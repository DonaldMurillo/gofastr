package crud

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// --- Shared Cross-Worker & EventStream Helpers ---

func withTestUserCtx(uid string) context.Context { return ctxWithUser(uid) }

func seatWaitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); !cond(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("condition did not hold within 3s")
		}
	}
}

func held(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, fmt.Sprint(x))
	}
	return out
}

func next[T any](t *testing.T, from <-chan T) T {
	t.Helper()
	return waitChan(t, from, 10*time.Second, "no event")
}

func mustSliceEq[T comparable](t testing.TB, what string, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

func subscribeBusEvent(t *testing.T, ch *CrudHandler, topic string) <-chan event.Event {
	t.Helper()
	ch.Events = event.NewEventBus()
	got := make(chan event.Event, 8)
	t.Cleanup(ch.Events.Subscribe(topic, func(_ context.Context, ev event.Event) error { got <- ev; return nil }))
	return got
}

func startStreamTo(h http.Handler, w http.ResponseWriter, req *http.Request) (context.CancelFunc, chan struct{}) {
	ctx, cancel := context.WithCancel(req.Context())
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, req.WithContext(ctx)) }()
	return cancel, done
}

func startStream(h http.Handler, req *http.Request) (func() string, chan struct{}) {
	rec := httptest.NewRecorder()
	cancel, done := startStreamTo(h, rec, req)
	return func() string { cancel(); <-done; return rec.Body.String() }, done
}

type sseStubWriter struct{ header http.Header }

func (w *sseStubWriter) Header() http.Header { return w.header }
func (w *sseStubWriter) WriteHeader(int)     {}
func (w *sseStubWriter) Flush()              {}

type ownerOutbox struct{ owners []string }

func (o *ownerOutbox) AppendFor(_ context.Context, _ DBExecutor, ow, _ string, _ any) (string, error) {
	o.owners = append(o.owners, ow)
	return "1", nil
}
func (o *ownerOutbox) Nudge() {}

func stampedOwners(t *testing.T, ch *CrudHandler) (chan string, *ownerOutbox) {
	t.Helper()
	b, ob, bus := event.NewEventBus(), &ownerOutbox{}, make(chan string, 8)
	ch.Events, ch.Outbox = b, ob
	for _, typ := range []string{event.EntityCreated, event.EntityUpdated, event.EntityDeleted} {
		t.Cleanup(b.Subscribe(typ, func(_ context.Context, e event.Event) error {
			bus <- typ + ":" + fmt.Sprint(e.Data.(map[string]any)[eventKeyOwnerID])
			return nil
		}))
	}
	return bus, ob
}

func stampedLogs(t *testing.T) (*CrudHandler, *sql.DB, chan string, *ownerOutbox) {
	t.Helper()
	installOwnerExtractor(t)
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Name: "logs", Table: "logs", Fields: []schema.Field{strField("notes")},
		Scope: &entity.ScopeConfig{OwnerField: "user_id"},
	}.WithTimestamps(false), `CREATE TABLE logs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, notes TEXT)`)
	bus, ob := stampedOwners(t, ch)
	return ch, conn, bus, ob
}

func stampedTasks(t *testing.T) (*CrudHandler, chan string, *ownerOutbox) {
	t.Helper()
	installOwnerExtractor(t)
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Name: "tasks", Table: "tasks",
		Fields: []schema.Field{strField("notes"), {Name: "status", Type: schema.Enum, Values: []string{"draft", "open"}, Default: "draft"}},
		Scope:  &entity.ScopeConfig{OwnerField: "user_id", SoftDelete: true},
		States: &entity.StatesConfig{Field: "status", Initial: []string{"draft"}, Transitions: []entity.Transition{{Key: "send", From: []string{"draft"}, To: "open"}}},
	}.WithTimestamps(false), `CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, notes TEXT, status TEXT NOT NULL DEFAULT 'draft', deleted_at TIMESTAMP)`)
	for _, id := range []string{"t1", "t2", "t3"} {
		mustExec(t, conn, `INSERT INTO tasks (id, user_id, notes) VALUES (?, 'bob', 'x')`, id)
	}
	bus, ob := stampedOwners(t, ch)
	return ch, bus, ob
}

func takeStamps(t *testing.T, bus chan string, n int) []string {
	t.Helper()
	got := make([]string, 0, n)
	for range n {
		got = append(got, waitChan(t, bus, 3*time.Second, fmt.Sprintf("missing stamp %d/%d", len(got), n)))
	}
	slices.Sort(got)
	return got
}

func assertStamps(t *testing.T, bus chan string, ob *ownerOutbox, wantBus, wantOB []string) {
	t.Helper()
	mustSliceEq(t, "bus stamps", takeStamps(t, bus, len(wantBus)), wantBus)
	mustSliceEq(t, "outbox owners", ob.owners, wantOB)
}

func seatCapFeedHandler(t *testing.T, mutators ...func(*CrudHandler)) *CrudHandler {
	t.Helper()
	ch, _ := newTestHandler(t, makeEntityConfig("cap_feed", "cap_feed", "user_id", []schema.Field{strField("user_id", true), strField("title")}),
		`CREATE TABLE cap_feed (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`)
	ch.Events = event.NewEventBus()
	for _, m := range mutators {
		m(ch)
	}
	return ch
}

type seatStreamResult struct {
	code       int
	retryAfter string
}

func openSeatStream(t *testing.T, ch *CrudHandler, user string) (context.CancelFunc, chan struct{}, chan seatStreamResult) {
	t.Helper()
	req := makeRequest(t, RequestOpts{Method: http.MethodGet, Path: "/cap_feed", UserID: user})
	sctx, cancel := context.WithCancel(req.Context())
	t.Cleanup(cancel)
	rec, done, res := httptest.NewRecorder(), make(chan struct{}), make(chan seatStreamResult, 1)
	go func() {
		defer close(done)
		ch.EventStream()(rec, req.WithContext(sctx))
		res <- seatStreamResult{rec.Code, rec.Header().Get("Retry-After")}
	}()
	return cancel, done, res
}

func waitSeats(t *testing.T, ch *CrudHandler, n int) {
	t.Helper()
	seatWaitUntil(t, func() bool { return ch.seats.liveSeats() == n })
}

func openOwnerStream(t *testing.T, srv *httptest.Server, uid string) <-chan string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	resp := mustVal(http.DefaultClient.Do(mustVal(http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"?as="+uid, nil))(t)))(t)
	t.Cleanup(func() { _ = resp.Body.Close() })
	mustEq(t, "stream status", resp.StatusCode, http.StatusOK)
	lines, sub := make(chan string, 16), make(chan struct{})
	go func() {
		sc, once := bufio.NewScanner(resp.Body), false
		for sc.Scan() {
			if line := sc.Text(); !once && strings.HasPrefix(line, ": subscribed") {
				once = true
				close(sub)
			} else if strings.HasPrefix(line, "data:") {
				lines <- line
			}
		}
		_ = sc.Err()
	}()
	waitChan(t, sub, 3*time.Second, "stream as "+uid+" never subscribed")
	return lines
}

// --- Owner Gate & Event Stamping ---

func assertAnonStreamRejected(t *testing.T, ch *CrudHandler, path string) {
	t.Helper()
	ch.Events = event.NewEventBus()
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	wantStatus(t, doHTTP(t, ch.EventStream(), http.MethodGet, path, nil, withCtx(func(context.Context) context.Context { return ctx })), http.StatusUnauthorized)
}

func TestEventStream_AnonymousIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerScopedHandler(t)
	assertAnonStreamRejected(t, ch, "/api/logs/_events")
}

func TestEventStream_FiltersByOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerScopedHandler(t)
	ch.Events = event.NewEventBus()
	got := make(chan map[string]any, 4)
	t.Cleanup(ch.Events.Subscribe(event.EntityCreated, func(_ context.Context, ev event.Event) error {
		if data, _ := ev.Data.(map[string]any); data["ownerId"] == nil || data["ownerId"] == "alice" {
			got <- data
		}
		return nil
	}))
	ch.EmitEvent(withTestUserCtx("bob"), event.EntityCreated, map[string]any{"id": "bob-row-2", "user_id": "bob", "notes": "bob"})
	ch.EmitEvent(withTestUserCtx("alice"), event.EntityCreated, map[string]any{"id": "alice-row-2", "user_id": "alice", "notes": "alice"})
	ev := waitChan(t, got, time.Second, "alice subscriber received no events")
	if ev["ownerId"] != "alice" || ev["record"].(map[string]any)["user_id"] == "bob" {
		t.Errorf("EVENT LEAK: %+v", ev)
	}
	wantQuiet(t, got, 50*time.Millisecond, "unexpected extra owner event")
}

func TestEventStream_EntityWithoutOwnerFieldStillRejectsAnonymous(t *testing.T) {
	ch, _ := newTestHandler(t, entity.EntityConfig{Table: "feeds", Fields: []schema.Field{strField("body")}}.WithTimestamps(false), `CREATE TABLE feeds (id TEXT PRIMARY KEY, body TEXT)`)
	assertAnonStreamRejected(t, ch, "/feeds/_events")
}

func TestCreateStampsHiddenOwner(t *testing.T) {
	ch, conn, bus, outbox := stampedLogs(t)
	ctx := owner.AllowCrossOwner(context.Background())
	mustVal(ch.CreateOne(ctx, map[string]any{"user_id": "bob", "notes": "single"}))(t)
	mustVal(ch.BatchCreateMany(ctx, []map[string]any{{"user_id": "carol", "notes": "batch one"}, {"user_id": "dave", "notes": "batch two"}}))(t)
	mustEq(t, "persisted owners", rowCount(t, conn, "logs", "user_id IN ('bob','carol','dave')"), 3)
	assertStamps(t, bus, outbox, []string{"entity.created:bob", "entity.created:carol", "entity.created:dave"}, []string{"bob", "carol", "dave"})
}

func assertCreateRouteStampsHookOwner(t *testing.T, path, body string, fn func(*CrudHandler) http.HandlerFunc, wantOwners, wantEvents []string, wantSub string) {
	t.Helper()
	ch, conn, bus, outbox := stampedLogs(t)
	ch.Hooks = regHook(hook.BeforeCreate, func(_ context.Context, data any) error { m := data.(M); m["user_id"] = m["notes"]; return nil })
	rec := doHTTP(t, fn(ch), http.MethodPost, path, body, asUser("alice"))
	mustEq(t, "2xx status", rec.Code/100, 2)
	if wantSub != "" {
		wantContains(t, rec.Body.String(), wantSub)
	}
	wantNotContains(t, rec.Body.String(), "user_id")
	mustEq(t, "persisted hook owners", rowCount(t, conn, "logs", "user_id = notes AND user_id != 'alice'"), len(wantOwners))
	assertStamps(t, bus, outbox, wantEvents, wantOwners)
}

func TestCreateRoutesStampHookOwner(t *testing.T) {
	t.Run("batch=false", func(t *testing.T) {
		assertCreateRouteStampsHookOwner(t, "/logs", `{"notes":"bob"}`, (*CrudHandler).Create, []string{"bob"}, []string{event.EntityCreated + ":bob"}, "")
	})
	t.Run("batch=true", func(t *testing.T) {
		assertCreateRouteStampsHookOwner(t, "/logs/_batch", `{"items":[{"notes":"bob"},{"notes":"carol"}]}`, (*CrudHandler).BatchCreate, []string{"bob", "carol"}, []string{event.EntityCreated + ":bob", event.EntityCreated + ":carol"}, `"committed":true`)
	})
}

func TestUpsertStampsHiddenHookOwner(t *testing.T) {
	ch, conn, bus, outbox := stampedLogs(t)
	ch.Hooks = regHook(hook.BeforeCreate, func(_ context.Context, data any) error { data.(M)["user_id"] = "bob"; return nil })
	mustVal(ch.UpsertOne(withTestUserCtx("alice"), M{"id": "hook-log", "notes": "upsert"}))(t)
	mustEq(t, "persisted owner", queryStr(t, conn, `SELECT user_id FROM logs WHERE id = 'hook-log'`), "bob")
	assertStamps(t, bus, outbox, []string{event.EntityCreated + ":bob"}, []string{"bob"})
}

func TestHiddenOwnerEventStampsRowOwner(t *testing.T) {
	ch, conn, bus, ob := stampedLogs(t)
	seedRow(t, conn, "log-b1", "bob", "one")
	seedRow(t, conn, "log-b2", "bob", "two")
	cross := owner.AllowCrossOwner(withTestUserCtx("alice"))
	mustVal(ch.UpdateOne(cross, "log-b1", M{"notes": "EDITED"}))(t)
	mustNoErr(t, ch.DeleteOne(cross, "log-b2"))
	assertStamps(t, bus, ob, []string{event.EntityDeleted + ":bob", event.EntityUpdated + ":bob"}, []string{"bob", "bob"})
}

func TestHiddenOwnerEveryArmStampsRowOwner(t *testing.T) {
	ch, bus, ob := stampedTasks(t)
	cross := owner.AllowCrossOwner(withTestUserCtx("alice"))
	mustVal(ch.RunTransition(cross, "t1", "send"))(t)
	mustNoErr(t, ch.DeleteOne(cross, "t1"))
	mustNoErr(t, ch.RestoreOne(cross, "t1"))
	mustNoErr(t, ch.DeleteOne(cross, "t2"))
	mustNoErr(t, ch.PurgeOne(cross, "t2"))
	mustVal(ch.BatchDeleteMany(cross, []string{"t3"}))(t)
	if len(ob.owners) < 6 {
		t.Fatalf("expected >= 6 outbox owners, got %v", ob.owners)
	}
	for _, o := range ob.owners {
		mustEq(t, "outbox owner", o, "bob")
	}
	for _, s := range takeStamps(t, bus, len(ob.owners)) {
		wantContains(t, s, ":bob")
	}
}

func TestDeleteEventStampsRowTenant(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{Name: "docs", Table: "docs", Fields: []schema.Field{strField("body")}, Scope: &entity.ScopeConfig{MultiTenant: true}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false), `CREATE TABLE docs (id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, body TEXT)`)
	mustExec(t, conn, `INSERT INTO docs VALUES ('d1', 'B', 'x')`)
	got := subscribeBusEvent(t, ch, event.EntityDeleted)
	mustNoErr(t, ch.DeleteOne(tenant.AllowCrossTenant(withTestUserCtx("alice")), "d1"))
	mustEq(t, "tenant stamp", fmt.Sprint(next(t, got).Data.(M)[eventKeyTenantID]), "B")
}

