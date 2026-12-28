package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// --- Shared read-hook & write-hook fixtures ---

type (
	M      = map[string]any
	maskFn = func(context.Context, any) any
)

func errOnly[T any](_ T, err error) error        { return err }
func eq[T comparable](t testing.TB, got, want T) { t.Helper(); mustEq(t, "value", got, want) }
func wantHas(t testing.TB, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		wantContains(t, s, sub)
	}
}
func wantLacks(t testing.TB, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		wantNotContains(t, s, sub)
	}
}
func regHook(ht hook.HookType, fn hook.HookFunc) *hook.HookRegistry {
	reg := hook.NewHookRegistry()
	reg.RegisterHook(ht, fn)
	return reg
}
func errHook(ht hook.HookType, msg string) *hook.HookRegistry {
	return regHook(ht, func(context.Context, any) error { return errors.New(msg) })
}
func onlyChild(target string, reg *hook.HookRegistry) func(string) *hook.HookRegistry {
	return func(name string) *hook.HookRegistry {
		if name == target {
			return reg
		}
		return nil
	}
}
func queryStr(t *testing.T, db *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	mustNoErr(t, db.QueryRow(q, args...).Scan(&s))
	return s
}
func snakeHandler(ent *entity.Entity, db *sql.DB) *CrudHandler {
	ent.SetDB(db)
	return NewCrudHandler(ent, db).WithJSONCase(CaseSnake)
}

func pubEnt(name string, fields []schema.Field, mods ...func(*entity.EntityConfig)) *entity.Entity {
	cfg := entity.EntityConfig{Name: name, Table: name, Fields: fields, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false)
	for _, m := range mods {
		m(&cfg)
	}
	return entity.Define(name, cfg)
}

func setupHookableHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, owner TEXT NOT NULL, body TEXT)`)
	ch := snakeHandler(entity.Define("notes", entity.EntityConfig{Fields: []schema.Field{strField("owner", true), strField("body")}}.WithTimestamps(false)), db)
	ch.Hooks = hook.NewHookRegistry()
	return ch, db
}

func crudReadHooksCtx() context.Context { return WithReadHooks(withTestUserCtx("u1")) }

func scopeToOpen(ch *CrudHandler) {
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, d any) error {
		d.(*hook.ListPayload).AddWhere("status = $1", "open")
		return nil
	})
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, d any) error { d.(*hook.GetPayload).AddWhere("status = $1", "open"); return nil })
}

func rhEntity(t *testing.T, name string, rels ...entity.Relation) *entity.Entity {
	t.Helper()
	return entity.Define(name, entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("card_number")}, Relations: rels})
}
func rhHandler(t *testing.T, parent *entity.Entity, childName string, reg *hook.HookRegistry) *CrudHandler {
	t.Helper()
	return &CrudHandler{Entity: parent, PrimaryKey: []string{"id"}, ChildHooks: onlyChild(childName, reg)}
}
func rhNode(target *entity.Entity, rel entity.Relation) *IncludeNode {
	return &IncludeNode{Name: rel.Name, Relation: rel, Target: target}
}

func maskedRowHandler(t *testing.T, chain hook.HookType) *CrudHandler {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE masked (id TEXT PRIMARY KEY, secret TEXT)`, `INSERT INTO masked (id, secret) VALUES ('1', 'stored-secret')`)
	ch := NewCrudHandler(entity.Define("masked", entity.EntityConfig{Fields: []schema.Field{strField("secret")}}.WithTimestamps(false)), db).WithJSONCase(CaseSnake)
	ch.Hooks = regHook(chain, func(_ context.Context, data any) error {
		switch p := data.(type) {
		case *hook.ListPayload:
			for _, row := range p.Results {
				row["secret"] = "***"
			}
		case *hook.GetPayload:
			p.Result["secret"] = "***"
		}
		return nil
	})
	return ch
}

func hookScopedNotes(t *testing.T, scope hook.HookFunc) *CrudHandler {
	t.Helper()
	_, notes := projectNotes(t, nil)
	notes.Hooks = regHook(hook.BeforeGet, scope)
	return notes
}

func serveWrite(t *testing.T, h http.HandlerFunc, method, target, body string, path map[string]string) (int, string) {
	t.Helper()
	rec := doHTTP(t, h, method, target, body, withHeader("Content-Type", "application/json"), func(r *http.Request) {
		for k, v := range path {
			r.SetPathValue(k, v)
		}
	})
	return rec.Code, rec.Body.String()
}
func doJSON(t *testing.T, h http.HandlerFunc, method, target, body string) (int, string) {
	t.Helper()
	return serveWrite(t, h, method, target, body, nil)
}

// --- Section 1: Before-hook scope ordering & untouchable IDs ---

type hookCalls struct {
	mu  sync.Mutex
	ids []string
}

func (c *hookCalls) add(s string) { c.mu.Lock(); c.ids = append(c.ids, s); c.mu.Unlock() }
func (c *hookCalls) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.ids
	c.ids = nil
	return out
}

func beforeOrderWorld(t *testing.T, db *sql.DB) (*CrudHandler, *hookCalls) {
	t.Helper()
	mustExec(t, db, `CREATE TABLE bnotes (id TEXT PRIMARY KEY, user_id TEXT, tenant_id TEXT, title TEXT, deleted_at TIMESTAMP)`)
	ent := entity.Define("bnotes", entity.EntityConfig{
		Table: "bnotes", Fields: []schema.Field{strField("user_id"), strField("tenant_id"), strField("title")},
		Scope: &entity.ScopeConfig{OwnerField: "user_id", MultiTenant: true, SoftDelete: true},
	}.WithTimestamps(false))
	ch, calls := snakeHandler(ent, db), &hookCalls{}
	ch.Hooks = regHook(hook.BeforeUpdate, func(context.Context, any) error { calls.add("update"); return nil })
	ch.Hooks.RegisterHook(hook.BeforeDelete, func(_ context.Context, d any) error { calls.add("delete:" + d.(string)); return nil })
	pgSeed(t, db, "bnotes", []M{
		{"id": "n-a", "user_id": "alice", "tenant_id": "t1", "title": "A"},
		{"id": "n-b", "user_id": "bob", "tenant_id": "t1", "title": "B"},
		{"id": "n-t", "user_id": "alice", "tenant_id": "t2", "title": "T"},
	})
	mustExec(t, db, `INSERT INTO bnotes (id, user_id, tenant_id, title, deleted_at) VALUES ('n-x', 'alice', 't1', 'X', CURRENT_TIMESTAMP)`)
	return ch, calls
}

func checkUntouchableID(t *testing.T, ch *CrudHandler, calls *hookCalls, ctx context.Context, id string) {
	t.Helper()
	wantErrIs(t, errOnly(ch.UpdateOne(ctx, id, M{"title": "hijack"})), errNotFound)
	wantErrIs(t, ch.DeleteOne(ctx, id), errNotFound)
	mustErr(t, errOnly(ch.BatchUpdateMany(ctx, []string{id}, []M{{"title": "hijack"}})))
	mustErr(t, errOnly(ch.BatchDeleteMany(ctx, []string{id})))
	setCtx := withCtx(func(context.Context) context.Context { return ctx })
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/bnotes/"+id, `{"title":"hijack"}`, withPathID(id), setCtx), http.StatusNotFound)
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/bnotes/"+id, nil, withPathID(id), setCtx), http.StatusNotFound)
	eq(t, len(calls.take()), 0)
}

func TestBeforeWriteHooksSkipUntouchableIDs(t *testing.T) {
	installOwnerExtractor(t)
	eachDialect(t, func(t *testing.T, db *sql.DB) {
		ch, calls := beforeOrderWorld(t, db)
		alice := tenant.SetTenantID(signedIn("alice"), "t1")
		for _, id := range []string{"n-b", "n-t", "n-x", "n-missing"} {
			checkUntouchableID(t, ch, calls, alice, id)
		}
		mustNoErr(t, errOnly(ch.UpdateOne(alice, "n-a", M{"title": "mine"})))
		mustNoErr(t, ch.DeleteOne(alice, "n-a"))
		eq(t, strings.Join(calls.take(), ","), "update,delete:n-a")
	})
}

// --- Section 2: Event stream hook scope ---

func editorScopeHooks() *hook.HookRegistry {
	add := func(r *http.Request, w func(string, ...any)) {
		u, _ := handler.GetUser(r.Context())
		if tu, _ := u.(*testUser); tu == nil || tu.id != "editor" {
			w("status = $1", "published")
		}
	}
	reg := regHook(hook.BeforeList, func(_ context.Context, d any) error {
		p := d.(*hook.ListPayload)
		add(p.Request, p.AddWhere)
		return nil
	})
	reg.RegisterHook(hook.BeforeGet, func(_ context.Context, d any) error {
		p := d.(*hook.GetPayload)
		add(p.Request, p.AddWhere)
		return nil
	})
	return reg
}

func subscribeEventsAt(t *testing.T, ch *CrudHandler, path, user string) func() string {
	t.Helper()
	req := makeRequest(t, RequestOpts{Method: http.MethodGet, Path: path, UserID: user})
	sctx, cancel := context.WithCancel(req.Context())
	rec, done := httptest.NewRecorder(), make(chan struct{})
	go func() { ch.EventStream()(rec, req.WithContext(sctx)); close(done) }()
	time.Sleep(50 * time.Millisecond)
	return func() string {
		cancel()
		waitChan(t, done, 2*time.Second, "event stream stop")
		return rec.Body.String()
	}
}

func postsStreamHandler(t *testing.T, ddl string, mod func(*entity.EntityConfig)) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := makeEntityConfig("posts", "posts", "", []schema.Field{strField("status"), strField("body")})
	cfg.Exposure = &entity.ExposureConfig{Public: true}
	if mod != nil {
		mod(&cfg)
	}
	ch, db := setupSecurityTestHandler(t, cfg, ddl)
	ch.Events, ch.Hooks = event.NewEventBus(), editorScopeHooks()
	return ch, db
}

func TestEventHookScopeFailsClosed(t *testing.T) {
	ch, db := postsStreamHandler(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, status TEXT, body TEXT);`, nil)
	seedRows(t, db, "posts", []M{{"id": "p1", "status": "published", "body": ""}})
	req := makeRequest(t, RequestOpts{Method: http.MethodGet, Path: "/posts/_events", UserID: "reader"})
	ev := func(rec M) event.Event {
		return event.Event{Type: event.EntityUpdated, Data: M{eventKeyEntity: "posts", eventKeyRecord: rec}}
	}
	ch.Hooks = errHook(hook.BeforeList, "scope store down")
	eq(t, ch.eventHookScopeHides(req, ev(M{"id": "p1", "status": "published"})), true)
	ch.Hooks = editorScopeHooks()
	eq(t, ch.eventHookScopeHides(req, ev(M{"status": "published"})), true)
	eq(t, ch.eventHookScopeHides(req, ev(M{"id": "p1", "status": "published"})), false)
}

func TestEventStreamReauthFloorOnField(t *testing.T) {
	eq(t, (&CrudHandler{EventStreamReauth: 500 * time.Millisecond}).eventStreamReauthInterval(), 30*time.Second)
}

func TestEventStreamRequiresTenant(t *testing.T) {
	ch, _ := setupSecurityTestHandler(t, tenantItemsConfig(), tenantItemsDDL)
	ch.Events = event.NewEventBus()
	req := makeRequest(t, RequestOpts{Method: http.MethodGet, Path: "/items/_events", UserID: "u1"})
	ctx, cancel := context.WithTimeout(req.Context(), 300*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	ch.EventStream()(rec, req.WithContext(ctx))
	wantStatus(t, rec, http.StatusUnauthorized)
}

func TestEventStreamHonoursBeforeHookScope(t *testing.T) {
	ch, db := postsStreamHandler(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, status TEXT, body TEXT);`, nil)
	seedRows(t, db, "posts", []M{{"id": "draft-1", "status": "draft", "body": "secret draft"}, {"id": "pub-1", "status": "published", "body": "visible post"}})
	lr := doHTTP(t, ch.List(), http.MethodGet, "/posts", nil, asUser("reader")).Body.String()
	wantLacks(t, lr, "secret draft")
	wantHas(t, lr, "visible post")
	reader, editor := subscribeEventsAt(t, ch, "/posts/_events", "reader"), subscribeEventsAt(t, ch, "/posts/_events", "editor")
	ch.EmitEvent(context.Background(), event.EntityUpdated, M{"id": "draft-1", "status": "draft", "body": "secret draft"})
	ch.EmitEvent(context.Background(), event.EntityUpdated, M{"id": "pub-1", "status": "published", "body": "visible post"})
	ch.EmitEvent(context.Background(), event.EntityDeleted, M{"id": "gone-hidden"})
	time.Sleep(200 * time.Millisecond)
	rb, eb := reader(), editor()
	wantLacks(t, rb, "secret draft", "gone-hidden")
	wantHas(t, rb, "visible post")
	wantHas(t, eb, "secret draft", "visible post", "gone-hidden")
}

func TestEventStreamSoftDeleteHonoursBeforeHookScope(t *testing.T) {
	ch, db := postsStreamHandler(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, status TEXT, body TEXT, deleted_at TIMESTAMP);`, func(c *entity.EntityConfig) { c.Scope.SoftDelete = true })
	seedRows(t, db, "posts", []M{{"id": "draft-1", "status": "draft", "body": "d", "deleted_at": "2026-11-01 00:00:00"}, {"id": "pub-1", "status": "published", "body": "p", "deleted_at": "2026-11-01 00:00:00"}})
	reader := subscribeEventsAt(t, ch, "/posts/_events", "reader")
	ch.EmitEvent(context.Background(), event.EntityDeleted, M{"id": "draft-1"})
	ch.EmitEvent(context.Background(), event.EntityDeleted, M{"id": "pub-1"})
	time.Sleep(200 * time.Millisecond)
	body := reader()
	wantLacks(t, body, "draft-1")
	wantHas(t, body, "pub-1")
}

// --- Section 3: Hook panic & status handling ---

const hookPanicSecret = "postgres://admin:hunter2@10.0.0.7/app"

func panicTestHandler(t *testing.T, table string, hooks ...hook.HookType) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := makeEntityConfig(table, table, "user_id", []schema.Field{strField("user_id", true), strField("name", true)})
	ch, db := newTestHandler(t, cfg, `CREATE TABLE `+table+` (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT)`, `INSERT INTO `+table+` (id, user_id, name) VALUES ('r1', 'alice', 'x')`)
	ch.Hooks = hook.NewHookRegistry()
	for _, ht := range hooks {
		ch.Hooks.RegisterHook(ht, func(context.Context, any) error { panic(hookPanicSecret) })
	}
	return ch, db
}

func wantNoPanicLeak(t *testing.T, code int, body string, wantCode int) {
	t.Helper()
	eq(t, code, wantCode)
	wantLacks(t, body, "hunter2", "hook panic")
}

func serveHookStatus(t *testing.T, method, path, body, id string, h http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	opts := []reqOpt{asUser("alice")}
	if id != "" {
		opts = append(opts, withPathID(id))
	}
	return doHTTP(t, h, method, path, body, opts...)
}

func TestBeforeHookPanicIsAServerError(t *testing.T) {
	ch, db := panicTestHandler(t, "hkpanic", hook.BeforeCreate, hook.BeforeUpdate, hook.BeforeDelete)
	cases := []struct {
		name, method, path, body, id string
		h                            http.HandlerFunc
		want                         int
	}{
		{"create", http.MethodPost, "/hkpanic", `{"name":"n"}`, "", ch.Create(), http.StatusInternalServerError},
		{"update", http.MethodPatch, "/hkpanic/r1", `{"name":"n"}`, "r1", ch.Update(), http.StatusInternalServerError},
		{"delete", http.MethodDelete, "/hkpanic/r1", "", "r1", ch.Delete(), http.StatusInternalServerError},
		{"batch-create", http.MethodPost, "/hkpanic/_batch", `{"items":[{"name":"n"}]}`, "", ch.BatchCreate(), http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rr := serveHookStatus(t, c.method, c.path, c.body, c.id, c.h)
			wantNoPanicLeak(t, rr.Code, rr.Body.String(), c.want)
		})
	}
	eq(t, rowCount(t, db, "hkpanic"), 1)
}

func TestHookPanicIsNotARefusal(t *testing.T) {
	eq(t, IsHookRefusal(&beforeHookError{err: &hook.PanicError{Value: "boom"}}), false)
	eq(t, IsHookRefusal(&beforeHookError{err: context.Canceled}), true)
}

func TestReadHookPanicIsAServerError(t *testing.T) {
	ch, _ := panicTestHandler(t, "hkrpanic", hook.BeforeList, hook.BeforeGet)
	rr := serveHookStatus(t, http.MethodGet, "/hkrpanic", "", "", ch.List())
	wantNoPanicLeak(t, rr.Code, rr.Body.String(), http.StatusInternalServerError)
	rr = serveHookStatus(t, http.MethodGet, "/hkrpanic/r1", "", "r1", ch.Get())
	wantNoPanicLeak(t, rr.Code, rr.Body.String(), http.StatusInternalServerError)
	projects, _ := projectNotes(t, map[string]*hook.HookRegistry{"notes": regHook(hook.BeforeList, func(context.Context, any) error { panic(hookPanicSecret) })})
	for _, target := range []string{"/projects?include=notes", "/projects?notes.body=x"} {
		code, body := listBody(t, projects, target)
		wantNoPanicLeak(t, code, body, http.StatusInternalServerError)
	}
}

func hookStatusHandler(t *testing.T, refuse error) *CrudHandler {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE hkstatus (id TEXT PRIMARY KEY, name TEXT)`, `INSERT INTO hkstatus (id, name) VALUES ('r1', 'x')`)
	ent := entity.Define("hkstatus", entity.EntityConfig{Name: "hkstatus", Table: "hkstatus", Fields: []schema.Field{strField("name", true)}})
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db)
	ch.Hooks = hook.NewHookRegistry()
	for _, ht := range []hook.HookType{hook.BeforeCreate, hook.BeforeUpdate, hook.BeforeDelete} {
		ch.Hooks.RegisterHook(ht, func(context.Context, any) error { return refuse })
	}
	return ch
}

