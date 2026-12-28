package control

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

func TestCommandRoundTrip(t *testing.T) {
	sid := ids.NewSessionID
	for _, want := range []Command{
		SendInput{SessionID: sid(), Content: []ContentBlock{{Type: "text", Text: "hello"}}, Wait: "turn"},
		CancelTurn{SessionID: sid()},
		AnswerPermission{SessionID: sid(), CallID: ids.NewCallID(), Decision: DecisionAllow, Scope: ScopeArgvGlob},
		CreateSession{Profile: "default"},
		AttachSession{SessionID: sid()},
		DetachSession{SessionID: sid()},
		SetModel{SessionID: sid(), Model: "zai:glm-4.6"},
		EnterPlanMode{SessionID: sid()},
		ExitPlanMode{SessionID: sid(), Approve: true},
		CustomCommand{SessionID: sid(), Namespace: "custom", Verb: "foo", Payload: json.RawMessage(`{"x":1}`)},
	} {
		t.Run(want.CommandKind(), func(t *testing.T) {
			data, err := MarshalCommand(want)
			if err != nil {
				t.Fatalf("MarshalCommand: %v", err)
			}
			if got, err := UnmarshalCommand(data); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("round-trip = (%+v, %v), want %+v", got, err, want)
			}
		})
	}
}

func TestUnmarshalRejectsUnknownCommand(t *testing.T) {
	if _, err := UnmarshalCommand([]byte(`{"kind":"NotAThing","body":{}}`)); err == nil {
		t.Fatal("expected error for unknown command kind")
	}
}

func TestEventRoundTrip(t *testing.T) {
	now, sess, orig := time.Now().UTC().Truncate(time.Millisecond), ids.NewSessionID(), ids.NewClientID()
	for _, want := range []Event{
		TextDelta{Text: "hi"},
		ToolCallStarted{CallID: ids.NewCallID(), Tool: "Bash", Args: json.RawMessage(`{"cmd":"ls"}`), Mutating: true},
		TurnEnded{Turn: 1, Reason: "complete"},
		Error{Reason: ReasonTurnInProgress, Message: "another client is sending input"},
		CustomEvent{Namespace: "plugin", Kind: "Heartbeat", Payload: json.RawMessage(`null`)},
	} {
		t.Run(want.EventKind(), func(t *testing.T) {
			env, err := EncodeEvent(42, want, sess, orig, now)
			if err != nil || env.Kind != want.EventKind() {
				t.Fatalf("EncodeEvent = (%q, %v), want %q", env.Kind, err, want.EventKind())
			}
			if got, err := DecodeEvent(env); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("DecodeEvent = (%+v, %v), want %+v", got, err, want)
			}
		})
	}
}

func TestIdentityClassJSON(t *testing.T) {
	for _, c := range []IdentityClass{IdentityHuman, IdentityAgent} {
		data, err := json.Marshal(c)
		var back IdentityClass
		if err != nil || json.Unmarshal(data, &back) != nil || back != c {
			t.Fatalf("round-trip %v -> (%v, %v)", c, back, err)
		}
	}
}

func TestIdentityClassRefusesUnknownWireString(t *testing.T) {
	var c IdentityClass
	if json.Unmarshal([]byte(`"robot"`), &c) == nil || IdentityClass(9).String() != "unknown" {
		t.Fatal("IdentityClass validation failed")
	}
}

func TestHandshakeKindsMatchPublicLists(t *testing.T) {
	if h := CurrentHandshake(FeaturesV01); len(h.CommandKinds) != 10 || len(h.EventKinds) != 20 || h.ResourceURIScheme != "harness/v1" {
		t.Fatalf("unexpected handshake: cmds=%d events=%d scheme=%q", len(h.CommandKinds), len(h.EventKinds), h.ResourceURIScheme)
	}
}

func TestParseEventIDIsTheOneResumeCursor(t *testing.T) {
	for raw, want := range map[string]struct {
		since       uint64
		resume, err bool
	}{
		"": {}, "0": {0, true, false}, "42": {42, true, false},
		"18446744073709551615": {18446744073709551615, true, false},
		"18446744073709551616": {err: true}, "-1": {err: true}, "abc": {err: true}, "1e3": {err: true}, " 1": {err: true},
	} {
		since, resume, err := ParseEventID(raw)
		if (err != nil) != want.err || since != want.since || resume != want.resume || (err != nil && !errors.Is(err, ErrBadEventID)) {
			t.Errorf("ParseEventID(%q) = %d, %v, %v; want %+v", raw, since, resume, err, want)
		}
	}
}