func TestHiddenOwnerDeleteRouteStampsRowOwner(t *testing.T) {
	ch, conn, bus, ob := stampedLogs(t)
	seedRow(t, conn, "log-b1", "bob", "one")
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/logs/log-b1", nil, withPathID("log-b1"), asUser("alice"), withCrossOwner()), http.StatusNoContent)
	assertStamps(t, bus, ob, []string{event.EntityDeleted + ":bob"}, []string{"bob"})
}

func TestHiddenOwnerRoutesStampRowOwner(t *testing.T) {
	for _, rt := range []struct {
		name, method, path, body string
		fn                       func(*CrudHandler) http.HandlerFunc
		opts                     []reqOpt
	}{
		{"update", http.MethodPatch, "/tasks/t1", `{"notes":"EDITED"}`, (*CrudHandler).Update, []reqOpt{withPathID("t1")}},
		{"batch update", http.MethodPatch, "/tasks/_batch", `{"items":[{"id":"t1","notes":"EDITED"}]}`, (*CrudHandler).BatchUpdate, nil},
		{"batch delete", http.MethodDelete, "/tasks/_batch", `{"ids":["t1"]}`, (*CrudHandler).BatchDelete, nil},
		{"transition", http.MethodPost, "/tasks/t1/transitions/send", "", (*CrudHandler).Transition, []reqOpt{withPathID("t1"), withPathVal("key", "send")}},
	} {
		t.Run(rt.name, func(t *testing.T) {
			ch, bus, ob := stampedTasks(t)
			opts := append([]reqOpt{withHeader("Content-Type", "application/json"), asUser("alice"), withCrossOwner()}, rt.opts...)
			mustEq(t, rt.name+" 2xx", doHTTP(t, rt.fn(ch), rt.method, rt.path, rt.body, opts...).Code/100, 2)
			wantContains(t, takeStamps(t, bus, 1)[0], ":bob")
			mustSliceEq(t, rt.name+" outbox", ob.owners, []string{"bob"})
		})
	}
}

func TestHiddenOwnerBatchUpdateStampsRowOwner(t *testing.T) {
	ch, bus, ob := stampedTasks(t)
	mustVal(ch.BatchUpdateMany(owner.AllowCrossOwner(withTestUserCtx("alice")), []string{"t1"}, []M{{"notes": "EDITED"}}))(t)
	assertStamps(t, bus, ob, []string{event.EntityUpdated + ":bob"}, []string{"bob"})
}

func TestEventStampHolderNests(t *testing.T) {
	ch, conn, _, _ := stampedLogs(t)
	seedRow(t, conn, "log-b1", "bob", "one")
	outer := withEventStamps(context.Background())
	mustNoErr(t, ch.stampRow(withEventStamps(outer), "log-b1"))
	s, ok := ch.rowStampFor(outer, M{"id": "log-b1"})
	mustEq(t, "stamp found", ok, true)
	mustEq(t, "stamp owner", s.owner, "bob")
}

func TestHiddenOwnerStampMatchesStoredKey(t *testing.T) {
	installOwnerExtractor(t)
	ch, conn := newTestHandler(t, entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("body")}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}}.WithTimestamps(false), `CREATE TABLE notes (id TEXT PRIMARY KEY COLLATE NOCASE, user_id TEXT NOT NULL, body TEXT)`)
	mustExec(t, conn, `INSERT INTO notes VALUES ('n1', 'bob', 'x'), ('n2', 'bob', 'y')`)
	bus, ob := stampedOwners(t, ch)
	cross := owner.AllowCrossOwner(withTestUserCtx("alice"))
	mustVal(ch.UpdateOne(cross, "N1", M{"body": "EDITED"}))(t)
	mustNoErr(t, ch.DeleteOne(cross, "N2"))
	assertStamps(t, bus, ob, []string{event.EntityDeleted + ":bob", event.EntityUpdated + ":bob"}, []string{"bob", "bob"})
}

func TestCrossOwnerEventStampsRecordOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, conn := setupOwnerScopedHandler(t)
	conn.SetMaxOpenConns(1)
	seedRow(t, conn, "log-b1", "bob", "bob's row")
	ch.Events = event.NewEventBus()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch.EventStream()(w, withTestUser(r, r.URL.Query().Get("as")))
	}))
	t.Cleanup(srv.Close)
	alice, bob := openOwnerStream(t, srv, "alice"), openOwnerStream(t, srv, "bob")
	mustVal(ch.UpdateOne(owner.AllowCrossOwner(withTestUserCtx("alice")), "log-b1", M{"notes": "EDITED-BY-ALICE"}))(t)
	wantContains(t, next(t, bob), "EDITED-BY-ALICE")
	wantQuiet(t, alice, 300*time.Millisecond, "alice's stream received bob's row")
}

func TestEventStampsRecordTenantAndOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch := NewCrudHandler(entity.Define("docs", entity.EntityConfig{Fields: []schema.Field{strField("user_id")}, Scope: &entity.ScopeConfig{MultiTenant: true, OwnerField: "user_id"}}.WithTimestamps(false)), nil).WithJSONCase(CaseCamel)
	ctx := tenant.AllowCrossTenant(tenant.SetTenantID(withTestUserCtx("alice"), "A"))
	data := ch.eventData(ctx, M{"id": "d1", "tenantId": "B", "userId": "bob"})
	mustEq(t, "row tenant", data[eventKeyTenantID], any("B"))
	mustEq(t, "row owner", data[eventKeyOwnerID], any("bob"))
	data = ch.eventData(ctx, M{"id": "d1"})
	mustEq(t, "fallback tenant", data[eventKeyTenantID], any("A"))
	mustEq(t, "fallback owner", data[eventKeyOwnerID], any("alice"))
}

// --- Warnings, Probe, Redaction ---

func TestDroppedEventWarningIsGeneric(t *testing.T) {
	unconfirmedWarnOnce = sync.Once{}
	var output syncBuffer
	prev := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { unconfirmedWarnOnce = sync.Once{}; log.SetOutput(prev) })
	NewCrudHandler(&entity.Entity{Config: entity.EntityConfig{Name: "Widget", Table: "widgets"}}, nil).emitAfterAmbientTx(t.Context(), nil, event.EntityCreated, nil)
	NewCrudHandler(&entity.Entity{Config: entity.EntityConfig{Name: "Order", Table: "orders"}}, nil).emitAfterAmbientTx(t.Context(), nil, event.EntityUpdated, nil)
	diag := output.String()
	mustEq(t, "crud: count", strings.Count(diag, "crud:"), 1)
	wantHas(t, diag, "all entity types and tables", "db.WithTxQueue")
	wantLacks(t, diag, "widgets", "orders", event.EntityCreated, event.EntityUpdated)
}

func TestAmbientProbeLeavesOwnerTxIntact(t *testing.T) {
	tx, done := mustBeginTx(t, pgtest.DB(t)), make(chan error, 1)
	go func() { done <- errOnly(tx.Exec("SELECT pg_sleep(0.5)")) }()
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	mustEq(t, "waitTxDone", waitTxDone(ctx, tx), false)
	mustNoErr(t, <-done)
	time.Sleep(200 * time.Millisecond)
	mustVal(tx.Exec("SELECT 1"))(t)
	mustNoErr(t, tx.Commit())
}

func redactedIDHandler(t *testing.T) *CrudHandler {
	t.Helper()
	ch, _ := setupRedactedHandler(t)
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil {
			p.Result["id"] = "REDACTED"
		}
		return nil
	})
	return ch
}

func TestRedactEventRecordRedactsKeyOnlyUpdate(t *testing.T) {
	ch, ev := redactedIDHandler(t), event.Event{Type: event.EntityUpdated, Data: M{eventKeyRecord: M{"id": "n1"}}}
	rec := ch.redactEventRecord(withTestUser(httptest.NewRequest(http.MethodGet, "/redacted_notes/_events", nil), "u1"), ev).Data.(M)[eventKeyRecord].(M)
	mustEq(t, "redacted id", rec["id"], any("REDACTED"))
}

func TestRedactEventRecordLeavesTheEnvelope(t *testing.T) {
	ch, data := redactedIDHandler(t), M{eventKeyEntity: "redacted_notes", eventKeyRecord: M{"id": "n1", "owner": "alice", "body": "b"}}
	ch.redactEventRecord(withTestUser(httptest.NewRequest(http.MethodGet, "/redacted_notes/_events", nil), "u1"), event.Event{Type: event.EntityCreated, Data: data})
	mustEq(t, "shared envelope id", data[eventKeyRecord].(M)["id"], any("n1"))
}

func TestRedactEventRecordAppliesMasks(t *testing.T) {
	f, ev := maskCrud(t), event.Event{Type: event.EntityUpdated, Data: M{eventKeyRecord: M{"id": "c1", "number": "4111222233334444", "pin": 1234}}}
	rec := f.ch.redactEventRecord(httptest.NewRequest(http.MethodGet, "/cards/_events", nil), ev).Data.(M)[eventKeyRecord].(M)
	mustEq(t, "masked number", rec["number"], any("****4444"))
	mustEq(t, "masked pin", rec["pin"], any(0))
}

// --- Seat Caps, Eviction, Latest Buffer, Fanout, Principals ---

func TestEventStreamPerUserIsBounded(t *testing.T) {
	ch, streams := seatCapFeedHandler(t), defaultEventStreamSeats+8
	cancels, dones, merged := make([]context.CancelFunc, 0, streams), make([]chan struct{}, 0, streams), make(chan seatStreamResult, streams)
	for range streams {
		cancel, done, res := openSeatStream(t, ch, "alice")
		cancels, dones = append(cancels, cancel), append(dones, done)
		go func(c chan seatStreamResult) { merged <- <-c }(res)
	}
	waitSeats(t, ch, defaultEventStreamSeats)
	ch.EmitEvent(context.Background(), event.EntityCreated, M{"id": "n1", "title": "t", "entity": "cap_feed", "ownerId": "alice"})
	for range streams - defaultEventStreamSeats {
		res := waitChan(t, merged, 3*time.Second, "missing seat refusal")
		mustEq(t, "refused code", res.code, http.StatusTooManyRequests)
		mustEq(t, "Retry-After non-empty", res.retryAfter != "", true)
	}
	bobCancel, bobDone, bobRes := openSeatStream(t, ch, "bob")
	wantQuiet(t, bobDone, 100*time.Millisecond, "bob refused under alice's cap")
	bobCancel()
	<-bobDone
	mustEq(t, "bob code", (<-bobRes).code, http.StatusOK)
	for i := range cancels {
		cancels[i]()
		<-dones[i]
	}
	waitSeats(t, ch, 0)
}

func evictFeedHandler(t *testing.T, seats int) *CrudHandler {
	t.Helper()
	return seatCapFeedHandler(t, func(h *CrudHandler) {
		h.WithEventStreamSeats(seats).WithEventStreamSeatOverflow(stream.SeatOverflowEvictOldest)
	})
}

func TestEventStreamSeatCapEvictOldest(t *testing.T) {
	ch := evictFeedHandler(t, 2)
	_, doneA, _ := openSeatStream(t, ch, "alice")
	waitSeats(t, ch, 1)
	cancelB, doneB, resB := openSeatStream(t, ch, "alice")
	waitSeats(t, ch, 2)
	cancelC, doneC, _ := openSeatStream(t, ch, "alice")
	waitChan(t, doneA, 3*time.Second, "EvictOldest did not close oldest stream")
	waitSeats(t, ch, 2)
	cancelB()
	<-doneB
	mustEq(t, "B code", (<-resB).code, http.StatusOK)
	cancelC()
	<-doneC
	waitSeats(t, ch, 0)
}

type stalledWriter struct {
	sseStubWriter
	mu               sync.Mutex
	deadline         time.Time
	changed, stalled chan struct{}
	stallOnce        sync.Once
}

func (w *stalledWriter) Write(p []byte) (int, error) {
	if !bytes.Contains(p, []byte("data:")) {
		return len(p), nil
	}
	w.stallOnce.Do(func() { close(w.stalled) })
	for {
		w.mu.Lock()
		d := w.deadline
		w.mu.Unlock()
		var expire <-chan time.Time
		if !d.IsZero() {
			wait := time.Until(d)
			if wait <= 0 {
				return 0, os.ErrDeadlineExceeded
			}
			expire = time.After(wait)
		}
		select {
		case <-expire:
		case <-w.changed:
		}
	}
}
func (w *stalledWriter) SetWriteDeadline(t time.Time) error {
	w.mu.Lock()
	w.deadline = t
	w.mu.Unlock()
	select {
	case w.changed <- struct{}{}:
	default:
	}
	return nil
}

func TestEvictedStreamLeavesBlockedWrite(t *testing.T) {
	ch, w := evictFeedHandler(t, 1), &stalledWriter{sseStubWriter: sseStubWriter{http.Header{}}, changed: make(chan struct{}, 1), stalled: make(chan struct{})}
	cancelA, doneA := startStreamTo(ch.EventStream(), w, makeRequest(t, RequestOpts{Method: http.MethodGet, Path: "/cap_feed", UserID: "alice"}))
	defer cancelA()
	waitSeats(t, ch, 1)
	seatWaitUntil(t, func() bool {
		ch.EmitEvent(context.Background(), event.EntityCreated, M{"id": "n1", "user_id": "alice", "title": "t", "entity": "cap_feed", "ownerId": "alice"})
		select {
		case <-w.stalled:
			return true
		case <-time.After(20 * time.Millisecond):
			return false
		}
	})
	cancelB, doneB, _ := openSeatStream(t, ch, "alice")
	waitChan(t, doneA, 3*time.Second, "evicted stream stayed parked in write")
	wantQuiet(t, doneB, 50*time.Millisecond, "replacement stream ended")
	mustEq(t, "live seats", ch.seats.liveSeats(), 1)
	cancelB()
	<-doneB
}

func TestAdmitCutsOnlyTheEvictedSeat(t *testing.T) {
	cuts, r, evict := map[string]int{}, newStreamSeatRegistry(), stream.SeatOverflowEvictOldest
	cutOf := func(name string) func() { return func() { cuts[name]++ } }
	want := func(step string, a, b, c int) {
		mustSliceEq(t, step, []int{cuts["a"], cuts["b"], cuts["c"]}, []int{a, b, c})
	}
	_, ok := r.admit("p", 2, evict, cutOf("a"))
	mustEq(t, "a admitted", ok, true)
	b, _ := r.admit("p", 2, evict, cutOf("b"))
	want("below cap", 0, 0, 0)
	_, ok = r.admit("p", 2, stream.SeatOverflowRefuse, cutOf("x"))
	mustEq(t, "refused", ok, false)
	want("refused at cap", 0, 0, 0)
	c, _ := r.admit("p", 2, evict, cutOf("c"))
	want("evicting oldest", 1, 0, 0)
	r.release(b)
	b.interruptWrite()
	want("released seat", 1, 0, 0)
	c.interruptWrite()
	want("live seat", 1, 0, 1)
}