func TestBeforeHookChoosesItsStatus(t *testing.T) {
	cases := []struct {
		name, text string
		err        error
		want       int
	}{
		{"plain error", "no thanks", errors.New("no thanks"), http.StatusBadRequest},
		{"handler 403", "technicians may not reassign", handler.Errorf(http.StatusForbidden, "technicians may not reassign"), http.StatusForbidden},
		{"handler 409 under a wrap", "already billed", fmt.Errorf("job: %w", handler.Errorf(http.StatusConflict, "already billed")), http.StatusConflict},
		{"handler 409 over a validation error", "could not add the invoice", &handler.Error{Code: http.StatusConflict, Message: "could not add the invoice", Err: NewValidationError(map[string][]schema.Violation{"internal_col": {{Reason: schema.ReasonRequired}}})}, http.StatusConflict},
		{"moved its own record", "onflict", fmt.Errorf("move: %w", ErrReentrantMove), http.StatusConflict},
		{"nil validation error", "validation failed", (*ValidationError)(nil), http.StatusBadRequest},
		{"wraps ErrForbidden", "not your crew", fmt.Errorf("not your crew: %w", ErrForbidden), http.StatusForbidden},
		{"handler 500 is still a refusal", "odd", handler.Errorf(http.StatusInternalServerError, "odd"), http.StatusBadRequest},
		{"handler 200 is still a refusal", "odd", handler.Errorf(http.StatusOK, "odd"), http.StatusBadRequest},
	}
	for _, r := range cases {
		ch := hookStatusHandler(t, r.err)
		t.Run(r.name, func(t *testing.T) {
			rr := serveHookStatus(t, http.MethodPost, "/hkstatus", `{"name":"n"}`, "", ch.Create())
			wantStatus(t, rr, r.want)
			wantHas(t, rr.Body.String(), r.text)
			wantLacks(t, rr.Body.String(), "nternal")
			eq(t, HookRefusalStatus(&beforeHookError{err: r.err}), r.want)
		})
	}
}

func TestBeforeUpdateAndDeleteHooksChooseTheirStatus(t *testing.T) {
	ch := hookStatusHandler(t, handler.Errorf(http.StatusForbidden, "dispatchers only"))
	wantStatus(t, serveHookStatus(t, http.MethodPatch, "/hkstatus/r1", `{"name":"n"}`, "r1", ch.Update()), http.StatusForbidden)
	wantStatus(t, serveHookStatus(t, http.MethodDelete, "/hkstatus/r1", "", "r1", ch.Delete()), http.StatusForbidden)
	eq(t, rowCount(t, ch.DB.(*sql.DB), "hkstatus"), 1)
}

func TestHookRefusalStatus(t *testing.T) {
	eq(t, HookRefusalStatus(&beforeHookError{err: handler.Errorf(http.StatusForbidden, "no")}), http.StatusForbidden)
	for _, err := range []error{nil, handler.Errorf(http.StatusForbidden, "no"), &beforeHookError{err: &hook.PanicError{Value: "boom"}}} {
		eq(t, HookRefusalStatus(err), 0)
	}
}

func TestHookFieldErrorsReachTheClient(t *testing.T) {
	v := map[string][]schema.Violation{"customer_id": {{Reason: schema.ReasonRequired}}}
	for _, refuse := range []error{NewValidationError(v), handler.ValidationError(v)} {
		rr := serveHookStatus(t, http.MethodPost, "/hkstatus", `{"name":"n"}`, "", hookStatusHandler(t, refuse).WithJSONCase(CaseCamel).Create())
		eq(t, rr.Code/100, 4)
		wantHas(t, rr.Body.String(), `"fields":{"customerId":["is required"]}`)
	}
}

func TestHookReasonReachesTheClient(t *testing.T) {
	rr := serveHookStatus(t, http.MethodPost, "/hkstatus", `{"name":"n"}`, "", hookStatusHandler(t, handler.Fail(http.StatusForbidden, schema.ReasonRequired, nil)).Create())
	wantStatus(t, rr, http.StatusForbidden)
	wantHas(t, rr.Body.String(), `"reason":"`+schema.ReasonRequired.Code()+`"`)
	wantLacks(t, rr.Body.String(), `"fields"`)
}

func TestHookErrorCauseStaysOutOfTheBody(t *testing.T) {
	rr := serveHookStatus(t, http.MethodPost, "/hkstatus", `{"name":"n"}`, "", hookStatusHandler(t, &handler.Error{Code: http.StatusForbidden, Message: "not allowed", Err: errors.New("pq: secret_table missing")}).Create())
	wantStatus(t, rr, http.StatusForbidden)
	wantLacks(t, rr.Body.String(), "secret_table")
	wantHas(t, rr.Body.String(), "not allowed")
}

func TestHooksNeverSeeTheFormToken(t *testing.T) {
	mp := "--b\r\nContent-Disposition: form-data; name=\"_csrf\"\r\n\r\ntok\r\n--b\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\nn\r\n--b\r\nContent-Disposition: form-data; name=\"nope\"\r\n\r\nx\r\n--b--\r\n"
	for _, tc := range []struct{ name, ct, body string }{{"json", "application/json", `{"_csrf":"tok","name":"n","nope":"x"}`}, {"multipart", "multipart/form-data; boundary=b", mp}} {
		ch := hookStatusHandler(t, nil)
		var seen []string
		ch.Hooks.RegisterHook(hook.BeforeUpdate, func(_ context.Context, d any) error { seen = slices.Sorted(maps.Keys(d.(M))); return nil })
		doHTTP(t, ch.Update(), http.MethodPatch, "/hkstatus/r1", tc.body, asUser("alice"), withPathID("r1"), withHeader("Content-Type", tc.ct))
		eq(t, slices.Contains(seen, "name") && !slices.Contains(seen, "_csrf") && slices.Contains(seen, "nope"), true)
	}
}

func TestAFieldNamedLikeTheFormTokenIsKept(t *testing.T) {
	ch := NewCrudHandler(entity.Define("hktoken", entity.EntityConfig{Name: "hktoken", Table: "hktoken", Fields: []schema.Field{{Name: "form_token", WireName: "_csrf", Type: schema.String}}}), nil)
	for _, req := range []*http.Request{
		makeRequest(t, RequestOpts{Method: http.MethodPost, Path: "/hktoken", Body: `{"_csrf":"mine"}`, UserID: "alice"}),
		buildMultipartReq(t, http.MethodPost, "/hktoken", [][2]string{{"_csrf", "mine"}}, nil),
	} {
		body, _, err := ch.readRequestBody(req)
		mustNoErr(t, err)
		eq(t, body["form_token"], any("mine"))
	}
}

func TestNestedHookRefusalNamesItsChild(t *testing.T) {
	v := map[string][]schema.Violation{"display_name": {{Reason: schema.ReasonRequired}}}
	cases := []struct {
		name, text string
		refuse     error
		want       int
	}{
		{"crud fields", `"fields":{"guests.0.display":["is required"]}`, NewValidationError(v), http.StatusBadRequest},
		{"handler fields", `"fields":{"guests.0.display":["is required"]}`, handler.ValidationError(v), http.StatusBadRequest},
		{"own status", `"not your guest"`, &handler.Error{Code: http.StatusForbidden, Message: "not your guest", Err: NewValidationError(v)}, http.StatusForbidden},
		{"plain error", "guests.0: no thanks", errors.New("no thanks"), http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, display_name TEXT)`, `CREATE TABLE guests (id TEXT PRIMARY KEY, post_id TEXT, display_name TEXT)`)
			guests := cascadeEntity("guests", []schema.Field{strField("post_id"), {Name: "display_name", WireName: "display", Type: schema.String}})
			posts := cascadeEntity("posts", []schema.Field{strField("display_name")}, entity.HasMany("guests", "guests", "post_id").WithCascadeWrite(true))
			ch := cascadeHandler(db, CaseSnake, posts, guests)
			child := regHook(hook.BeforeCreate, func(context.Context, any) error { return tc.refuse })
			ch.Hooks, ch.ChildHooks = hook.NewHookRegistry(), func(string) *hook.HookRegistry { return child }
			rr := serveHookStatus(t, http.MethodPost, "/posts", `{"guests":[{"display":"g"}]}`, "", ch.Create())
			wantStatus(t, rr, tc.want)
			wantHas(t, rr.Body.String(), tc.text)
		})
	}
}

// --- Section 4: List/Get hooks & partial update ---

func TestBeforeListHookCanFilter(t *testing.T) {
	ch, db := setupHookableHandler(t)
	mustExec(t, db, `INSERT INTO notes (id, owner, body) VALUES ('n1','alice','a-one'),('n2','bob','b-one'),('n3','alice','a-two')`)
	fired := false
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, d any) error {
		fired = true
		d.(*hook.ListPayload).AddWhere("owner = $1", "alice")
		return nil
	})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/notes", nil, asUser("u1"))
	eq(t, fired, true)
	wantStatus(t, rec, http.StatusOK)
	eq(t, decodeJSON[ListResponse](t, rec).Total, 2)
}

func TestBeforeGetHookCanFilter(t *testing.T) {
	ch, db := setupHookableHandler(t)
	mustExec(t, db, `INSERT INTO notes (id, owner, body) VALUES ('n1','alice','secret'),('n2','bob','other')`)
	fired := false
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, d any) error {
		fired = true
		p := d.(*hook.GetPayload)
		eq(t, p.ID, "n1")
		p.AddWhere("owner = $1", "bob")
		return nil
	})
	rec := doHTTP(t, ch.Get(), http.MethodGet, "/notes/n1", nil, asUser("u1"), withPathID("n1"))
	eq(t, fired, true)
	wantStatus(t, rec, http.StatusNotFound)
}

func TestUpdate_RejectsPresentEmptyRequired(t *testing.T) {
	ch, db := setupHookableHandler(t)
	mustExec(t, db, `INSERT INTO notes (id, owner, body) VALUES ('n1', 'alice', 'original')`)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/notes/n1", `{"owner":""}`, asUser("u1"), withPathID("n1")), http.StatusBadRequest)
	eq(t, queryStr(t, db, `SELECT owner FROM notes WHERE id = ?`, "n1"), "alice")
}

func TestUpdate_AbsentFieldNoOp(t *testing.T) {
	ch, db := setupHookableHandler(t)
	mustExec(t, db, `INSERT INTO notes (id, owner, body) VALUES ('n1', 'alice', 'original')`)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/notes/n1", `{"body":"updated"}`, asUser("u1"), withPathID("n1")), http.StatusOK)
	eq(t, queryStr(t, db, `SELECT body FROM notes WHERE id = ?`, "n1"), "updated")
	eq(t, queryStr(t, db, `SELECT owner FROM notes WHERE id = ?`, "n1"), "alice")
}

func TestAfterListHookCanMutateResults(t *testing.T) {
	ch, db := setupHookableHandler(t)
	mustExec(t, db, `INSERT INTO notes (id, owner, body) VALUES ('n1','alice','sensitive')`)
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, d any) error {
		for _, r := range d.(*hook.ListPayload).Results {
			r["body"] = "REDACTED"
		}
		return nil
	})
	resp := decodeJSON[ListResponse](t, doHTTP(t, ch.List(), http.MethodGet, "/notes", nil, asUser("u1")))
	eq(t, len(resp.Data), 1)
	eq(t, resp.Data[0]["body"], any("REDACTED"))
}

func TestHookedEmptyListIsArrayNotNull(t *testing.T) {
	ch, _ := setupHookableHandler(t)
	ch.Hooks.RegisterHook(hook.AfterList, func(context.Context, any) error { return nil })
	rec := doHTTP(t, ch.List(), http.MethodGet, "/notes", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	wantHas(t, rec.Body.String(), `"data":[]`)
}

// --- Section 5: Field Mask round-trip & security ---

const storedPAN, maskedPAN = "4111111111111111", "****1111"

func maskLastFour(_ context.Context, v any) any {
	s, _ := v.(string)
	return "****" + s[max(len(s)-4, 0):]
}

type maskedCards struct {
	t              *testing.T
	db             *sql.DB
	cards, wallets *CrudHandler
	router         *router.Router
	mcp            *mcp.Server
}

func newMaskedCards(t *testing.T, jsonCase JSONCase, pan schema.Field) maskedCards {
	t.Helper()
	panDDL := "pan TEXT"
	if pan.Required {
		panDDL += " NOT NULL"
	}
	pan.Name, pan.Type, pan.Mask = "pan", schema.String, maskLastFour
	hs, _, db := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "cards", Table: "cards", Fields: []schema.Field{strField("id"), strField("wallet_id"), strField("label"), pan}}.WithTimestamps(false),
		entity.EntityConfig{Name: "wallets", Table: "wallets", Fields: []schema.Field{strField("name")}, Relations: []entity.Relation{entity.HasMany("cards", "cards", "wallet_id").WithCascadeWrite(true)}}.WithTimestamps(false),
	}, `CREATE TABLE wallets (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE cards (id TEXT PRIMARY KEY, wallet_id TEXT, label TEXT, `+panDDL+`)`, `INSERT INTO wallets (id, name) VALUES ('w1', 'w')`)
	m := maskedCards{t: t, db: db, router: router.New(), mcp: mcp.NewServer(), cards: hs["cards"].WithJSONCase(jsonCase), wallets: hs["wallets"].WithJSONCase(jsonCase)}
	RegisterCrudRoutes(m.router, m.cards, "/cards")
	mustNoErr(t, RegisterEntityMCPTools(m.mcp, m.cards, m.router))
	m.seed(t, storedPAN)
	return m
}

func (m maskedCards) seed(t *testing.T, pan any) {
	t.Helper()
	mustExec(t, m.db, `DELETE FROM cards`)
	mustExec(t, m.db, `INSERT INTO cards (id, wallet_id, label, pan) VALUES ('c1', 'w1', 'old', ?)`, pan)
}

func (m maskedCards) wantStored(t *testing.T, wantLabel, wantPAN string) {
	t.Helper()
	var label string
	var pan sql.NullString
	mustNoErr(t, m.db.QueryRow(`SELECT label, pan FROM cards WHERE id = 'c1'`).Scan(&label, &pan))
	eq(t, pan.Valid, true)
	eq(t, pan.String, wantPAN)
	eq(t, label, wantLabel)
}

func (m maskedCards) serve(method, path string, body any) *httptest.ResponseRecorder {
	return doRouter(m.t, m.router, method, path, body, asUser("u1"))
}

func runMaskedWriteSite(m maskedCards, site, l, p string) error {
	ctx, ok := ctxWithUser("u1"), func(rec *httptest.ResponseRecorder) error {
		if rec.Code != http.StatusOK {
			return errors.New(rec.Body.String())
		}
		return nil
	}
	switch site {
	case "REST PATCH":
		return ok(m.serve(http.MethodPatch, "/cards/c1", M{"label": l, "pan": p}))
	case "REST PUT":
		return ok(m.serve(http.MethodPut, "/cards/c1", M{"label": l, "pan": p}))
	case "_batch update":
		return ok(m.serve(http.MethodPatch, "/cards/_batch", M{"items": []M{{"id": "c1", "label": l, "pan": p}}}))
	case "MCP update tool":
		return errOnly(m.mcp.CallTool(ctx, "cards_update", M{"id": "c1", "label": l, "pan": p}))
	case "UpdateOne":
		return errOnly(m.cards.UpdateOne(ctx, "c1", M{"label": l, "pan": p}))
	case "BatchUpdateMany":
		return errOnly(m.cards.BatchUpdateMany(ctx, []string{"c1"}, []M{{"label": l, "pan": p}}))
	case "UpsertOne conflict arm":
		return errOnly(m.cards.UpsertOne(ctx, M{"id": "c1", "wallet_id": "w1", "label": l, "pan": p}))
	case "cascade child update":
		return errOnly(m.wallets.UpdateOne(ctx, "w1", M{"cards": []any{M{"id": "c1", "label": l, "pan": p}}}))
	}
	panic("unknown site: " + site)
}

func forEachMaskedWrite(t *testing.T, panField schema.Field, sent, wantPAN string) {
	t.Helper()
	for _, site := range []string{"REST PATCH", "REST PUT", "_batch update", "MCP update tool", "UpdateOne", "BatchUpdateMany", "UpsertOne conflict arm", "cascade child update"} {
		t.Run(site, func(t *testing.T) {
			m := newMaskedCards(t, CaseSnake, panField)
			mustNoErr(t, runMaskedWriteSite(m, site, "new", sent))
			m.wantStored(t, "new", wantPAN)
		})
	}
}

func TestMaskedValueRoundTripKeepsStoredValue(t *testing.T) {
	forEachMaskedWrite(t, schema.Field{}, maskedPAN, storedPAN)
}
func TestMaskedFieldTakesANewValue(t *testing.T) {
	forEachMaskedWrite(t, schema.Field{}, "4222222222222222", "4222222222222222")
}
func TestMaskedRequiredFieldEchoIsAccepted(t *testing.T) {
	forEachMaskedWrite(t, schema.Field{Required: true, Pattern: `^[0-9]{16}$`}, maskedPAN, storedPAN)
}

func TestMaskedRoundTripOfAReadRecord(t *testing.T) {
	m := newMaskedCards(t, CaseCamel, schema.Field{})
	row := decodeSingleResponse(t, m.serve(http.MethodGet, "/cards/c1", nil).Body.Bytes())
	eq(t, row["pan"], any(maskedPAN))
	row["label"] = "new"
	delete(row, "id")
	wantStatus(t, m.serve(http.MethodPut, "/cards/c1", row), http.StatusOK)
	m.wantStored(t, "new", storedPAN)
}

func TestMaskedEchoAloneWritesNothing(t *testing.T) {
	m := newMaskedCards(t, CaseSnake, schema.Field{})
	wantStatus(t, m.serve(http.MethodPatch, "/cards/c1", M{"pan": maskedPAN}), http.StatusBadRequest)
	m.wantStored(t, "old", storedPAN)
}

func TestMaskedEchoAloneUpsertAnswersTheRow(t *testing.T) {
	m := newMaskedCards(t, CaseSnake, schema.Field{Required: true})
	eq(t, mustVal(m.cards.UpsertOne(ctxWithUser("u1"), M{"id": "c1", "pan": maskedPAN}))(t)["label"], any("old"))
	m.wantStored(t, "old", storedPAN)
}

func TestMaskedStoredNullIsNeverAnEcho(t *testing.T) {
	m := newMaskedCards(t, CaseSnake, schema.Field{})
	m.seed(t, nil)
	wantStatus(t, m.serve(http.MethodPatch, "/cards/c1", M{"pan": "****"}), http.StatusOK)
	m.wantStored(t, "old", "****")
}

func TestMaskedStoredEmptyEchoIsDropped(t *testing.T) {
	m := newMaskedCards(t, CaseSnake, schema.Field{})
	m.seed(t, "")
	wantStatus(t, m.serve(http.MethodPatch, "/cards/c1", M{"label": "new", "pan": "****"}), http.StatusOK)
	m.wantStored(t, "new", "")
}

func TestMaskedCreateStoresWhatItIsSent(t *testing.T) {
	m := newMaskedCards(t, CaseSnake, schema.Field{})
	wantStatus(t, m.serve(http.MethodPost, "/cards", M{"id": "c2", "label": "l", "pan": maskedPAN}), http.StatusCreated)
	eq(t, queryStr(t, m.db, `SELECT pan FROM cards WHERE id = 'c2'`), maskedPAN)
}

func TestMaskedEchoReadsUnderOwnerScope(t *testing.T) {
	installOwnerExtractor(t)
	cfg := makeEntityConfig("vault", "vault", "user_id", []schema.Field{strField("user_id"), {Name: "pan", Type: schema.String, Mask: maskLastFour}})
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE vault (id TEXT PRIMARY KEY, user_id TEXT, pan TEXT)`, `INSERT INTO vault (id, user_id, pan) VALUES ('v1', 'alice', '`+storedPAN+`')`)
	for user, want := range map[string]error{"alice": errNoFieldsToUpdate, "bob": errNotFound} {
		wantErrIs(t, errOnly(ch.UpdateOne(ctxWithUser(user), "v1", M{"pan": maskedPAN})), want)
	}
}

func TestSameWireValue(t *testing.T) {
	cases := []struct {
		masked, given any
		want          bool
	}{
		{"****1111", "****1111", true}, {[]byte("****1111"), "****1111", true}, {"****1111", "4111", false},
		{"0", json.Number("0"), false}, {0, json.Number("0"), true}, {0, float64(0), true}, {0, "0", true},
		{true, "true", true}, {nil, nil, true}, {nil, "null", false}, {M{"a": 1}, M{"a": json.Number("1")}, true},
	}
	for _, c := range cases {
		eq(t, sameWireValue(c.masked, c.given), c.want)
	}
}

func pgMaskedCards(t *testing.T, table string) (*CrudHandler, *sql.DB) {
	t.Helper()
	return pgCrudSetup(t, entity.EntityConfig{
		Name: table, Table: table, Fields: []schema.Field{strField("id"), strField("label"), {Name: "pan", Type: schema.String, Required: true, Mask: maskLastFour}},
	}.WithTimestamps(false), `CREATE TABLE `+table+` (id TEXT PRIMARY KEY, label TEXT, pan TEXT NOT NULL)`)
}

func TestPGMaskedRoundTripKeepsStoredValue(t *testing.T) {
	ch, db := pgMaskedCards(t, "mask_cards")
	pgSeed(t, db, "mask_cards", []M{{"id": "c1", "label": "old", "pan": storedPAN}})
	ctx := ctxWithUser("u1")
	mustNoErr(t, errOnly(ch.UpdateOne(ctx, "c1", M{"label": "patched", "pan": maskedPAN})))
	mustNoErr(t, errOnly(ch.UpsertOne(ctx, M{"id": "c1", "label": "upserted", "pan": maskedPAN})))
	eq(t, queryStr(t, db, `SELECT label FROM mask_cards WHERE id = 'c1'`), "upserted")
	eq(t, queryStr(t, db, `SELECT pan FROM mask_cards WHERE id = 'c1'`), storedPAN)
}

func runHookChangedKeyUpsert(t *testing.T, table string, open func(*testing.T) (*CrudHandler, *sql.DB)) {
	t.Helper()
	for _, c := range []struct{ name, seedLower, sent, want string }{
		{"new key has no row", "", maskedPAN, maskedPAN},
		{"new key holds another value", "5500000000002222", maskedPAN, maskedPAN},
		{"new key's own echo", "5500000000002222", "****2222", "5500000000002222"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ch, db := open(t)
			ch.Hooks = regHook(hook.BeforeCreate, func(_ context.Context, d any) error {
				b := d.(M)
				b["id"] = strings.ToLower(b["id"].(string))
				return nil
			})
			seed := []M{{"id": "ABC", "label": "upper", "pan": storedPAN}}
			if c.seedLower != "" {
				seed = append(seed, M{"id": "abc", "label": "lower", "pan": c.seedLower})
			}
			pgSeed(t, db, table, seed)
			mustNoErr(t, errOnly(ch.UpsertOne(ctxWithUser("u1"), M{"id": "ABC", "label": "new", "pan": c.sent})))
			eq(t, queryStr(t, db, `SELECT pan FROM `+table+` WHERE id = 'abc'`), c.want)
			eq(t, queryStr(t, db, `SELECT pan FROM `+table+` WHERE id = 'ABC'`), storedPAN)
		})
	}
}

