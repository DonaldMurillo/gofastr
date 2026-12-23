package crud

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// writtenIn makes a write of the app's own: with no transaction around it, in
// one with a commit queue, and in one without.
func writtenIn(t *testing.T, conn *sql.DB, write func(name string, begin func(context.Context) (context.Context, func()))) {
	t.Helper()
	in := func(with func(context.Context, *sql.Tx) (context.Context, func())) func(context.Context) (context.Context, func()) {
		return func(ctx context.Context) (context.Context, func()) {
			tx, err := conn.Begin()
			if err != nil {
				t.Fatal(err)
			}
			ctx, committed := with(ctx, tx)
			return ctx, func() {
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
				committed()
			}
		}
	}
	write("no transaction", func(ctx context.Context) (context.Context, func()) { return ctx, func() {} })
	write("a transaction with a commit queue", in(func(ctx context.Context, tx *sql.Tx) (context.Context, func()) {
		ctx, q := db.WithTxQueue(ctx, tx)
		return ctx, q.RunAfterCommit
	}))
	write("a transaction without one", in(func(ctx context.Context, tx *sql.Tx) (context.Context, func()) {
		return db.WithTx(ctx, tx), func() {}
	}))
}

// next waits for what a subscriber sends.
func next[T any](t *testing.T, from <-chan T) (got T) {
	t.Helper()
	select {
	case got = <-from:
	case <-time.After(10 * time.Second):
		t.Fatal("no event")
	}
	return got
}

// Who wrote is on the context, and a subscriber needs it however the write's
// transaction was opened.
func TestSubscriberGetsTheWritersContextAfterATransaction(t *testing.T) {
	ch, conn := setupInvoiceWorld(t)
	ch.Events = event.NewEventBus()
	trace, who := struct{ trace int }{}, any(&testUser{id: "alice"})
	type heard struct {
		trace, user any
		inTx        bool
		gone        error
	}
	got := make(chan heard, 2)
	ch.Events.Subscribe(event.EntityCreated, func(ctx context.Context, _ event.Event) error {
		_, inTx := db.TxFromContext(ctx)
		user, _ := handler.GetUser(ctx)
		got <- heard{ctx.Value(trace), user, inTx, ctx.Err()}
		return nil
	})
	writtenIn(t, conn, func(name string, begin func(context.Context) (context.Context, func())) {
		ctx, cancel := context.WithCancel(context.WithValue(handler.SetUser(context.Background(), who), trace, "t1"))
		inTx, commit := begin(ctx)
		if _, err := ch.CreateOne(inTx, map[string]any{"status": name}); err != nil {
			t.Fatal(err)
		}
		cancel()
		commit()
		if h := next(t, got); h != (heard{trace: "t1", user: who}) {
			t.Errorf("after %s the subscriber got %+v, want the writer's values and neither its transaction nor its end", name, h)
		}
	})
}

func TestSecurity_SubscriberGetsNoneOfTheWritesMarks(t *testing.T) {
	ch, conn := setupInvoiceWorld(t)
	ch.Events = event.NewEventBus()
	got := make(chan context.Context, 1)
	ch.Events.Subscribe(event.EntityCreated, func(ctx context.Context, _ event.Event) error { got <- ctx; return nil })
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	writtenIn(t, conn, func(name string, begin func(context.Context) (context.Context, func())) {
		ctx := WithServerWrites(WithElevation(WithStateOverride(WithReadHooks(WithUploadedKeys(ctxWithUser("alice"), "k")), "why"), "invoices"))
		ctx = owner.AllowCrossOwner(tenant.AllowCrossTenant(ctx))
		ctx, commit := begin(withRecordWrite(WithRequest(WithBrokeredCall(WithAuditRequest(ctx, r)), r), "invoices", "i1"))
		if _, err := ch.CreateOne(ctx, map[string]any{"status": name}); err != nil {
			t.Fatal(err)
		}
		commit()
		ctx = next(t, got)
		for mark, on := range map[string]bool{
			"WithServerWrites":   serverWrites(ctx),
			"WithElevation":      elevated(ctx, "invoices"),
			"WithStateOverride":  hasStateOverride(ctx),
			"WithReadHooks":      readHooksEnabled(ctx),
			"WithUploadedKeys":   len(uploadedKeys(ctx)) > 0,
			"WithRequest":        ctx.Value(servedRequestKey{}) != nil,
			"the write it is in": recordWriteInFlight(ctx, "invoices", "i1"),
			"AllowCrossOwner":    owner.IsCrossOwner(ctx),
			"AllowCrossTenant":   tenant.IsCrossTenant(ctx),
		} {
			if on {
				t.Errorf("after %s the subscriber has the mark of %s", name, mark)
			}
		}
		if AuditRequestFromContext(ctx) != r || !IsBrokeredCall(ctx) {
			t.Errorf("after %s the subscriber lost the request its writes are audited for, or the limit of a broker's call", name)
		}
	})
}