func TestEventStream_DeliversRemoteIntOwnerEvent(t *testing.T) {
	chB, _ := covOwnerNotesHandler(t)
	chA, _ := covOwnerNotesHandler(t)
	prev := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		if raw, ok := handler.GetUser(ctx); ok {
			if u, ok := raw.(*testUser); ok && u.GetID() == "alice" {
				return int64(7), true
			}
		}
		return nil, false
	})
	t.Cleanup(func() { owner.SetExtractor(prev) })
	f, busA, busB := fanout.NewInProcess(), event.NewEventBus(), event.NewEventBus()
	t.Cleanup(mustVal(event.AttachFanout(busA, f))(t))
	t.Cleanup(mustVal(event.AttachFanout(busB, f))(t))
	chA.Events, chB.Events = busA, busB
	stop, _ := startStream(chB.EventStream(), httptest.NewRequest("GET", "/onotes/_events", nil).WithContext(ctxWithUser("alice")))
	time.Sleep(100 * time.Millisecond)
	chA.EmitEvent(ctxWithUser("alice"), event.EntityCreated, map[string]any{"id": "remote-n1", "user_id": int64(7)})
	time.Sleep(300 * time.Millisecond)
	chB.EmitEvent(ctxWithUser("alice"), event.EntityCreated, map[string]any{"id": "local-n2", "user_id": int64(7)})
	time.Sleep(300 * time.Millisecond)
	body := stop()
	wantContains(t, body, "local-n2")
	wantContains(t, body, "remote-n1")
}

type pausedStreamWriter struct {
	sseStubWriter
	text                  syncBuffer
	ready, paused, resume chan struct{}
	readyOnce, pauseOnce  sync.Once
}

func (w *pausedStreamWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(": subscribed")) {
		w.readyOnce.Do(func() { close(w.ready) })
	}
	if bytes.Contains(p, []byte("data:")) {
		w.pauseOnce.Do(func() { close(w.paused); <-w.resume })
	}
	return w.text.Write(p)
}

func TestEventStreamKeepsLatest(t *testing.T) {
	ch := seatCapFeedHandler(t)
	w := &pausedStreamWriter{sseStubWriter: sseStubWriter{http.Header{}}, ready: make(chan struct{}), paused: make(chan struct{}), resume: make(chan struct{})}
	req := makeRequest(t, RequestOpts{Method: http.MethodGet, Path: "/cap_feed", UserID: "alice"})
	cancel, done := startStreamTo(ch.EventStream(), w, req)
	resume := sync.OnceFunc(func() { close(w.resume) })
	t.Cleanup(func() { cancel(); resume(); <-done })
	waitChan(t, w.ready, 3*time.Second, "stream not ready")
	for i := range 41 {
		mustNoErr(t, ch.Events.Emit(context.Background(), event.Event{Type: event.EntityCreated, Data: ch.eventData(req.Context(), map[string]any{"id": fmt.Sprint(i), "user_id": "alice", "title": "entry"})}))
		if i == 0 {
			waitChan(t, w.paused, 3*time.Second, "stream did not pause")
		}
	}
	resume()
	seatWaitUntil(t, func() bool { return strings.Contains(w.text.String(), `"id":"40"`) })
	wantNotContains(t, w.text.String(), `"id":"1"`)
}

func TestStreamSeatPrincipalBuckets(t *testing.T) {
	ch, req := &CrudHandler{}, httptest.NewRequest("GET", "/", nil)
	uReq, tReq := req.WithContext(handler.SetUser(req.Context(), &testUser{id: "u1"})), req.WithContext(tenant.SetTenantID(req.Context(), "t1"))
	mustEq(t, "owner", ch.streamSeatPrincipal(req, "o1"), "owner:o1")
	mustEq(t, "user", ch.streamSeatPrincipal(uReq, nil), "user:u1")
	mustEq(t, "tenant", ch.streamSeatPrincipal(tReq, nil), "tenant:t1")
	mustEq(t, "anon", ch.streamSeatPrincipal(req, nil), "")
	mustEq(t, "owner precedence", ch.streamSeatPrincipal(uReq, "o2"), "owner:o2")
	if ch.seatRegistry() == nil || ch.seatRegistry() != ch.seats {
		t.Fatal("seatRegistry did not allocate and memoise")
	}
}

// --- Mid-Stream Reauth & Scope/Tenant Rechecks ---

func TestEventStreamRechecksReadScope(t *testing.T) {
	ch := projectHandler(t, "notes", "notes", "", func(c *entity.EntityConfig) {
		c.Exposure = &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "status", Value: "published"}}, Unrestricted: "notes:review"}}
	}, "status", "body")
	ch.Events = event.NewEventBus()
	var demoted atomic.Bool
	req := grantRequest(httptest.NewRequest(http.MethodGet, "/notes/_events", nil), "u1", "notes:review")
	ctx := handler.WithPrincipalCheck(req.Context(), func(c context.Context) (context.Context, bool) {
		if demoted.Load() {
			return access.WithRoles(c, nil), true
		}
		return c, true
	})
	stop, _ := startStream(ch.EventStream(), req.WithContext(ctx))
	time.Sleep(50 * time.Millisecond)
	demoted.Store(true)
	ch.EmitEvent(context.Background(), event.EntityCreated, map[string]any{"id": "draft-1", "status": "draft", "body": "secret draft"})
	time.Sleep(150 * time.Millisecond)
	ch.EmitEvent(context.Background(), event.EntityCreated, map[string]any{"id": "pub-1", "status": "published", "body": "visible"})
	time.Sleep(150 * time.Millisecond)
	body := stop()
	wantNotContains(t, body, "draft-1")
	wantContains(t, body, "pub-1")
}

func TestEventStreamRevokesMidStream(t *testing.T) {
	ch, _ := setupPermissionedHandler(t)
	ch.Events = event.NewEventBus()
	var denied atomic.Bool
	decider := func(_ context.Context, _ []string, cap access.Permission, res access.Ref) access.Decision {
		if denied.Load() && cap == "docs:read" && res.Type == "docs" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	mkReq := func(path string) *http.Request {
		r := grantReq(withTestUser(httptest.NewRequest(http.MethodGet, path, nil), "u1"), "docs:read")
		return r.WithContext(access.WithDecider(r.Context(), decider))
	}
	stop, _ := startStream(ch.EventStream(), mkReq("/api/docs/_events"))
	time.Sleep(100 * time.Millisecond)
	ch.EmitEvent(context.Background(), event.EntityCreated, map[string]any{"id": "d-before", "body": "before-revoke"})
	time.Sleep(300 * time.Millisecond)
	denied.Store(true)
	listRec := httptest.NewRecorder()
	ch.List()(listRec, mkReq("/api/docs"))
	wantStatus(t, listRec, http.StatusForbidden)
	ch.EmitEvent(context.Background(), event.EntityCreated, map[string]any{"id": "d-after", "body": "after-revoke"})
	time.Sleep(300 * time.Millisecond)
	body := stop()
	wantContains(t, body, "d-before")
	wantNotContains(t, body, "d-after")
}

func tenantReauthHandler(t *testing.T) *CrudHandler {
	t.Helper()
	ch, _ := setupTenantInProcHandler(t)
	ch.Events = event.NewEventBus()
	return ch.WithEventStreamReauth(time.Second)
}

func TestEventStreamClosesOnTenantChange(t *testing.T) {
	ch := tenantReauthHandler(t)
	var moved atomic.Bool
	req := withTestUser(httptest.NewRequest(http.MethodGet, "/api/docs/_events", nil), "u1")
	ctx := handler.WithPrincipalCheck(tenant.SetTenantID(req.Context(), "tenant-a"), func(c context.Context) (context.Context, bool) {
		if moved.Load() {
			return tenant.SetTenantID(c, "tenant-b"), true
		}
		return c, true
	})
	stop, done := startStream(ch.EventStream(), req.WithContext(ctx))
	defer stop()
	time.Sleep(200 * time.Millisecond)
	moved.Store(true)
	waitChan(t, done, 6*time.Second, "stream stayed open after tenant change")
}

func TestEventStreamClosesWhenMemberLeaves(t *testing.T) {
	ch := tenantReauthHandler(t)
	var left atomic.Bool
	h := tenant.ResolveMiddleware(func(context.Context) string {
		if left.Load() {
			return ""
		}
		return "tenant-a"
	})(ch.EventStream())
	stop, done := startStream(h, withTestUser(httptest.NewRequest(http.MethodGet, "/api/docs/_events", nil), "u1"))
	defer stop()
	wantQuiet(t, done, 1500*time.Millisecond, "stream closed prematurely")
	left.Store(true)
	waitChan(t, done, 6*time.Second, "stream stayed open after member left")
}

// --- Live Seam & Recording Sink ---

type sinkCall struct {
	entity, id string
	values     map[string]any
	inTx       bool
}
type recordingSink struct {
	by     []string
	mu     sync.Mutex
	calls  []sinkCall
	refuse error
}

func (s *recordingSink) ByColumns(string) []string { return s.by }
func (s *recordingSink) Changed(ctx context.Context, ent, id string, values map[string]any) error {
	_, inTx := db.CommitQueueFromContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, sinkCall{ent, id, values, inTx})
	return s.refuse
}
func (s *recordingSink) last(t *testing.T) sinkCall {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		t.Fatal("sink heard nothing")
	}
	c := s.calls[len(s.calls)-1]
	s.calls = nil
	return c
}

type queueSink struct{ recordingSink }

func (s *queueSink) Changed(ctx context.Context, ent, id string, values map[string]any) error {
	if q, ok := db.CommitQueueFromContext(ctx); ok {
		q.Add(func() { _ = s.recordingSink.Changed(ctx, ent, id, values) })
		return nil
	}
	return s.recordingSink.Changed(ctx, ent, id, values)
}
func (s *queueSink) heard() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.calls))
	for i, c := range s.calls {
		out[i] = c.entity
	}
	slices.Sort(out)
	return out
}

func laneCardsHandler(t *testing.T, extra ...schema.Field) (*CrudHandler, *recordingSink, *sql.DB) {
	t.Helper()
	ddl := `CREATE TABLE cards (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, lane TEXT`
	for _, f := range extra {
		ddl += `, ` + f.Name + ` TEXT`
	}
	ch, conn := newTestHandler(t, makeEntityConfig("cards", "cards", "user_id", append([]schema.Field{strField("user_id"), strField("lane")}, extra...)), ddl+`)`)
	sink := &recordingSink{by: []string{"lane"}}
	ch.changes = sink
	return ch, sink, conn
}