func TestMaskedUpsertEchoFollowsAHookChangedKey(t *testing.T) {
	runHookChangedKeyUpsert(t, "cards", func(t *testing.T) (*CrudHandler, *sql.DB) {
		m := newMaskedCards(t, CaseSnake, schema.Field{Required: true})
		return m.cards, m.db
	})
}

func TestPGMaskedUpsertEchoFollowsAHookChangedKey(t *testing.T) {
	runHookChangedKeyUpsert(t, "mask_hook_cards", func(t *testing.T) (*CrudHandler, *sql.DB) { return pgMaskedCards(t, "mask_hook_cards") })
}

type maskFixture struct {
	ch *CrudHandler
	r  *router.Router
	db *sql.DB
}

func maskCrud(t *testing.T) *maskFixture {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE cards (id TEXT PRIMARY KEY, number TEXT, pin INTEGER)`)
	ent := pubEnt("cards", []schema.Field{
		strField("id"),
		{Name: "number", Type: schema.String, Mask: func(_ context.Context, v any) any {
			if v == nil {
				t.Error("Mask was handed a NULL")
			}
			return maskLastFour(context.Background(), v)
		}},
		{Name: "pin", Type: schema.Int, Mask: func(context.Context, any) any { return 0 }},
	})
	ch, r := snakeHandler(ent, db), router.New()
	RegisterCrudRoutes(r, ch, "/cards")
	seedRows(t, db, "cards", []M{{"id": "c1", "number": "4111222233334444", "pin": 1234}, {"id": "c2", "number": nil, "pin": nil}})
	return &maskFixture{ch: ch, r: r, db: db}
}

func (f *maskFixture) get(target string) (int, string) {
	rec := httptest.NewRecorder()
	f.r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec.Code, rec.Body.String()
}

func setFieldMask(t *testing.T, ch *CrudHandler, name string, mask maskFn) {
	t.Helper()
	for i := range ch.Entity.Config.Fields {
		if ch.Entity.Config.Fields[i].Name == name {
			ch.Entity.Config.Fields[i].Mask = mask
			ch.VisibleFields()
			return
		}
	}
	t.Fatalf("no field %q", name)
}

func TestMaskMarksFieldNoQuery(t *testing.T) {
	f := maskCrud(t)
	for _, fld := range f.ch.Entity.GetFields() {
		if fld.Mask != nil {
			eq(t, fld.NoQuery, true)
		}
	}
	for _, q := range []string{"?number=4111222233334444", "?number_like=4111", "?sort=number", "?pin_gt=1000"} {
		code, body := f.get("/cards" + q)
		eq(t, code, http.StatusBadRequest)
		wantLacks(t, body, "c1")
	}
}

func TestMaskKeepsStoredValue(t *testing.T) {
	f := maskCrud(t)
	_, body := f.get("/cards/c1")
	wantHas(t, body, `"number":"****4444"`, `"pin":0`)
	wantLacks(t, body, "4111")
	_, listBody := f.get("/cards")
	wantHas(t, listBody, `"number":null`)
	eq(t, queryStr(t, f.db, `SELECT number FROM cards WHERE id = 'c1'`), "4111222233334444")
	eq(t, mustVal(f.ch.GetOne(context.Background(), "c1", nil))(t)["number"], any("4111222233334444"))
	eq(t, mustVal(f.ch.GetOne(WithReadHooks(context.Background()), "c1", nil))(t)["number"], any("****4444"))
}

func TestMaskRunsBeforeAfterHooks(t *testing.T) {
	f := maskCrud(t)
	var seen any
	f.ch.Hooks = regHook(hook.AfterGet, func(_ context.Context, d any) error { seen = d.(*hook.GetPayload).Result["number"]; return nil })
	f.get("/cards/c1")
	eq(t, seen, any("****4444"))
}

func TestMaskRefusesAggregates(t *testing.T) {
	f, ctx := maskCrud(t), WithReadHooks(context.Background())
	wantErrIs(t, errOnly(f.ch.SumAll(ctx, "pin", ListOptions{})), ErrAggregateMasked)
	wantErrIs(t, errOnly(f.ch.GroupCountAll(ctx, "number", ListOptions{}, 0)), ErrAggregateMasked)
	eq(t, mustVal(f.ch.SumAll(context.Background(), "pin", ListOptions{}))(t), "1234")
}

func TestMaskSkipsOnlyIncludedRow(t *testing.T) {
	ent := entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{strField("id"), {Name: "author_id", Type: schema.Relation, To: "users", Mask: maskTo("masked")}, {Name: "meta", Type: schema.JSON, Mask: maskTo("masked")}}}.WithTimestamps(false))
	rows := []M{{"author_id": M{"id": "x"}, "meta": M{"secret": "s"}}}
	maskRows(context.Background(), ent, func(s string) string { return s }, rows)
	eq(t, rows[0]["author_id"].(M)["id"], any("x"))
	eq(t, rows[0]["meta"], any("masked"))
}

func TestMaskCoversNestedWriteChild(t *testing.T) {
	hs, _, _ := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "cards", Table: "cards", Fields: []schema.Field{strField("id"), strField("wallet_id"), {Name: "number", Type: schema.String, Mask: maskTo("****")}}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false),
		entity.EntityConfig{Name: "wallets", Table: "wallets", Fields: []schema.Field{strField("id"), strField("name")}, Relations: []entity.Relation{entity.HasMany("cards", "cards", "wallet_id").WithCascadeWrite(true)}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false),
	}, `CREATE TABLE wallets (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE cards (id TEXT PRIMARY KEY, wallet_id TEXT, number TEXT)`)
	rec := doHTTP(t, hs["wallets"].Create(), http.MethodPost, "/wallets", `{"id":"w1","name":"main","cards":[{"id":"k1","number":"5555666677778888"}]}`)
	wantStatus(t, rec, http.StatusCreated)
	wantLacks(t, rec.Body.String(), "5555")
	wantHas(t, rec.Body.String(), `"number":"****"`)
}

func TestMaskPanicReadsAsNull(t *testing.T) {
	f := maskCrud(t)
	setFieldMask(t, f.ch, "number", func(context.Context, any) any { panic("bad card") })
	code, body := f.get("/cards/c1")
	eq(t, code, http.StatusOK)
	wantHas(t, body, `"number":null`)
	wantLacks(t, body, "4111")
}

func TestMaskRefusesKeyAndCursorField(t *testing.T) {
	for name, cfg := range map[string]entity.EntityConfig{
		"key":    {Fields: []schema.Field{{Name: "id", Type: schema.String, Mask: maskTo("x")}}},
		"cursor": {Fields: []schema.Field{strField("id"), {Name: "rank", Type: schema.Int, Mask: maskTo("x")}}, Pagination: &entity.PaginationConfig{CursorFields: []string{"rank"}}},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() { wantHas(t, fmt.Sprint(recover()), "NoQuery") }()
			entity.Define("masked_"+name, cfg.WithTimestamps(false))
		})
	}
}

func TestMaskChangedAfterConstructionAppliesOnRepublish(t *testing.T) {
	cases := []struct {
		name, field string
		steps       []maskFn
		want        string
	}{
		{"added", "id", []maskFn{maskTo("hidden-id")}, `"id":"hidden-id"`},
		{"replaced", "number", []maskFn{maskTo("swapped")}, `"number":"swapped"`},
		{"removed", "pin", []maskFn{nil}, `"pin":1234`},
		{"replaced by a closure of the same function", "number", []maskFn{maskTo("first"), maskTo("second")}, `"number":"second"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, code, body := maskCrud(t), 0, ""
			for _, m := range tc.steps {
				setFieldMask(t, f.ch, tc.field, m)
				code, body = f.get("/cards/c1")
			}
			eq(t, code, http.StatusOK)
			wantHas(t, body, tc.want)
		})
	}
}

//go:noinline
func maskTo(v string) maskFn { return func(context.Context, any) any { return v } }

// --- Section 6: Read hook wire keys & NoQuery / mutation guards ---

