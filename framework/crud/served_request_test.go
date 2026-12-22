package crud

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

type traceKey struct{}

// A hook that goes by a header has to decide for a call made in Go while a
// request is served as it does for the route.
func TestReadHooksSeeTheRequestACallIsMadeFor(t *testing.T) {
	ch, conn := setupInvoiceWorld(t)
	seedInvoices(t, conn, map[string]any{"id": "i1", "user_id": "alice", "status": "open"})
	var seen []*http.Request
	for _, typ := range []hook.HookType{hook.BeforeList, hook.AfterList} {
		ch.Hooks.RegisterHook(typ, func(_ context.Context, data any) error {
			seen = append(seen, data.(*hook.ListPayload).Request)
			return nil
		})
	}
	for _, typ := range []hook.HookType{hook.BeforeGet, hook.AfterGet} {
		ch.Hooks.RegisterHook(typ, func(_ context.Context, data any) error {
			seen = append(seen, data.(*hook.GetPayload).Request)
			return nil
		})
	}
	r := httptest.NewRequest(http.MethodPost, "/sync?tenant=other", nil)
	r.Header.Set("X-Role", "auditor")
	ctx := WithReadHooks(context.WithValue(WithRequest(ctxWithUser("alice"), r), traceKey{}, "t1"))
	for name, c := range map[string]struct {
		hooks int
		call  func() error
	}{
		"list":     {2, func() error { _, err := ch.ListAll(ctx, ListOptions{}); return err }},
		"get":      {2, func() error { _, err := ch.GetOne(ctx, "i1", nil); return err }},
		"count":    {1, func() error { _, err := ch.CountAll(ctx, ListOptions{}); return err }},
		"update":   {1, func() error { _, err := ch.UpdateOne(ctx, "i1", map[string]any{"status": "paid"}); return err }},
		"relation": {1, func() error { seen = append(seen, ch.requestFrom(ctx)); return nil }},
	} {
		seen = nil
		if err := c.call(); err != nil || len(seen) < c.hooks {
			t.Fatalf("%s: %v, and %d hooks got a request", name, err, len(seen))
		}
		for _, got := range seen {
			ctx := got.Context()
			if got.Header.Get("X-Role") != "auditor" || got.RemoteAddr != r.RemoteAddr || ctx.Value(traceKey{}) != "t1" || readHooksEnabled(ctx) {
				t.Errorf("%s: a hook got %s %s from %s, with the call's context %v, with the opt-in %v",
					name, got.Method, got.URL, got.RemoteAddr, ctx.Value(traceKey{}) == "t1", readHooksEnabled(ctx))
			}
		}
	}
}

// A write under WithReadHooks answers as a screen reads, but a hook of it
// works with what is stored, as when the route runs it.
func TestWriteHooksDoNotGetTheReadHookOptIn(t *testing.T) {
	ch, _ := setupInvoiceWorld(t)
	ran := map[hook.HookType]bool{}
	for _, typ := range []hook.HookType{hook.BeforeCreate, hook.AfterCreate, hook.BeforeUpdate, hook.AfterUpdate, hook.BeforeDelete, hook.AfterDelete} {
		ch.Hooks.RegisterHook(typ, func(ctx context.Context, _ any) error {
			ran[typ] = true
			if readHooksEnabled(ctx) {
				t.Errorf("%v runs with the opt-in, so what it reads is masked", typ)
			}
			return nil
		})
	}
	ctx := WithReadHooks(ctxWithUser("alice"))
	row, err := ch.CreateOne(ctx, map[string]any{"status": "new"})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := row["id"].(string)
	if _, err := ch.UpdateOne(ctx, id, map[string]any{"status": "newer"}); err != nil {
		t.Fatal(err)
	}
	if err := ch.DeleteOne(ctx, id); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 6 {
		t.Fatalf("the hooks that ran: %v", ran)
	}
}

// Who wrote is on the context, and a subscriber needs it however the write's
// transaction was opened.
func TestSubscriberGetsTheWritersContextAfterATransaction(t *testing.T) {
	ch, conn := setupInvoiceWorld(t)
	ch.Events = event.NewEventBus()
	type heard struct {
		trace any
		inTx  bool
		gone  error
	}
	got := make(chan heard, 2)
	ch.Events.Subscribe(event.EntityCreated, func(ctx context.Context, _ event.Event) error {
		_, inTx := db.TxFromContext(ctx)
		got <- heard{ctx.Value(traceKey{}), inTx, ctx.Err()}
		return nil
	})
	for name, begin := range map[string]func(context.Context, *sql.Tx) (context.Context, func()){
		"with a commit queue": func(ctx context.Context, tx *sql.Tx) (context.Context, func()) {
			ctx, q := db.WithTxQueue(ctx, tx)
			return ctx, q.RunAfterCommit
		},
		"without one": func(ctx context.Context, tx *sql.Tx) (context.Context, func()) { return db.WithTx(ctx, tx), func() {} },
	} {
		ctx, cancel := context.WithCancel(context.WithValue(ctxWithUser("alice"), traceKey{}, "t1"))
		tx, err := conn.Begin()
		if err != nil {
			t.Fatal(err)
		}
		inTx, committed := begin(ctx, tx)
		if _, err := ch.CreateOne(inTx, map[string]any{"status": name}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		cancel()
		committed()
		select {
		case h := <-got:
			if h != (heard{trace: "t1"}) {
				t.Errorf("%s: the subscriber got %+v, want the writer's values and neither its transaction nor its end", name, h)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s: no event", name)
		}
	}
}