func TestConcurrentWritersTellTheLaneTheRowLeft(t *testing.T) {
	ch, conn := pgCrudSetup(t, entity.EntityConfig{Name: "lanecards", Table: "lanecards", Fields: []schema.Field{strField("lane")}}.WithTimestamps(false), `CREATE TABLE lanecards (id TEXT PRIMARY KEY, lane TEXT)`)
	pgSeed(t, conn, "lanecards", []map[string]any{{"id": "c1", "lane": "a"}})
	sink := &recordingSink{by: []string{"lane"}}
	ch.changes = sink
	begin := func(pool *sql.DB) (context.Context, func()) {
		tx := mustBeginTx(t, pool)
		ctx, q := db.WithTxQueue(context.Background(), tx)
		return ctx, func() { mustNoErr(t, tx.Commit()); q.RunAfterCommit() }
	}
	second, probe := pgtest.Replica(t, conn), pgtest.Replica(t, conn)
	ctx1, commit1 := begin(conn)
	mustVal(ch.UpdateOne(ctx1, "c1", map[string]any{"lane": "b"}))(t)
	ctx2, commit2 := begin(second)
	done := make(chan error, 1)
	go func() { _, err := ch.UpdateOne(ctx2, "c1", map[string]any{"lane": "c"}); done <- err }()
	seatWaitUntil(t, func() bool {
		var n int
		mustNoErr(t, probe.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`).Scan(&n))
		return n > 0
	})
	commit1()
	mustNoErr(t, <-done)
	commit2()
	mustSliceEq(t, "second move lanes", held(sink.last(t).values["lane"]), []string{"b", "c"})
}

func TestWritesTellTheSinkOldAndNewByValues(t *testing.T) {
	ch, sink, _ := laneCardsHandler(t, strField("title"))
	ctx := ctxWithUser("alice")
	id := fmt.Sprint(mustVal(ch.CreateOne(ctx, map[string]any{"lane": "todo", "title": "a"}))(t)["id"])
	c := sink.last(t)
	if c.entity != "cards" || c.id != id || !c.inTx {
		t.Fatalf("create told %+v", c)
	}
	mustSliceEq(t, "create lane", held(c.values["lane"]), []string{"todo"})
	mustVal(ch.UpdateOne(ctx, id, map[string]any{"lane": "done"}))(t)
	mustSliceEq(t, "update lane", held(sink.last(t).values["lane"]), []string{"todo", "done"})
	mustVal(ch.UpdateOne(ctx, id, map[string]any{"title": "b"}))(t)
	mustSliceEq(t, "title-only lane", held(sink.last(t).values["lane"]), []string{"done", "done"})
	mustNoErr(t, ch.DeleteOne(ctx, id))
	c = sink.last(t)
	mustEq(t, "delete id", c.id, id)
	mustSliceEq(t, "delete lane", held(c.values["lane"]), []string{"done"})
}

func TestBulkWritesTellTheSink(t *testing.T) {
	ch, sink, _ := laneCardsHandler(t)
	ctx := ctxWithUser("alice")
	for _, lane := range []string{"a", "b"} {
		mustVal(ch.CreateOne(ctx, map[string]any{"lane": lane}))(t)
	}
	all := NewTypedQuery[map[string]any](ch)
	none := NewTypedQuery[map[string]any](ch).Where(entity.NewStringColumn("lane").Eq("gone"))
	for name, write := range map[string]func(q *TypedQuery[map[string]any]) (int, error){
		"UpdateAll": func(q *TypedQuery[map[string]any]) (int, error) { return q.UpdateAll(ctx, map[string]any{"lane": "c"}) },
		"DeleteAll": func(q *TypedQuery[map[string]any]) (int, error) { return q.DeleteAll(ctx) },
	} {
		sink.calls = nil
		if n := mustVal(write(none))(t); n != 0 || len(sink.calls) != 0 {
			t.Errorf("%s of no row wrote %d and told %+v", name, n, sink.calls)
		}
		sink.refuse = errors.New("refused")
		if n, err := write(all); !errors.Is(err, sink.refuse) || n != 0 {
			t.Errorf("%s with a sink that refuses = %d (%v)", name, n, err)
		}
		mustEq(t, name+" left the rows", rowCount(t, ch.DB.(*sql.DB), "cards", "lane <> 'gone'"), 2)
		sink.refuse = nil
		sink.calls = nil
	}
	mustEq(t, "UpdateAll", mustVal(all.UpdateAll(ctx, map[string]any{"lane": "c"}))(t), 2)
	if c := sink.last(t); c.entity != "cards" || c.id != "" || len(c.values) != 0 || !c.inTx {
		t.Errorf("UpdateAll told %+v", c)
	}
	mustEq(t, "DeleteAll", mustVal(all.DeleteAll(ctx))(t), 2)
	if c := sink.last(t); c.entity != "cards" || c.id != "" || !c.inTx {
		t.Errorf("DeleteAll told %+v", c)
	}
}

func TestDeleteNamesTheEntitiesItTakesAlong(t *testing.T) {
	belongs := func(name, table string, action entity.OnDeleteAction, target string) *entity.Entity {
		return entity.Define(name, entity.EntityConfig{Table: table, Fields: []schema.Field{strField("up_id")}, Relations: []entity.Relation{
			entity.BelongsTo("up", target, "up_id").OnDeleteAction(action),
		}}.WithTimestamps(false))
	}
	reg := versionedStubRegistry{ents: []*entity.Entity{
		belongs("posts", "posts", entity.OnDeleteCascade, "folders"),
		belongs("replies", "replies", entity.OnDeleteCascade, "posts"),
		belongs("votes", "votes", entity.OnDeleteCascade, "replies"),
		belongs("marks", "marks", entity.OnDeleteSetNull, "replies"),
		belongs("mark_logs", "mark_logs", entity.OnDeleteCascade, "marks"),
		belongs("locks", "locks", entity.OnDeleteRestrict, "posts"),
		belongs("folders", "folders", entity.OnDeleteCascade, "votes"), // closes a cycle
	}}
	posts := mustVal(reg.Get("posts"))(t)
	got := entitiesDeletedWith(reg, posts)
	slices.Sort(got)
	mustSliceEq(t, "deleted with posts", got, []string{"folders", "marks", "posts", "replies", "votes"})
}

func TestOnlyAHardDeleteTakesRowsAlong(t *testing.T) {
	pub := &entity.ExposureConfig{Public: true}
	h, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "topics", Table: "topics", Fields: []schema.Field{strField("title")}, Scope: &entity.ScopeConfig{SoftDelete: true}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "pins", Table: "pins", Fields: []schema.Field{strField("topic_id")}, Relations: []entity.Relation{entity.BelongsTo("topic", "topics", "topic_id").OnDeleteCascade()}, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE topics (id TEXT PRIMARY KEY, title TEXT, deleted_at TIMESTAMP)`, `CREATE TABLE pins (id TEXT PRIMARY KEY, topic_id TEXT)`)
	mustExec(t, conn, `INSERT INTO topics (id, title) VALUES ('a', 'a'), ('b', 'b'), ('c', 'c')`)
	ch, ctx := h["topics"], context.Background()
	for _, w := range []struct {
		name  string
		write func() error
		want  []string
	}{
		{"soft delete", func() error { return ch.DeleteOne(ctx, "a") }, []string{"topics"}},
		{"purge", func() error { return ch.PurgeOne(ctx, "a") }, []string{"pins", "topics"}},
		{"copy delete", func() error { return ch.Copy().Delete(ctx, "b") }, []string{"pins", "topics"}},
		{"soft delete all", func() error {
			_, err := NewTypedQuery[map[string]any](ch).DeleteAll(ctx)
			return err
		}, []string{"topics"}},
	} {
		sink := &queueSink{}
		ch.changes = sink
		mustNoErr(t, w.write())
		mustSliceEq(t, w.name, sink.heard(), w.want)
	}
}

func TestNestedWriteDoesNotBorrowPreImage(t *testing.T) {
	ch, sink, _ := laneCardsHandler(t)
	ctx := ctxWithUser("alice")
	a := mustVal(ch.CreateOne(ctx, map[string]any{"lane": "x"}))(t)
	sink.last(t)
	mustNoErr(t, ch.stageChange(WithAuditPreImage(ctx, map[string]any{"id": fmt.Sprint(a["id"]), "lane": "outer"}), "entity.updated", map[string]any{"id": "other", "lane": "y"}))
	mustEq(t, "nested lane", sink.last(t).values["lane"], any(nil))
}

func runCascadeSinkTx(t *testing.T, finish func(*sql.Tx, *db.CommitQueue), want []string) {
	pub, key := &entity.ExposureConfig{Public: true}, schema.Field{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID, ReadOnly: true}
	h, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("title")}, Relations: []entity.Relation{
			entity.HasMany("notes", "notes", "post_id").WithCascadeWrite(true),
			entity.ManyToMany("tagged", "notes", "links", "post_id", "note_id").WithCascadeWrite(true),
		}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{key, strField("post_id"), strField("body")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "links", Table: "links", Fields: []schema.Field{key, strField("post_id"), strField("note_id")}, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`, `CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, body TEXT)`, `CREATE TABLE links (id TEXT PRIMARY KEY, post_id TEXT, note_id TEXT)`)
	seedRows(t, conn, "notes", []map[string]any{{"id": "n1", "body": "old"}})
	sink := &queueSink{}
	h["posts"].changes = sink
	tx := mustBeginTx(t, conn)
	ctx, q := db.WithTxQueue(context.Background(), tx)
	mustVal(h["posts"].CreateOne(ctx, map[string]any{"title": "t", "notes": []any{map[string]any{"body": "new"}}, "tagged": []any{map[string]any{"id": "n1", "body": "edited"}}}))(t)
	finish(tx, q)
	mustSliceEq(t, "cascade sink entities", sink.heard(), want)
}

func TestCascadeChildrenTellTheSink(t *testing.T) {
	t.Run("commit=true", func(t *testing.T) {
		runCascadeSinkTx(t, func(tx *sql.Tx, q *db.CommitQueue) { mustNoErr(t, tx.Commit()); q.RunAfterCommit() }, []string{"links", "notes", "notes", "posts"})
	})
	t.Run("commit=false", func(t *testing.T) { runCascadeSinkTx(t, func(*sql.Tx, *db.CommitQueue) {}, nil) })
}

func TestUpsertWithoutAPreImageLeavesByColumnsUnknown(t *testing.T) {
	ch, sink, _ := laneCardsHandler(t)
	ctx := ctxWithUser("alice")
	mustVal(ch.UpsertOne(ctx, map[string]any{"id": "c1", "lane": "todo"}))(t)
	if c := sink.last(t); c.id != "c1" || len(c.values) != 0 {
		t.Fatalf("insert-arm upsert told %+v, want no By values", c)
	}
	mustVal(ch.UpsertOne(ctx, map[string]any{"id": "c1", "lane": "done"}))(t)
	mustSliceEq(t, "update-arm upsert lane", held(sink.last(t).values["lane"]), []string{"todo", "done"})
}

type interleaved struct {
	DBExecutor
	stmt string
}

func (x interleaved) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	if x.stmt != "" && strings.HasPrefix(q, "INSERT INTO cards") {
		if _, err := x.ExecContext(ctx, x.stmt); err != nil {
			panic(err)
		}
	}
	return x.DBExecutor.QueryRowContext(ctx, q, args...)
}

func TestWriteOutsideATransactionLeavesByColumnsUnknown(t *testing.T) {
	for _, name := range []string{"upsert", "update", "delete"} {
		t.Run(name, func(t *testing.T) {
			ch, sink, conn := laneCardsHandler(t)
			mustExec(t, conn, `INSERT INTO cards VALUES ('c1', 'alice', 'A')`)
			ch.DB = interleaved{conn, `UPDATE cards SET lane = 'B'`}
			ctx := ctxWithUser("alice")
			switch name {
			case "upsert":
				mustVal(ch.UpsertOne(ctx, map[string]any{"id": "c1", "lane": "C"}))(t)
			case "update":
				mustVal(ch.UpdateOne(ctx, "c1", map[string]any{"lane": "C"}))(t)
			case "delete":
				mustNoErr(t, ch.DeleteOne(ctx, "c1"))
			}
			mustEq(t, name+" values len", len(sink.last(t).values), 0)
		})
	}
}

// --- ProjectEvent, Versioned Streams, StageEvent, Streaming Truncation ---

func projectCtx(uid string, perms ...string) context.Context {
	ctx := context.Background()
	if uid != "" {
		ctx = ctxWithUser(uid)
	}
	if len(perms) > 0 {
		p := access.NewRolePolicy()
		for _, perm := range perms {
			if err := p.Grant("granted", access.Permission(perm)); err != nil {
				panic(err)
			}
		}
		ctx = access.WithRoles(access.WithPolicy(ctx, p), []string{"granted"})
	}
	return ctx
}

type projCase struct {
	ctx  context.Context
	want bool
}

func assertProj(t *testing.T, ch *CrudHandler, rec map[string]any, cases map[string]projCase) {
	t.Helper()
	ev := event.Event{Type: event.EntityCreated, Data: ch.eventData(context.Background(), rec)}
	for name, tc := range cases {
		_, ok := ch.ProjectEvent(tc.ctx, ev)
		mustEq(t, name, ok, tc.want)
	}
}

func projectHandler(t *testing.T, name, table, ownerField string, mut func(*entity.EntityConfig), extra ...string) *CrudHandler {
	t.Helper()
	fields := []schema.Field{strField("title")}
	ddl := "CREATE TABLE " + table + " (id TEXT PRIMARY KEY, title TEXT"
	for _, col := range extra {
		fields = append(fields, strField(col))
		ddl += ", " + col + " TEXT"
	}
	cfg := makeEntityConfig(name, table, ownerField, fields)
	if mut != nil {
		mut(&cfg)
	}
	if cfg.Scope != nil && cfg.Scope.MultiTenant {
		ddl += ", tenant_id TEXT"
	}
	ch, _ := newTestHandler(t, cfg, ddl+")")
	return ch
}

func TestProjectEventRequiresTableReadScope(t *testing.T) {
	ch := projectHandler(t, "notes", "private_notes", "", nil)
	ctx := projectCtx("u1")
	assertProj(t, ch, map[string]any{"id": "n1", "title": "x"}, map[string]projCase{
		"wrong": {access.WithHeldScopes(ctx, []string{"notes:read"}), false},
		"table": {access.WithHeldScopes(ctx, []string{"private_notes:read"}), true},
	})
}

func TestProjectEventAppliesTheReadGates(t *testing.T) {
	hrRead := func(c *entity.EntityConfig) {
		c.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "hr:read"}}
	}
	t.Run("read-permission", func(t *testing.T) {
		assertProj(t, projectHandler(t, "payslips", "payslips", "", hrRead), M{"id": "p1", "title": "salary"}, map[string]projCase{"anon": {projectCtx(""), false}, "no-perm": {projectCtx("u1"), false}, "granted": {projectCtx("u1", "hr:read"), true}})
	})
	t.Run("record-decider", func(t *testing.T) {
		ch := projectHandler(t, "payslips", "payslips", "", hrRead)
		ctx := access.WithDecider(projectCtx("u1", "hr:read"), func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
			if ref.ID == "p2" {
				return access.DecisionDeny
			}
			return access.DecisionAbstain
		})
		assertProj(t, ch, M{"id": "p2", "title": "x"}, map[string]projCase{"denied p2": {ctx, false}})
		assertProj(t, ch, M{"id": "p1", "title": "x"}, map[string]projCase{"allowed p1": {ctx, true}})
	})
	t.Run("non-public", func(t *testing.T) {
		assertProj(t, projectHandler(t, "notes", "notes", "", nil), M{"id": "n1", "title": "x"}, map[string]projCase{"anon": {projectCtx(""), false}, "user": {projectCtx("u1"), true}})
		ch := projectHandler(t, "notes", "notes", "", func(c *entity.EntityConfig) {
			c.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: entity.Anyone}}
		})
		assertProj(t, ch, M{"id": "n1", "title": "x"}, map[string]projCase{"anyone without public": {projectCtx(""), false}})
	})
	t.Run("owner", func(t *testing.T) {
		ch := projectHandler(t, "orders", "orders", "user_id", func(c *entity.EntityConfig) { c.Scope.CrossOwnerRead = "orders:read_all" }, "user_id")
		assertProj(t, ch, M{"id": "o1", "title": "x", "user_id": "alice"}, map[string]projCase{"bob": {projectCtx("bob"), false}, "anon": {projectCtx(""), false}, "alice": {projectCtx("alice"), true}, "cross": {projectCtx("bob", "orders:read_all"), true}})
	})
	t.Run("tenant", func(t *testing.T) {
		ch := projectHandler(t, "docs", "docs", "", func(c *entity.EntityConfig) {
			c.Scope.MultiTenant, c.Exposure = true, &entity.ExposureConfig{Public: true}
		})
		assertProj(t, ch, M{"id": "d1", "title": "x", "tenant_id": "t1"}, map[string]projCase{"t2": {tenant.SetTenantID(projectCtx("u1"), "t2"), false}, "none": {projectCtx("u1"), false}, "t1": {tenant.SetTenantID(projectCtx("u1"), "t1"), true}})
	})
}

func TestProjectEventHonoursReadScope(t *testing.T) {
	ch := projectHandler(t, "notes", "notes", "", func(c *entity.EntityConfig) {
		c.Exposure = &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "status", Value: "published"}}, Unrestricted: "notes:review"}}
	}, "status", "body")
	assertProj(t, ch, M{"id": "n1", "status": "draft", "body": "secret"}, map[string]projCase{"draft normal": {projectCtx("u1"), false}, "draft reviewer": {projectCtx("u1", "notes:review"), true}})
	assertProj(t, ch, M{"id": "n2", "status": "published", "body": "x"}, map[string]projCase{"published normal": {projectCtx("u1"), true}})
}

func TestEventStreamMatchesTheEntityVersion(t *testing.T) {
	pub := func(c *entity.EntityConfig) { c.Exposure = &entity.ExposureConfig{Public: true} }
	v1, v2 := projectHandler(t, "posts", "posts", "", pub, "body"), projectHandler(t, "posts", "posts", "", pub, "body")
	v2.Entity.Version, v1.Events = "/v2", event.NewEventBus()
	v2.Events = v1.Events
	unversioned, versioned := subscribeEventsAt(t, v1, "/posts/_events", "u1"), subscribeEventsAt(t, v2, "/posts/_events", "u1")
	v1.EmitEvent(context.Background(), event.EntityCreated, M{"id": "a", "body": "from-unversioned"})
	v2.EmitEvent(context.Background(), event.EntityCreated, M{"id": "b", "body": "from-v2"})
	time.Sleep(200 * time.Millisecond)
	vb, ub := versioned(), unversioned()
	wantNotContains(t, vb, "from-unversioned")
	wantContains(t, vb, "from-v2")
	wantNotContains(t, ub, "from-v2")
	wantContains(t, ub, "from-unversioned")
}

func TestStageEventTagsRecordOwner(t *testing.T) {
	for _, tc := range []struct {
		ent  *entity.Entity
		want string
	}{
		{entity.Define("memos", entity.EntityConfig{Fields: []schema.Field{strField("user_id"), strField("body")}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}}), "bob"},
		{entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{strField("body")}}), ""},
	} {
		ob, ch := &ownerOutbox{}, NewCrudHandler(tc.ent, nil).WithJSONCase(CaseSnake)
		ch.Outbox = ob
		mustNoErr(t, ch.StageEvent(context.Background(), "created", M{"id": "1", "user_id": "bob", "body": "x"}))
		mustSliceEq(t, tc.ent.GetName()+" staged owners", ob.owners, []string{tc.want})
	}
}

type cancelOnFlush struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (c cancelOnFlush) Flush() { c.cancel(); time.Sleep(50 * time.Millisecond) }

func TestStreamErrorLeavesJSONOpen(t *testing.T) {
	ch, conn := newTestHandler(t, entity.EntityConfig{Name: "logs", Table: "logs", Fields: []schema.Field{strField("id"), strField("msg")}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false), `CREATE TABLE logs (id TEXT PRIMARY KEY, msg TEXT)`)
	for _, id := range []string{"a", "b", "c", "d"} {
		seedRows(t, conn, "logs", []M{{"id": id, "msg": "m"}})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := cancelOnFlush{httptest.NewRecorder(), cancel}
	ch.ServeStreamingList(ctx, w, makeRequest(t, RequestOpts{Method: http.MethodGet, Path: "/logs?stream=true"}), ch.visibleFields(), nil, nil, nil, 1, 10, nil)
	mustEq(t, "truncated JSON valid", json.Valid(w.Body.Bytes()), false)
}

// --- Subscribers ---

func invoiceBus(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, conn := setupInvoiceWorld(t)
	ch.Events = event.NewEventBus()
	return ch, conn
}

func writtenIn(t *testing.T, conn *sql.DB, write func(string, func(context.Context) (context.Context, func()))) {
	t.Helper()
	in := func(with func(context.Context, *sql.Tx) (context.Context, func())) func(context.Context) (context.Context, func()) {
		return func(ctx context.Context) (context.Context, func()) {
			tx := mustBeginTx(t, conn)
			ctx, done := with(ctx, tx)
			return ctx, func() { mustNoErr(t, tx.Commit()); done() }
		}
	}
	write("no transaction", func(ctx context.Context) (context.Context, func()) { return ctx, func() {} })
	write("a transaction with a commit queue", in(func(ctx context.Context, tx *sql.Tx) (context.Context, func()) {
		ctx, q := db.WithTxQueue(ctx, tx)
		return ctx, q.RunAfterCommit
	}))
	write("a transaction without one", in(func(ctx context.Context, tx *sql.Tx) (context.Context, func()) { return db.WithTx(ctx, tx), func() {} }))
}

func TestSubscriberGetsTheWritersContextAfterATransaction(t *testing.T) {
	ch, conn := invoiceBus(t)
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
		mustVal(ch.CreateOne(inTx, M{"status": name}))(t)
		cancel()
		commit()
		mustEq(t, name, next(t, got), heard{trace: "t1", user: who})
	})
}

func TestSecurity_SubscriberGetsNoneOfTheWritesMarks(t *testing.T) {
	ch, conn := invoiceBus(t)
	got := make(chan context.Context, 1)
	ch.Events.Subscribe(event.EntityCreated, func(ctx context.Context, _ event.Event) error { got <- ctx; return nil })
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	writtenIn(t, conn, func(name string, begin func(context.Context) (context.Context, func())) {
		ctx := owner.AllowCrossOwner(tenant.AllowCrossTenant(WithServerWrites(WithElevation(WithStateOverride(WithReadHooks(WithUploadedKeys(ctxWithUser("alice"), "k")), "why"), "invoices"))))
		ctx, commit := begin(withRecordWrite(WithRequest(WithBrokeredCall(WithAuditRequest(ctx, r)), r), "invoices", "i1"))
		mustVal(ch.CreateOne(ctx, M{"status": name}))(t)
		commit()
		ctx = next(t, got)
		for mark, on := range map[string]bool{
			"WithServerWrites": serverWrites(ctx), "WithElevation": elevated(ctx, "invoices"), "WithStateOverride": hasStateOverride(ctx),
			"WithReadHooks": readHooksEnabled(ctx), "WithUploadedKeys": len(uploadedKeys(ctx)) > 0, "WithRequest": ctx.Value(servedRequestKey{}) != nil,
			"recordWriteInFlight": recordWriteInFlight(ctx, "invoices", "i1"), "AllowCrossOwner": owner.IsCrossOwner(ctx), "AllowCrossTenant": tenant.IsCrossTenant(ctx),
		} {
			mustEq(t, name+" "+mark, on, false)
		}
		mustEq(t, name+" audit req", AuditRequestFromContext(ctx), r)
		mustEq(t, name+" brokered", IsBrokeredCall(ctx), true)
	})
}

func TestSubscriberTellsAPurgeFromADelete(t *testing.T) {
	ch, _ := invoiceBus(t)
	ctx := ctxWithUser("alice")
	id := mustVal(ch.CreateOne(ctx, M{"status": "open"}))(t)["id"].(string)
	got := make(chan string, 1)
	ch.Events.Subscribe(event.EntityDeleted, func(ctx context.Context, _ event.Event) error {
		got <- AuditOperationFor(ctx, "invoices", id)
		return nil
	})
	mustNoErr(t, ch.DeleteOne(ctx, id))
	mustEq(t, "soft delete op", next(t, got), "")
	mustNoErr(t, ch.PurgeOne(ctx, id))
	mustEq(t, "purge op", next(t, got), "purge")
}

func TestSubscriberWritesTheRecordAHookRanFor(t *testing.T) {
	ch, conn := seededInvoiceWorld(t, mutateInvoiceField("amount", func(f *schema.Field) { f.ReadOnly = true }))
	ch.Events, ch.Hooks = event.NewEventBus(), hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, data any) error {
		if data.(M)["number"] != "sent" || TransitionFromContext(ctx) != "" {
			return nil
		}
		return errOnly(ch.CreateOne(WithServerWrites(ctx), M{"number": "reminder", "amount": 1}))
	})
	done := make(chan error, 1)
	ch.Events.Subscribe(event.EntityCreated, func(ctx context.Context, _ event.Event) error {
		_, paid := ch.RunTransition(ctx, "i1", "pay")
		_, edited := ch.UpdateOne(ctx, "i1", M{"number": "reminded", "amount": 0})
		done <- errors.Join(paid, edited)
		return nil
	})
	mustVal(ch.UpdateOne(t.Context(), "i1", M{"number": "sent"}))(t)
	mustNoErr(t, next(t, done))
	var number, status string
	var amount int
	mustNoErr(t, conn.QueryRow(`SELECT number, status, amount FROM invoices WHERE id = 'i1'`).Scan(&number, &status, &amount))
	if number != "reminded" || status != "paid" || amount != 7 {
		t.Fatalf("i1 = %s, %s, %d; want reminded, paid, 7", number, status, amount)
	}
}

// stubRegistry is a minimal entity.Registry for resolving relation targets.
type stubRegistry struct{ byName map[string]*entity.Entity }

func (s stubRegistry) All() map[string]*entity.Entity { return s.byName }
func (s stubRegistry) AllSorted() []*entity.Entity {
	out := make([]*entity.Entity, 0, len(s.byName))
	for _, e := range s.byName {
		out = append(out, e)
	}
	return out
}
func (s stubRegistry) Get(name string) (*entity.Entity, error) {
	if e, ok := s.byName[name]; ok {
		return e, nil
	}
	return nil, errNoSuchStubEntity
}

var errNoSuchStubEntity = &stubErr{}

type stubErr struct{}

func (*stubErr) Error() string { return "no such entity" }

type testRegistry struct{ mu map[string]*entity.Entity }

func newTestRegistry(t *testing.T) *testRegistry {
	return &testRegistry{mu: make(map[string]*entity.Entity)}
}
func (r *testRegistry) add(t *testing.T, e *entity.Entity) {
	r.mu[e.GetName()] = e
	r.mu[e.GetTable()] = e
}
func (r *testRegistry) addByName(e *entity.Entity)     { r.mu[e.GetName()] = e }
func (r *testRegistry) All() map[string]*entity.Entity { return maps.Clone(r.mu) }
func (r *testRegistry) AllSorted() []*entity.Entity {
	seen, out := map[*entity.Entity]bool{}, []*entity.Entity(nil)
	for _, e := range r.mu {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}
func (r *testRegistry) Get(name string) (*entity.Entity, error) {
	if e, ok := r.mu[name]; ok {
		return e, nil
	}
	return nil, fmt.Errorf("entity %q not registered", name)
}

type versionedStubRegistry struct{ ents []*entity.Entity }

func (r versionedStubRegistry) All() map[string]*entity.Entity {
	out := make(map[string]*entity.Entity, len(r.ents))
	for _, e := range r.ents {
		out[e.GetName()] = e
	}
	return out
}
func (r versionedStubRegistry) AllSorted() []*entity.Entity {
	out := append([]*entity.Entity(nil), r.ents...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].GetName() != out[j].GetName() {
			return out[i].GetName() < out[j].GetName()
		}
		return out[i].Version < out[j].Version
	})
	return out
}
func (r versionedStubRegistry) Get(name string) (*entity.Entity, error) {
	var matches []*entity.Entity
	for _, e := range r.ents {
		if e.GetName() != name {
			continue
		}
		if e.Version == "" {
			return e, nil
		}
		matches = append(matches, e)
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return nil, fmt.Errorf("ambiguous entity %q", name)
}
func (r versionedStubRegistry) GetVersioned(name, version string) (*entity.Entity, error) {
	for _, e := range r.ents {
		if e.GetName() == name && e.Version == version {
			return e, nil
		}
	}
	return nil, fmt.Errorf("entity %q version %q not found", name, version)
}

type nilTargetRegistry struct{}

func (nilTargetRegistry) Get(string) (*entity.Entity, error) { return nil, nil }
func (nilTargetRegistry) All() map[string]*entity.Entity     { return nil }
func (nilTargetRegistry) AllSorted() []*entity.Entity        { return nil }

type countingExecutor struct {
	DBExecutor
	queries atomic.Int64
}

func (c *countingExecutor) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	c.queries.Add(1)
	return c.DBExecutor.QueryContext(ctx, q, args...)
}
func (c *countingExecutor) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	c.queries.Add(1)
	return c.DBExecutor.QueryRowContext(ctx, q, args...)
}

func TestEagerScopeFiltersFailClosedNeverBindEmptyString(t *testing.T) {
	for _, tc := range []struct {
		name string
		ent  *entity.Entity
	}{
		{"empty-tenant", gateEntity(t, "items", entity.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true}})},
		{"missing-owner", gateEntity(t, "notes", entity.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "owner_id"}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preds := eagerScopeFilters(context.Background(), tc.ent)
			if len(preds) != 1 {
				t.Fatalf("got %d predicates, want 1", len(preds))
			}
			if fc, fargs := filterClause(preds, 1); len(fargs) != 0 || !strings.Contains(fc, "IS NULL AND 1 = 0") {
				t.Fatalf("filterClause = (%q, %#v)", fc, fargs)
			}
			if rc, rargs := renderReadScope(preds, "sub", 1); len(rargs) != 0 || !strings.Contains(rc, "IS NULL AND 1 = 0") {
				t.Fatalf("renderReadScope = (%q, %#v)", rc, rargs)
			}
		})
	}
}

func TestEagerLoadDoesNotMatchEmptyTenantOrOwnerRows(t *testing.T) {
	conn := openTestDB(t,
		`CREATE TABLE parents (id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE children (id TEXT PRIMARY KEY, parent_id TEXT, tenant_id TEXT, owner_id TEXT, title TEXT)`,
		`INSERT INTO parents (id, name) VALUES ('p1', 'Parent')`,
		`INSERT INTO children (id, parent_id, tenant_id, owner_id, title) VALUES ('c1', 'p1', '', '', 'Leaked')`)
	childEnt := entity.Define("children", entity.EntityConfig{
		Table: "children", Scope: &entity.ScopeConfig{MultiTenant: true, OwnerField: "owner_id"},
		Fields: []schema.Field{strField("id"), strField("parent_id"), strField("tenant_id"), strField("owner_id"), strField("title")},
	}.WithTimestamps(false))
	rel := entity.Relation{Name: "children", Type: entity.RelHasMany, Entity: "children", ForeignKey: []string{"parent_id"}}
	parentEnt := entity.Define("parents", entity.EntityConfig{
		Table: "parents", Fields: []schema.Field{strField("id"), strField("name")}, Relations: []entity.Relation{rel},
	}.WithTimestamps(false))
	reg := &stubRegistry{byName: map[string]*entity.Entity{"parents": parentEnt, "children": childEnt}}
	loaded, err := EagerLoad(context.Background(), conn, parentEnt, []entity.Relation{rel}, []string{"p1"}, reg)
	mustNoErr(t, err)
	if kids, _ := loaded["p1"]["children"].([]map[string]any); len(kids) != 0 {
		t.Fatalf("empty tenant/owner context matched %d rows: %#v", len(kids), kids)
	}
	sqlStr, args := scopedTargetQuery(context.Background(), childEnt, "children", "id", []string{"id = $1"}, []any{"c1"}, reg)
	var gotID string
	if err := conn.QueryRow(sqlStr, args...).Scan(&gotID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("scopedTargetQuery = (%q, %v), want ErrNoRows", gotID, err)
	}
}

func budgetHandler(t *testing.T, rows int) *CrudHandler {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("bg_nodes", "bg_nodes", "", []schema.Field{strField("parent"), strField("label")}, func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{entity.BelongsTo("up", "bg_nodes", "parent"), entity.HasMany("down", "bg_nodes", "parent")}
		}),
	}, `CREATE TABLE bg_nodes (id TEXT PRIMARY KEY, parent TEXT, label TEXT)`)
	seed := []map[string]any{{"id": "root", "parent": "root", "label": "root"}}
	for i := range rows {
		seed = append(seed, map[string]any{"id": fmt.Sprintf("n%03d", i), "parent": "root", "label": "leaf"})
	}
	seedRows(t, conn, "bg_nodes", seed)
	return hs["bg_nodes"]
}

func TestIncludeDepthBudget(t *testing.T) {
	ch := budgetHandler(t, 20)
	for _, tc := range []struct {
		name, include string
		h             *CrudHandler
	}{
		{"over-deep", "up.down.up.down.up", ch},
		{"cyclic", strings.TrimSuffix(strings.Repeat("up.down.", 6), "."), ch},
		{"over budget", "up.down.up.down", budgetHandler(t, 60)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantStatus(t, doHTTP(t, tc.h.List(), http.MethodGet, "/bg_nodes?include="+tc.include, nil, asUser("u1")), http.StatusBadRequest)
		})
	}
	t.Run("legitimate two-level", func(t *testing.T) {
		rec := doHTTP(t, ch.List(), http.MethodGet, "/bg_nodes?include=up.down", nil, asUser("u1"))
		wantStatus(t, rec, http.StatusOK)
		if !strings.Contains(rec.Body.String(), `"up"`) {
			t.Errorf("missing up relation: %s", rec.Body.String())
		}
	})
}

func TestIncludeSharedSubtreeNotRecopied(t *testing.T) {
	rec := doHTTP(t, budgetHandler(t, 20).List(), http.MethodGet, "/bg_nodes?include=up.down.up.down", nil, asUser("u1"))
	if rec.Code != http.StatusOK && rec.Code != http.StatusBadRequest {
		t.Fatalf("unexpected status %d (len %d)", rec.Code, rec.Body.Len())
	}
	if rec.Body.Len() > 512<<10 {
		t.Errorf("SECURITY: [dos] produced %d bytes > 512KiB", rec.Body.Len())
	}
}

func TestIncludeBudgetAccounting(t *testing.T) {
	var nilBudget *includeBudget
	mustNoErr(t, nilBudget.spend(1_000_000))
	b := &includeBudget{remaining: 3}
	mustNoErr(t, b.spend(2))
	mustNoErr(t, b.spend(1))
	if err := b.spend(1); !errors.Is(err, errIncludeBudget) {
		t.Errorf("spend past zero = %v, want errIncludeBudget", err)
	}
	if err := (&includeBudget{remaining: 3}).spend(9); !errors.Is(err, errIncludeBudget) {
		t.Errorf("oversized charge = %v, want errIncludeBudget", err)
	}
}

func TestIncludeErrorStatusSplit(t *testing.T) {
	rr := httptest.NewRecorder()
	writeIncludeError(rr, httptest.NewRequest(http.MethodGet, "/", nil), "list", errIncludeBudget)
	wantStatus(t, rr, http.StatusBadRequest)
	if !strings.Contains(rr.Body.String(), "narrow the include") {
		t.Errorf("budget 400 body = %s", rr.Body.String())
	}
	rr = httptest.NewRecorder()
	writeIncludeError(rr, httptest.NewRequest(http.MethodGet, "/", nil), "list", errors.New("some sql driver failure"))
	wantStatus(t, rr, http.StatusInternalServerError)
	if strings.Contains(rr.Body.String(), "sql driver") {
		t.Errorf("server fault leaked detail: %s", rr.Body.String())
	}
}

func TestDeepConvertMapShapes(t *testing.T) {
	ch := NewCrudHandler(entity.Define("dc", entity.EntityConfig{Name: "dc", Table: "dc", Fields: []schema.Field{strField("x")}}), nil).WithJSONCase(CaseCamel)
	shared := map[string]any{"inner_key": "v"}
	in := map[string]any{"list_field": []any{map[string]any{"nested_key": 1}, "scalar", nil}, "slice_field": []map[string]any{shared}, "shared_again": shared}
	out, n, err := ch.deepConvertMap(in, nil, map[uintptr]*convertedSubtree{}, newIncludeBudget())
	mustNoErr(t, err)
	got := out.(map[string]any)
	arr, _ := got["listField"].([]any)
	if len(arr) != 3 || arr[0].(map[string]any)["nestedKey"] == nil || arr[1] != "scalar" || arr[2] != nil {
		t.Errorf("bad listField: %v", got)
	}
	if got["sharedAgain"].(map[string]any)["innerKey"] != "v" || n < 3 {
		t.Errorf("bad memoised subtree: n=%d got=%v", n, got)
	}
}

func TestIncludeMentionCountBounded(t *testing.T) {
	ch := budgetHandler(t, 2)
	counter := &countingExecutor{DBExecutor: ch.DB}
	ch.DB = counter
	parts := make([]string, 512)
	for i := range parts {
		parts[i] = fmt.Sprintf("up(label_gt=%d)", i+1)
	}
	inc := strings.Join(parts, ",")
	for _, tc := range []struct {
		name, path string
		h          http.HandlerFunc
		opts       []reqOpt
	}{
		{"list", "/bg_nodes?include=" + inc, ch.List(), []reqOpt{asUser("u1")}},
		{"get", "/bg_nodes/root?include=" + inc, ch.Get(), []reqOpt{asUser("u1"), withPathID("root")}},
		{"cursor_list", "/bg_nodes?cursor=&include=" + inc, ch.List(), []reqOpt{asUser("u1")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := counter.queries.Load()
			rec := doHTTP(t, tc.h, http.MethodGet, tc.path, nil, tc.opts...)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("SECURITY: [dos] %d after %d queries, want 400", rec.Code, counter.queries.Load()-before)
			}
		})
	}
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/bg_nodes?include=up(label_gt=0),up(label_gt=1)", nil, asUser("u1")), http.StatusOK)
}

func hiddenRelationWorld(t *testing.T, conn *sql.DB) (users, notes *CrudHandler) {
	t.Helper()
	mustExec(t, conn, `CREATE TABLE zusers (id TEXT PRIMARY KEY, email TEXT)`)
	mustExec(t, conn, `CREATE TABLE znotes (id TEXT PRIMARY KEY, body TEXT, secret_owner_ref TEXT, covert_editor_id TEXT, author_id TEXT)`)
	pub := &entity.ExposureConfig{Public: true}
	userEnt := entity.Define("zusers", entity.EntityConfig{
		Fields: []schema.Field{strField("id"), strField("email")}, Relations: []entity.Relation{entity.HasMany("notes", "znotes", "author_id")}, Exposure: pub,
	}.WithTimestamps(false))
	noteEnt := entity.Define("znotes", entity.EntityConfig{
		Fields: []schema.Field{
			strField("id"), strField("body"),
			{Name: "secret_owner_ref", Type: schema.Relation, To: "zusers", Hidden: true},
			{Name: "covert_editor_id", Type: schema.String, Hidden: true},
			{Name: "author_id", Type: schema.Relation, To: "zusers"},
		},
		Relations: []entity.Relation{entity.BelongsTo("covert_editor", "zusers", "covert_editor_id")}, Exposure: pub,
	}.WithTimestamps(false))
	users, notes = cascadeHandler(conn, CaseSnake, userEnt, noteEnt), cascadeHandler(conn, CaseSnake, noteEnt, userEnt)
	pgSeed(t, conn, "zusers", []map[string]any{{"id": "u-owner", "email": "owner-secret@x"}, {"id": "u-author", "email": "author@x"}})
	pgSeed(t, conn, "znotes", []map[string]any{{"id": "n1", "body": "b", "secret_owner_ref": "u-owner", "covert_editor_id": "u-owner", "author_id": "u-author"}})
	return users, notes
}

func normUnknownResp(code int, body, name string) string {
	return http.StatusText(code) + " " + strings.ReplaceAll(body, name, "NAME")
}

func TestHiddenRelationIsNotIncludable(t *testing.T) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		users, notes := hiddenRelationWorld(t, conn)
		checkHiddenRelSurfaces(t, users, notes)
		checkHiddenRelHintsAndVisible(t, notes)
	})
}

func checkHiddenRelSurfaces(t *testing.T, users, notes *CrudHandler) {
	t.Helper()
	getNote := func(target string) (int, string) {
		rec := doHTTP(t, notes.Get(), http.MethodGet, target, nil, withPathID("n1"))
		return rec.Code, rec.Body.String()
	}
	c, b := listBody(t, notes, "/znotes?include=nosuchrel")
	wantList := normUnknownResp(c, b, "nosuchrel")
	c, b = getNote("/znotes/n1?include=nosuchrel")
	wantGet := normUnknownResp(c, b, "nosuchrel")
	c, b = listBody(t, notes, "/znotes?include=nosuchrel(email=owner-secret@x)")
	wantScoped := normUnknownResp(c, b, "nosuchrel")
	c, b = listBody(t, notes, "/znotes?nosuchrel.email=owner-secret@x")
	wantNested := normUnknownResp(c, b, "nosuchrel")
	if c != http.StatusBadRequest {
		t.Fatalf("premise: unknown nested-filter answered %d: %s", c, b)
	}
	for _, rel := range []string{"secret_owner_ref", "covert_editor"} {
		for _, tc := range []struct{ target, want string }{
			{"/znotes?include=" + rel, wantList}, {"/znotes?include=" + rel + "&cursor=", wantList},
			{"/znotes?include=" + rel + "(email=owner-secret@x)", wantScoped}, {"/znotes?" + rel + ".email=owner-secret@x", wantNested},
		} {
			code, body := listBody(t, notes, tc.target)
			if got := normUnknownResp(code, body, rel); got != tc.want {
				t.Errorf("GET %s = %s, want %s", tc.target, got, tc.want)
			}
		}
		if code, body := getNote("/znotes/n1?include=" + rel); normUnknownResp(code, body, rel) != wantGet {
			t.Errorf("GET /znotes/n1?include=%s mismatch", rel)
		}
		if code, body := listBody(t, users, "/zusers?include=notes."+rel); code != http.StatusBadRequest || strings.Contains(body, "owner-secret") {
			t.Errorf("GET /zusers?include=notes.%s = %d %s", rel, code, body)
		}
		checkHiddenRelInProcess(t, notes, rel)
	}
}

func checkHiddenRelInProcess(t *testing.T, notes *CrudHandler, rel string) {
	t.Helper()
	ctx := context.Background()
	_, err := notes.GetOne(ctx, "n1", []string{rel})
	mustErr(t, err)
	_, err = notes.ListAll(ctx, ListOptions{Includes: []string{rel}})
	mustErr(t, err)
	type note struct {
		ID string `json:"id"`
	}
	_, err = NewTypedQuery[note](notes).Include(rel).Find(ctx)
	mustErr(t, err)
}

func checkHiddenRelHintsAndVisible(t *testing.T, notes *CrudHandler) {
	t.Helper()
	for _, guess := range []string{"zusers", "zuser", "secret_owner", "covert_editor_id"} {
		if _, body := listBody(t, notes, "/znotes?include="+guess); strings.Contains(body, "secret_owner_ref") || strings.Contains(body, `covert_editor\"`) || strings.Contains(body, `"covert_editor"`) {
			t.Errorf("?include=%s hinted at hidden relation: %s", guess, body)
		}
	}
	code, body := listBody(t, notes, "/znotes?include=author_id")
	if code != http.StatusOK || !strings.Contains(body, "author@x") || strings.Contains(body, "owner-secret") || strings.Contains(body, "u-owner") {
		t.Fatalf("?include=author_id = %d %s", code, body)
	}
}

