package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session/sqlite"
)

type sliceLog []control.EventEnvelope

func (l sliceLog) EventsSince(_ context.Context, _ ids.SessionID, since uint64, limit int) ([]control.EventEnvelope, error) {
	var out []control.EventEnvelope
	for _, e := range l {
		if e.ID > since && (limit <= 0 || len(out) < limit) {
			out = append(out, e)
		}
	}
	return out, nil
}

type pageCountLog struct {
	sliceLog
	pages int
}

func (l *pageCountLog) EventsSince(ctx context.Context, s ids.SessionID, since uint64, limit int) ([]control.EventEnvelope, error) {
	l.pages++
	return l.sliceLog.EventsSince(ctx, s, since, limit)
}

type panicLog struct{}

func (panicLog) EventsSince(context.Context, ids.SessionID, uint64, int) ([]control.EventEnvelope, error) {
	panic("session store exploded")
}

func newBus(t *testing.T) *Bus {
	t.Helper()
	b := NewBus(ids.NewSessionID())
	t.Cleanup(b.Close)
	return b
}

func publishN(t *testing.T, b *Bus, n int) []control.EventEnvelope {
	t.Helper()
	out := make([]control.EventEnvelope, 0, n)
	for range n {
		env, err := b.Publish(control.TextDelta{Text: "x"}, "")
		must(t, err)
		out = append(out, env)
	}
	return out
}

func nextEnv(t *testing.T, ch <-chan control.EventEnvelope) control.EventEnvelope {
	t.Helper()
	select {
	case env, ok := <-ch:
		if !ok {
			t.Fatal("stream closed")
		}
		return env
	case <-time.After(time.Second):
		t.Fatal("no event")
		return control.EventEnvelope{}
	}
}

func assertIDs(t *testing.T, ch <-chan control.EventEnvelope, want ...uint64) {
	t.Helper()
	for _, w := range want {
		if got := nextEnv(t, ch).ID; got != w {
			t.Fatalf("got id %d, want %d", got, w)
		}
	}
}

func assertChannelClosed(t *testing.T, ch <-chan control.EventEnvelope) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if ok {
			_, ok = <-ch
		}
		if ok {
			t.Fatal("expected channel closed")
		}
	case <-time.After(time.Second):
		t.Fatal("channel never closed")
	}
}

func streamFrom(evs ...provider.StreamEvent) <-chan provider.StreamEvent {
	ch := make(chan provider.StreamEvent, len(evs))
	for _, ev := range evs {
		ch <- ev
	}
	close(ch)
	return ch
}

func TestBusPublishMonotonic(t *testing.T) {
	if all := publishN(t, newBus(t), 2); all[0].ID >= all[1].ID {
		t.Fatalf("non-monotonic IDs: %d >= %d", all[0].ID, all[1].ID)
	}
}

