package event_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/internal/reexectest"
)

type gateFanout struct {
	gate    chan struct{}
	entered chan struct{}
	once    sync.Once
	mu      sync.Mutex
	got     []string
}

func (g *gateFanout) Publish(_ context.Context, _ string, p []byte) error {
	g.once.Do(func() { close(g.entered) })
	<-g.gate
	g.mu.Lock()
	g.got = append(g.got, string(p))
	g.mu.Unlock()
	return nil
}

func (g *gateFanout) Subscribe(string, func([]byte)) (func(), error) { return func() {}, nil }

func TestAttachFanoutRefusesNil(t *testing.T) {
	if stop, err := event.AttachFanout(event.NewEventBus(), nil); err == nil || stop != nil {
		t.Fatalf("AttachFanout(nil) = %v, %v; want an error and no stop", stop != nil, err)
	}
}

func TestBridgeOverflowDropsOldest(t *testing.T) {
	f := &gateFanout{gate: make(chan struct{}), entered: make(chan struct{})}
	bus := event.NewEventBus()
	stop, err := event.AttachFanout(bus, f)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx := context.Background()
	_ = bus.Emit(ctx, event.Event{Type: "t", Data: 0})
	select {
	case <-f.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the publisher never took the first envelope")
	}
	for i := 1; i < 400; i++ {
		_ = bus.Emit(ctx, event.Event{Type: "t", Data: i})
	}
	close(f.gate)
	want := []int{0}
	for i := 400 - 256; i < 400; i++ {
		want = append(want, i)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		n := len(f.got)
		f.mu.Unlock()
		if n >= len(want) || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	var got []int
	for _, raw := range f.got {
		_, body, err := fanout.Unwrap([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		var ev struct{ Data int }
		if err := json.Unmarshal(body, &ev); err != nil {
			t.Fatal(err)
		}
		got = append(got, ev.Data)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("published %d events %v, want the in-flight 0 and the newest 256 (144..399)", len(got), got)
	}
}

func TestEmitStampsAZeroTimestamp(t *testing.T) {
	bus := event.NewEventBus()
	seen := make(chan time.Time, 3)
	bus.On("t", func(_ context.Context, e event.Event) error { seen <- e.Timestamp; return nil })
	_ = bus.Emit(context.Background(), event.Event{Type: "t"})
	_ = bus.EmitStrict(context.Background(), event.Event{Type: "t"})
	bus.EmitAsync(context.Background(), event.Event{Type: "t"})
	for range 3 {
		select {
		case ts := <-seen:
			if ts.IsZero() {
				t.Fatal("a handler saw a zero Timestamp")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("handler not called")
		}
	}
}

func TestBridgeMarshalLogKeepsPublishing(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	defer slog.SetDefault(previous)

	buses, _, stop := attachBuses(t, 2)
	defer stop()
	origin, remote := buses[0], buses[1]
	delivered := make(chan struct{}, 1)
	remote.On("valid", func(context.Context, event.Event) error {
		delivered <- struct{}{}
		return nil
	})
	for _, data := range []any{make(chan int), func() {}} {
		if err := origin.Emit(context.Background(), event.Event{Type: "invalid", Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	if err := origin.Emit(context.Background(), event.Event{Type: "valid", Data: "still published"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-delivered:
	case <-time.After(2 * time.Second):
		t.Fatal("valid event after marshal failures was not published")
	}
	message := output.String()
	if strings.Count(message, "non-marshalable") != 1 || strings.Contains(message, "disabled") || !strings.Contains(message, "later events") || !strings.Contains(message, "logging once") {
		t.Fatalf("marshal log must describe a per-event skip and log-once policy: %s", message)
	}
}

func TestEventBus_EmitNilHandlerDoesNotPanic(t *testing.T) {
	t.Parallel()
	bus := event.NewEventBus()
	bus.On("thing.happened", nil)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("SECURITY: [event] Emit panicked on nil handler: %v. Attack: process crash via nil event subscriber.", r)
		}
	}()

	_ = bus.Emit(context.Background(), event.Event{Type: "thing.happened"})
}

func TestEventBus_EmitPanickingHandlerDoesNotCrash(t *testing.T) {
	t.Parallel()
	bus := event.NewEventBus()
	bus.On("thing.happened", func(context.Context, event.Event) error {
		panic("boom")
	})

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("SECURITY: [event] Emit propagated handler panic: %v. Attack: synchronous event-triggered process crash.", r)
		}
	}()

	_ = bus.Emit(context.Background(), event.Event{Type: "thing.happened"})
}

func TestEventBus_EmitAsyncPanickingHandlerDoesNotCrashProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv("GOFASTR_EVENT_ASYNC_PANIC") == "1" {
		bus := event.NewEventBus()
		bus.On("thing.happened", func(context.Context, event.Event) error {
			panic("boom")
		})
		bus.EmitAsync(context.Background(), event.Event{Type: "thing.happened"})
		time.Sleep(100 * time.Millisecond)
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestEventBus_EmitAsyncPanickingHandlerDoesNotCrashProcess$")
	cmd.Env = append(os.Environ(), "GOFASTR_EVENT_ASYNC_PANIC=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("SECURITY: [event] EmitAsync panicking handler crashed subprocess: %v\n%s", err, out)
	}
}

func TestEventBus_SubscribeNilHandlerDoesNotRetainSubscription(t *testing.T) {
	t.Parallel()
	bus := event.NewEventBus()
	bus.Subscribe("thing.happened", nil)

	if got := len(bus.Snapshot("thing.happened")); got != 0 {
		t.Fatalf("SECURITY: [event] nil handler was retained as a live subscription (count=%d). Attack: latent process crash via nil subscriber registration.", got)
	}
}

func TestEventBus_EmitAsyncNilHandlerDoesNotCrashProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv("GOFASTR_EVENT_ASYNC_NIL") == "1" {
		bus := event.NewEventBus()
		bus.On("thing.happened", nil)
		bus.EmitAsync(context.Background(), event.Event{Type: "thing.happened"})
		time.Sleep(100 * time.Millisecond)
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestEventBus_EmitAsyncNilHandlerDoesNotCrashProcess$")
	cmd.Env = append(os.Environ(), "GOFASTR_EVENT_ASYNC_NIL=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("SECURITY: [event] EmitAsync nil handler crashed subprocess: %v\n%s", err, out)
	}
}

// ---------------------------------------------------------------------------
// Property: EmitStrict SURFACES a panicking subscriber as a delivery error
// instead of swallowing it — the exact contract the transactional outbox's
// relay depends on (a panicking consumer must be retried/dead-lettered,
// never silently credited as delivered).
// ---------------------------------------------------------------------------

func TestEventBus_EmitStrictSurfacesPanicAsError(t *testing.T) {
	t.Parallel()
	bus := event.NewEventBus()
	bus.On("order.placed", func(context.Context, event.Event) error {
		panic("consumer bug")
	})
	afterRan := false
	bus.On("order.placed", func(context.Context, event.Event) error {
		afterRan = true
		return nil
	})

	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: [event] EmitStrict let a subscriber panic escape: %v", r)
			}
		}()
		err = bus.EmitStrict(context.Background(), event.Event{Type: "order.placed"})
	}()
	if err == nil {
		t.Fatal("SECURITY: [event] EmitStrict swallowed a panicking subscriber (outbox would dead-mark it dispatched)")
	}
	if afterRan {
		t.Error("EmitStrict continued to later subscribers after a panicking one (first-error-stops violated)")
	}
}

// ---------------------------------------------------------------------------
// Property: Emit stops at the FIRST handler error and returns it — later
// subscribers are skipped for that event, deterministically, regardless of
// registration order. A bus that kept delivering after an error would run
// side effects for an event whose earlier consumer already rejected it.
// ---------------------------------------------------------------------------

func TestEventBus_EmitStopsAtFirstHandlerError(t *testing.T) {
	t.Parallel()
	bus := event.NewEventBus()
	var calls []int
	reject := errors.New("rejected")
	bus.On("t", func(context.Context, event.Event) error {
		calls = append(calls, 1)
		return reject
	})
	bus.On("t", func(context.Context, event.Event) error {
		calls = append(calls, 2)
		return nil
	})

	if err := bus.Emit(context.Background(), event.Event{Type: "t"}); !errors.Is(err, reject) {
		t.Fatalf("Emit err = %v, want the first handler's error", err)
	}
	if len(calls) != 1 {
		t.Errorf("handlers called = %v, want only the first (short-circuit on error)", calls)
	}
}

// ---------------------------------------------------------------------------
// Property: a subscription's cancel removes exactly its own handler — safe
// to call repeatedly, never a sibling's registration. A cancel that
// over-removed would silently unsubscribe an unrelated consumer; one that
// under-removed would keep delivering to a torn-down subscriber.
// ---------------------------------------------------------------------------

func TestEventBus_CancelRemovesOnlyOwnSubscription(t *testing.T) {
	t.Parallel()
	bus := event.NewEventBus()
	aGots, bGots := 0, 0

	cancelA := bus.Subscribe("t", func(context.Context, event.Event) error {
		aGots++
		return nil
	})
	cancelB := bus.Subscribe("t", func(context.Context, event.Event) error {
		bGots++
		return nil
	})

	cancelA()
	cancelA() // idempotent
	if err := bus.Emit(context.Background(), event.Event{Type: "t"}); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	if aGots != 0 {
		t.Errorf("cancelled subscriber A still received %d events", aGots)
	}
	if bGots != 1 {
		t.Errorf("sibling B received %d events, want 1 (cancel must not touch siblings)", bGots)
	}
	cancelB()
}

// ---------------------------------------------------------------------------
// Property: panic isolation at the fanout bridge's publisher goroutine —
// AttachFanout hands a framework-owned goroutine to host-supplied backend
// code (fanout.Fanout.Publish); a panic there is recovered and logged
// like the marshal-failure path, and the goroutine keeps draining the
// documented lossy best-effort lane instead of killing the process.
// ---------------------------------------------------------------------------

const bridgePanicChildEnv = "GOFASTR_TEST_EVENT_BRIDGE_PANIC_CHILD"

// TestBridgePublishPanicContained: a panicking fanout backend must not
// kill the process from the bridge's publisher goroutine, and the
// goroutine must survive to publish later events. Proven by re-exec.
func TestBridgePublishPanicContained(t *testing.T) {
	if os.Getenv(bridgePanicChildEnv) == "1" {
		bridgePublishPanicChild()
		return // unreachable; the child exits
	}

	reexectest.RunChild(t, "TestBridgePublishPanicContained", bridgePanicChildEnv,
		"[bridge-publish-panic]",
		"[bridge-publish-panic] a panicking fanout backend killed the whole process "+
			"from the bridge's publisher goroutine")
}

// panicFanout panics on its first Publish (a backend bug) and succeeds
// afterwards, so survival is observable: the second emit must still be
// published by a living publisher goroutine.
type panicFanout struct {
	calls atomic.Int32
}

func (f *panicFanout) Publish(_ context.Context, _ string, _ []byte) error {
	if f.calls.Add(1) == 1 {
		panic("fanout backend bug on first publish")
	}
	return nil
}

func (f *panicFanout) Subscribe(_ string, _ func([]byte)) (func(), error) {
	return func() {}, nil
}

// bridgePublishPanicChild is the child-side scenario. It never returns.
func bridgePublishPanicChild() {
	eb := event.NewEventBus()
	f := &panicFanout{}
	stop, err := event.AttachFanout(eb, f)
	if err != nil {
		os.Exit(10)
	}
	defer stop()

	// First emit: the tap enqueues synchronously; the publisher goroutine
	// calls f.Publish, which panics. Without the recover guard this
	// terminates the process (exit status 2).
	if err := eb.Emit(context.Background(), event.Event{Type: "bridge.ping", Data: map[string]any{"n": 1}}); err != nil {
		os.Exit(11)
	}
	// Second emit: proves the publisher goroutine (and the process)
	// survived the first panic and kept draining the bridge queue.
	if err := eb.Emit(context.Background(), event.Event{Type: "bridge.ping", Data: map[string]any{"n": 2}}); err != nil {
		os.Exit(12)
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if f.calls.Load() < 2 {
		os.Exit(13) // publisher goroutine died or stalled: second publish never happened
	}
	os.Exit(0)
}

type badPanicStringer struct{}

func (badPanicStringer) String() string { panic("stringer exploded") }

// TestEmitStrictPanicScrubbedAndSafe pins that emitStrict scrubs recovered
// panic values in its returned error and emitSafe/emitStrict scrub event_type
// in their error logs.
func TestEmitStrictPanicScrubbedAndSafe(t *testing.T) {
	bus := event.NewEventBus()
	bus.On("order.ok", func(context.Context, event.Event) error { panic("consumer bug") })
	if err := bus.EmitStrict(context.Background(), event.Event{Type: "order.ok"}); err == nil || !strings.Contains(err.Error(), "consumer bug") {
		t.Fatalf("clean panic err = %v, want consumer bug", err)
	}

	busCtrl := event.NewEventBus()
	busCtrl.On("order.ctrl", func(context.Context, event.Event) error {
		panic("boom\r\nforged\x1b[2J\u202e")
	})
	err := busCtrl.EmitStrict(context.Background(), event.Event{Type: "order.ctrl"})
	if err == nil || strings.ContainsAny(err.Error(), "\r\n\x1b\u202e") {
		t.Errorf("EmitStrict returned nil or unscrubbed panic error: %v", err)
	}

	busStr := event.NewEventBus()
	busStr.On("order.str", func(context.Context, event.Event) error { panic(badPanicStringer{}) })
	if err := busStr.EmitStrict(context.Background(), event.Event{Type: "order.str"}); err == nil {
		t.Error("EmitStrict returned nil on panicking Stringer")
	}

	assertEventTypeLogScrubbed(t)
}

func assertEventTypeLogScrubbed(t *testing.T) {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	dirtyType := "evt\nforged\x1b[2J\u202e"
	bus := event.NewEventBus()
	bus.On(dirtyType, func(context.Context, event.Event) error { panic("x") })
	_ = bus.Emit(context.Background(), event.Event{Type: dirtyType})
	_ = bus.EmitStrict(context.Background(), event.Event{Type: dirtyType})

	for i, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("line %d json: %v", i, err)
		}
		if et, _ := rec["event_type"].(string); strings.ContainsAny(et, "\r\n\x1b\u202e") {
			t.Errorf("log record %d emitted raw control/bidi bytes in event_type: %q", i, et)
		}
	}
}