func TestLLMMDNamesNoHiddenRelation(t *testing.T) {
	_, notes := hiddenRelationWorld(t, openTestDB(t))
	doc := EntityLLMMD(notes.Entity)
	if !strings.Contains(doc, "`author_id`") || strings.Contains(doc, "secret_owner_ref") || strings.Contains(doc, "covert_editor") {
		t.Fatalf("unexpected llm.md:\n%s", doc)
	}
}

const maskedFKStored = "ACCT-STORED"

func lastFour(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	return "****" + s[max(len(s)-4, 0):]
}

type maskedFKFixture struct {
	r        *router.Router
	accounts *CrudHandler
	payments *CrudHandler
}

func (f *maskedFKFixture) serve(t *testing.T, method, target, body string) (int, string) {
	rec := doRouter(t, f.r, method, target, body)
	return rec.Code, rec.Body.String()
}

func maskedFKHookRegistry() *hook.HookRegistry {
	hooks := hook.NewHookRegistry()
	maskRow := func(row map[string]any) {
		for _, k := range []string{"account_id", "payer_ref"} {
			if v, ok := row[k]; ok && v != nil {
				row[k] = lastFour(v)
			}
		}
	}
	hooks.RegisterHook(hook.AfterGet, func(_ context.Context, d any) error { maskRow(d.(*hook.GetPayload).Result); return nil })
	hooks.RegisterHook(hook.AfterList, func(_ context.Context, d any) error {
		for _, row := range d.(*hook.ListPayload).Results {
			maskRow(row)
		}
		return nil
	})
	return hooks
}