func TestBusSubscribeDelivery(t *testing.T) {
	b, want := newBus(t), []string{"a", "b", "c"}
	ch := b.Subscribe(t.Context())
	for _, s := range want {
		_, err := b.Publish(control.TextDelta{Text: s}, ids.NewClientID())
		must(t, err)
	}
	var got []string
	for range want {
		ev, err := control.DecodeEvent(nextEnv(t, ch))
		must(t, err)
		got = append(got, ev.(control.TextDelta).Text)
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestBusSubscribeCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := newBus(t).Subscribe(ctx)
	cancel()
	assertChannelClosed(t, ch)
}

func TestBusCloseClosesSubscribers(t *testing.T) {
	b := NewBus(ids.NewSessionID())
	ch := b.Subscribe(t.Context())
	b.Close()
	assertChannelClosed(t, ch)
}

func TestBusSlowSubscriberDoesntBlock(t *testing.T) {
	b, done := newBus(t), make(chan struct{})
	_ = b.Subscribe(t.Context())
	go func() {
		for range 1024 {
			_, _ = b.Publish(control.TextDelta{Text: "x"}, ids.NewClientID())
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blocked on slow subscriber")
	}
}

func TestSubscribeSinceReplaysThenLive(t *testing.T) {
	b := newBus(t)
	publishN(t, b, 3)
	ch := b.SubscribeSince(t.Context(), 1)
	assertIDs(t, ch, 2, 3)
	publishN(t, b, 1)
	assertIDs(t, ch, 4)
}

func TestSubscribeSinceReadsLog(t *testing.T) {
	b := newBus(t)
	b.histMax = 2
	b.SetLog(sliceLog(publishN(t, b, 5)))
	assertIDs(t, b.SubscribeSince(t.Context(), 0), 1, 2, 3, 4, 5)
}

func assertGapThenWindow(t *testing.T, b *Bus) {
	t.Helper()
	ch := b.SubscribeSince(t.Context(), 0)
	ev, err := control.DecodeEvent(nextEnv(t, ch))
	must(t, err)
	if gap, ok := ev.(control.StreamGap); !ok || gap.From != 1 || gap.To != 3 {
		t.Fatalf("first event = %+v, want StreamGap 1..3", ev)
	}
	assertIDs(t, ch, 4, 5)
}

func TestSubscribeSinceMarksGap(t *testing.T) {
	b := newBus(t)
	b.histMax = 2
	publishN(t, b, 5)
	assertGapThenWindow(t, b)
}

func TestSubscribeSinceLogPanicContained(t *testing.T) {
	b := newBus(t)
	b.histMax = 2
	publishN(t, b, 5)
	b.SetLog(panicLog{})
	assertGapThenWindow(t, b)
}

func TestSubBusSharesParentIDs(t *testing.T) {
	parent := newBus(t)
	sub := NewSubBus(parent, "agent_1")
	defer sub.Close()
	a, _ := parent.Publish(control.TextDelta{Text: "a"}, "")
	b, _ := sub.Publish(control.TextDelta{Text: "b"}, "")
	c, _ := parent.Publish(control.TextDelta{Text: "c"}, "")
	if !(a.ID < b.ID && b.ID < c.ID) || b.SubAgent != "agent_1" || a.SubAgent != "" {
		t.Fatalf("ids=%d,%d,%d tags=%q,%q", a.ID, b.ID, c.ID, a.SubAgent, b.SubAgent)
	}
}

func newPagedBus(t *testing.T) (*Bus, *pageCountLog) {
	t.Helper()
	b := newBus(t)
	b.histMax = 2
	log := &pageCountLog{sliceLog: sliceLog(publishN(t, b, 3*logPage+5))}
	b.SetLog(log)
	return b, log
}

func TestBacklogStopsPagingAtLimit(t *testing.T) {
	b, log := newPagedBus(t)
	if got := b.Backlog(t.Context(), 0, 10); len(got) != 10 || got[0].ID != 1 || got[9].ID != 10 || log.pages != 1 {
		t.Fatalf("len=%d pages=%d", len(got), log.pages)
	}
}

func TestBacklogStopsOnCancel(t *testing.T) {
	b, log := newPagedBus(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	b.Backlog(ctx, 0, 0)
	if log.pages > 1 {
		t.Fatalf("read %d pages after cancel", log.pages)
	}
}

func TestSubscribeAllNeverDrops(t *testing.T) {
	b := newBus(t)
	audit := b.SubscribeAll(t.Context())
	const n = 600
	go func() {
		for range n {
			_, _ = b.Publish(control.TextDelta{Text: "x"}, "")
		}
	}()
	time.Sleep(50 * time.Millisecond)
	for want := uint64(1); want <= n; want++ {
		assertIDs(t, audit, want)
	}
}

func TestCloseFreesBlockedPublish(t *testing.T) {
	b, done, closed := NewBus(ids.NewSessionID()), make(chan struct{}), make(chan struct{})
	_ = b.SubscribeAll(t.Context())
	go func() {
		defer close(done)
		for range 300 {
			_, _ = b.Publish(control.TextDelta{Text: "x"}, "")
		}
	}()
	time.Sleep(50 * time.Millisecond)
	go func() { b.Close(); close(closed) }()
	for _, ch := range []chan struct{}{closed, done} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("Close or blocked publish hung")
		}
	}
}

func TestWindowAndLogAnswerSinceAlike(t *testing.T) {
	bus := newBus(t)
	sub := NewSubBus(bus, "helper")
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "sessions.db"))
	must(t, err)
	defer store.Close()
	for i := range 12 {
		b := bus
		if i%4 == 3 {
			b = sub
		}
		env, err := b.Publish(control.TextDelta{Text: fmt.Sprintf("event %d", i)}, ids.ClientID("cli_x"))
		must(t, err)
		must(t, store.AppendEvent(context.Background(), env))
	}
	for _, since := range []uint64{0, 1, 3, 4, 7, 11, 12, 20} {
		window, _ := bus.windowSince(since)
		all, err := store.EventsSince(context.Background(), bus.Session(), since, 0)
		must(t, err)
		logged := slices.DeleteFunc(all, func(env control.EventEnvelope) bool { return env.SubAgent != "" })
		if !slices.EqualFunc(window, logged, func(w, l control.EventEnvelope) bool {
			return w.ID == l.ID && w.Kind == l.Kind && w.Originator == l.Originator && string(w.Payload) == string(l.Payload) && w.TS.Equal(l.TS)
		}) {
			t.Errorf("since %d: window=%+v log=%+v", since, window, logged)
		}
	}
}

