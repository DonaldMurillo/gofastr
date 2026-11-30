package harness

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session"
)

type panicStore struct{ session.Store }

func (panicStore) AppendEvent(context.Context, control.EventEnvelope) error { panic("boom") }

func TestAppendEventPanicBecomesError(t *testing.T) {
	h := &Harness{Sessions: panicStore{}}
	if err := h.appendEventGuarded(context.Background(), control.EventEnvelope{}); err == nil {
		t.Fatal("a panicking AppendEvent returned no error")
	}
}

func TestCreateSessionGivesEngineTheToolCatalog(t *testing.T) {
	h := newShutdownTestHarness(t)
	defer h.Shutdown()
	sid, err := h.CreateSession(nil, "m")
	if err != nil {
		t.Fatal(err)
	}
	e := h.Mux.EngineFor(sid)
	if e == nil || len(e.Tools) == 0 || len(e.Tools) != len(h.toolSchemas()) {
		t.Fatal("the session's engine does not carry the registered tool schemas")
	}
}
