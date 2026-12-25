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
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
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
	by    []string
	mu    sync.Mutex
	calls []sinkCall
}

func (s *recordingSink) ByColumns(string) []string { return s.by }
func (s *recordingSink) Changed(ctx context.Context, ent, id string, values map[string]any) {
	_, inTx := db.CommitQueueFromContext(ctx)
	s.mu.Lock()
	s.calls = append(s.calls, sinkCall{ent, id, values, inTx})
	s.mu.Unlock()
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

func (s *queueSink) Changed(ctx context.Context, ent, id string, values map[string]any) {
	if q, ok := db.CommitQueueFromContext(ctx); ok {
		q.Add(func() { s.recordingSink.Changed(ctx, ent, id, values) })
	} else {
		s.recordingSink.Changed(ctx, ent, id, values)
	}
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

func TestNestedWriteDoesNotBorrowPreImage(t *testing.T) {
	ch, sink, _ := laneCardsHandler(t)
	ctx := ctxWithUser("alice")
	a := mustVal(ch.CreateOne(ctx, map[string]any{"lane": "x"}))(t)
	sink.last(t)
	ch.stageChange(WithAuditPreImage(ctx, map[string]any{"id": fmt.Sprint(a["id"]), "lane": "outer"}), "entity.updated", map[string]any{"id": "other", "lane": "y"})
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
			_ = p.Grant("granted", access.Permission(perm))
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