func maskedFKWorld(t *testing.T, mode string) *maskedFKFixture {
	t.Helper()
	conn := openTestDB(t,
		`CREATE TABLE accounts (id TEXT PRIMARY KEY, label TEXT)`,
		`CREATE TABLE ledgers (id TEXT PRIMARY KEY, label TEXT)`,
		`CREATE TABLE payments (id TEXT PRIMARY KEY, account_id TEXT, payer_ref TEXT, ledger_id TEXT, memo TEXT)`)
	pub := &entity.ExposureConfig{Public: true}
	accountID := strField("account_id")
	payerRef := schema.Field{Name: "payer_ref", Type: schema.Relation, To: "accounts"}
	hooks := hook.NewHookRegistry()
	if mode == "mask" {
		mask := func(_ context.Context, v any) any { return lastFour(v) }
		accountID.Mask, payerRef.Mask = mask, mask
	} else {
		accountID.NoQuery, payerRef.NoQuery = true, true
		hooks = maskedFKHookRegistry()
	}
	accounts := entity.Define("accounts", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("label")}, Relations: []entity.Relation{entity.HasMany("payments", "payments", "account_id")}, Exposure: pub}.WithTimestamps(false))
	ledgers := entity.Define("ledgers", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("label")}, Exposure: pub}.WithTimestamps(false))
	payments := entity.Define("payments", entity.EntityConfig{
		Fields:    []schema.Field{strField("id"), accountID, payerRef, {Name: "ledger_id", Type: schema.Relation, To: "ledgers"}, strField("memo")},
		Relations: []entity.Relation{entity.BelongsTo("account", "accounts", "account_id").WithCascadeWrite(true)}, Exposure: pub,
	}.WithTimestamps(false))
	reg := stubRegistry{byName: map[string]*entity.Entity{"accounts": accounts, "ledgers": ledgers, "payments": payments}}
	f := &maskedFKFixture{r: router.New()}
	mount := func(e *entity.Entity) *CrudHandler {
		e.SetDB(conn)
		ch := NewCrudHandler(e, conn).WithJSONCase(CaseSnake)
		ch.Registry = reg
		ch.ChildHooks = func(name string) *hook.HookRegistry {
			if name == "payments" {
				return hooks
			}
			return nil
		}
		RegisterCrudRoutes(f.r, ch, "/"+e.GetName())
		return ch
	}
	f.accounts, _, f.payments = mount(accounts), mount(ledgers), mount(payments)
	f.payments.Hooks = hooks
	seedRows(t, conn, "accounts", []map[string]any{{"id": "ACCT-STORED-0001", "label": "first"}, {"id": "ACCT-STORED-0002", "label": "second"}})
	seedRows(t, conn, "ledgers", []map[string]any{{"id": "LEDGER-1", "label": "ledger"}})
	seedRows(t, conn, "payments", []map[string]any{
		{"id": "p1", "account_id": "ACCT-STORED-0001", "payer_ref": "ACCT-STORED-0001", "ledger_id": "LEDGER-1", "memo": "one"},
		{"id": "p2", "account_id": "ACCT-STORED-0002", "payer_ref": "ACCT-STORED-0002", "ledger_id": "LEDGER-1", "memo": "two"},
	})
	return f
}