// Both deletes are entity.deleted, and only one of them can be restored.
func TestSubscriberTellsAPurgeFromADelete(t *testing.T) {
	ch, _ := setupInvoiceWorld(t)
	ch.Events = event.NewEventBus()
	ctx := ctxWithUser("alice")
	row, err := ch.CreateOne(ctx, map[string]any{"status": "open"})
	if err != nil {
		t.Fatal(err)
	}
	id, got := row["id"].(string), make(chan string, 1)
	ch.Events.Subscribe(event.EntityDeleted, func(ctx context.Context, _ event.Event) error {
		got <- AuditOperationFor(ctx, "invoices", id)
		return nil
	})
	if err := ch.DeleteOne(ctx, id); err != nil {
		t.Fatal(err)
	}
	if op := next(t, got); op != "" {
		t.Errorf("a delete is a %q to a subscriber", op)
	}
	if err := ch.PurgeOne(ctx, id); err != nil {
		t.Fatal(err)
	}
	if op := next(t, got); op != "purge" {
		t.Errorf("a purge is a %q to a subscriber", op)
	}
}

// A subscriber to what a hook wrote may go on with the record the hook was for,
// as itself.
func TestSubscriberWritesTheRecordAHookRanFor(t *testing.T) {
	ch, conn := statesWorld(t, func(cfg *entity.EntityConfig) {
		i := slices.IndexFunc(cfg.Fields, func(f schema.Field) bool { return f.Name == "amount" })
		cfg.Fields[i].ReadOnly = true
	})
	seedStateInvoice(t, conn, "i1", "open", nil)
	ch.Events, ch.Hooks = event.NewEventBus(), hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, data any) error {
		if data.(map[string]any)["number"] != "sent" || TransitionFromContext(ctx) != "" {
			return nil
		}
		_, err := ch.CreateOne(WithServerWrites(ctx), map[string]any{"number": "reminder", "amount": 1})
		return err
	})
	done := make(chan error, 1)
	ch.Events.Subscribe(event.EntityCreated, func(ctx context.Context, _ event.Event) error {
		_, paid := ch.RunTransition(ctx, "i1", "pay")
		_, edited := ch.UpdateOne(ctx, "i1", map[string]any{"number": "reminded", "amount": 0})
		done <- errors.Join(paid, edited)
		return nil
	})
	if _, err := ch.UpdateOne(t.Context(), "i1", map[string]any{"number": "sent"}); err != nil {
		t.Fatal(err)
	}
	if err := next(t, done); err != nil {
		t.Error(err)
	}
	var number, status string
	var amount int
	if err := conn.QueryRow(`SELECT number, status, amount FROM invoices WHERE id = 'i1'`).Scan(&number, &status, &amount); err != nil {
		t.Fatal(err)
	}
	if number != "reminded" || status != "paid" || amount != 7 {
		t.Errorf("i1 is %s, %s, %d; want it reminded and paid, and its ReadOnly amount kept at 7", number, status, amount)
	}
}