func TestCommandSessionCoversEveryCommand(t *testing.T) {
	cmds := []Command{
		SendInput{}, CancelTurn{}, AnswerPermission{}, CreateSession{}, AttachSession{},
		DetachSession{}, SetModel{}, EnterPlanMode{}, ExitPlanMode{}, CustomCommand{},
	}
	if len(cmds) != len(AllCommandKinds()) {
		t.Fatalf("stale command list: %d vs %d", len(cmds), len(AllCommandKinds()))
	}
	sess := ids.NewSessionID()
	for _, c := range cmds {
		v := reflect.New(reflect.TypeOf(c)).Elem()
		f := v.FieldByName("SessionID")
		if f.IsValid() {
			f.Set(reflect.ValueOf(sess))
		}
		if got, ok := CommandSession(v.Interface().(Command)); ok != f.IsValid() || (ok && got != sess) || (!ok && got != "") {
			t.Errorf("CommandSession(%s) = (%q, %v), has SessionID=%v", c.CommandKind(), got, ok, f.IsValid())
		}
	}
}

func TestUnmarshalCommandRefusesAmbiguousKeysAtAnyDepth(t *testing.T) {
	for name, in := range map[string]string{
		"duplicate envelope key": `{"kind":"CancelTurn","kind":"SetModel","body":{}}`,
		"case-folded envelope":   `{"kind":"CancelTurn","KIND":"SetModel","body":{}}`,
		"duplicate body key":     `{"kind":"SetModel","body":{"model":"a","model":"b"}}`,
		"case-folded body key":   `{"kind":"SetModel","body":{"model":"a","MODEL":"b"}}`,
		"nested duplicate":       `{"kind":"SendInput","body":{"content":[{"type":"text","text":"a","text":"b"}]}}`,
	} {
		if _, err := UnmarshalCommand([]byte(in)); err == nil {
			t.Errorf("%s: accepted %s", name, in)
		}
	}
	if got, err := UnmarshalCommand([]byte(`{"kind":"SetModel","body":{"model":"m","futureField":1}}`)); err != nil || got.(SetModel).Model != "m" {
		t.Fatalf("unknown body field: got (%+v, %v)", got, err)
	}
}

func TestKindListsMatchCodecs(t *testing.T) {
	for _, k := range AllCommandKinds() {
		if c, err := UnmarshalCommand([]byte(`{"kind":"` + k + `","body":{}}`)); err != nil || c.CommandKind() != k {
			t.Errorf("command %q -> (%v, %v)", k, c, err)
		}
	}
	for _, k := range AllEventKinds() {
		if e, err := DecodeEvent(EventEnvelope{Kind: k, Payload: json.RawMessage(`{}`)}); err != nil || e.EventKind() != k {
			t.Errorf("event %q -> (%v, %v)", k, e, err)
		}
	}
	if _, err := DecodeEvent(EventEnvelope{Kind: "NotAThing", Payload: json.RawMessage(`{}`)}); err == nil {
		t.Error("DecodeEvent accepted unknown kind")
	}
}

func assertSeatCapAndIsolation(t *testing.T) {
	t.Helper()
	tb := NewSeatTable()
	for i := range DefaultStreamSeats {
		if _, ok := tb.AcquireSeat("p", 0, stream.SeatOverflowRefuse); !ok {
			t.Fatalf("seat %d refused under default cap", i)
		}
	}
	if _, ok := tb.AcquireSeat("p", 0, stream.SeatOverflowRefuse); ok {
		t.Fatal("seat past DefaultStreamSeats admitted")
	}
	if _, ok := tb.AcquireSeat("q", 0, stream.SeatOverflowRefuse); !ok {
		t.Fatal("other principal refused")
	}
	ref, n := map[string][]*Seat{}, 0
	for {
		if _, ok := stream.AdmitSeat(ref, "p", 0, stream.SeatOverflowRefuse, func(p string) *Seat { return &Seat{p, make(chan struct{})} }); !ok {
			break
		}
		n++
	}
	if n != DefaultStreamSeats {
		t.Fatalf("DefaultStreamSeats = %d, core/stream = %d", DefaultStreamSeats, n)
	}
}

func assertSeatUnlimitedAndEvict(t *testing.T) {
	t.Helper()
	un := NewSeatTable()
	for range DefaultStreamSeats * 2 {
		if _, ok := un.AcquireSeat("p", -1, stream.SeatOverflowRefuse); !ok {
			t.Fatal("negative cap must be unlimited")
		}
	}
	ev := NewSeatTable()
	first, _ := ev.AcquireSeat("p", 1, stream.SeatOverflowEvictOldest)
	second, ok := ev.AcquireSeat("p", 1, stream.SeatOverflowEvictOldest)
	if !ok {
		t.Fatal("EvictOldest refused")
	}
	select {
	case <-first.Done:
	default:
		t.Fatal("evicted seat Done not closed")
	}
	ev.ReleaseSeat(first)
	ev.ReleaseSeat(second)
	ev.ReleaseSeat(second)
	if len(ev.order["p"]) != 0 {
		t.Fatalf("FIFO retains departed seats: %d", len(ev.order["p"]))
	}
	if _, ok := ev.AcquireSeat("p", 1, stream.SeatOverflowRefuse); !ok || DefaultSeatTable() != DefaultSeatTable() {
		t.Fatal("released seat still counted or DefaultSeatTable not singleton")
	}
}

func TestSeatTableCapAndEviction(t *testing.T) {
	assertSeatCapAndIsolation(t)
	assertSeatUnlimitedAndEvict(t)
}