func eachMaskedFKMode(t *testing.T, fn func(t *testing.T, f *maskedFKFixture)) {
	for _, mode := range []string{"mask", "hooks"} {
		t.Run(mode, func(t *testing.T) { fn(t, maskedFKWorld(t, mode)) })
	}
}

func TestMaskedForeignKeyRelationIsNotIncludable(t *testing.T) {
	eachMaskedFKMode(t, func(t *testing.T, f *maskedFKFixture) {
		checkMaskedFKHTTP(t, f)
		checkMaskedFKInProcess(t, f)
		checkMaskedFKVisible(t, f)
	})
}

func checkMaskedFKHTTP(t *testing.T, f *maskedFKFixture) {
	t.Helper()
	if code, body := f.serve(t, http.MethodGet, "/payments/p1", ""); code != http.StatusOK || !strings.Contains(body, `"account_id":"****0001"`) || !strings.Contains(body, `"payer_ref":"****0001"`) || strings.Contains(body, maskedFKStored) {
		t.Fatalf("control /payments/p1 = %d %s", code, body)
	}
	if code, body := f.serve(t, http.MethodGet, "/payments?account_id=ACCT-STORED-0001", ""); code != http.StatusBadRequest || !strings.Contains(body, "not_filterable") {
		t.Fatalf("control ?account_id= = %d %s", code, body)
	}
	unknown := func(target, name string) string {
		code, body := f.serve(t, http.MethodGet, strings.ReplaceAll(target, "REL", name), "")
		return http.StatusText(code) + " " + strings.ReplaceAll(body, name, "REL")
	}
	for _, target := range []string{
		"/payments/p1?include=REL", "/payments?include=REL", "/payments?cursor=&include=REL", "/payments?stream=true&include=REL",
		"/payments?include=REL(id=ACCT-STORED-0001)", "/payments?include=REL(label=first)", "/accounts?include=payments.REL",
		"/payments?REL.id=ACCT-STORED-0001", "/payments?REL.id_like=STORED-0001", "/payments?REL.id[like]=STORED-0001",
		"/payments?REL.label=first", "/accounts?payments.REL.label=first",
	} {
		want := unknown(target, "nosuchrel")
		if !strings.HasPrefix(want, "Bad Request ") {
			t.Fatalf("premise: GET %s = %s", target, want)
		}
		for _, rel := range []string{"account", "payer_ref"} {
			if got := unknown(target, rel); got != want {
				t.Errorf("SECURITY: GET %s = %s, want %s", strings.ReplaceAll(target, "REL", rel), got, want)
			}
		}
	}
}

func checkMaskedFKInProcess(t *testing.T, f *maskedFKFixture) {
	t.Helper()
	type payment struct {
		ID string `json:"id"`
	}
	for _, ctx := range []context.Context{context.Background(), crudReadHooksCtx()} {
		for _, rel := range []string{"account", "payer_ref"} {
			nested := []NestedFilter{{Relation: rel, Field: "id", Op: filter.OpEq, Value: "ACCT-STORED-0001"}}
			_, e1 := f.payments.GetOne(ctx, "p1", []string{rel})
			_, e2 := f.payments.ListAll(ctx, ListOptions{Includes: []string{rel}})
			_, e3 := f.payments.ListAll(ctx, ListOptions{NestedFilters: nested})
			_, e4 := f.payments.CountAll(ctx, ListOptions{NestedFilters: nested})
			_, e5 := NewTypedQuery[payment](f.payments).Include(rel).Find(ctx)
			for _, err := range []error{e1, e2, e3, e4, e5} {
				mustErr(t, err)
			}
		}
	}
}

func checkMaskedFKVisible(t *testing.T, f *maskedFKFixture) {
	t.Helper()
	for _, guess := range []string{"accounts", "account_id", "payer"} {
		if _, body := f.serve(t, http.MethodGet, "/payments?include="+guess, ""); strings.Contains(body, `"account"`) || strings.Contains(body, `account\"`) || strings.Contains(body, "payer_ref") {
			t.Errorf("?include=%s hinted masked relation: %s", guess, body)
		}
	}
	if code, body := f.serve(t, http.MethodGet, "/payments?include=ledger_id", ""); code != http.StatusOK || !strings.Contains(body, `"label":"ledger"`) || strings.Contains(body, maskedFKStored) {
		t.Errorf("ledger_id include = %d %s", code, body)
	}
	if code, body := f.serve(t, http.MethodGet, "/accounts/ACCT-STORED-0002?include=payments", ""); code != http.StatusOK || !strings.Contains(body, `"memo":"two"`) || !strings.Contains(body, `"account_id":"****0002"`) {
		t.Errorf("accounts payments include = %d %s", code, body)
	}
}

func checkMaskedFKCascadeRefused(t *testing.T, f *maskedFKFixture, conn *sql.DB) {
	t.Helper()
	for _, c := range []struct{ method, target, body string }{
		{http.MethodPost, "/payments", `{"id":"p9","memo":"new","account":{"id":"ACCT-NEW-0009","label":"made"}}`},
		{http.MethodPatch, "/payments/p1", `{"memo":"moved","account":{"id":"ACCT-STORED-0001","label":"renamed"}}`},
		{http.MethodPut, "/payments/p1", `{"memo":"moved","account":{"label":"renamed"}}`},
	} {
		code, body := f.serve(t, c.method, c.target, c.body)
		if code != http.StatusBadRequest || !strings.Contains(body, "cascade_relation_hidden") || strings.Contains(body, maskedFKStored) {
			t.Errorf("SECURITY: %s %s = %d %s", c.method, c.target, code, body)
		}
		if rowCount(t, conn, "accounts") != 2 || rowCount(t, conn, "payments") != 2 || queryVal[string](t, conn, `SELECT label FROM accounts WHERE id = 'ACCT-STORED-0001'`) != "first" {
			t.Errorf("refused %s mutated rows", c.method)
		}
	}
}

func TestCascadeRefusesMaskedForeignKeyRelation(t *testing.T) {
	eachMaskedFKMode(t, func(t *testing.T, f *maskedFKFixture) {
		conn := f.payments.DB.(*sql.DB)
		checkMaskedFKCascadeRefused(t, f, conn)
		if _, body := f.serve(t, http.MethodGet, "/payments/p1", ""); !strings.Contains(body, `"memo":"one"`) {
			t.Errorf("refused write changed payment: %s", body)
		}
		if code, body := f.serve(t, http.MethodPatch, "/payments/p1", `{"account_id":"ACCT-STORED-0002"}`); code != http.StatusOK || !strings.Contains(body, `"account_id":"****0002"`) || strings.Contains(body, maskedFKStored) {
			t.Errorf("PATCH account_id = %d %s", code, body)
		}
		_, err := f.payments.CreateOne(WithServerWrites(context.Background()), map[string]any{"id": "p8", "memo": "server", "account": map[string]any{"id": "ACCT-NEW-0008", "label": "server"}})
		mustNoErr(t, err)
		if rowCount(t, conn, "accounts") != 3 || rowCount(t, conn, "payments") != 3 {
			t.Errorf("server write counts mismatch")
		}
	})
}

func TestLLMMDNamesNoMaskedForeignKeyRelation(t *testing.T) {
	eachMaskedFKMode(t, func(t *testing.T, f *maskedFKFixture) {
		doc := EntityLLMMD(f.payments.Entity)
		if !strings.Contains(doc, "`accountId`") || !strings.Contains(doc, "`payerRef`") {
			t.Fatalf("llm.md lost masked fields:\n%s", doc)
		}
		_, includes, ok := strings.Cut(doc, "## Includes")
		if !ok {
			t.Fatalf("llm.md missing Includes:\n%s", doc)
		}
		includes, _, _ = strings.Cut(includes, "\n## ")
		if !strings.Contains(includes, "| `ledger_id` |") || strings.Contains(includes, "account") || strings.Contains(includes, "payer") {
			t.Errorf("bad llm.md Includes:\n%s", includes)
		}
	})
}

func seededOwnerPostsComments(t *testing.T) *CrudHandler {
	t.Helper()
	hs, _, conn := postsCommentsWorld(t, []entity.Relation{entity.HasMany("comments", "comments", "post_id")}, nil)
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "user_id": "alice", "title": "alice post"}})
	seedRows(t, conn, "comments", []map[string]any{
		{"id": "c-alice", "user_id": "alice", "post_id": "p1", "body": "alice comment"},
		{"id": "c-bob", "user_id": "bob", "post_id": "p1", "body": "bob secret"},
	})
	return hs["posts"]
}

func TestInclude_RelatedTableOwnerScope(t *testing.T) {
	rec := doHTTP(t, seededOwnerPostsComments(t).List(), http.MethodGet, "/posts?include=comments", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "bob secret") || !strings.Contains(body, "alice comment") {
		t.Errorf("SECURITY: [idor] unexpected owner-scoped include: %s", body)
	}
}

func TestInclude_ScopedFilterCannotBypassOwnerScope(t *testing.T) {
	rec := doHTTP(t, seededOwnerPostsComments(t).List(), http.MethodGet, "/posts?include=comments(user_id=bob)", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "bob secret") {
		t.Errorf("SECURITY: [idor] scoped filter bypassed owner scope: %s", rec.Body.String())
	}
}

func TestInclude_RelatedHiddenFieldNotLeaked(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("rf_posts", "rf_posts", "user_id", []schema.Field{strField("user_id", true), strField("author_id"), strField("title")},
			func(c *entity.EntityConfig) {
				c.Relations = []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "rf_users", ForeignKey: []string{"author_id"}}}
			}),
		makeEntityConfig("rf_users", "rf_users", "", []schema.Field{strField("name"), {Name: "password_hash", Type: schema.String, Hidden: true}}),
	}, `CREATE TABLE rf_posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, author_id TEXT, title TEXT)`,
		`CREATE TABLE rf_users (id TEXT PRIMARY KEY, name TEXT, password_hash TEXT)`)
	seedRows(t, conn, "rf_users", []map[string]any{{"id": "u1", "name": "alice", "password_hash": "super_secret_hash"}})
	seedRows(t, conn, "rf_posts", []map[string]any{{"id": "p1", "user_id": "alice", "author_id": "u1", "title": "alice post"}})
	rec := doHTTP(t, hs["rf_posts"].List(), http.MethodGet, "/rf_posts?include=author", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "super_secret_hash") || !strings.Contains(body, "alice post") || !strings.Contains(body, `"author"`) {
		t.Errorf("SECURITY: [disclosure] body=%s", body)
	}
}

func TestIncludeUnregisteredTargetFails(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("ur_posts", "ur_posts", "user_id",
		[]schema.Field{strField("user_id", true), strField("author_id"), strField("title")},
		func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "ur_users", ForeignKey: []string{"author_id"}}}
		}), `CREATE TABLE ur_posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, author_id TEXT, title TEXT)`,
		`CREATE TABLE ur_users (id TEXT PRIMARY KEY, name TEXT, password_hash TEXT)`)
	reg := newTestRegistry(t)
	reg.add(t, ch.Entity)
	ch.Registry = reg
	seedRows(t, conn, "ur_users", []map[string]any{{"id": "u-bob", "name": "bob", "password_hash": "bob_secret_hash"}})
	seedRows(t, conn, "ur_posts", []map[string]any{{"id": "p1", "user_id": "alice", "author_id": "u-bob", "title": "alice post"}})
	for _, s := range []struct {
		name, path string
		h          http.HandlerFunc
		opts       []reqOpt
	}{
		{"list", "/ur_posts?include=author", ch.List(), []reqOpt{asUser("alice")}},
		{"list+cursor", "/ur_posts?include=author&cursor=", ch.List(), []reqOpt{asUser("alice")}},
		{"get", "/ur_posts/p1?include=author", ch.Get(), []reqOpt{asUser("alice"), withPathID("p1")}},
	} {
		t.Run(s.name, func(t *testing.T) {
			rec := doHTTP(t, s.h, http.MethodGet, s.path, nil, s.opts...)
			if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "bob_secret_hash") {
				t.Errorf("SECURITY: %s served unregistered target: %d %s", s.name, rec.Code, rec.Body.String())
			}
		})
	}
	_, err := ch.GetOne(withTestUserCtx("alice"), "p1", []string{"author"})
	mustErr(t, err)
	_, err = ch.ListAll(withTestUserCtx("alice"), ListOptions{Includes: []string{"author"}})
	mustErr(t, err)
}

func TestIncludeResolvesByNameNotTable(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("nt_posts", "nt_posts", "user_id",
		[]schema.Field{strField("user_id", true), strField("author_id"), strField("title")},
		func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "nt_users", ForeignKey: []string{"author_id"}}}
		}), `CREATE TABLE nt_posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, author_id TEXT, title TEXT)`,
		`CREATE TABLE nt_user_rows (id TEXT PRIMARY KEY, name TEXT, password_hash TEXT)`)
	userEnt := entity.Define("nt_users", makeEntityConfig("nt_users", "nt_user_rows", "", []schema.Field{strField("name"), {Name: "password_hash", Type: schema.String, Hidden: true}}))
	userEnt.SetDB(conn)
	reg := newTestRegistry(t)
	reg.addByName(ch.Entity)
	reg.addByName(userEnt)
	ch.Registry = reg
	seedRows(t, conn, "nt_user_rows", []map[string]any{{"id": "u1", "name": "alice", "password_hash": "name_table_secret"}})
	seedRows(t, conn, "nt_posts", []map[string]any{{"id": "p1", "user_id": "alice", "author_id": "u1", "title": "alice post"}})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/nt_posts?include=author", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "name_table_secret") || !strings.Contains(body, `"alice"`) {
		t.Errorf("unexpected Name!=Table include: %s", body)
	}
}