// attachBuses wires n buses to a single InProcess fanout, returning the buses
// and a single stop that detaches all of them. Each bus gets a handler for
// "ping" that increments its counter.
func attachBuses(t *testing.T, n int) (buses []*event.EventBus, counts []*int64, stop func()) {
	t.Helper()
	f := fanout.NewInProcess()
	buses = make([]*event.EventBus, n)
	counts = make([]*int64, n)
	stops := make([]func(), n)
	for i := range buses {
		buses[i] = event.NewEventBus()
		var c int64
		counts[i] = &c
		buses[i].On("ping", func(_ context.Context, _ event.Event) error {
			atomic.AddInt64(&c, 1)
			return nil
		})
		s, err := event.AttachFanout(buses[i], f)
		if err != nil {
			t.Fatalf("AttachFanout[%d]: %v", i, err)
		}
		stops[i] = s
	}
	return buses, counts, func() {
		for _, s := range stops {
			s()
		}
	}
}

// waitCounter polls c until it reaches want or the deadline passes.
func waitCounter(t *testing.T, c *int64, want int64, msg string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt64(c) >= want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("%s: counter = %d, want >= %d", msg, atomic.LoadInt64(c), want)
}

// TestBridgeTwoBusCrossDelivery: an Emit on bus A fires the handler on bus B
// (connected to the other replica via the shared fanout).
func TestBridgeTwoBusCrossDelivery(t *testing.T) {
	buses, counts, stop := attachBuses(t, 2)
	defer stop()

	if err := buses[0].Emit(context.Background(), event.Event{Type: "ping"}); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	// A fires synchronously (1), B fires via remote re-emit.
	waitCounter(t, counts[0], 1, "bus A")
	waitCounter(t, counts[1], 1, "bus B")
}