func TestCollectStreamTextOnly(t *testing.T) {
	b := newBus(t)
	sub := b.Subscribe(t.Context())
	s, err := CollectStream(context.Background(), b, ids.NewClientID(), streamFrom(
		provider.StreamEvent{Kind: provider.KindTextDelta, Text: "Hello"},
		provider.StreamEvent{Kind: provider.KindTextDelta, Text: " world"},
		provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"},
	))
	if err != nil || s.Text != "Hello world" || s.FinishReason != "stop" {
		t.Fatalf("summary=%+v err=%v", s, err)
	}
	count := 0
	for _, k := range drainKinds(sub, 50*time.Millisecond) {
		if k == "TextDelta" {
			count++
		}
	}
	if count != 2 {
		t.Errorf("got %d TextDelta events, want 2", count)
	}
}

func TestCollectStreamToolUse(t *testing.T) {
	s, err := CollectStream(context.Background(), newBus(t), ids.NewClientID(), streamFrom(
		provider.StreamEvent{Kind: provider.KindToolUseStart, ToolUse: &control.ToolUse{ID: "call_x", Name: "Echo"}},
		provider.StreamEvent{Kind: provider.KindToolUseDelta, InputDelta: `{"text"`},
		provider.StreamEvent{Kind: provider.KindToolUseDelta, InputDelta: `:"hi"}`},
		provider.StreamEvent{Kind: provider.KindToolUseStop},
		provider.StreamEvent{Kind: provider.KindStop, FinishReason: "tool_use"},
	))
	if err != nil || len(s.ToolUses) != 1 || s.ToolUses[0].Name != "Echo" || !strings.Contains(string(s.ToolUses[0].Input), `"text":"hi"`) {
		t.Fatalf("summary=%+v err=%v", s, err)
	}
}

func TestCollectStreamErrorAborts(t *testing.T) {
	if s, err := CollectStream(context.Background(), newBus(t), ids.NewClientID(), streamFrom(
		provider.StreamEvent{Kind: provider.KindTextDelta, Text: "partial"},
		provider.StreamEvent{Kind: provider.KindError, Err: ErrStreamClosed},
	)); err == nil || s.Text != "partial" {
		t.Fatalf("summary=%+v err=%v", s, err)
	}
}