func TestReadHooksSeeWireKeys(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, internal_notes TEXT)`, `INSERT INTO posts (id, internal_notes) VALUES ('p1', 'NOTE-SECRET')`)
	ent := pubEnt("posts", []schema.Field{strField("id"), strField("internal_notes")})
	serve := func(key string) (string, string) {
		ch := NewCrudHandler(ent, db)
		ch.Hooks = regHook(hook.AfterList, func(_ context.Context, d any) error {
			for _, r := range d.(*hook.ListPayload).Results {
				delete(r, key)
			}
			return nil
		})
		ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, d any) error { delete(d.(*hook.GetPayload).Result, key); return nil })
		return doHTTP(t, ch.List(), http.MethodGet, "/posts", nil).Body.String(), doHTTP(t, ch.Get(), http.MethodGet, "/posts/p1", nil, withPathID("p1")).Body.String()
	}
	list, get := serve("internalNotes")
	wantLacks(t, list, "NOTE-SECRET")
	wantLacks(t, get, "NOTE-SECRET")
	wantHas(t, list, "p1")
	wantHas(t, get, "p1")
	list, get = serve("internal_notes")
	wantHas(t, list, "NOTE-SECRET")
	wantHas(t, get, "NOTE-SECRET")
}

func TestListAllRejectsNoQueryNestedFilter(t *testing.T) {
	ch, _ := setupNoQueryRelated(t)
	_, err := ch.ListAll(context.Background(), ListOptions{NestedFilters: []NestedFilter{{Relation: "author", Field: "secret", Op: filter.OpLike, Value: "SECRET-0"}}})
	mustErr(t, err)
	wantHas(t, err.Error(), "cannot be filtered")
}

func TestEventStreamRunsResponseHook(t *testing.T) {
	ch, _ := setupRedactedHandler(t)
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, d any) error {
		if p := d.(*hook.GetPayload); p.Result["body"] != nil {
			p.Result["body"] = "REDACTED"
		}
		return nil
	})
	ch.Events = event.NewEventBus()
	stop := subscribeEventsAt(t, ch, "/redacted_notes/_events", "u1")
	ch.EmitEvent(withTestUserCtx("u1"), event.EntityCreated, M{"id": "n1", "owner": "alice", "body": "SECRET-042"})
	time.Sleep(50 * time.Millisecond)
	body := stop()
	wantLacks(t, body, "SECRET-042")
	wantHas(t, body, "REDACTED")
}

func TestMCPListToolRefusesNoQueryArguments(t *testing.T) {
	parent, db := setupNoQueryRelated(t)
	ch := NewCrudHandler(mustVal(parent.Registry.Get("nq_authors"))(t), db)
	var called bool
	var got url.Values
	rt := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called, got = true, r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[],"total":0}`))
	})
	for _, key := range []string{"secret", "secret_like"} {
		called = false
		mustErr(t, errOnly(ch.listTool(rt)(context.Background(), M{"name": "alice", key: "SECRET-042"})))
		eq(t, called, false)
	}
	mustNoErr(t, errOnly(ch.listTool(rt)(context.Background(), M{"name": "alice"})))
	eq(t, got.Get("name"), "alice")
}

func TestLLMMDFilterExampleSkipsLeadingNoQueryField(t *testing.T) {
	doc := EntityLLMMD(entity.Define("llm_noquery_order", entity.EntityConfig{
		PrimaryKey: []string{"name"}, Fields: []schema.Field{{Name: "secret", Type: schema.String, NoQuery: true}, strField("name", true)},
	}.WithTimestamps(false)))
	wantLacks(t, doc, "secret_like", "`secret=active`")
	wantHas(t, doc, "name_like")
}

// --- Section 7: Read-hook parity matrix ---

const parityHidden, paritySecret = "HIDDEN", "STORED-SECRET"

type parityFixture struct {
	db              *sql.DB
	r               *router.Router
	notes, projects *CrudHandler
	mcp             *mcp.Server
	liftCtx         func(context.Context) context.Context
}

type parityMode struct {
	name         string
	bodyMask     func(*testing.T, *sql.DB) maskFn
	registerMask func(*hook.HookRegistry)
	liftCtx      func(context.Context) context.Context
}

func parityMask(_ context.Context, v any) any {
	if s, _ := v.(string); s != "" {
		return "****"
	}
	return v
}

func registerParityAfterHooks(reg *hook.HookRegistry) {
	reg.RegisterHook(hook.AfterGet, func(_ context.Context, d any) error {
		r := d.(*hook.GetPayload).Result
		r["body"] = parityMask(nil, r["body"])
		return nil
	})
	reg.RegisterHook(hook.AfterList, func(_ context.Context, d any) error {
		for _, r := range d.(*hook.ListPayload).Results {
			r["body"] = parityMask(nil, r["body"])
		}
		return nil
	})
}

func elevatedParityMask(t *testing.T, db *sql.DB) maskFn {
	t.Helper()
	private := NewCrudHandler(entity.Define("private", entity.EntityConfig{Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "private:read"}}}.WithTimestamps(false)), db)
	eq(t, private.CanReadScoped(context.Background()), false)
	eq(t, private.CanReadScoped(WithElevation(context.Background(), "private")), true)
	fn := func(ctx context.Context, v any) any {
		if private.CanReadScoped(ctx) {
			return v
		}
		return parityMask(ctx, v)
	}
	policy := access.NewRolePolicy()
	mustNoErr(t, policy.Grant("reader", "private:read"))
	eq(t, fn(access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"reader"}), paritySecret), any(paritySecret))
	return fn
}

