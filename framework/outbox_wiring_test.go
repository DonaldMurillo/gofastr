package framework

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/outbox"
)

type stalledRelayConnector struct {
	probed  atomic.Bool
	entered chan struct{}
	release chan struct{}
}

// sqliteProbeConn answers outbox.New's strict dialect probe with SQLite's
// deterministic "no such function: version" and reports IsValid() == false so
// database/sql discards it before the relay opens its own connection.
type sqliteProbeConn struct{}

func (sqliteProbeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (sqliteProbeConn) Close() error              { return nil }
func (sqliteProbeConn) Begin() (driver.Tx, error) { return nil, errors.New("not implemented") }
func (sqliteProbeConn) IsValid() bool             { return false }
func (sqliteProbeConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "version()") {
		return nil, errors.New("no such function: version")
	}
	return nil, errors.New("connection unavailable")
}

func (c *stalledRelayConnector) Connect(context.Context) (driver.Conn, error) {
	if c.probed.CompareAndSwap(false, true) {
		return sqliteProbeConn{}, nil
	}
	if c.entered != nil {
		select {
		case c.entered <- struct{}{}:
		default:
		}
		<-c.release
	}
	return nil, errors.New("connection unavailable")
}

func (*stalledRelayConnector) Driver() driver.Driver { return nil }

func TestShutdownJoinsOutboxRelay(t *testing.T) {
	for _, name := range []string{"before deadline", "at deadline", "already-expired ctx"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				connector := &stalledRelayConnector{}
				db := sql.OpenDB(connector)
				defer db.Close()
				relay, err := outbox.New(db, outbox.WithoutEnsureTable())
				if err != nil {
					t.Fatal(err)
				}
				relay.Consume("witness", "example", func(context.Context, event.Event) error { return nil })
				expired := name == "already-expired ctx"
				release := func() {}
				if !expired {
					connector.entered = make(chan struct{}, 1)
					connector.release = make(chan struct{})
					release = sync.OnceFunc(func() { close(connector.release) })
				}

				app := NewApp(WithRole(RoleWorker))
				app.outbox = relay // Stall only the relay's DB, not the app's boot.
				stopped := make(chan struct{})
				app.OnStop(func() error { close(stopped); return nil })
				runCtx, cancelRun := context.WithCancel(t.Context())
				defer cancelRun()
				defer release()
				run := make(chan error, 1)
				go func() { run <- app.Run(runCtx, ServicesHost()) }()
				select {
				case <-app.ServicesReady():
				case err := <-run:
					t.Fatalf("app did not start: %v", err)
				}
				if !expired {
					select {
					case <-connector.entered:
					case <-time.After(time.Second):
						t.Fatal("relay never entered Connect")
					}
				}

				const budget = time.Second
				ctx, cancel := context.WithTimeout(t.Context(), budget)
				defer cancel()
				if expired {
					synctest.Wait()
					cancel()
				}
				shutdown := make(chan error, 1)
				go func() { shutdown <- app.Shutdown(ctx) }()
				synctest.Wait()
				if !expired {
					select {
					case <-stopped:
						t.Fatal("OnStop ran while the relay was still blocked and the deadline had not elapsed")
					default:
					}
				}
				var want error
				switch name {
				case "before deadline":
					release()
				case "at deadline":
					want = context.DeadlineExceeded
				case "already-expired ctx":
					want = context.Canceled
				}
				select {
				case err := <-shutdown:
					if !errors.Is(err, want) {
						t.Fatalf("Shutdown = %v, want %v", err, want)
					}
					if want != nil && !strings.Contains(err.Error(), "outbox relay stop abandoned") {
						t.Fatalf("Shutdown did not report that it stopped waiting for the outbox relay: %v", err)
					}
				case <-time.After(budget + time.Second):
					t.Fatal("Shutdown blocked past its deadline while the outbox relay was stuck")
				}
				select {
				case <-stopped:
				default:
					t.Fatal("Shutdown returned without running the following OnStop hook")
				}
				if err := <-run; err != nil {
					t.Fatalf("Run: %v", err)
				}
			})
		})
	}
}

// outboxTestApp builds an app with the outbox enabled, one entity, a
// declared durable witness consumer, and a relay running (tests drive the
// router directly, so the Start()-owned relay never launches, start one
// on the app's outbox by hand). Returns the durable witness channel so
// tests can assert a staged event reached a declared consumer.
func outboxTestApp(t *testing.T, db *sql.DB) (*App, chan event.Event, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	// The relay goroutine runs claims concurrently with the HTTP writes.
	// testdb's sqlite is a plain ":memory:" DSN where every pooled
	// connection is its own empty database, concurrency would open a
	// second conn and see "no such table". One conn serializes them onto
	// the same memory database (Postgres already pins to 1 in testdb).
	db.SetMaxOpenConns(1)

	// Durable witness: a declared consumer that records every delivered
	// lifecycle event. This is the per-consumer delivery lane, distinct
	// from the real-time bus lane (EmitEvent) that tests also subscribe to.
	durable := make(chan event.Event, 16)
	witness := func(_ context.Context, e event.Event) error {
		durable <- e
		return nil
	}
	// Zero handler grace so parents complete promptly in the test (the age
	// gate that protects rolling-deploy consumer adds otherwise holds a
	// parent pending for the grace window).
	app := NewApp(WithDB(db), WithOutbox(outbox.WithHandlerGrace(0)), WithoutDefaultMiddleware(),
		WithOutboxConsumer("witness", event.EntityCreated, witness),
		WithOutboxConsumer("witness", event.EntityUpdated, witness),
		WithOutboxConsumer("witness", event.EntityDeleted, witness),
	)
	app.Entity("posts", entity.EntityConfig{
		Table:  "posts",
		Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}},
	}.WithTimestamps(false))
	if err := AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop := app.Outbox().StartRelay(ctx)
	t.Cleanup(func() { cancel(); stop() })

	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		// posts has no OwnerField/Access/Public, the secure-by-default
		// session gate (issue #65) requires a session for every op; stamp
		// one so these outbox-wiring tests exercise the relay, not auth.
		r = r.WithContext(handler.SetUser(r.Context(), struct{ ID string }{ID: "u1"}))
		app.Router().ServeHTTP(rec, r)
		return rec
	}
	return app, durable, do
}