func TestCollectStreamFailsClosedOnBareClose(t *testing.T) {
	for _, tc := range []struct {
		name, wantText string
		events         []provider.StreamEvent
		wantErr        bool
	}{
		{"bare close mid text", "partial", []provider.StreamEvent{{Kind: provider.KindTextDelta, Text: "par"}, {Kind: provider.KindTextDelta, Text: "tial"}}, true},
		{"bare close mid tool args", "", []provider.StreamEvent{{Kind: provider.KindToolUseStart, ToolUse: &control.ToolUse{ID: "call_x", Name: "Echo"}}, {Kind: provider.KindToolUseDelta, InputDelta: `{"path":"/et`}}, true},
		{"empty stream, no terminal", "", nil, true},
		{"close after KindStop succeeds", "", textRound("done"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := CollectStream(context.Background(), newBus(t), ids.NewClientID(), streamFrom(tc.events...))
			if tc.wantErr != (err != nil) || (tc.wantErr && !errors.Is(err, ErrStreamClosed)) {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if tc.wantText != "" && s.Text != tc.wantText {
				t.Errorf("partial text=%q, want %q", s.Text, tc.wantText)
			}
		})
	}
}

func TestRunTurnBareCloseNotRecordedComplete(t *testing.T) {
	e := newTestEngine(t, &fakeProvider{scripts: [][]provider.StreamEvent{{{Kind: provider.KindTextDelta, Text: "The answer is 4"}}}}, "fake-model", nil)
	if err := e.RunTurn(context.Background(), ids.NewClientID(), SimpleInput("hi")); err == nil {
		t.Error("RunTurn returned nil on bare close")
	}
	if n := len(e.History); n > 0 && e.History[n-1].Role == provider.RoleAssistant {
		t.Errorf("truncated stream appended to History (%d entries)", n)
	}
	if te := turnEnds(t, e.Bus); len(te) == 0 || te[0].Reason == "complete" {
		t.Errorf("TurnEnded = %+v, want error reason", te)
	}
}

func TestTruncatedToolInputKeepsHistoryValid(t *testing.T) {
	b := newBus(t)
	s, err := CollectStream(context.Background(), b, ids.NewClientID(), streamFrom(
		provider.StreamEvent{Kind: provider.KindToolUseStart, ToolUse: &control.ToolUse{ID: "call_x", Name: "Echo"}},
		provider.StreamEvent{Kind: provider.KindToolUseDelta, InputDelta: `{"path":"/et`},
		provider.StreamEvent{Kind: provider.KindToolUseStop},
		provider.StreamEvent{Kind: provider.KindStop, FinishReason: "tool_calls"},
	))
	if err != nil || len(s.ToolUses) != 1 {
		t.Fatalf("summary=%+v err=%v", s, err)
	}
	if _, err := json.Marshal(assistantContentFromSummary(s)); err != nil {
		t.Errorf("assistant content marshal: %v", err)
	}
	if _, err := control.EncodeEvent(1, control.ToolCallStarted{CallID: ids.NewCallID(), Tool: "Echo", Args: s.ToolUses[0].Input}, b.Session(), ids.NewClientID(), time.Now()); err != nil {
		t.Errorf("ToolCallStarted EncodeEvent: %v", err)
	}
}

func runStreamCap(t *testing.T, capBytes int, evs []provider.StreamEvent) (StreamSummary, error) {
	t.Helper()
	ch := make(chan provider.StreamEvent, 64)
	go func() {
		defer close(ch)
		for _, ev := range evs {
			ch <- ev
		}
		ch <- provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"}
	}()
	s, err := CollectStreamWithCap(context.Background(), newBus(t), ids.NewClientID(), ch, capBytes)
	go func() {
		for range ch {
		}
	}()
	return s, err
}

func repeatEvent(n int, ev provider.StreamEvent) []provider.StreamEvent {
	out := make([]provider.StreamEvent, n)
	for i := range out {
		out[i] = ev
	}
	return out
}

func thinkingBytes(s StreamSummary) int {
	total := 0
	for _, b := range s.Thinking {
		total += len(b)
	}
	return total
}

func TestCollectStreamCapsTurnBytes(t *testing.T) {
	if DefaultMaxStreamBytesPerTurn != 8<<20 {
		t.Fatalf("DefaultMaxStreamBytesPerTurn = %d, want 8 MiB", DefaultMaxStreamBytesPerTurn)
	}
	const capBytes = 1 << 20
	toolEvs := append([]provider.StreamEvent{{Kind: provider.KindToolUseStart, ToolUse: &control.ToolUse{ID: "call_cap", Name: "Echo"}}},
		repeatEvent(300, provider.StreamEvent{Kind: provider.KindToolUseDelta, InputDelta: strings.Repeat("x", 8192)})...)
	for _, tc := range []struct {
		name string
		cap  int
		evs  []provider.StreamEvent
		kept func(StreamSummary) bool
	}{
		{"text deltas", capBytes, repeatEvent(300, provider.StreamEvent{Kind: provider.KindTextDelta, Text: strings.Repeat("a", 8192)}), func(s StreamSummary) bool { return len(s.Text) > 0 && len(s.Text) <= capBytes }},
		{"thinking deltas", capBytes, repeatEvent(300, provider.StreamEvent{Kind: provider.KindThinkingDelta, Thinking: []byte(strings.Repeat("t", 8192))}), func(s StreamSummary) bool { n := thinkingBytes(s); return n > 0 && n <= capBytes }},
		{"tool-call argument deltas", capBytes, toolEvs, func(s StreamSummary) bool { return len(s.ToolUses) == 1 && len(s.ToolUses[0].Input) > 0 }},
		{"default cap enforced", 0, repeatEvent(144, provider.StreamEvent{Kind: provider.KindTextDelta, Text: strings.Repeat("a", 64*1024)}), func(s StreamSummary) bool { return len(s.Text) <= DefaultMaxStreamBytesPerTurn }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if s, err := runStreamCap(t, tc.cap, tc.evs); !errors.Is(err, ErrStreamCapExceeded) || !tc.kept(s) {
				t.Fatalf("err=%v summary=%+v", err, s)
			}
		})
	}
}