func parityCrud(t *testing.T, mode parityMode) *parityFixture {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, project_id TEXT, team_id TEXT, label TEXT, body TEXT, status TEXT, amount INTEGER, deleted_at TIMESTAMP)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, note_id TEXT, text TEXT)`)
	body := strField("body")
	if mode.bodyMask != nil {
		body.Mask = mode.bodyMask(t, db)
	}
	projEnt := pubEnt("projects", []schema.Field{strField("id"), strField("name")}, func(c *entity.EntityConfig) {
		c.Relations = []entity.Relation{entity.HasMany("notes", "notes", "project_id")}
	})
	noteEnt := pubEnt("notes", []schema.Field{strField("id"), strField("project_id"), strField("team_id"), strField("label"), body, {Name: "status", Type: schema.Enum, Values: []string{"open", "closed"}, Default: "open"}, intField("amount")}, func(c *entity.EntityConfig) {
		c.SearchFields, c.Relations, c.Scope = []string{"label"}, []entity.Relation{entity.BelongsTo("project", "projects", "project_id")}, &entity.ScopeConfig{SoftDelete: true}
		c.States = &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "close", From: []string{"open"}, To: "closed"}}}
	})
	commentEnt := pubEnt("comments", []schema.Field{strField("id"), strField("note_id"), strField("text")}, func(c *entity.EntityConfig) {
		c.Relations = []entity.Relation{entity.BelongsTo("note", "notes", "note_id")}
	})
	hooks := regHook(hook.BeforeList, teamScope("a"))
	hooks.RegisterHook(hook.BeforeGet, teamScope("a"))
	if mode.registerMask != nil {
		mode.registerMask(hooks)
	}
	lift := mode.liftCtx
	if lift == nil {
		lift = func(ctx context.Context) context.Context { return ctx }
	}
	reg, child := stubRegistry{byName: map[string]*entity.Entity{"projects": projEnt, "notes": noteEnt, "comments": commentEnt}}, onlyChild("notes", hooks)
	f := &parityFixture{db: db, r: router.New(), mcp: mcp.NewServer(), liftCtx: lift}
	mount := func(ent *entity.Entity, path string) *CrudHandler {
		ch := snakeHandler(ent, db)
		ch.Registry, ch.ChildHooks = reg, child
		RegisterCrudRoutes(f.r, ch, path)
		return ch
	}
	f.notes, f.projects = mount(noteEnt, "/notes"), mount(projEnt, "/projects")
	f.notes.Hooks, f.notes.Events = hooks, event.NewEventBus()
	mount(commentEnt, "/comments")
	mustNoErr(t, RegisterEntityMCPTools(f.mcp, f.notes, f.r))
	seedRows(t, db, "projects", []M{{"id": "p1", "name": "mixed-project"}, {"id": "p2", "name": "only-hidden-notes-project"}})
	seedRows(t, db, "notes", []M{
		{"id": "n1", "project_id": "p1", "team_id": "a", "label": "visible-label", "body": "VIS-STORED-SECRET", "status": "open", "amount": 1},
		{"id": "n2", "project_id": "p1", "team_id": "b", "label": "HIDDEN-LABEL", "body": "HIDDEN-STORED-SECRET", "status": "open", "amount": 1000},
		{"id": "n3", "project_id": "p2", "team_id": "b", "label": "HIDDEN-ONLY-LABEL", "body": "HIDDEN-ONLY-STORED-SECRET", "status": "open", "amount": 1000},
		{"id": "n4", "project_id": "p1", "team_id": "a", "label": "visible-binned-label", "body": "VIS-BIN-STORED-SECRET", "status": "open", "amount": 1, "deleted_at": "2026-01-01 00:00:00"},
		{"id": "n5", "project_id": "p1", "team_id": "b", "label": "HIDDEN-BINNED-LABEL", "body": "HIDDEN-BIN-STORED-SECRET", "status": "open", "amount": 1000, "deleted_at": "2026-01-01 00:00:00"},
	})
	seedRows(t, db, "comments", []M{{"id": "c1", "note_id": "n1", "text": "on visible"}, {"id": "c2", "note_id": "n2", "text": "on hidden"}})
	return f
}

func (f *parityFixture) serve(method, target, body string) (int, string) {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.r.ServeHTTP(rec, req.WithContext(f.liftCtx(withTestUserCtx("u1"))))
	return rec.Code, rec.Body.String()
}

func (f *parityFixture) noteRow(t *testing.T, id string) string {
	t.Helper()
	var label, status string
	var del any
	var links int
	if err := f.db.QueryRow(`SELECT label, status, deleted_at FROM notes WHERE id = ?`, id).Scan(&label, &status, &del); err != nil {
		return "<gone>"
	}
	mustNoErr(t, f.db.QueryRow(`SELECT COUNT(*) FROM comments WHERE note_id = ?`, id).Scan(&links))
	return fmt.Sprintf("%s|%s|%v|%d", label, status, del != nil, links)
}

func parityCheck(t *testing.T, _, body string, forbid ...string) {
	t.Helper()
	wantLacks(t, body, append([]string{parityHidden, paritySecret}, forbid...)...)
}

type (
	parityNote struct {
		ID    string `json:"id"`
		Label string `json:"label"`
		Body  string `json:"body"`
	}
	parityReadCase struct {
		name   string
		read   func(*parityFixture) string
		want   string
		forbid []string
	}
)

func (f *parityFixture) httpStatusOut(method, target, body string) string {
	code, out := f.serve(method, target, body)
	return fmt.Sprintf("%d %s", code, out)
}
func (f *parityFixture) mcpCall(tool string, args M) string {
	if args == nil {
		args = M{}
	}
	return jsonOf(f.mcp.CallTool(f.liftCtx(withTestUserCtx("u1")), tool, args))
}

func parityEventsRead(f *parityFixture) string {
	req := httptest.NewRequest(http.MethodGet, "/notes/_events", nil)
	sctx, cancel := context.WithCancel(f.liftCtx(withTestUserCtx("u1")))
	rec, done := httptest.NewRecorder(), make(chan struct{})
	go func() { f.r.ServeHTTP(rec, req.WithContext(sctx)); close(done) }()
	time.Sleep(50 * time.Millisecond)
	for _, row := range []M{{"id": "n2", "team_id": "b", "label": "HIDDEN-LABEL", "body": "HIDDEN-STORED-SECRET"}, {"id": "n1", "team_id": "a", "label": "visible-label", "body": "VIS-STORED-SECRET"}} {
		f.notes.EmitEvent(context.Background(), event.EntityUpdated, row)
	}
	f.notes.EmitEvent(context.Background(), event.EntityDeleted, M{"id": "HIDDEN-GONE"})
	time.Sleep(200 * time.Millisecond)
	cancel()
	<-done
	return rec.Body.String()
}

func paritySumRead(f *parityFixture) string {
	s, err := f.notes.SumAll(f.liftCtx(crudReadHooksCtx()), "amount", ListOptions{})
	if err == nil && s != "1" {
		return "HIDDEN rows summed: " + s
	}
	return jsonOf(M{"sum": s}, err)
}

func parityGroupRead(f *parityFixture) string {
	g, err := f.notes.GroupCountAll(f.liftCtx(crudReadHooksCtx()), "team_id", ListOptions{}, 0)
	for _, gc := range g {
		if gc.Value == "b" {
			return "HIDDEN rows grouped: " + jsonOf(g, nil)
		}
	}
	return jsonOf(g, err)
}

func parityReadCases() []parityReadCase {
	ctx := func(f *parityFixture) context.Context { return f.liftCtx(crudReadHooksCtx()) }
	req := func(m, t, b string) func(*parityFixture) string {
		return func(f *parityFixture) string { _, out := f.serve(m, t, b); return out }
	}
	get := func(t string) func(*parityFixture) string { return req(http.MethodGet, t, "") }
	mcpR := func(tool string, args M) func(*parityFixture) string {
		return func(f *parityFixture) string { return f.mcpCall(tool, args) }
	}
	cnt := func(n int, err error) string { return jsonOf(M{"count": n}, err) }
	return []parityReadCase{
		{"GET list", get("/notes"), "visible-label", nil},
		{"GET list total", get("/notes"), `"total":1`, nil},
		{"GET list search", get("/notes?q=label"), "visible-label", nil},
		{"GET list sorted on the masked field", get("/notes?sort=body"), "visible-label", nil},
		{"GET list filtered on the masked field", get("/notes?body_like=VIS"), "", nil},
		{"GET list filtered to the hidden row", get("/notes?label=HIDDEN-LABEL"), `"total":0`, nil},
		{"GET trash", get("/notes?trashed=true"), "visible-label", nil},
		{"GET cursor page", get("/notes?cursor="), "visible-label", nil},
		{"GET stream", get("/notes?stream=true"), "", nil},
		{"GET record", get("/notes/n1"), "visible-label", nil},
		{"GET hidden record", get("/notes/n2"), "", nil},
		{"GET hidden binned record", get("/notes/n5?trashed=true"), "", nil},
		{"GET has-many include", get("/projects?include=notes"), "visible-label", nil},
		{"GET has-many include on a record", get("/projects/p1?include=notes"), "visible-label", nil},
		{"GET to-one include", get("/comments?include=note"), "visible-label", nil},
		{"GET nested filter on the hidden child", get("/projects?notes.label=HIDDEN-ONLY-LABEL"), "", []string{"only-hidden-notes-project"}},
		{"POST create response", req(http.MethodPost, "/notes", `{"id":"n9","team_id":"a","label":"new-label","body":"NEW-STORED-SECRET"}`), "new-label", nil},
		{"POST create into hidden scope response", req(http.MethodPost, "/notes", `{"id":"n9","team_id":"b","label":"HIDDEN-NEW-LABEL","body":"x"}`), "n9", nil},
		{"PATCH response", req(http.MethodPatch, "/notes/n1", `{"label":"patched-label"}`), "patched-label", nil},
		{"POST _batch create response", req(http.MethodPost, "/notes/_batch", `{"items":[{"id":"n9","team_id":"a","label":"new-label","body":"NEW-STORED-SECRET"}]}`), "new-label", nil},
		{"POST transition response", req(http.MethodPost, "/notes/n1/transitions/close", `{}`), "closed", nil},
		{"_events", parityEventsRead, "visible-label", nil},
		{"MCP list", mcpR("notes_list", nil), "visible-label", nil},
		{"MCP get", mcpR("notes_get", M{"id": "n1"}), "visible-label", nil},
		{"MCP get hidden", mcpR("notes_get", M{"id": "n2"}), "", nil},
		{"ListAll", func(f *parityFixture) string { return jsonOf(f.notes.ListAll(ctx(f), ListOptions{})) }, "visible-label", nil},
		{"ListAll trash", func(f *parityFixture) string { return jsonOf(f.notes.ListAll(ctx(f), ListOptions{Deleted: true})) }, "visible-binned-label", nil},
		{"ListAll with include", func(f *parityFixture) string {
			return jsonOf(f.projects.ListAll(ctx(f), ListOptions{Includes: []string{"notes"}}))
		}, "visible-label", nil},
		{"CountAll", func(f *parityFixture) string { return cnt(f.notes.CountAll(ctx(f), ListOptions{})) }, `"count":1`, nil},
		{"GetOne", func(f *parityFixture) string { return jsonOf(f.notes.GetOne(ctx(f), "n1", nil)) }, "visible-label", nil},
		{"GetOne hidden", func(f *parityFixture) string { return jsonOf(f.notes.GetOne(ctx(f), "n2", nil)) }, "", nil},
		{"GetOne with include", func(f *parityFixture) string { return jsonOf(f.projects.GetOne(ctx(f), "p1", []string{"notes"})) }, "visible-label", nil},
		{"SumAll", paritySumRead, "", nil},
		{"GroupCountAll", parityGroupRead, "", nil},
		{"TypedQuery Find", func(f *parityFixture) string { return jsonOf(NewTypedQuery[parityNote](f.notes).Find(ctx(f))) }, "visible-label", nil},
		{"TypedQuery First", func(f *parityFixture) string {
			return jsonOf(NewTypedQuery[parityNote](f.notes).Where(entity.NewStringColumn("label").Eq("HIDDEN-LABEL")).First(ctx(f)))
		}, "", nil},
		{"TypedQuery Count", func(f *parityFixture) string { return cnt(NewTypedQuery[parityNote](f.notes).Count(ctx(f))) }, `"count":1`, nil},
	}
}

func parityAct(f *parityFixture, name, id string) string {
	ctx := crudReadHooksCtx()
	switch name {
	case "PATCH":
		return f.httpStatusOut(http.MethodPatch, "/notes/"+id, `{"label":"overwritten"}`)
	case "PUT":
		return f.httpStatusOut(http.MethodPut, "/notes/"+id, `{"label":"overwritten","team_id":"a"}`)
	case "DELETE":
		return f.httpStatusOut(http.MethodDelete, "/notes/"+id, "")
	case "transition":
		return f.httpStatusOut(http.MethodPost, "/notes/"+id+"/transitions/close", `{}`)
	case "_batch update":
		return f.httpStatusOut(http.MethodPatch, "/notes/_batch", fmt.Sprintf(`{"items":[{"id":"%s","label":"overwritten"}]}`, id))
	case "_batch delete":
		return f.httpStatusOut(http.MethodDelete, "/notes/_batch", fmt.Sprintf(`{"ids":["%s"]}`, id))
	case "belongs_to link":
		return f.httpStatusOut(http.MethodPost, "/comments", fmt.Sprintf(`{"id":"c9","note_id":"%s","text":"linker"}`, id))
	case "MCP update":
		return f.mcpCall("notes_update", M{"id": id, "label": "overwritten"})
	case "MCP delete":
		return f.mcpCall("notes_delete", M{"id": id})
	case "MCP transition":
		return f.mcpCall("notes_close", M{"id": id})
	case "UpdateOne":
		return jsonOf(nil, errOnly(f.notes.UpdateOne(ctx, id, M{"label": "overwritten"})))
	case "DeleteOne":
		return jsonOf(nil, f.notes.DeleteOne(ctx, id))
	case "RunTransition":
		return jsonOf(nil, errOnly(f.notes.RunTransition(ctx, id, "close")))
	case "BatchUpdateMany":
		return jsonOf(nil, errOnly(f.notes.BatchUpdateMany(ctx, []string{id}, []M{{"label": "overwritten"}})))
	case "BatchDeleteMany":
		return jsonOf(nil, errOnly(f.notes.BatchDeleteMany(ctx, []string{id})))
	case "RestoreOne":
		return jsonOf(nil, f.notes.RestoreOne(ctx, id))
	case "PurgeOne":
		return jsonOf(nil, f.notes.PurgeOne(ctx, id))
	case "UpsertOne":
		return jsonOf(nil, errOnly(f.notes.UpsertOne(ctx, M{"id": id, "label": "overwritten", "team_id": "a"})))
	}
	panic("unknown parity act: " + name)
}

func runParityRead(t *testing.T, mode parityMode, c parityReadCase, maskWants map[string]string) {
	t.Helper()
	body := c.read(parityCrud(t, mode))
	parityCheck(t, c.name, body, c.forbid...)
	want := c.want
	if w, ok := maskWants[c.name]; ok && mode.bodyMask != nil {
		want = w
	}
	if want != "" {
		wantContains(t, body, want)
	}
}

func runParityAct(t *testing.T, mode parityMode, name, hidden, shown string) {
	t.Helper()
	f := parityCrud(t, mode)
	before := f.noteRow(t, hidden)
	parityCheck(t, name, parityAct(f, name, hidden))
	eq(t, f.noteRow(t, hidden), before)
	before = f.noteRow(t, shown)
	if out := parityAct(f, name, shown); f.noteRow(t, shown) == before {
		t.Errorf("%s left visible twin unchanged (%s)", name, out)
	}
}

func TestReadHookParityCrud(t *testing.T) {
	hooksMode := parityMode{name: "hooks", registerMask: registerParityAfterHooks}
	modes := []parityMode{
		hooksMode,
		{name: "mask", bodyMask: func(*testing.T, *sql.DB) maskFn { return parityMask }},
		{name: "mask elevated", bodyMask: elevatedParityMask, liftCtx: func(ctx context.Context) context.Context {
			return WithElevation(ctx, "notes", "projects", "comments", "private")
		}},
	}
	maskWants := map[string]string{"GET list sorted on the masked field": `"reason":"not_sortable"`, "GET list filtered on the masked field": `"reason":"not_filterable"`}
	reads := parityReadCases()
	for _, mode := range modes {
		for _, c := range reads {
			t.Run(mode.name+"/read/"+c.name, func(t *testing.T) { runParityRead(t, mode, c, maskWants) })
		}
	}
	acts := []string{"PATCH", "PUT", "DELETE", "transition", "_batch update", "_batch delete", "belongs_to link", "MCP update", "MCP delete", "MCP transition", "UpdateOne", "DeleteOne", "RunTransition", "BatchUpdateMany", "BatchDeleteMany", "RestoreOne", "PurgeOne", "UpsertOne"}
	for _, name := range acts {
		hidden, shown := "n2", "n1"
		if name == "RestoreOne" || name == "PurgeOne" {
			hidden, shown = "n5", "n4"
		}
		t.Run("act/"+name, func(t *testing.T) { runParityAct(t, hooksMode, name, hidden, shown) })
	}
}

func jsonOf(v any, err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// --- Section 8: Before-scope in-process reads & ReadHooksRestrict ---

func seedOpenAndClosedInvoices(t *testing.T) *CrudHandler {
	t.Helper()
	ch, db := setupInvoiceWorld(t)
	seedInvoices(t, db, M{"id": "a1", "user_id": "alice", "status": "open"}, M{"id": "a2", "user_id": "alice", "status": "closed"})
	scopeToOpen(ch)
	return ch
}

func TestReadHooksApplyBeforeScopes(t *testing.T) {
	ch, ctx := seedOpenAndClosedInvoices(t), WithReadHooks(ctxWithUser("alice"))
	rows := mustVal(ch.ListAll(ctx, ListOptions{}))(t)
	eq(t, len(rows), 1)
	eq(t, rows[0]["id"], any("a1"))
	eq(t, mustVal(ch.CountAll(ctx, ListOptions{}))(t), 1)
	wantErrIs(t, errOnly(ch.GetOne(ctx, "a2", nil)), errNotFound)
	mustNoErr(t, errOnly(ch.GetOne(ctx, "a1", nil)))
}

func TestTypedQueryAppliesBeforeList(t *testing.T) {
	type inv struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	ch, ctx := seedOpenAndClosedInvoices(t), WithReadHooks(ctxWithUser("alice"))
	rows := mustVal(NewTypedQuery[inv](ch).Find(ctx))(t)
	eq(t, len(rows), 1)
	eq(t, rows[0].ID, "a1")
	eq(t, mustVal(NewTypedQuery[inv](ch).Count(ctx))(t), 1)
	mustErr(t, errOnly(NewTypedQuery[inv](ch).Where(entity.NewStringColumn("id").Eq("a2")).First(ctx)))
}

func TestBeforeScopesNeedReadHooks(t *testing.T) {
	ch, ctx := seedOpenAndClosedInvoices(t), ctxWithUser("alice")
	eq(t, len(mustVal(ch.ListAll(ctx, ListOptions{}))(t)), 2)
	mustNoErr(t, errOnly(ch.GetOne(ctx, "a2", nil)))
}

func TestBeforeScopeErrorRefusesRead(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	seedInvoices(t, db, M{"id": "a1", "user_id": "alice", "status": "open"})
	ch.Hooks.RegisterHook(hook.BeforeList, func(context.Context, any) error { return errors.New("no team") })
	ch.Hooks.RegisterHook(hook.BeforeGet, func(context.Context, any) error { return errors.New("no team") })
	ctx := WithReadHooks(ctxWithUser("alice"))
	mustErr(t, errOnly(ch.ListAll(ctx, ListOptions{})))
	mustErr(t, errOnly(ch.CountAll(ctx, ListOptions{})))
	mustErr(t, errOnly(ch.GetOne(ctx, "a1", nil)))
}

func TestBeforeScopeHookDoesNotRecurse(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	seedInvoices(t, db, M{"id": "a1", "user_id": "alice", "status": "open"})
	calls := 0
	ch.Hooks.RegisterHook(hook.BeforeList, func(ctx context.Context, d any) error {
		calls++
		if calls > 3 {
			return errors.New("recursed")
		}
		if err := errOnly(ch.ListAll(ctx, ListOptions{})); err != nil {
			return err
		}
		return errOnly(ch.ListAll(d.(*hook.ListPayload).Request.Context(), ListOptions{}))
	})
	mustNoErr(t, errOnly(ch.ListAll(WithReadHooks(ctxWithUser("alice")), ListOptions{})))
	eq(t, calls, 1)
}

func TestReadHooksRestrictDoesNotRecurse(t *testing.T) {
	ch, _ := setupInvoiceWorld(t)
	calls := 0
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, d any) error {
		calls++
		if calls > 3 {
			return errors.New("recursed")
		}
		return errOnly(ch.ListAll(d.(*hook.ListPayload).Request.Context(), ListOptions{}))
	})
	eq(t, ch.ReadHooksRestrict(ctxWithUser("alice"), "gone"), false)
	eq(t, calls, 1)
}

func TestReadHooksRestrictSeesRealRequest(t *testing.T) {
	ch, _ := setupInvoiceWorld(t)
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, d any) error {
		if p := d.(*hook.GetPayload); p.Request.Header.Get("X-Role") != "auditor" {
			p.Where = append(p.Where, hook.WhereClause{SQL: "user_id = ?", Args: []any{"nobody"}})
		}
		return nil
	})
	r := httptest.NewRequest(http.MethodGet, "/admin/audit", nil)
	r.Header.Set("X-Role", "auditor")
	eq(t, ch.ReadHooksRestrict(withRealRequest(ctxWithUser("alice"), r), "gone"), false)
	eq(t, ch.ReadHooksRestrict(ctxWithUser("alice"), "gone"), true)
}

// --- Section 9: Child read hooks, reattach, nested filter & event edges ---

func maskingRegistry(seen *int) *hook.HookRegistry {
	return regHook(hook.AfterList, func(_ context.Context, d any) error {
		for _, row := range d.(*hook.ListPayload).Results {
			*seen++
			if _, has := row["cardNumber"]; has {
				row["cardNumber"] = "****"
			}
		}
		return nil
	})
}

func rhRelSetup(t *testing.T, parent string, rel entity.Relation, reg *hook.HookRegistry) (*CrudHandler, []*IncludeNode) {
	t.Helper()
	return rhHandler(t, rhEntity(t, parent, rel), rel.Name, reg), []*IncludeNode{rhNode(rhEntity(t, rel.Name), rel)}
}
func rhKidsSetup(t *testing.T, reg *hook.HookRegistry) (*CrudHandler, []*IncludeNode) {
	return rhRelSetup(t, "parents", entity.HasMany("kids", "kids", "parent_id"), reg)
}
func rhAuthorSetup(t *testing.T, reg *hook.HookRegistry) (*CrudHandler, []*IncludeNode) {
	return rhRelSetup(t, "posts", entity.BelongsTo("author", "author", "author_id"), reg)
}
func rhGrandchildSetup(t *testing.T, reg *hook.HookRegistry) (*CrudHandler, []*IncludeNode) {
	t.Helper()
	node := rhNode(rhEntity(t, "author"), entity.BelongsTo("author", "author", "author_id"))
	node.Children = []*IncludeNode{rhNode(rhEntity(t, "profiles"), entity.HasMany("profiles", "profiles", "author_id"))}
	return rhHandler(t, rhEntity(t, "posts"), "profiles", reg), []*IncludeNode{node}
}
func runChildHooks(ch *CrudHandler, nodes []*IncludeNode, rows ...M) error {
	return ch.applyChildReadHooks(WithReadHooks(context.Background()), nodes, rows)
}
func reattachKids(orig, got []M) error { return reattachHookResults("kids", []string{"id"}, orig, got) }

func nestedFilterFixture() (*entity.Entity, stubRegistry) {
	target := entity.Define("authors", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("name"), {Name: "secret", Type: schema.String, NoQuery: true}, {Name: "token", Type: schema.String, Hidden: true}}})
	posts := entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "authors", "author_id")}})
	return posts, stubRegistry{byName: map[string]*entity.Entity{"posts": posts, "authors": target}}
}

func TestWithRealRequestIgnoresNil(t *testing.T) {
	ctx := context.Background()
	eq(t, withRealRequest(ctx, nil), ctx)
}

func TestRunAfterGetReturnsTheHookError(t *testing.T) {
	ch := &CrudHandler{PrimaryKey: []string{"id"}, Hooks: errHook(hook.AfterGet, "redactor unavailable")}
	got, err := ch.runAfterGet(WithReadHooks(context.Background()), nil, "r1", M{"secret": "S"})
	mustErr(t, err)
	eq(t, got == nil, true)
}

func TestApplyChildReadHooksSkipsNilNodes(t *testing.T) {
	seen := 0
	ch := rhHandler(t, rhEntity(t, "parents"), "kids", maskingRegistry(&seen))
	mustNoErr(t, runChildHooks(ch, []*IncludeNode{nil, {Name: "kids", Relation: entity.HasMany("kids", "kids", "parent_id")}}, M{"id": "p1", "kids": []M{{"id": "k1"}}}))
	eq(t, seen, 0)
}

func TestApplyChildReadHooksSkipsNilElements(t *testing.T) {
	seen := 0
	ch, nodes := rhKidsSetup(t, maskingRegistry(&seen))
	mustNoErr(t, runChildHooks(ch, nodes, M{"id": "p1", "kids": []any{nil, M{"id": "k1", "cardNumber": "4111"}}}))
	eq(t, seen, 1)
}

func TestApplyChildReadHooksPropagatesReattachFailure(t *testing.T) {
	ch, nodes := rhKidsSetup(t, regHook(hook.AfterList, func(_ context.Context, d any) error {
		p := d.(*hook.ListPayload)
		p.Results = p.Results[:len(p.Results)-1]
		return nil
	}))
	err := runChildHooks(ch, nodes, M{"id": "p1", "kids": []M{{"id": "k1"}, {"id": "k2"}}})
	mustErr(t, err)
	wantHas(t, err.Error(), "row count")
}

func TestApplyChildReadHooksPropagatesAfterGetError(t *testing.T) {
	ch, nodes := rhAuthorSetup(t, errHook(hook.AfterGet, "redactor unavailable"))
	mustErr(t, runChildHooks(ch, nodes, M{"id": "p1", "author": M{"id": "a1", "cardNumber": "4111"}}))
}

func TestApplyChildReadHooksRefusesNilledToOneRow(t *testing.T) {
	ch, nodes := rhAuthorSetup(t, regHook(hook.AfterGet, func(_ context.Context, d any) error { d.(*hook.GetPayload).Result = nil; return nil }))
	mustErr(t, runChildHooks(ch, nodes, M{"id": "p1", "author": M{"id": "a1"}}))
}

func TestApplyChildReadHooksPropagatesFromDepth(t *testing.T) {
	ch, nodes := rhGrandchildSetup(t, errHook(hook.AfterList, "deep redactor unavailable"))
	mustErr(t, runChildHooks(ch, nodes, M{"id": "p1", "author": M{"id": "a1", "profiles": []M{{"id": "pr1"}}}}))
}

func TestResolveNestedFiltersRejectsBadSpecs(t *testing.T) {
	posts, reg := nestedFilterFixture()
	cases := map[string]struct {
		spec NestedFilter
		want string
	}{
		"unknown relation":  {NestedFilter{Relation: "nope", Field: "name"}, "unknown relation"},
		"unsafe identifier": {NestedFilter{Relation: "author", Field: "name OR 1=1 --"}, "unsafe"},
		"no_query column":   {NestedFilter{Relation: "author", Field: "secret"}, "cannot be filtered"},
		"hidden column":     {NestedFilter{Relation: "author", Field: "token"}, "not declared"},
		"absent column":     {NestedFilter{Relation: "author", Field: "nope"}, "not declared"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := resolveNestedFilters(posts, reg, []NestedFilter{tc.spec})
			mustErr(t, err)
			wantHas(t, err.Error(), tc.want)
		})
	}
}

func TestResolveNestedFiltersAcceptsAQueryableColumn(t *testing.T) {
	posts, reg := nestedFilterFixture()
	got := mustVal(resolveNestedFilters(posts, reg, []NestedFilter{{Relation: "author", Field: "name", Op: filter.OpIn, Values: []string{"a", "b"}}}))(t)
	eq(t, len(got), 1)
	eq(t, len(got[0].Values), 2)
}

func TestBuildExistsSubqueryRefusesUnsafeIdentifiers(t *testing.T) {
	q, args := buildExistsSubquery("posts", []string{"id"}, nestedFilter{Relation: entity.BelongsTo("author", "authors", "author_id"), Field: "name OR 1=1 --", Op: filter.OpEq, Value: "x"})
	wantHas(t, q, "1 = 0")
	wantLacks(t, q, "1=1")
	eq(t, len(args), 0)
}

func TestRedactEventRecordPassesUnexpectedEnvelopes(t *testing.T) {
	ch := &CrudHandler{Entity: entity.Define("rows", entity.EntityConfig{Fields: []schema.Field{strField("id")}}), PrimaryKey: []string{"id"}, Hooks: regHook(hook.AfterGet, func(context.Context, any) error { return nil })}
	req := httptest.NewRequest(http.MethodGet, "/rows/_events", nil)
	eq(t, ch.redactEventRecord(req, event.Event{Type: event.EntityUpdated, Data: "just a string"}).Data, any("just a string"))
	eq(t, ch.redactEventRecord(req, event.Event{Type: event.EntityUpdated, Data: M{"entity": "rows"}}).Data.(M)["entity"], any("rows"))
}

func TestRedactEventRecordSkipsWithoutHooks(t *testing.T) {
	ch := &CrudHandler{PrimaryKey: []string{"id"}, Hooks: hook.NewHookRegistry()}
	if ch.redactEventRecord(nil, event.Event{Type: event.EntityUpdated, Data: M{"record": M{"id": "r1"}}}).Data == nil {
		t.Fatal("delivery dropped when nothing to redact")
	}
}

func TestApplyCascadeChildReadHooks_RedactsChildren(t *testing.T) {
	child := entity.Define("profiles", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("secret")}})
	parent := entity.Define("users", entity.EntityConfig{Fields: []schema.Field{strField("id")}, Relations: []entity.Relation{entity.HasOne("profile", "profiles", "user_id").WithCascadeWrite(true)}})
	ch := rhHandler(t, parent, "profiles", regHook(hook.AfterGet, func(_ context.Context, d any) error { delete(d.(*hook.GetPayload).Result, "secret"); return nil }))
	ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"users": parent, "profiles": child}}
	result := M{"id": "u1", "profile": M{"id": "p1", "secret": "topsecret"}}
	mustNoErr(t, ch.applyCascadeChildReadHooks(WithReadHooks(context.Background()), result))
	if _, has := result["profile"].(M)["secret"]; has {
		t.Fatalf("child secret not redacted: %#v", result["profile"])
	}
}

type dataOutbox struct{ staged []any }

func (o *dataOutbox) AppendFor(_ context.Context, _ DBExecutor, _, _ string, data any) (string, error) {
	o.staged = append(o.staged, data)
	return "1", nil
}
func (o *dataOutbox) Nudge() {}

func TestStageEventDropsCascadeChildren(t *testing.T) {
	parent := entity.Define("users", entity.EntityConfig{
		Fields:    []schema.Field{strField("name")},
		Relations: []entity.Relation{entity.HasOne("profile", "profiles", "user_id").WithCascadeWrite(true), entity.HasMany("posts", "posts", "user_id")},
	})
	ob := &dataOutbox{}
	ch := &CrudHandler{Entity: parent, PrimaryKey: []string{"id"}, Outbox: ob}
	row := M{"id": "u1", "name": "Ann", "profile": M{"id": "p1", "bio": "private"}, "posts": []any{"kept: not a cascade relation"}}
	mustNoErr(t, ch.StageEvent(context.Background(), event.EntityCreated, row))
	rec := ob.staged[0].(M)["record"].(M)
	if _, leaked := rec["profile"]; leaked || rec["name"] != "Ann" || rec["posts"] == nil {
		t.Fatalf("staged parent event unexpected: %v", rec)
	}
	if _, ok := row["profile"]; !ok {
		t.Fatal("StageEvent stripped caller's row")
	}
}

func TestReattachInPlaceIsANoOp(t *testing.T) {
	row := M{"id": "a", "cardNumber": "****"}
	mustNoErr(t, reattachKids([]M{row}, []M{row}))
	eq(t, row["cardNumber"], any("****"))
}

func TestReattachFoldsProjectionIntoAttachedRow(t *testing.T) {
	row := M{"id": "a", "cardNumber": "4111", "extra": 1}
	mustNoErr(t, reattachKids([]M{row}, []M{{"id": "a"}}))
	if _, still := row["cardNumber"]; still {
		t.Errorf("dropped key survived: %#v", row)
	}
	eq(t, row["id"], any("a"))
}

func TestReattachRefusesRowCountChange(t *testing.T) {
	err := reattachKids([]M{{"id": "a"}, {"id": "b"}}, []M{{"id": "a"}})
	mustErr(t, err)
	wantHas(t, err.Error(), "row count")
}

func TestReattachAllowsReorderWithoutCorruption(t *testing.T) {
	a, b, c := M{"id": "a"}, M{"id": "b"}, M{"id": "c"}
	orig := []M{a, b, c}
	mustNoErr(t, reattachKids(orig, []M{c, b, a}))
	for i, want := range []string{"a", "b", "c"} {
		eq(t, orig[i]["id"], any(want))
	}
}

func TestReattachFoldsReorderedProjections(t *testing.T) {
	orig := []M{{"id": "a", "secret": "S1"}, {"id": "b", "secret": "S2"}, {"id": "c", "secret": "S3"}}
	mustNoErr(t, reattachKids(orig, []M{{"id": "c", "secret": "****"}, {"id": "b", "secret": "****"}, {"id": "a", "secret": "****"}}))
	for i, want := range []string{"a", "b", "c"} {
		eq(t, orig[i]["id"], any(want))
		eq(t, orig[i]["secret"], any("****"))
	}
}

func TestReattachRefusesProjectionWithoutID(t *testing.T) {
	a := M{"id": "a", "secret": "S"}
	mustErr(t, reattachKids([]M{a}, []M{{"secret": "****"}}))
	eq(t, a["secret"], any("S"))
}

func TestReattachRefusesProjectionWithoutIDWhenValuesMatch(t *testing.T) {
	a := M{"id": "a", "name": "n", "secret": "S"}
	mustErr(t, reattachKids([]M{a}, []M{{"name": "n"}}))
	eq(t, a["secret"], any("S"))
}

var pkID = &CrudHandler{PrimaryKey: []string{"id"}}

func TestReattachRefusesUnknownRow(t *testing.T) {
	mustErr(t, reattachKids([]M{{"id": "a"}}, []M{{"id": "zzz"}}))
}
func TestReattachRefusesNilRow(t *testing.T) { mustErr(t, reattachKids([]M{{"id": "a"}}, []M{nil})) }
func TestFoldHookRowRejectsNil(t *testing.T) { mustErr(t, foldHookRow("kids", 0, M{"id": "a"}, nil)) }
func TestReattachWithEmptyPKKey(t *testing.T) {
	mustErr(t, reattachHookResults("kids", nil, []M{{"id": "a"}}, []M{{"id": "a"}}))
}
func TestIdentityOnlyWithoutAPrimaryKeyIsEmpty(t *testing.T) {
	eq(t, len(pkID.identityOnly(M{"secret": "S"})), 0)
}
func TestRequestFromStripsTheOptIn(t *testing.T) {
	eq(t, readHooksEnabled(pkID.requestFrom(WithReadHooks(context.Background())).Context()), false)
}
func TestHookRequestStripsTheOptIn(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/things", nil).WithContext(WithReadHooks(context.Background()))
	eq(t, readHooksEnabled(hookRequest(r).Context()), false)
}
func TestReattachRefusesDuplicateRow(t *testing.T) {
	a, b := M{"id": "a"}, M{"id": "b"}
	mustErr(t, reattachKids([]M{a, b}, []M{a, a}))
}
func TestSameMapComparesIdentityNotContents(t *testing.T) {
	a, b := M{"id": "x"}, M{"id": "x"}
	eq(t, sameMap(a, b), false)
	eq(t, sameMap(a, a), true)
}

func TestIdentityOnlyKeepsOnlyThePrimaryKey(t *testing.T) {
	got := pkID.identityOnly(M{"id": "r1", "secret": "S", "other": 2})
	eq(t, len(got), 1)
	eq(t, got["id"], any("r1"))
}

func TestRequestFromPrefersTheInFlightRequest(t *testing.T) {
	real := httptest.NewRequest(http.MethodGet, "/things?role=admin", nil)
	eq(t, pkID.requestFrom(withRealRequest(context.Background(), real)), real)
}

func TestHookRequestLeavesAnOrdinaryRequestAlone(t *testing.T) {
	real := httptest.NewRequest(http.MethodGet, "/things", nil)
	eq(t, hookRequest(real), real)
	eq(t, hookRequest(nil) == nil, true)
}

func TestApplyChildReadHooksCoversEveryAttachmentShape(t *testing.T) {
	for _, c := range []struct {
		name string
		wrap func(M) any
	}{
		{"single object", func(m M) any { return m }},
		{"[]map[string]any", func(m M) any { return []M{m} }},
		{"[]any", func(m M) any { return []any{m} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, seen := M{"id": "k1", "cardNumber": "4111"}, 0
			ch, nodes := rhKidsSetup(t, maskingRegistry(&seen))
			mustNoErr(t, runChildHooks(ch, nodes, M{"id": "p1", "kids": c.wrap(m)}))
			eq(t, m["cardNumber"], any("****"))
		})
	}
}

func TestApplyChildReadHooksSkipsEmptyAttachments(t *testing.T) {
	calls := 0
	ch, nodes := rhKidsSetup(t, regHook(hook.AfterList, func(context.Context, any) error { calls++; return nil }))
	mustNoErr(t, runChildHooks(ch, nodes, M{"id": "p1", "kids": nil}, M{"id": "p2", "kids": []M{}}, M{"id": "p3"}))
	eq(t, calls, 0)
}

func TestApplyChildReadHooksDedupesSharedRow(t *testing.T) {
	shared, seen := M{"id": "a1", "cardNumber": "4111"}, 0
	ch, nodes := rhAuthorSetup(t, maskingRegistry(&seen))
	mustNoErr(t, runChildHooks(ch, nodes, M{"id": "p1", "author": shared}, M{"id": "p2", "author": shared}))
	eq(t, seen, 1)
}

func TestApplyChildReadHooksNeedsTheOptIn(t *testing.T) {
	seen := 0
	ch, nodes := rhKidsSetup(t, maskingRegistry(&seen))
	mustNoErr(t, ch.applyChildReadHooks(context.Background(), nodes, []M{{"id": "p1", "kids": []M{{"id": "k1", "cardNumber": "4111"}}}}))
	eq(t, seen, 0)
}

func TestApplyChildReadHooksRunsAfterGetOnToOne(t *testing.T) {
	child, parent, gotID := rhEntity(t, "author"), rhEntity(t, "posts"), ""
	ch := rhHandler(t, parent, "author", regHook(hook.AfterGet, func(_ context.Context, d any) error {
		p := d.(*hook.GetPayload)
		gotID, p.Result["cardNumber"] = p.ID, "****"
		return nil
	}))
	for _, rel := range []entity.Relation{entity.BelongsTo("author", "author", "author_id"), entity.HasOne("author", "author", "post_id")} {
		gotID = ""
		attached := M{"id": "a1", "cardNumber": "4111"}
		mustNoErr(t, runChildHooks(ch, []*IncludeNode{rhNode(child, rel)}, M{"id": "p1", "author": attached}))
		eq(t, attached["cardNumber"], any("****"))
		eq(t, gotID, "a1")
	}
}

func TestApplyChildReadHooksSkipsAfterGetOnToMany(t *testing.T) {
	ran := 0
	ch, nodes := rhKidsSetup(t, regHook(hook.AfterGet, func(context.Context, any) error { ran++; return nil }))
	mustNoErr(t, runChildHooks(ch, nodes, M{"id": "p1", "kids": []M{{"id": "k1"}}}))
	eq(t, ran, 0)
}

func TestApplyChildReadHooksPropagatesHookError(t *testing.T) {
	ch, nodes := rhKidsSetup(t, errHook(hook.AfterList, "redactor unavailable"))
	mustErr(t, runChildHooks(ch, nodes, M{"id": "p1", "kids": []M{{"id": "k1", "cardNumber": "4111"}}}))
}

func TestApplyChildReadHooksRecursesIntoGrandchildren(t *testing.T) {
	seen := 0
	ch, nodes := rhGrandchildSetup(t, maskingRegistry(&seen))
	deep := M{"id": "pr1", "cardNumber": "4111"}
	mustNoErr(t, runChildHooks(ch, nodes, M{"id": "p1", "author": M{"id": "a1", "profiles": []M{deep}}}))
	eq(t, deep["cardNumber"], any("****"))
}

func TestApplyChildReadHooksHandlesMissingRegistry(t *testing.T) {
	rel := entity.HasMany("kids", "kids", "parent_id")
	ch := &CrudHandler{Entity: rhEntity(t, "parents", rel), PrimaryKey: []string{"id"}, ChildHooks: func(string) *hook.HookRegistry { return nil }}
	mustNoErr(t, runChildHooks(ch, []*IncludeNode{rhNode(rhEntity(t, "kids"), rel)}, M{"id": "p1", "kids": []M{{"id": "k1"}}}))
}

func TestApplyChildReadHooksConvertsMultiWordRelationName(t *testing.T) {
	rel, seen := entity.HasMany("order_items", "order_items", "order_id"), 0
	ch := rhHandler(t, rhEntity(t, "orders", rel), "order_items", maskingRegistry(&seen))
	ch.JSONCase = CaseCamel
	kid := M{"id": "k1", "cardNumber": "4111"}
	mustNoErr(t, runChildHooks(ch, []*IncludeNode{rhNode(rhEntity(t, "order_items"), rel)}, M{"id": "o1", "orderItems": []M{kid}}))
	eq(t, seen, 1)
	eq(t, kid["cardNumber"], any("****"))
}

func TestReattachWithoutAPrimaryKeyColumn(t *testing.T) {
	a := M{"label": "x"}
	mustNoErr(t, reattachKids([]M{a}, []M{a}))
	err := reattachKids([]M{a}, []M{{"label": "y"}})
	mustErr(t, err)
	if !strings.Contains(err.Error(), `no "id"`) && !strings.Contains(err.Error(), "carry no") {
		t.Fatalf("error = %v, want explanation", err)
	}
}

func TestReattachDoesNotMutateBeforeARefusal(t *testing.T) {
	a, b := M{"id": "a", "secret": "S1"}, M{"id": "b", "secret": "S2"}
	mustErr(t, reattachKids([]M{a, b}, []M{{"id": "a", "secret": "****"}, {"id": "zzz"}}))
	eq(t, a["secret"], any("S1"))
	eq(t, b["secret"], any("S2"))
}

// --- Section 10: Scope sweep & server writes ---

func TestBeforeScopeCheckFailsClosed(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE fc (id TEXT PRIMARY KEY, team_id TEXT)`, `INSERT INTO fc (id, team_id) VALUES ('r1', 'a')`)
	ctx, ok := context.Background(), []hook.WhereClause{{SQL: "team_id = $1", Args: []any{"a"}}}
	eq(t, beforeScopeHidesKey(ctx, db, "fc", []string{"id"}, []any{"r1"}, ok), false)
	eq(t, beforeScopeHidesKey(ctx, db, "fc", []string{"id"}, nil, ok), true)
	eq(t, beforeScopeHidesKey(ctx, db, "fc; drop", []string{"id"}, []any{"r1"}, ok), true)
	eq(t, beforeScopeHidesKey(ctx, db, "fc", []string{"id"}, []any{"r1"}, []hook.WhereClause{{SQL: "no_such_column = $1", Args: []any{"a"}}}), true)
}