func TestNestedLikeIsLiteralSubstring(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("nl_posts", "nl_posts", "user_id", []schema.Field{strField("user_id", true), strField("author_id"), strField("title")},
			func(c *entity.EntityConfig) {
				c.Relations = []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "nl_users", ForeignKey: []string{"author_id"}}}
			}),
		makeEntityConfig("nl_users", "nl_users", "", []schema.Field{strField("name")}),
	}, `CREATE TABLE nl_posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, author_id TEXT, title TEXT)`,
		`CREATE TABLE nl_users (id TEXT PRIMARY KEY, name TEXT)`)
	seedRows(t, conn, "nl_users", []map[string]any{{"id": "u1", "name": "100% cotton"}, {"id": "u2", "name": "alice"}})
	seedRows(t, conn, "nl_posts", []map[string]any{
		{"id": "p1", "user_id": "alice", "author_id": "u1", "title": "literal-match"},
		{"id": "p2", "user_id": "alice", "author_id": "u2", "title": "wildcard-match"},
	})
	rec := doHTTP(t, hs["nl_posts"].List(), http.MethodGet, "/nl_posts?author.name_like=100%25", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); !strings.Contains(body, "literal-match") || strings.Contains(body, "wildcard-match") {
		t.Errorf("literal nested _like = %s", body)
	}
	rec = doHTTP(t, hs["nl_posts"].List(), http.MethodGet, "/nl_posts?author.name_like=%25", nil, asUser("alice"))
	if strings.Contains(rec.Body.String(), "wildcard-match") {
		t.Errorf("bare %% matched wildcard-match: %s", rec.Body.String())
	}
}

func tenantPostsCommentsHandler(t *testing.T, postScope *entity.ScopeConfig) *CrudHandler {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("posts", "posts", "", []schema.Field{strField("title")}, func(c *entity.EntityConfig) {
			c.Scope = postScope
			c.Relations = []entity.Relation{entity.HasMany("comments", "comments", "post_id")}
		}),
		scopedEntity("comments", "", true, false, strField("post_id", true), strField("body")),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, title TEXT)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, post_id TEXT NOT NULL, body TEXT)`)
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "tenant_id": "tenant-A", "title": "a post"}})
	seedRows(t, conn, "comments", []map[string]any{
		{"id": "c-a", "tenant_id": "tenant-A", "post_id": "p1", "body": "tenant A comment"},
		{"id": "c-b", "tenant_id": "tenant-B", "post_id": "p1", "body": "tenant B secret"},
	})
	return hs["posts"]
}

func TestInclude_RelatedTableTenantScope(t *testing.T) {
	ch := tenantPostsCommentsHandler(t, &entity.ScopeConfig{MultiTenant: true})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?include=comments", nil, asUser("u1"), inTenant("tenant-A"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "tenant B secret") || !strings.Contains(body, "tenant A comment") {
		t.Errorf("SECURITY: [idor] tenant include = %s", body)
	}
}

func TestInclude_EmptyTenantFailsClosed(t *testing.T) {
	ch := tenantPostsCommentsHandler(t, &entity.ScopeConfig{})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?include=comments", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "tenant A comment") || strings.Contains(body, "tenant B secret") {
		t.Errorf("SECURITY: [idor] empty tenant leaked comments: %s", body)
	}
}

func softDeletedLinks() entity.EntityConfig {
	cfg := readerLinksConfig()
	cfg.Scope = &entity.ScopeConfig{SoftDelete: true}
	return cfg
}

func wantCounts(t *testing.T, what string, got map[string]int, err error, want map[string]int) {
	t.Helper()
	mustNoErr(t, err)
	if !maps.Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestCountRelatedCountsOnlyReadableRows(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	f.hideClosed()
	r := f.handler(f.issues).Reader(aliceT1())
	got, err := r.CountRelated("blocks", []string{"i1", "i2", "i4", "nope", ""}, ListOptions{})
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 1, "i2": 1, "i4": 0, "nope": 0, "": 0})
	got, err = r.CountRelated("blocked_by", []string{"i1", "i2", "i8"}, ListOptions{})
	wantCounts(t, "blocked_by", got, err, map[string]int{"i1": 1, "i2": 1, "i8": 0})
	got, err = r.CountRelated("blocks", []string{"i1", "i8"}, ListOptions{})
	wantCounts(t, "blocks i1/i8", got, err, map[string]int{"i1": 1, "i8": 0})
	got, err = r.CountRelated("blocks", []string{"i1"}, ListOptions{Filters: []filter.ParsedFilter{{Field: "status", Op: filter.OpEq, Value: "open"}}})
	wantCounts(t, "blocks open", got, err, map[string]int{"i1": 1})
	got, err = r.CountRelated("blocks", []string{"i1"}, ListOptions{Filters: []filter.ParsedFilter{{Field: "status", Op: filter.OpEq, Value: "draft"}}})
	wantCounts(t, "blocks draft", got, err, map[string]int{"i1": 0})
	got, err = r.CountRelated("outgoing", []string{"i1", "i2", "i4"}, ListOptions{})
	wantCounts(t, "outgoing", got, err, map[string]int{"i1": 6, "i2": 1, "i4": 0})
	got, err = f.handler(f.links).Reader(aliceT1()).CountRelated("blocked", []string{"l12", "l13", "l14", "l15", "l16", "l17", "l28"}, ListOptions{})
	wantCounts(t, "blocked", got, err, map[string]int{"l12": 1, "l13": 0, "l14": 0, "l15": 0, "l16": 0, "l17": 0, "l28": 0})
}

func TestCountRelatedRunsTargetAndPivotHooks(t *testing.T) {
	f := newReaderFixture(t, readerIssuesConfig(), readerLinksConfig())
	f.seedTracker(t)
	f.hooks["issue_links"].RegisterHook(hook.BeforeList, func(_ context.Context, d any) error {
		d.(*hook.ListPayload).AddWhere("blocked_id <> $1", "i2")
		return nil
	})
	f.hooks["issues"].RegisterHook(hook.BeforeGet, func(_ context.Context, d any) error {
		d.(*hook.GetPayload).AddWhere("id <> $1", "i3")
		return nil
	})
	r := f.handler(f.issues).Reader(ctxWithUser("alice"))
	got, err := r.CountRelated("outgoing", []string{"i1"}, ListOptions{})
	wantCounts(t, "outgoing", got, err, map[string]int{"i1": 5})
	got, err = r.CountRelated("blocks", []string{"i1"}, ListOptions{})
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 5})
	got, err = f.handler(f.links).Reader(ctxWithUser("alice")).CountRelated("blocked", []string{"l13", "l14"}, ListOptions{})
	wantCounts(t, "blocked", got, err, map[string]int{"l13": 0, "l14": 1})
}

func TestCountRelatedRefusesBadOptions(t *testing.T) {
	cfg := readerIssuesConfig()
	cfg.Relations = append(cfg.Relations, entity.Relation{Type: entity.RelHasMany, Name: "secret_links", Entity: "issue_links", ForeignKey: []string{"blocked_id"}, Hidden: true})
	f := newReaderFixture(t, cfg, readerLinksConfig())
	r := f.handler(f.issues).Reader(ctxWithUser("alice"))
	for name, opts := range map[string]ListOptions{
		"limit": {Limit: 1}, "offset": {Offset: 1}, "sorts": {Sorts: []filter.ParsedSort{{Field: "id"}}},
		"fields": {Fields: []string{"id"}}, "include": {Includes: []string{"blocks"}},
		"nested":  {NestedFilters: []NestedFilter{{Relation: "blocks", Field: "id", Value: "x"}}},
		"deleted": {Deleted: true}, "hidden": {Filters: []filter.ParsedFilter{{Field: "nope", Op: filter.OpEq, Value: "x"}}},
	} {
		if _, err := r.CountRelated("blocks", []string{"i1"}, opts); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, rel := range []string{"nope", "secret_links"} {
		if _, err := r.CountRelated(rel, []string{"i1"}, ListOptions{}); err == nil {
			t.Errorf("relation %s: accepted", rel)
		}
	}
}

func TestCountRelatedRunsOneQueryPerChunk(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	f.hideClosed()
	exec := &countingExecutor{DBExecutor: f.db}
	r := f.handlerOn(f.issues, exec).Reader(aliceT1())
	_, err := r.CountRelated("blocks", []string{"i1"}, ListOptions{})
	mustNoErr(t, err)
	exec.queries.Store(0)
	got, err := r.CountRelated("blocks", []string{"i1", "i2", "i8"}, ListOptions{})
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 1, "i2": 1, "i8": 0})
	if exec.queries.Load() != 1 {
		t.Errorf("three-id page ran %d queries, want 1", exec.queries.Load())
	}
	ids := make([]string, 2*relationBatchSize+10)
	for i := range ids {
		ids[i] = fmt.Sprintf("x%d", i)
	}
	ids[0], ids[len(ids)-1] = "i1", "i2"
	exec.queries.Store(0)
	got, err = r.CountRelated("blocks", ids, ListOptions{})
	mustNoErr(t, err)
	if got["i1"] != 1 || got["i2"] != 1 || len(got) != len(ids) || exec.queries.Load() != 3 {
		t.Errorf("chunked: i1=%d i2=%d len=%d queries=%d", got["i1"], got["i2"], len(got), exec.queries.Load())
	}
}

func TestReaderReadsThroughTheTransaction(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	tx := beginTestTx(t, f.db)
	defer func() { _ = tx.Rollback() }()
	_, err := tx.Exec(`INSERT INTO issues (id, owner, tenant_id, status) VALUES ('i9', 'alice', 't1', 'open')`)
	mustNoErr(t, err)
	_, err = tx.Exec(`INSERT INTO issue_links (id, blocker_id, blocked_id, owner, tenant_id) VALUES ('l19', 'i1', 'i9', 'alice', 't1')`)
	mustNoErr(t, err)
	r := f.handler(f.issues).Reader(db.WithTx(aliceT1(), tx))
	_, err = r.Get("i9")
	mustNoErr(t, err)
	got, err := r.CountRelated("blocks", []string{"i1"}, ListOptions{})
	wantCounts(t, "blocks in tx", got, err, map[string]int{"i1": 3})
	mustNoErr(t, tx.Rollback())
	if _, err := f.handler(f.issues).Reader(aliceT1()).Get("i9"); !IsNotFound(err) {
		t.Errorf("Get after rollback = %v, want not found", err)
	}
}

func TestCountRelatedRefusalWrapsForbidden(t *testing.T) {
	f := newReaderFixture(t, readerIssuesConfig(), readerLinksConfig())
	if _, err := f.handler(f.issues).Reader(context.Background()).CountRelated("blocks", nil, ListOptions{}); !errors.Is(err, ErrForbidden) {
		t.Errorf("anonymous CountRelated = %v, want ErrForbidden", err)
	}
}

func selfIssuesConfig() entity.EntityConfig {
	cfg := scopedIssuesConfig()
	cfg.Fields = append(cfg.Fields, strField("parent_id"))
	cfg.Relations = append(cfg.Relations, entity.BelongsTo("parent", "issues", "parent_id"), entity.ManyToMany("twins", "issues", "issues", "id", "parent_id"))
	return cfg
}

func TestCountRelatedReachesTheOuterRowOnASelfRelation(t *testing.T) {
	f := newReaderFixture(t, selfIssuesConfig(), readerLinksConfig())
	f.exec(t, `ALTER TABLE issues ADD COLUMN parent_id TEXT`)
	f.seedTracker(t)
	f.hideClosed()
	f.exec(t, `UPDATE issues SET parent_id = CASE id WHEN 'i1' THEN 'i2' WHEN 'i2' THEN 'i3' WHEN 'i8' THEN 'i4' END`)
	r := f.handler(f.issues).Reader(aliceT1())
	got, err := r.CountRelated("parent", []string{"i1", "i2", "i8"}, ListOptions{})
	wantCounts(t, "parent", got, err, map[string]int{"i1": 1, "i2": 0, "i8": 0})
	if _, err := r.CountRelated("twins", []string{"i1"}, ListOptions{}); err == nil || !strings.Contains(err.Error(), "its own target table") {
		t.Errorf("twins through issues = %v", err)
	}
}

func countOverAwkwardTables(t *testing.T, open func(*testing.T) *sql.DB) {
	t.Run("keyword parent table", func(t *testing.T) {
		cfg := readerLinksConfig()
		cfg.Table = "order"
		f := newReaderFixtureOn(t, open(t), readerIssuesConfig(), cfg)
		f.seedTracker(t)
		f.exec(t, `ALTER TABLE issue_links RENAME TO "order"`)
		got, err := f.handler(f.links).Reader(aliceT1()).CountRelated("blocked", []string{"l12"}, ListOptions{})
		wantCounts(t, "blocked from order", got, err, map[string]int{"l12": 1})
	})
	for _, table := range []string{"gofastr_rel_parent", "issues_ref", "gofastr_ref", "GOFASTR_REF2", strings.Repeat("t", 63)} {
		t.Run("self relation on "+table, func(t *testing.T) {
			cfg := selfIssuesConfig()
			cfg.Table = table
			f := newReaderFixtureOn(t, open(t), cfg, readerLinksConfig())
			f.exec(t, `ALTER TABLE issues ADD COLUMN parent_id TEXT`)
			f.seedTracker(t)
			f.exec(t, `UPDATE issues SET parent_id = 'i2' WHERE id = 'i1'`)
			f.exec(t, `ALTER TABLE issues RENAME TO `+table)
			got, err := f.handler(f.issues).Reader(aliceT1()).CountRelated("parent", []string{"i1"}, ListOptions{})
			wantCounts(t, "parent", got, err, map[string]int{"i1": 1})
		})
	}
	t.Run("join table in another case", func(t *testing.T) {
		cfg := selfIssuesConfig()
		cfg.Relations[len(cfg.Relations)-1].Through = "ISSUES"
		f := newReaderFixtureOn(t, open(t), cfg, readerLinksConfig())
		f.exec(t, `ALTER TABLE issues ADD COLUMN parent_id TEXT`)
		f.seedTracker(t)
		if _, err := f.handler(f.issues).Reader(aliceT1()).CountRelated("twins", []string{"i1"}, ListOptions{}); err == nil || !strings.Contains(err.Error(), "its own target table") {
			t.Errorf("twins through ISSUES = %v", err)
		}
	})
}

func TestCountRelatedSurvivesAwkwardTableNames(t *testing.T) {
	countOverAwkwardTables(t, func(t *testing.T) *sql.DB { return sqltest.OpenMemory(t) })
}