func TestStreamCapsToolUseHeadersAndThinking(t *testing.T) {
	t.Run("tool use headers count against cap", func(t *testing.T) {
		var evs []provider.StreamEvent
		for range 10 {
			evs = append(evs, provider.StreamEvent{Kind: provider.KindToolUseStart, ToolUse: &control.ToolUse{ID: "call_big", Name: strings.Repeat("n", 512)}}, provider.StreamEvent{Kind: provider.KindToolUseStop})
		}
		if _, err := runStreamCap(t, 1024, evs); !errors.Is(err, ErrStreamCapExceeded) {
			t.Errorf("err=%v, want ErrStreamCapExceeded", err)
		}
	})
	t.Run("invalid thinking JSON stays marshalable", func(t *testing.T) {
		b := newBus(t)
		s, err := CollectStream(context.Background(), b, ids.NewClientID(), streamFrom(
			provider.StreamEvent{Kind: provider.KindThinkingDelta, Thinking: []byte(`{"thought":"cut`)},
			provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"},
		))
		must(t, err)
		if _, err := json.Marshal(assistantContentFromSummary(s)); err != nil {
			t.Errorf("assistant marshal: %v", err)
		}
		if _, err := control.EncodeEvent(1, control.ThinkingDelta{Block: s.Thinking[0]}, b.Session(), ids.NewClientID(), time.Now()); err != nil {
			t.Errorf("ThinkingDelta EncodeEvent: %v", err)
		}
	})
}