func TestServerWritesStillProbeGuardedTarget(t *testing.T) {
	installOwnerExtractor(t)
	eachDialect(t, func(t *testing.T, db *sql.DB) {
		ch, calls := beforeOrderWorld(t, db)
		ctx := WithServerWrites(tenant.SetTenantID(signedIn("alice"), "t1"))
		for _, id := range []string{"n-b", "n-t", "n-x", "n-missing"} {
			_, _ = ch.UpdateOne(ctx, id, M{"title": "x"})
			_ = ch.DeleteOne(ctx, id)
			eq(t, len(calls.take()), 0)
		}
	})
}

func TestUpsertHookErrorRefuses(t *testing.T) {
	notes := hookScopedNotes(t, func(_ context.Context, d any) error {
		if _, ok := d.(*hook.GetPayload); ok {
			return errors.New("scope unavailable")
		}
		return nil
	})
	mustErr(t, errOnly(notes.UpsertOne(WithReadHooks(context.Background()), M{"id": "n2", "body": "OVERWRITTEN"})))
	eq(t, noteBody(t, notes.DB, "n2"), "B-NOTE-SECRET")
}

func TestElevationReplacesItsSet(t *testing.T) {
	ctx := WithElevation(WithElevation(context.Background(), "a"), "b")
	eq(t, elevated(ctx, "a"), false)
	eq(t, elevated(ctx, "b"), true)
	eq(t, elevated(WithoutElevation(ctx), "b"), false)
}

func TestCascadeChildHookErrorHidesReadBack(t *testing.T) {
	ch, _ := hookScopedNotesHandler(t)
	failing := errHook(hook.BeforeList, "scope unavailable")
	failing.RegisterHook(hook.BeforeGet, func(context.Context, any) error { return errors.New("scope unavailable") })
	ch.ChildHooks = onlyChild("notes", failing)
	rec := sendPosts(ch, http.MethodPost, "/posts", "", `{"title":"t","notes":[{"status":"published","body":"SECRET"}]}`)
	wantStatus(t, rec, http.StatusCreated)
	wantLacks(t, rec.Body.String(), "SECRET")
}

func TestServerWritesSkipBeforeGetScope(t *testing.T) {
	notes := hookScopedNotes(t, teamScope("a"))
	mustNoErr(t, errOnly(notes.UpdateOne(WithServerWrites(WithReadHooks(context.Background())), "n2", M{"body": "SERVER"})))
	eq(t, noteBody(t, notes.DB, "n2"), "SERVER")
}

// --- Section 11: TypedQuery read hooks ---

type maskedRow struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