// TestBridgeThreeBusExactlyOnce: a 3-bus network delivers each event exactly
// once per remote bus and never loops or duplicates, the core loop guard.
func TestBridgeThreeBusExactlyOnce(t *testing.T) {
	buses, counts, stop := attachBuses(t, 3)
	defer stop()

	if err := buses[0].Emit(context.Background(), event.Event{Type: "ping", Data: map[string]any{"k": "v"}}); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	waitCounter(t, counts[0], 1, "bus A (origin)")
	waitCounter(t, counts[1], 1, "bus B")
	waitCounter(t, counts[2], 1, "bus C")

	// Give any would-be loop time to manifest, then assert exactly-once.
	time.Sleep(120 * time.Millisecond)
	for i, c := range counts {
		if got := atomic.LoadInt64(c); got != 1 {
			t.Fatalf("bus %d fired %d times, want exactly 1 (loop/duplicate detected)", i, got)
		}
	}
}

// TestBridgeDataRoundTripsAsMap: remote handlers see Event.Data as a
// map[string]any (JSON round-trip), even though it was emitted as a typed map.
func TestBridgeDataRoundTripsAsMap(t *testing.T) {
	f := fanout.NewInProcess()
	busA := event.NewEventBus()
	busB := event.NewEventBus()
	stopA, _ := event.AttachFanout(busA, f)
	defer stopA()
	stopB, _ := event.AttachFanout(busB, f)
	defer stopB()

	got := make(chan event.Event, 1)
	busB.On("ping", func(_ context.Context, e event.Event) error {
		got <- e
		return nil
	})

	_ = busA.Emit(context.Background(), event.Event{
		Type: "ping",
		Data: map[string]any{"entity": "widget", "count": float64(3)},
	})
	select {
	case e := <-got:
		m, ok := e.Data.(map[string]any)
		if !ok {
			t.Fatalf("remote Data type = %T, want map[string]any", e.Data)
		}
		if m["entity"] != "widget" {
			t.Errorf("entity = %v, want widget", m["entity"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for remote delivery")
	}
}

// TestBridgeMarshalFailureSkipsPublish: an event whose Data can't be JSON-
// marshalled is skipped for remote publish but still delivered locally.
func TestBridgeMarshalFailureSkipsPublish(t *testing.T) {
	f := fanout.NewInProcess()
	busA := event.NewEventBus()
	busB := event.NewEventBus()
	stopA, _ := event.AttachFanout(busA, f)
	defer stopA()
	stopB, _ := event.AttachFanout(busB, f)
	defer stopB()

	var aLocal int64
	busA.On("bad", func(context.Context, event.Event) error {
		atomic.AddInt64(&aLocal, 1)
		return nil
	})
	var bRemote atomic.Int64
	busB.On("bad", func(context.Context, event.Event) error {
		bRemote.Add(1)
		return nil
	})

	// A channel is not JSON-marshalable.
	_ = busA.Emit(context.Background(), event.Event{
		Type: "bad",
		Data: make(chan int),
	})

	// Local delivery on A must still work.
	waitCounter(t, &aLocal, 1, "local emit on A")
	// Remote must NOT have been published (marshal failed), so B stays 0.
	time.Sleep(120 * time.Millisecond)
	if got := bRemote.Load(); got != 0 {
		t.Fatalf("marshal-failed event was delivered to remote bus B (%d times); publish should have been skipped", got)
	}
}

func TestBridgePreservesJSONNumbersOutsideFloatRange(t *testing.T) {
	buses, _, stop := attachBuses(t, 2)
	defer stop()
	got := make(chan any, 1)
	buses[1].On("numbers", func(_ context.Context, ev event.Event) error {
		got <- ev.Data
		return nil
	})
	want := []any{json.Number("1e400"), json.Number("-1e-400")}
	if err := buses[0].Emit(t.Context(), event.Event{Type: "numbers", Data: want}); err != nil {
		t.Fatal(err)
	}
	select {
	case payload := <-got:
		encoded, err := json.Marshal(payload)
		if err != nil || string(encoded) != `[1e400,-1e-400]` {
			t.Fatalf("remote subscriber received %s (%v), want the original numbers", encoded, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("remote subscriber did not receive the payload")
	}
}

// TestBridgeStopDetaches: after stop(), an Emit on A is no longer mirrored to
// the fanout, so B never sees it.
func TestBridgeStopDetaches(t *testing.T) {
	f := fanout.NewInProcess()
	busA := event.NewEventBus()
	busB := event.NewEventBus()
	stopA, _ := event.AttachFanout(busA, f)
	stopB, _ := event.AttachFanout(busB, f)
	defer stopB()

	var bRemote int64
	busB.On("ping", func(context.Context, event.Event) error {
		atomic.AddInt64(&bRemote, 1)
		return nil
	})

	// Confirm it works before stop.
	_ = busA.Emit(context.Background(), event.Event{Type: "ping"})
	waitCounter(t, &bRemote, 1, "before stop")

	stopA()
	// Reset and emit again; B must not advance.
	prev := atomic.LoadInt64(&bRemote)
	_ = busA.Emit(context.Background(), event.Event{Type: "ping"})
	time.Sleep(120 * time.Millisecond)
	if got := atomic.LoadInt64(&bRemote); got != prev {
		t.Fatalf("after stop, B advanced %d -> %d; A's tap should be detached", prev, got)
	}
}

// TestBridgeEmitAsyncCrossDelivers: EmitAsync (the path crud.EmitEvent uses)
// also crosses replicas via the tap.
func TestBridgeEmitAsyncCrossDelivers(t *testing.T) {
	buses, counts, stop := attachBuses(t, 2)
	defer stop()

	buses[0].EmitAsync(context.Background(), event.Event{Type: "ping"})
	waitCounter(t, counts[0], 1, "bus A (async)")
	waitCounter(t, counts[1], 1, "bus B (async)")
}

// stallFanout is a fanout.Fanout whose Publish blocks until release is closed
// (ignoring ctx, like a pathological stalled backend). Used to prove the
// bridge tap never blocks a synchronous emitter on a stalled backend.
type stallFanout struct {
	release <-chan struct{}
}

func (s *stallFanout) Publish(_ context.Context, _ string, _ []byte) error {
	<-s.release
	return nil
}
func (s *stallFanout) Subscribe(_ string, _ func([]byte)) (func(), error) {
	return func() {}, nil
}

func TestBridgeReportsDroppingOldestEvent(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	release := make(chan struct{})
	bus := event.NewEventBus()
	stop, err := event.AttachFanout(bus, &stallFanout{release: release})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		close(release)
		stop()
	}()
	for range 600 {
		if err := bus.Emit(t.Context(), event.Event{Type: "ping"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Count(logs.String(), "publish queue overflowed"); got != 1 {
		t.Fatalf("logged %d overflows, want one", got)
	}
}

type cancelableFanout struct {
	started chan struct{}
	release chan struct{}
}

func (f *cancelableFanout) Publish(ctx context.Context, _ string, _ []byte) error {
	close(f.started)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-f.release:
		return nil
	}
}

func (*cancelableFanout) Subscribe(string, func([]byte)) (func(), error) {
	return func() {}, nil
}

func TestBridgeStopCancelsActivePublish(t *testing.T) {
	backend := &cancelableFanout{started: make(chan struct{}), release: make(chan struct{})}
	defer close(backend.release)
	bus := event.NewEventBus()
	stop, err := event.AttachFanout(bus, backend)
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Emit(t.Context(), event.Event{Type: "ping"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-backend.started:
	case <-time.After(2 * time.Second):
		t.Fatal("publisher did not start")
	}
	done := make(chan struct{})
	go func() {
		stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop waited for the publish timeout instead of canceling the publish")
	}
}

// TestBridgeEmitDoesNotBlockOnStalledFanout: a fanout whose Publish blocks
// forever must not stall Emit, the tap enqueues to a bounded queue serviced
// by a dedicated goroutine, so synchronous emitters return promptly and
// overflow drops oldest (lossy real-time lane).
func TestBridgeEmitDoesNotBlockOnStalledFanout(t *testing.T) {
	release := make(chan struct{})
	bus := event.NewEventBus()
	stop, err := event.AttachFanout(bus, &stallFanout{release: release})
	if err != nil {
		t.Fatalf("AttachFanout: %v", err)
	}

	// Emit far more than the queue depth while the backend is stalled; none
	// of these should block.
	start := time.Now()
	for range 600 {
		if err := bus.Emit(context.Background(), event.Event{Type: "x"}); err != nil {
			close(release)
			stop()
			t.Fatalf("Emit: %v", err)
		}
	}
	if d := time.Since(start); d > time.Second {
		close(release)
		stop()
		t.Fatalf("Emit blocked %s on a stalled fanout backend (tap must be non-blocking)", d)
	}

	// Release the backend so the publisher goroutine can finish and stop() returns.
	close(release)
	stop()
}

// TestAttachFanoutRejectsDoubleAttach: a second AttachFanout on the same bus
// must error (otherwise the first subscription stays live with a stale nodeID
// and echoes this bus's own emissions back to its handlers, double delivery).
func TestAttachFanoutRejectsDoubleAttach(t *testing.T) {
	f := fanout.NewInProcess()
	bus := event.NewEventBus()
	stop1, err := event.AttachFanout(bus, f)
	if err != nil {
		t.Fatalf("attach 1: %v", err)
	}
	defer stop1()
	if _, err := event.AttachFanout(bus, f); err == nil {
		t.Fatal("expected error on double AttachFanout, got nil")
	}
	// A single local emit still delivers exactly once (no self-echo via a
	// stale first subscription).
	var n atomic.Int64
	bus.On("ping", func(context.Context, event.Event) error { n.Add(1); return nil })
	if err := bus.Emit(context.Background(), event.Event{Type: "ping"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if got := n.Load(); got != 1 {
		t.Errorf("handler fired %d times for one local Emit, want 1", got)
	}
}

// TestAttachFanoutDetachReattach: stop() clears the attachment guard so
// detach→attach works (a transient detach must not permanently lock the bus).
func TestAttachFanoutDetachReattach(t *testing.T) {
	f := fanout.NewInProcess()
	bus := event.NewEventBus()
	stop1, err := event.AttachFanout(bus, f)
	if err != nil {
		t.Fatalf("attach 1: %v", err)
	}
	stop1() // detach clears the guard
	stop2, err := event.AttachFanout(bus, f)
	if err != nil {
		t.Fatalf("reattach after detach failed: %v", err)
	}
	stop2()
}

type delayedFanout struct {
	payload []byte
	deliver func([]byte)
}

func (f *delayedFanout) Publish(_ context.Context, _ string, payload []byte) error {
	f.payload = payload
	return nil
}

func (f *delayedFanout) Subscribe(_ string, fn func([]byte)) (func(), error) {
	f.deliver = fn
	return func() { f.deliver = nil }, nil
}

func TestBridgeReattachDropsDelayedSelfEcho(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := new(delayedFanout)
		bus := event.NewEventBus()
		var calls atomic.Int64
		bus.On("ping", func(context.Context, event.Event) error {
			calls.Add(1)
			return nil
		})
		stop, err := event.AttachFanout(bus, f)
		if err != nil {
			t.Fatal(err)
		}
		if err := bus.Emit(t.Context(), event.Event{Type: "ping"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		stop()
		stop, err = event.AttachFanout(bus, f)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()

		// The backend accepted this publish before detach but dispatches it
		// to the current subscription after reattach.
		_, body, err := fanout.Unwrap(f.payload)
		if err != nil {
			t.Fatal(err)
		}
		f.deliver(f.payload)
		synctest.Wait()
		if got := calls.Load(); got != 1 {
			t.Fatalf("delayed self-echo caused %d deliveries, want 1", got)
		}
		f.deliver(fanout.Wrap("another-node", body))
		synctest.Wait()
		if got := calls.Load(); got != 2 {
			t.Fatalf("after foreign delivery got %d calls, want 2", got)
		}
	})
}

// TestIsRemoteReflectsOrigin: IsRemote is true inside a handler that received
// an event from another replica, and false for a locally-emitted event.
func TestIsRemoteReflectsOrigin(t *testing.T) {
	f := fanout.NewInProcess()
	busA := event.NewEventBus()
	busB := event.NewEventBus()
	stopA, _ := event.AttachFanout(busA, f)
	defer stopA()
	stopB, _ := event.AttachFanout(busB, f)
	defer stopB()

	var remote, local atomic.Bool
	busB.On("x", func(ctx context.Context, _ event.Event) error {
		if event.IsRemote(ctx) {
			remote.Store(true)
		} else {
			local.Store(true)
		}
		return nil
	})
	// A→B is a remote delivery; B-local is not.
	if err := busA.Emit(context.Background(), event.Event{Type: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := busB.Emit(context.Background(), event.Event{Type: "x"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if !remote.Load() {
		t.Error("IsRemote=false for a remote-delivered event")
	}
	if !local.Load() {
		t.Error("IsRemote=true for a locally-emitted event")
	}
}

// TestDerivedEventGatedExactlyOnce: the documented gating pattern
// (`if IsRemote(ctx) { return nil }`) makes a derived event ("y" from "x")
// deliver exactly once on every replica of a 2-bus network. Without the
// gate, every replica re-derives y and remote replicas observe duplicates.
func TestDerivedEventGatedExactlyOnce(t *testing.T) {
	f := fanout.NewInProcess()
	busA := event.NewEventBus()
	busB := event.NewEventBus()
	stopA, _ := event.AttachFanout(busA, f)
	defer stopA()
	stopB, _ := event.AttachFanout(busB, f)
	defer stopB()

	// Reactive handler on BOTH buses: derive "y" from "x", but only on the
	// origin replica.
	derive := func(bus *event.EventBus) event.EventHandler {
		return func(ctx context.Context, _ event.Event) error {
			if event.IsRemote(ctx) {
				return nil // remote-origin x: don't re-derive y here
			}
			return bus.Emit(context.Background(), event.Event{Type: "y"})
		}
	}
	busA.On("x", derive(busA))
	busB.On("x", derive(busB))

	var yA, yB atomic.Int64
	busA.On("y", func(context.Context, event.Event) error { yA.Add(1); return nil })
	busB.On("y", func(context.Context, event.Event) error { yB.Add(1); return nil })

	if err := busA.Emit(context.Background(), event.Event{Type: "x"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if gotA, gotB := yA.Load(), yB.Load(); gotA != 1 || gotB != 1 {
		t.Errorf("derived y: origin A=%d, remote B=%d; want 1 each (exactly-once with IsRemote gating)", gotA, gotB)
	}
}

// panicMarshaler's MarshalJSON panics, which json.Marshal re-panics.
type panicMarshaler struct{}

func (panicMarshaler) MarshalJSON() ([]byte, error) { panic("marshal blew up") }

// A payload whose marshaler panics skips the fanout and still reaches
// local subscribers, rather than crashing the async goroutine.
func TestBridgeMarshalPanicIsContained(t *testing.T) {
	bus := event.NewEventBus()
	stop, _ := event.AttachFanout(bus, fanout.NewInProcess())
	defer stop()
	var local int64
	bus.On("bad", func(context.Context, event.Event) error {
		atomic.AddInt64(&local, 1)
		return nil
	})
	bus.EmitAsync(context.Background(), event.Event{Type: "bad", Data: panicMarshaler{}})
	waitCounter(t, &local, 1, "local delivery after a marshaler panic")
}

// One async subscriber blocking does not hold back the next.
func TestEmitAsyncSlowHandlerIsolated(t *testing.T) {
	bus := event.NewEventBus()
	release := make(chan struct{})
	defer close(release)
	bus.On("ping", func(context.Context, event.Event) error { <-release; return nil })
	var second int64
	bus.On("ping", func(context.Context, event.Event) error {
		atomic.AddInt64(&second, 1)
		return nil
	})
	bus.EmitAsync(context.Background(), event.Event{Type: "ping"})
	waitCounter(t, &second, 1, "second subscriber behind a blocked first")
}

// TestBridgeKeepsBigIntegers: a remote handler sees an integer past 2^53
// in Event.Data with the digits the emitter sent, not a rounded float64.
func TestBridgeKeepsBigIntegers(t *testing.T) {
	f := fanout.NewInProcess()
	busA := event.NewEventBus()
	busB := event.NewEventBus()
	stopA, _ := event.AttachFanout(busA, f)
	defer stopA()
	stopB, _ := event.AttachFanout(busB, f)
	defer stopB()

	got := make(chan event.Event, 1)
	busB.On("ping", func(_ context.Context, e event.Event) error {
		got <- e
		return nil
	})
	_ = busA.Emit(context.Background(), event.Event{
		Type: "ping",
		Data: map[string]any{"id": int64(9007199254740993), "n": 3},
	})
	select {
	case e := <-got:
		b, err := json.Marshal(e.Data)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"id":9007199254740993,"n":3}`; string(b) != want {
			t.Fatalf("remote Data = %s, want %s", b, want)
		}
		if n, ok := e.Data.(map[string]any)["n"].(float64); !ok || n != 3 {
			t.Fatalf("small number = %#v, want float64(3)", e.Data.(map[string]any)["n"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for remote delivery")
	}
}