func TestOutbox_CreateDeliversViaRelay(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, durable, do := outboxTestApp(t, db)

		// Real-time lane: EmitEvent always notifies the live bus now, so a
		// plain bus subscription still receives the event.
		got := make(chan event.Event, 4)
		app.Events().On(event.EntityCreated, func(_ context.Context, e event.Event) error {
			got <- e
			return nil
		})

		if rec := do(http.MethodPost, "/posts", `{"title":"hello"}`); rec.Code != http.StatusCreated {
			t.Fatalf("create = %d: %s", rec.Code, rec.Body)
		}

		// Durable lane: the declared witness consumer received the event.
		var e event.Event
		select {
		case e = <-durable:
		case <-time.After(3 * time.Second):
			t.Fatal("declared consumer never received the create event")
		}
		if e.ID == "" {
			t.Error("relayed event has no durable ID")
		}
		data, ok := e.Data.(map[string]any)
		if !ok {
			t.Fatalf("event data type %T, want map[string]any", e.Data)
		}
		if data["entity"] != "posts" {
			t.Errorf("event entity = %v, want posts", data["entity"])
		}

		// Real-time lane also delivered (EmitEvent → bus).
		select {
		case <-got:
		case <-time.After(3 * time.Second):
			t.Fatal("real-time bus never received the create event")
		}

		// No double delivery on the bus: the relay delivers only to the
		// declared consumer now, never back to the bus, so the bus saw the
		// event exactly once (from EmitEvent).
		select {
		case dup := <-got:
			t.Fatalf("bus event delivered twice (second: %+v)", dup)
		case <-time.After(200 * time.Millisecond):
		}

		waitOutboxStatus(t, app, "dispatched", 1)
	})
}

func TestOutbox_RollbackStagesNothing(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, durable, do := outboxTestApp(t, db)

		// Missing required title → validation error → tx rollback. The
		// staged outbox row must roll back with it.
		if rec := do(http.MethodPost, "/posts", `{}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid create = %d, want 400", rec.Code)
		}

		select {
		case e := <-durable:
			t.Fatalf("rolled-back write still delivered an event: %+v", e)
		case <-time.After(300 * time.Millisecond):
		}
		for _, status := range []string{"pending", "dispatched"} {
			rows, err := app.Outbox().List(context.Background(), status, 10)
			if err != nil {
				t.Fatalf("list %s: %v", status, err)
			}
			if len(rows) != 0 {
				t.Fatalf("%d %s outbox rows after rollback, want 0", len(rows), status)
			}
		}
	})
}

func TestOutbox_UpdateAndDeleteDeliver(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, durable, do := outboxTestApp(t, db)

		rec := do(http.MethodPost, "/posts", `{"title":"hello"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create = %d: %s", rec.Code, rec.Body)
		}
		var created struct {
			Data struct {
				ID any `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
			t.Fatalf("decode create response: %v", err)
		}
		id := fmt.Sprintf("%v", created.Data.ID)
		if f, ok := created.Data.ID.(float64); ok {
			id = fmt.Sprintf("%d", int64(f))
		}

		if rec := do(http.MethodPut, "/posts/"+id, `{"title":"renamed"}`); rec.Code != http.StatusOK {
			t.Fatalf("update = %d: %s", rec.Code, rec.Body)
		}
		if rec := do(http.MethodDelete, "/posts/"+id, ""); rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
			t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
		}

		want := map[string]bool{
			event.EntityCreated: false,
			event.EntityUpdated: false,
			event.EntityDeleted: false,
		}
		deadline := time.After(3 * time.Second)
		for n := range 3 {
			select {
			case e := <-durable:
				want[e.Type] = true
			case <-deadline:
				t.Fatalf("only %d/3 lifecycle events reached the consumer: %+v", n, want)
			}
		}
		for et, seen := range want {
			if !seen {
				t.Errorf("event %s never reached the declared consumer", et)
			}
		}
		waitOutboxStatus(t, app, "dispatched", 3)
	})
}

func TestOutbox_WithoutDBPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("NewApp(WithOutbox()) without WithDB should panic")
		}
	}()
	NewApp(WithOutbox())
}

func TestOutboxConsumer_WithoutOutboxPanics(t *testing.T) {
	// A declared consumer with no WithOutbox would be silently dropped;
	// NewApp must fail loudly rather than swallow the durable-delivery config.
	defer func() {
		if recover() == nil {
			t.Fatal("NewApp(WithOutboxConsumer(...)) without WithOutbox should panic")
		}
	}()
	NewApp(WithOutboxConsumer("email", "entity.created",
		func(context.Context, event.Event) error { return nil }))
}

// waitOutboxStatus polls until exactly n rows reach status (relay settles
// rows asynchronously after delivering).
func waitOutboxStatus(t *testing.T, app *App, status string, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := app.Outbox().List(context.Background(), status, 50)
		if err != nil {
			t.Fatalf("outbox list: %v", err)
		}
		if len(rows) == n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	rows, _ := app.Outbox().List(context.Background(), status, 50)
	t.Fatalf("outbox %s rows = %d, want %d", status, len(rows), n)
}