func failingHookHandler(t *testing.T, chain hook.HookType) *CrudHandler {
	t.Helper()
	ch := maskedRowHandler(t, chain)
	ch.Hooks = errHook(chain, "hook refused")
	return ch
}

func TestTypedFindRunsAfterList(t *testing.T) {
	rows := mustVal(NewTypedQuery[maskedRow](maskedRowHandler(t, hook.AfterList)).Find(WithReadHooks(context.Background())))(t)
	eq(t, len(rows), 1)
	eq(t, rows[0].Secret, "***")
}

func TestTypedFirstRunsAfterGet(t *testing.T) {
	eq(t, mustVal(NewTypedQuery[maskedRow](maskedRowHandler(t, hook.AfterGet)).First(WithReadHooks(context.Background())))(t).Secret, "***")
}

func TestTypedFirstPreservesLimitDuringAfterGet(t *testing.T) {
	ch, _ := covItems(t, nil, 4)
	q := NewTypedQuery[sweepItem](ch).Offset(1).Limit(2)
	var page []*sweepItem
	ch.Hooks = regHook(hook.AfterGet, func(ctx context.Context, _ any) error { var err error; page, err = q.Find(ctx); return err })
	eq(t, mustVal(q.First(WithReadHooks(t.Context())))(t).ID, "b")
	eq(t, fmt.Sprintf("%d %s %s", len(page), page[0].ID, page[1].ID), "2 b c")
}

func TestTypedReadWithoutOptInIsRaw(t *testing.T) {
	rows := mustVal(NewTypedQuery[maskedRow](maskedRowHandler(t, hook.AfterList)).Find(context.Background()))(t)
	eq(t, len(rows), 1)
	eq(t, rows[0].Secret, "stored-secret")
	eq(t, mustVal(NewTypedQuery[maskedRow](maskedRowHandler(t, hook.AfterGet)).First(context.Background()))(t).Secret, "stored-secret")
}

func TestTypedFindPropagatesHookError(t *testing.T) {
	mustErr(t, errOnly(NewTypedQuery[maskedRow](failingHookHandler(t, hook.AfterList)).Find(WithReadHooks(context.Background()))))
}
func TestTypedFirstPropagatesHookError(t *testing.T) {
	mustErr(t, errOnly(NewTypedQuery[maskedRow](failingHookHandler(t, hook.AfterGet)).First(WithReadHooks(context.Background()))))
}
func TestTypedFirstNoRows(t *testing.T) {
	wantErrIs(t, errOnly(NewTypedQuery[maskedRow](maskedRowHandler(t, hook.AfterGet)).Where(entity.NewStringColumn("id").Eq("nope")).First(context.Background())), sql.ErrNoRows)
}

// --- Section 12: Write read-back hook scope & response hooks ---

func TestWriteResponseRunsBeforeGetScope(t *testing.T) {
	cases := []struct {
		name, method, target, body string
		path                       map[string]string
		h                          func(*CrudHandler) http.HandlerFunc
	}{
		{"update", http.MethodPatch, "/notes/n1", `{"team_id":"b","body":"B-NOTE-SECRET"}`, map[string]string{"id": "n1"}, (*CrudHandler).Update},
		{"create", http.MethodPost, "/notes", `{"id":"n9","team_id":"b","body":"B-NOTE-SECRET"}`, nil, (*CrudHandler).Create},
		{"batch update", http.MethodPatch, "/notes/_batch", `{"items":[{"id":"n1","team_id":"b","body":"B-NOTE-SECRET"}]}`, nil, (*CrudHandler).BatchUpdate},
		{"batch create", http.MethodPost, "/notes/_batch", `{"items":[{"id":"n9","team_id":"b","body":"B-NOTE-SECRET"}]}`, nil, (*CrudHandler).BatchCreate},
	}
	for _, w := range cases {
		t.Run(w.name, func(t *testing.T) {
			notes := hookScopedNotes(t, teamScope("a"))
			code, _ := serveWrite(t, notes.Get(), http.MethodGet, "/notes/n2", "", map[string]string{"id": "n2"})
			eq(t, code, http.StatusNotFound)
			code, body := serveWrite(t, w.h(notes), w.method, w.target, w.body, w.path)
			eq(t, code/100, 2)
			wantLacks(t, body, "B-NOTE-SECRET", "team_id")
		})
	}
}

func TestWriteResponseKeepsInScopeRow(t *testing.T) {
	code, body := serveWrite(t, hookScopedNotes(t, teamScope("a")).Update(), http.MethodPatch, "/notes/n1", `{"body":"A-EDITED"}`, map[string]string{"id": "n1"})
	eq(t, code, http.StatusOK)
	wantHas(t, body, "A-EDITED", "team_id")
}

func TestWriteResponseUnscopedHookKeepsRow(t *testing.T) {
	code, body := serveWrite(t, hookScopedNotes(t, func(context.Context, any) error { return nil }).Update(), http.MethodPatch, "/notes/n2", `{"body":"B-EDITED"}`, map[string]string{"id": "n2"})
	eq(t, code, http.StatusOK)
	wantHas(t, body, "B-EDITED")
}

func TestGetScopeHidesKeylessRow(t *testing.T) {
	eq(t, hookScopedNotes(t, teamScope("a")).getScopeHidesRow(httptest.NewRequest(http.MethodPatch, "/notes/n1", nil), M{"body": "A-NOTE"}), true)
}

func TestWriteResponseHookErrorHidesRow(t *testing.T) {
	code, body := serveWrite(t, hookScopedNotes(t, func(context.Context, any) error { return errors.New("no read") }).Create(), http.MethodPost, "/notes", `{"id":"n9","team_id":"a","body":"A-EDITED"}`, nil)
	eq(t, code, http.StatusCreated)
	wantLacks(t, body, "A-EDITED")
}

func TestTransitionResponseRunsBeforeGetScope(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE tickets (id TEXT PRIMARY KEY, team_id TEXT, body TEXT, status TEXT NOT NULL DEFAULT 'draft')`, `INSERT INTO tickets (id, team_id, body) VALUES ('k1', 'b', 'B-TICKET-SECRET')`)
	ent := pubEnt("tickets", []schema.Field{strField("team_id"), strField("body"), {Name: "status", Type: schema.Enum, Values: []string{"draft", "open"}, Default: "draft"}}, func(c *entity.EntityConfig) {
		c.States = &entity.StatesConfig{Field: "status", Initial: []string{"draft"}, Transitions: []entity.Transition{{Key: "send", From: []string{"draft"}, To: "open"}}}
	})
	ch := snakeHandler(ent, db)
	ch.Hooks = regHook(hook.BeforeGet, func(_ context.Context, d any) error {
		d.(*hook.GetPayload).AddWhere("status = $1", "draft")
		return nil
	})
	code, body := serveWrite(t, ch.Transition(), http.MethodPost, "/tickets/k1/transitions/send", "", map[string]string{"id": "k1", "key": "send"})
	eq(t, code/100, 2)
	wantLacks(t, body, "B-TICKET-SECRET")
}

func setupWriteHookHandler(t *testing.T, hooks *hook.HookRegistry, sqls ...string) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openTestDB(t, append([]string{`CREATE TABLE cards (id TEXT PRIMARY KEY, label TEXT, number TEXT)`}, sqls...)...)
	ch := snakeHandler(pubEnt("cards", []schema.Field{strField("label"), {Name: "number", Type: schema.String, NoQuery: true}}), db)
	ch.Hooks = hooks
	return ch, db
}

func maskNumberHook() *hook.HookRegistry {
	return regHook(hook.AfterGet, func(_ context.Context, d any) error {
		if p := d.(*hook.GetPayload); p.Result != nil && p.Result["number"] != nil {
			p.Result["number"] = "****1111"
		}
		return nil
	})
}

func wantDegradedBatch(t *testing.T, code int, body string, wantCount int) {
	t.Helper()
	eq(t, code == http.StatusInternalServerError, false)
	wantLacks(t, body, "4111111111111111")
	resp := decodeBodyJSON[struct {
		Committed bool               `json:"committed"`
		Results   []struct{ Data M } `json:"results"`
	}](t, body)
	eq(t, resp.Committed, true)
	eq(t, len(resp.Results), wantCount)
	for _, r := range resp.Results {
		eq(t, len(r.Data) == 1 && r.Data["id"] != nil, true)
	}
}

func wantRolledBackBatch(t *testing.T, code int, body string, hookCalls int) {
	t.Helper()
	eq(t, code == http.StatusInternalServerError, false)
	wantHas(t, body, `"committed":false`)
	eq(t, hookCalls, 0)
}

func TestCreateResponseRunsAfterGet(t *testing.T) {
	ch, _ := setupWriteHookHandler(t, maskNumberHook())
	code, body := doJSON(t, ch.Create(), http.MethodPost, "/cards", `{"label":"Visa","number":"4111111111111111"}`)
	eq(t, code, http.StatusCreated)
	wantLacks(t, body, "4111111111111111")
	wantHas(t, body, "****1111")
}

func TestCreateDegradesToIDWhenTheHookFails(t *testing.T) {
	ch, db := setupWriteHookHandler(t, errHook(hook.AfterGet, "redactor unavailable"))
	code, body := doJSON(t, ch.Create(), http.MethodPost, "/cards", `{"label":"Visa","number":"4111111111111111"}`)
	eq(t, code, http.StatusCreated)
	wantLacks(t, body, "4111111111111111")
	data := decodeSingleResponse(t, []byte(body))
	eq(t, len(data) == 1 && data["id"] != nil, true)
	eq(t, rowCount(t, db, "cards"), 1)
}

func TestUpdateDegradesToIDWhenTheHookFails(t *testing.T) {
	ch, db := setupWriteHookHandler(t, errHook(hook.AfterGet, "redactor unavailable"), `INSERT INTO cards (id, label, number) VALUES ('c1','Visa','4111111111111111')`)
	code, body := serveWrite(t, ch.Update(), http.MethodPut, "/cards/c1", `{"label":"Visa Gold"}`, map[string]string{"id": "c1"})
	eq(t, code, http.StatusOK)
	wantLacks(t, body, "4111111111111111")
	eq(t, queryStr(t, db, `SELECT label FROM cards WHERE id='c1'`), "Visa Gold")
}

func TestBatchCreateRedactsEachItem(t *testing.T) {
	ch, _ := setupWriteHookHandler(t, maskNumberHook())
	code, body := doJSON(t, ch.BatchCreate(), http.MethodPost, "/cards/_batch", `{"items":[{"label":"A","number":"4111111111111111"},{"label":"B","number":"4222222222222222"}]}`)
	eq(t, code, http.StatusOK)
	wantLacks(t, body, "4111111111111111", "4222222222222222")
}

func TestBatchCreateDegradesToIDsWhenTheHookFails(t *testing.T) {
	ch, db := setupWriteHookHandler(t, errHook(hook.AfterGet, "redactor unavailable"))
	code, body := doJSON(t, ch.BatchCreate(), http.MethodPost, "/cards/_batch", `{"items":[{"label":"A","number":"4111111111111111"},{"label":"B","number":"4222222222222222"}]}`)
	wantDegradedBatch(t, code, body, 2)
	eq(t, rowCount(t, db, "cards"), 2)
}

func TestBatchRollbackKeepsThePerItemReport(t *testing.T) {
	hookCalls := 0
	ch, db := setupWriteHookHandler(t, regHook(hook.AfterGet, func(context.Context, any) error { hookCalls++; return errors.New("redactor unavailable") }), `CREATE UNIQUE INDEX cards_label ON cards(label)`)
	code, body := doJSON(t, ch.BatchCreate(), http.MethodPost, "/cards/_batch", `{"items":[{"label":"A","number":"1"},{"label":"A","number":"2"}]}`)
	wantRolledBackBatch(t, code, body, hookCalls)
	eq(t, rowCount(t, db, "cards"), 0)
}

func TestBatchUpdateRedactsEachItem(t *testing.T) {
	ch, _ := setupWriteHookHandler(t, maskNumberHook(), `INSERT INTO cards (id, label, number) VALUES ('c1','A','4111111111111111')`)
	code, body := doJSON(t, ch.BatchUpdate(), http.MethodPatch, "/cards/_batch", `{"items":[{"id":"c1","label":"A2"}]}`)
	eq(t, code, http.StatusOK)
	wantLacks(t, body, "4111111111111111")
}

func TestBatchUpdateDegradesToIDsWhenTheHookFails(t *testing.T) {
	ch, db := setupWriteHookHandler(t, errHook(hook.AfterGet, "redactor unavailable"), `INSERT INTO cards (id, label, number) VALUES ('c1','A','4111111111111111'),('c2','B','4222222222222222')`)
	code, body := doJSON(t, ch.BatchUpdate(), http.MethodPatch, "/cards/_batch", `{"items":[{"id":"c1","label":"A2"},{"id":"c2","label":"B2"}]}`)
	wantDegradedBatch(t, code, body, 2)
	eq(t, queryStr(t, db, `SELECT label FROM cards WHERE id='c1'`), "A2")
}

func TestBatchUpdateRollbackSkipsTheResponseHook(t *testing.T) {
	hookCalls := 0
	ch, db := setupWriteHookHandler(t, regHook(hook.AfterGet, func(context.Context, any) error { hookCalls++; return nil }), `INSERT INTO cards (id, label, number) VALUES ('c1','A','1'),('c2','B','2')`, `CREATE UNIQUE INDEX cards_label ON cards(label)`)
	code, body := doJSON(t, ch.BatchUpdate(), http.MethodPatch, "/cards/_batch", `{"items":[{"id":"c1","label":"X"},{"id":"c2","label":"X"}]}`)
	wantRolledBackBatch(t, code, body, hookCalls)
	eq(t, queryStr(t, db, `SELECT label FROM cards WHERE id='c1'`), "A")
}

const trashedTS = "2026-01-01T00:00:00Z"

func setupSoftDeleteWorld(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := scopedEntity("invoices", "user_id", false, true, strField("title"))
	cfg.Fields = []schema.Field{strField("user_id", true), strField("title")}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE invoices (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, deleted_at TEXT)`)
	installOwnerExtractor(t)
	ch.Hooks = hook.NewHookRegistry()
	return ch, db
}

func seedInvoice(t *testing.T, db *sql.DB, id, user, deletedAt any) {
	t.Helper()
	mustExec(t, db, `INSERT INTO invoices (id, user_id, title, deleted_at) VALUES (?, ?, ?, ?)`, id, user, "row "+id.(string), deletedAt)
}

func rowDeletedAt(t *testing.T, db *sql.DB, table, id string) (isNull bool) {
	t.Helper()
	var deleted sql.NullString
	mustNoErr(t, db.QueryRow(`SELECT deleted_at FROM `+table+` WHERE id = ?`, id).Scan(&deleted))
	return !deleted.Valid
}

func w2WantErrIs(t testing.TB, err, target error, label string) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("%s = %v, want %v", label, err, target)
	}
}

func assertStillTrashed(t *testing.T, db *sql.DB, table, id string) {
	t.Helper()
	if rowDeletedAt(t, db, table, id) {
		t.Fatalf("%s/%s unexpectedly cleared deleted_at", table, id)
	}
}

func w2RowCount(t testing.TB, db *sql.DB, table, where string, want int) {
	t.Helper()
	if got := rowCount(t, db, table, where); got != want {
		t.Fatalf("%s (%s) count = %d, want %d", table, where, got, want)
	}
}

func setupTenantSoftDelete(t *testing.T, table string) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := newTestHandler(t, scopedEntity(table, "", true, true, strField("title")),
		`CREATE TABLE `+table+` (id TEXT PRIMARY KEY, tenant_id TEXT, title TEXT, deleted_at TEXT)`)
	seedRows(t, db, table, []map[string]any{{"id": "t2row", "tenant_id": "t2", "deleted_at": trashedTS}})
	return ch, db
}

func setupSoftDeleteTasks(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := scopedEntity("tasks", "user_id", false, true, strField("title"))
	cfg.Fields = []schema.Field{strField("user_id", true), strField("title")}
	return newTestHandler(t, cfg, `CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, deleted_at TEXT)`)
}

