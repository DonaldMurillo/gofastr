package inproc

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

type fakeProvider struct{ provider.Provider }

func (fakeProvider) Name() string { return "fake" }
func (fakeProvider) Chat(context.Context, *provider.Request) (<-chan provider.StreamEvent, error) {
	ch := make(chan provider.StreamEvent, 2)
	ch <- provider.StreamEvent{Kind: provider.KindTextDelta, Text: "pong"}
	ch <- provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"}
	close(ch)
	return ch, nil
}

type countingDispatcher struct{ n int }

func (d *countingDispatcher) Dispatch(context.Context, control.Client, control.Command) error {
	d.n++
	return nil
}

func TestInprocSendInputReachesEngine(t *testing.T) {
	session := ids.NewSessionID()
	bus, mux := engine.NewBus(session), multiplex.New()
	defer bus.Close()
	mux.RegisterEngine(engine.NewEngine(session, bus, fakeProvider{}, "m", engine.NewDispatcher(bus, tool.NewRegistry())))
	c := New(ids.NewClientID(), control.IdentityHuman, bus, mux)
	if err := mux.Attach(session, c); err != nil {
		t.Fatal(err)
	}
	sub := c.Subscribe(t.Context())
	if err := c.Send(context.Background(), control.SendInput{SessionID: session, Content: engine.SimpleInput("ping")}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	for gotText, gotEnd, deadline := false, false, time.After(2*time.Second); !(gotText && gotEnd); {
		select {
		case env := <-sub:
			gotText, gotEnd = gotText || env.Kind == "TextDelta", gotEnd || env.Kind == "TurnEnded"
		case <-deadline:
			t.Fatalf("timeout: gotText=%v gotEnd=%v", gotText, gotEnd)
		}
	}
}

func TestInprocCloseStopsSend(t *testing.T) {
	c := New(ids.NewClientID(), control.IdentityHuman, nil, nil)
	if _, open := <-c.Subscribe(context.Background()); open || c.IdentityClass() != control.IdentityHuman {
		t.Fatalf("a client with no bus: subscription open = %v, class = %v", open, c.IdentityClass())
	}
	if err := c.Send(context.Background(), control.CancelTurn{}); err == nil || errors.Is(err, control.ErrClientClosed) {
		t.Fatalf("Send with no dispatcher: err = %v, want its own refusal", err)
	}
	_ = c.Close()
	if !c.IsClosed() {
		t.Fatal("expected IsClosed after Close")
	}
}

func TestClosedClientRefusesSendAndEndsSubscribe(t *testing.T) {
	d := &countingDispatcher{}
	c := New(ids.NewClientID(), control.IdentityHuman, engine.NewBus(ids.NewSessionID()), d)
	sub := c.Subscribe(context.Background())
	_ = c.Close()
	if err := c.Send(context.Background(), control.CancelTurn{}); !errors.Is(err, control.ErrClientClosed) || d.n != 0 {
		t.Fatalf("Send after Close: err = %v, dispatched %d", err, d.n)
	}
	select {
	case _, ok := <-sub:
		if ok {
			t.Fatal("Subscribe channel delivered after Close")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Subscribe channel stayed open after Close")
	}
}

func TestQueuedDeliversWhatArrivedBeforeItsSourceClosed(t *testing.T) {
	in := make(chan control.EventEnvelope, 2)
	in <- control.EventEnvelope{ID: 1}
	in <- control.EventEnvelope{ID: 2}
	close(in)
	var got []uint64
	for env := range queued(context.Background(), in) {
		got = append(got, env.ID)
	}
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("delivered %v, want [1 2]", got)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, open := <-queued(ended, make(chan control.EventEnvelope)); open {
		t.Fatal("a cancelled context left the queue open while its source was")
	}
}