func setupSoftDeletePublicAnnouncements(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := scopedEntity("announcements", "", false, true, strField("title"))
	cfg.Exposure = &entity.ExposureConfig{Public: true}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE announcements (id TEXT PRIMARY KEY, title TEXT, deleted_at TEXT)`)
	seedRows(t, db, "announcements", []map[string]any{{"id": "ann-1", "title": "deleted announcement", "deleted_at": "2024-01-01T00:00:00Z"}})
	return ch, db
}

func subscribeRecordID(bus *event.EventBus, kind string) (<-chan string, func()) {
	ch := make(chan string, 1)
	cancel := bus.Subscribe(kind, func(_ context.Context, ev event.Event) error {
		if d, ok := ev.Data.(map[string]any); ok {
			if m, _ := d[eventKeyRecord].(map[string]any); m != nil {
				ch <- m["id"].(string)
			}
		}
		return nil
	})
	return ch, cancel
}

func expectEventID(t *testing.T, ch <-chan string, want, name string) {
	t.Helper()
	select {
	case id := <-ch:
		if id != want {
			t.Fatalf("%s carried id %q, want %q", name, id, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("%s event not emitted", name)
	}
}

func TestRestoreDenialWrapsErrForbidden(t *testing.T) {
	ctx := access.WithRoles(access.WithPolicy(ctxWithUser("alice"), access.NewRolePolicy()), []string{"member"})

	restore, db := setupSoftDeleteWorld(t)
	restore.Entity.Config.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Update: "invoices:write"}}
	seedInvoice(t, db, "locked", "alice", trashedTS)
	w2WantErrIs(t, restore.RestoreOne(ctx, "locked"), ErrForbidden, "denied restore")
	assertStillTrashed(t, db, "invoices", "locked")

	purge, pdb := setupSoftDeleteWorld(t)
	purge.Entity.Config.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Delete: "invoices:delete"}}
	seedInvoice(t, pdb, "gone", "alice", trashedTS)
	w2WantErrIs(t, purge.PurgeOne(ctx, "gone"), ErrForbidden, "denied purge")
	w2RowCount(t, pdb, "invoices", "id = 'gone'", 1)
}

func TestCrossOwnerReadCannotRestoreForeign(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	ch.Entity.Config.Scope.CrossOwnerRead = "invoices:read:all"
	seedInvoice(t, db, "a1", "alice", trashedTS)
	seedInvoice(t, db, "a2", "alice", nil)
	hookRan := false
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(_ context.Context, _ any) error { hookRan = true; return nil })
	ctx := withPermission(ctxWithUser("bob"), "invoices:read:all")

	row, err := ch.GetOne(ctx, "a2", nil)
	mustNoErr(t, err)
	if row["user_id"] != "alice" {
		t.Fatalf("control read %v, want alice's row", row)
	}
	w2WantErrIs(t, ch.RestoreOne(ctx, "a1"), errNotFound, "SECURITY: cross-owner read restore foreign")
	if hookRan {
		t.Fatal("SECURITY: update hooks ran for a foreign trashed row")
	}
	assertStillTrashed(t, db, "invoices", "a1")
}

func TestCrossOwnerReadCannotPurgeForeign(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	ch.Entity.Config.Scope.CrossOwnerRead = "invoices:read:all"
	seedInvoice(t, db, "a1", "alice", trashedTS)
	ctx := withPermission(ctxWithUser("bob"), "invoices:read:all")
	w2WantErrIs(t, ch.PurgeOne(ctx, "a1"), errNotFound, "SECURITY: cross-owner read purge foreign")
	w2RowCount(t, db, "invoices", "id = 'a1'", 1)
}

func TestRestoreOneClearsDeletedAt(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "a1", "alice", trashedTS)
	mustNoErr(t, ch.RestoreOne(ctxWithUser("alice"), "a1"))
	if !rowDeletedAt(t, db, "invoices", "a1") {
		t.Fatal("deleted_at not cleared")
	}
	rows, err := ch.ListAll(ctxWithUser("alice"), ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 1 || rows[0]["id"] != "a1" {
		t.Fatalf("restored row not listed: %v", rows)
	}
}

func TestRestoreOneOwnerIsolation(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "a1", "alice", trashedTS)
	w2WantErrIs(t, ch.RestoreOne(ctxWithUser("bob"), "a1"), errNotFound, "SECURITY: bob restoring alice's row")
	assertStillTrashed(t, db, "invoices", "a1")
}

func TestRestoreOneTenantIsolation(t *testing.T) {
	ch, db := setupTenantSoftDelete(t, "tdocs")
	w2WantErrIs(t, ch.RestoreOne(tenant.SetTenantID(context.Background(), "t1"), "t2row"), errNotFound, "SECURITY: cross-tenant restore")
	assertStillTrashed(t, db, "tdocs", "t2row")
}

func TestRestoreOneNotDeletedRefused(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "live", "alice", nil)
	w2WantErrIs(t, ch.RestoreOne(ctxWithUser("alice"), "live"), ErrNotSoftDeleted, "restoring live row")
}

func TestRestoreOneUnknownIdNotFound(t *testing.T) {
	ch, _ := setupSoftDeleteWorld(t)
	w2WantErrIs(t, ch.RestoreOne(ctxWithUser("alice"), "nope"), errNotFound, "unknown id")
}

func TestRestoreOneRefusesWithoutSoftDelete(t *testing.T) {
	ch, _ := setupOwnerScopedHandler(t)
	w2WantErrIs(t, ch.RestoreOne(ctxWithUser("alice"), "log-a1"), ErrNoSoftDelete, "restore without soft delete")
	w2WantErrIs(t, ch.PurgeOne(ctxWithUser("alice"), "log-a1"), ErrNoSoftDelete, "purge without soft delete")
}

func TestRestoreOneDeciderDeny(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	ch.Entity.Config.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Update: "invoices:write"}}
	seedInvoice(t, db, "locked", "alice", trashedTS)
	ctx := access.WithDecider(withPermission(ctxWithUser("alice"), "invoices:write"),
		func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
			if ref.ID == "locked" {
				return access.DecisionDeny
			}
			return access.DecisionAbstain
		})
	mustErr(t, ch.RestoreOne(ctx, "locked"))
	assertStillTrashed(t, db, "invoices", "locked")
	seedInvoice(t, db, "free", "alice", trashedTS)
	mustNoErr(t, ch.RestoreOne(ctx, "free"))
}

func TestRestoreOneHooksAuditOpAndEvent(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "a1", "alice", trashedTS)
	ch.Events = event.NewEventBus()
	var before, after, auditOp, preImageDeleted bool
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(_ context.Context, _ any) error { before = true; return nil })
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
		after = true
		auditOp = AuditOperationFor(ctx, "invoices", "a1") == "restore"
		pre := AuditPreImageFromContext(ctx)
		preImageDeleted = pre != nil && pre["deleted_at"] != nil
		return nil
	})
	updated, cancel := subscribeRecordID(ch.Events, event.EntityUpdated)
	defer cancel()
	mustNoErr(t, ch.RestoreOne(ctxWithUser("alice"), "a1"))
	if !before || !after || !auditOp || !preImageDeleted {
		t.Fatalf("restore hooks/audit failed: before=%v after=%v auditOp=%v preImageDeleted=%v", before, after, auditOp, preImageDeleted)
	}
	expectEventID(t, updated, "a1", "entity.updated")
}

func TestPurgeOneRefusesLiveRow(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "live", "alice", nil)
	w2WantErrIs(t, ch.PurgeOne(ctxWithUser("alice"), "live"), ErrNotSoftDeleted, "purging live row")
	w2RowCount(t, db, "invoices", "id = 'live'", 1)
}

func TestPurgeOneRemovesTrashedRow(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "gone", "alice", trashedTS)
	mustNoErr(t, ch.PurgeOne(ctxWithUser("alice"), "gone"))
	w2RowCount(t, db, "invoices", "id = 'gone'", 0)
}

func TestPurgeOneOwnerIsolation(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "a1", "alice", trashedTS)
	w2WantErrIs(t, ch.PurgeOne(ctxWithUser("bob"), "a1"), errNotFound, "SECURITY: bob purging alice's row")
	w2RowCount(t, db, "invoices", "id = 'a1'", 1)
}

func TestPurgeOneTenantIsolation(t *testing.T) {
	ch, db := setupTenantSoftDelete(t, "tdocs2")
	w2WantErrIs(t, ch.PurgeOne(tenant.SetTenantID(context.Background(), "t1"), "t2row"), errNotFound, "SECURITY: cross-tenant purge")
	w2RowCount(t, db, "tdocs2", "", 1)
}

func TestPurgeOneDeciderDeny(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	ch.Entity.Config.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Delete: "invoices:delete"}}
	seedInvoice(t, db, "locked", "alice", trashedTS)
	ctx := access.WithDecider(withPermission(ctxWithUser("alice"), "invoices:delete"),
		func(_ context.Context, _ []string, _ access.Permission, _ access.Ref) access.Decision {
			return access.DecisionDeny
		})
	mustErr(t, ch.PurgeOne(ctx, "locked"))
	w2RowCount(t, db, "invoices", "id = 'locked'", 1)
}

func TestPurgeOneHooksAuditOpAndEvent(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "gone", "alice", trashedTS)
	ch.Events = event.NewEventBus()
	var before, after, auditOp bool
	ch.Hooks.RegisterHook(hook.BeforeDelete, func(_ context.Context, _ any) error { before = true; return nil })
	ch.Hooks.RegisterHook(hook.AfterDelete, func(ctx context.Context, _ any) error {
		after = true
		auditOp = AuditOperationFor(ctx, "invoices", "gone") == "purge"
		return nil
	})
	deleted, cancel := subscribeRecordID(ch.Events, event.EntityDeleted)
	defer cancel()
	mustNoErr(t, ch.PurgeOne(ctxWithUser("alice"), "gone"))
	if !before || !after || !auditOp {
		t.Fatalf("purge hooks/audit failed: before=%v after=%v auditOp=%v", before, after, auditOp)
	}
	expectEventID(t, deleted, "gone", "entity.deleted")
}

func TestPurgeOneResultInvisible(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "gone", "alice", trashedTS)
	mustNoErr(t, ch.PurgeOne(ctxWithUser("alice"), "gone"))
	w2RowCount(t, db, "invoices", "", 0)
}

func TestRestoreOneWithTimestamps(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT, created_at TEXT, updated_at TEXT, deleted_at TEXT)`,
		`INSERT INTO notes (id, title, deleted_at) VALUES ('n1', 'x', '2026-01-01T00:00:00Z')`)
	ent := entity.Define("notes", entity.EntityConfig{
		Name: "notes", Table: "notes", Scope: &entity.ScopeConfig{SoftDelete: true}, Fields: []schema.Field{strField("title")},
	})
	ent.SetDB(db)
	mustNoErr(t, NewCrudHandler(ent, db).WithJSONCase(CaseSnake).RestoreOne(context.Background(), "n1"))
	if !rowDeletedAt(t, db, "notes", "n1") {
		t.Fatal("deleted_at not cleared")
	}
	var updated sql.NullString
	mustNoErr(t, db.QueryRow(`SELECT updated_at FROM notes WHERE id = 'n1'`).Scan(&updated))
	if !updated.Valid {
		t.Fatal("updated_at not set on restore")
	}
}

func TestSoftDelete_PublicListDoesNotExposeDeletedRecords(t *testing.T) {
	ch, _ := setupSoftDeletePublicAnnouncements(t)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/announcements?trashed=true", nil)
	wantStatus(t, rec, http.StatusOK)
	assertBodyNotContains(t, rec, "deleted announcement", "softdelete", "anonymous caller retrieved deleted rows via ?trashed=true")
	if resp := decodeListResponse(t, rec.Body.String()); resp.Total != 0 {
		t.Fatalf("SECURITY: [softdelete] trashed=true public list returned total=%d", resp.Total)
	}
}

func TestSoftDelete_PublicGetWithTrashedReturnsNotFound(t *testing.T) {
	ch, _ := setupSoftDeletePublicAnnouncements(t)
	rec := doHTTP(t, ch.Get(), http.MethodGet, "/announcements/ann-1?trashed=true", nil, withPathID("ann-1"))
	assertStatus(t, rec, http.StatusNotFound, "softdelete", "anonymous caller fetched soft-deleted public record via GET ?trashed=true")
	assertBodyNotContains(t, rec, "deleted announcement", "softdelete", "anonymous caller fetched soft-deleted public record")
}

func TestSoftDelete_PublicPagedListDoesNotExposeDeletedRecords(t *testing.T) {
	for _, tc := range []struct{ name, path, attack string }{
		{"stream", "/announcements?trashed=true&stream=true&limit=100000", "stream=true bypassed soft-delete visibility controls"},
		{"cursor", "/announcements?trashed=true&cursor=", "anonymous caller paged through deleted rows via ?trashed=true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, _ := setupSoftDeletePublicAnnouncements(t)
			rec := doHTTP(t, ch.List(), http.MethodGet, tc.path, nil)
			wantStatus(t, rec, http.StatusOK)
			assertBodyNotContains(t, rec, "deleted announcement", "softdelete", tc.attack)
		})
	}
}

func TestSoftDelete_IncludeHidesDeletedRelatedRows(t *testing.T) {
	postCfg := entity.EntityConfig{
		Name: "posts", Table: "posts", Fields: []schema.Field{strField("title")},
		Relations: []entity.Relation{entity.HasMany("comments", "comments", "post_id")},
	}.WithTimestamps(false)
	commentCfg := scopedEntity("comments", "", false, true, strField("post_id", true), strField("body"))
	handlers, _, db := newGraphHandlers(t, []entity.EntityConfig{postCfg, commentCfg},
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT NOT NULL, body TEXT, deleted_at TEXT)`)
	seedRows(t, db, "posts", []map[string]any{{"id": "p1", "title": "post"}})
	seedRows(t, db, "comments", []map[string]any{
		{"id": "c-live", "post_id": "p1", "body": "live comment", "deleted_at": nil},
		{"id": "c-dead", "post_id": "p1", "body": "deleted comment", "deleted_at": "2024-01-01T00:00:00Z"},
	})
	rr := doHTTP(t, handlers["posts"].List(), http.MethodGet, "/posts?include=comments", nil, asUser("u1"))
	wantStatus(t, rr, http.StatusOK)
	assertBodyNotContains(t, rr, "deleted comment", "softdelete", "include=comments leaked a soft-deleted related row")
	if !strings.Contains(rr.Body.String(), "live comment") {
		t.Errorf("include dropped live comment: %s", rr.Body.String())
	}
}

func TestSoftDelete_UnauthenticatedTrashedListRejected(t *testing.T) {
	ch, db := setupSoftDeleteTasks(t)
	seedRows(t, db, "tasks", []map[string]any{{"id": "task-1", "user_id": "alice", "title": "deleted task", "deleted_at": "2024-01-01T00:00:00Z"}})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/tasks?trashed=true", nil)
	assertStatus(t, rr, http.StatusUnauthorized, "softdelete", "anonymous user accesses trashed records via ?trashed=true")
	assertBodyNotContains(t, rr, "deleted task", "softdelete", "trashed records leaked to unauthenticated user")
}

func TestSoftDelete_CrossUserTrashedAccessRejected(t *testing.T) {
	ch, db := setupSoftDeleteTasks(t)
	seedRows(t, db, "tasks", []map[string]any{
		{"id": "task-bob", "user_id": "bob", "title": "bob's deleted secret", "deleted_at": "2024-01-01T00:00:00Z"},
		{"id": "task-alice", "user_id": "alice", "title": "alice's active task", "deleted_at": ""},
	})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/tasks?trashed=true", nil, asUser("alice"))
	assertBodyNotContains(t, rr, "bob's deleted secret", "softdelete", "cross-user access to trashed records via ?trashed=true")
}

func TestSoftDelete_ForceDeleteScopedToOwner(t *testing.T) {
	ch, db := setupSoftDeleteTasks(t)
	seedRows(t, db, "tasks", []map[string]any{{"id": "task-bob", "user_id": "bob", "title": "bob data", "deleted_at": "2024-01-01T00:00:00Z"}})
	rr := doHTTP(t, ch.Delete(), http.MethodDelete, "/tasks/task-bob?force=true", nil, asUser("alice"), withPathID("task-bob"))
	assertStatus(t, rr, http.StatusNotFound, "softdelete", "cross-user force-delete of soft-deleted record")
	w2RowCount(t, db, "tasks", "id = 'task-bob'", 1)
}

func TestSoftDeleteStoresCanonicalTimestampLayout(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE docs (id TEXT PRIMARY KEY, title TEXT, deleted_at TIMESTAMP); INSERT INTO docs (id, title) VALUES ('d1', 'One'), ('d2', 'Two')`)
	ent := entity.Define("docs", entity.EntityConfig{
		Table: "docs", Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{strField("id"), strField("title"), {Name: "deleted_at", Type: schema.Timestamp}},
	}.WithTimestamps(false))
	ch := NewCrudHandler(ent, db)
	mustNoErr(t, ch.doDelete(context.Background(), httptest.NewRequest("DELETE", "/docs/d1", nil), "d1"))
	type docRow struct {
		ID string `json:"id"`
	}
	if n, err := NewTypedQuery[docRow](ch).Where(entity.NewStringColumn("id").Eq("d2")).DeleteAll(context.Background()); err != nil || n != 1 {
		t.Fatalf("DeleteAll = (%d, %v), want (1, nil)", n, err)
	}
	for _, id := range []string{"d1", "d2"} {
		var raw string
		mustNoErr(t, db.QueryRow(`SELECT deleted_at || '' FROM docs WHERE id = ?`, id).Scan(&raw))
		if parsed, err := time.Parse(schema.TimestampLayout, raw); err != nil || schema.FormatTimestamp(parsed) != raw {
			t.Errorf("%s deleted_at = %q, want canonical UTC TimestampLayout (%s): %v", id, raw, schema.TimestampLayout, err)
		}
	}
}
