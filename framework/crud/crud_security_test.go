package crud

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// --- Cross-worker shared helpers (exact signatures preserved) ---

func setupCamelDocsHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE reddocs (id TEXT PRIMARY KEY, body_text TEXT)`)
	ent := entity.Define("reddocs", entity.EntityConfig{
		Table: "reddocs", Fields: []schema.Field{strField("body_text")},
	}.WithTimestamps(false))
	ent.SetDB(db)
	return NewCrudHandler(ent, db).WithJSONCase(CaseCamel), db
}

func setupTenantInProcHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, dbc := newTestHandler(t, scopedEntity("docs", "", true, false, strField("tenant_id"), strField("title")),
		`CREATE TABLE docs (id TEXT PRIMARY KEY, tenant_id TEXT, title TEXT)`)
	seedRows(t, dbc, "docs", []map[string]any{
		{"id": "doc-a", "tenant_id": "tenant-a", "title": "Alpha"},
		{"id": "doc-b", "tenant_id": "tenant-b", "title": "Beta"},
	})
	return ch, dbc
}

func setupOwnerReadInProcHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, dbc := newTestHandler(t, scopedEntity("onotes", "user_id", false, false, strField("title")),
		`CREATE TABLE onotes (id TEXT PRIMARY KEY, user_id TEXT, title TEXT)`)
	seedRows(t, dbc, "onotes", []map[string]any{
		{"id": "note-a", "user_id": "alice", "title": "Alpha"},
		{"id": "note-b", "user_id": "bob", "title": "Beta"},
	})
	return ch, dbc
}

type capturingDecider struct {
	cap  access.Permission
	ref  access.Ref
	seen bool
	ret  access.Decision
}

func (c *capturingDecider) fn(_ context.Context, _ []string, capability access.Permission, resource access.Ref) access.Decision {
	c.cap, c.ref, c.seen = capability, resource, true
	return c.ret
}

func reqWithDecider(r *http.Request, d access.Decider) *http.Request {
	return r.WithContext(access.WithDecider(r.Context(), d))
}

func noteBody(t *testing.T, ex DBExecutor, id string) string {
	t.Helper()
	var body sql.NullString
	err := ex.QueryRowContext(context.Background(), `SELECT body FROM notes WHERE id = ?`, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "<gone>"
	}
	mustNoErr(t, err)
	return body.String
}

func setupNoQueryRelated(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	hs, _, dbc := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "nq_authors", Table: "nq_authors", Fields: []schema.Field{strField("name"), {Name: "secret", Type: schema.String, NoQuery: true}}}.WithTimestamps(false),
		entity.EntityConfig{Name: "nq_posts", Table: "nq_posts", Fields: []schema.Field{strField("title"), strField("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "nq_authors", "author_id")}}.WithTimestamps(false),
	},
		`CREATE TABLE nq_authors (id TEXT PRIMARY KEY, name TEXT, secret TEXT)`,
		`CREATE TABLE nq_posts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`,
		`INSERT INTO nq_authors (id, name, secret) VALUES ('a1','alice','SECRET-042')`,
		`INSERT INTO nq_posts (id, title, author_id) VALUES ('p1','hello','a1')`)
	return hs["nq_posts"], dbc
}

func setupPermissionedHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := entity.EntityConfig{
		Name: "docs", Table: "docs", Fields: []schema.Field{strField("body")},
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "docs:read", Create: "docs:write", Update: "docs:write", Delete: "docs:delete"}},
	}.WithTimestamps(false)
	return newTestHandler(t, cfg, `CREATE TABLE docs (id TEXT PRIMARY KEY, body TEXT)`)
}

func grantReq(r *http.Request, perms ...access.Permission) *http.Request {
	policy := access.NewRolePolicy()
	policy.Grant("member", perms...)
	return r.WithContext(access.WithRoles(access.WithPolicy(r.Context(), policy), []string{"member"}))
}

func setupRedactedHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := entity.EntityConfig{
		Name: "redacted_notes", Table: "redacted_notes",
		Fields: []schema.Field{strField("owner", true), {Name: "body", Type: schema.String, NoQuery: true}},
	}.WithTimestamps(false)
	ch, dbc := newTestHandler(t, cfg, `CREATE TABLE redacted_notes (id TEXT PRIMARY KEY, owner TEXT NOT NULL, body TEXT)`)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.ListPayload); ok {
			for i := range p.Results {
				p.Results[i]["body"] = "REDACTED"
			}
		}
		return nil
	})
	return ch, dbc
}

func thingsHandler(t *testing.T, cfg entity.EntityConfig) *CrudHandler {
	t.Helper()
	dbc := openTestDB(t, `CREATE TABLE things (id TEXT PRIMARY KEY, owner_id TEXT, tenant_id TEXT, title TEXT)`)
	cfg.Fields = append(cfg.Fields, strField("title"))
	ent := entity.Define("things", cfg.WithTimestamps(false))
	ent.SetDB(dbc)
	return NewCrudHandler(ent, dbc)
}

func readBackNotes(t *testing.T, acl *entity.AccessControl) *CrudHandler {
	t.Helper()
	cfg := makeEntityConfig("notes", "notes", "", []schema.Field{strField("id"), strField("status"), strField("title"), strField("body")})
	exp := &entity.ExposureConfig{ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "status", Value: "published"}}, Unrestricted: "notes:review"}}
	if acl == nil {
		exp.Public, exp.ReadScope.Unrestricted = true, ""
	} else {
		exp.Access = *acl
	}
	cfg.Exposure = exp
	ch, dbc := newTestHandler(t, cfg, `CREATE TABLE notes (id TEXT PRIMARY KEY, status TEXT, title TEXT, body TEXT)`)
	seedRows(t, dbc, "notes", []map[string]any{
		{"id": "n1", "status": "published", "title": "public", "body": "pub"},
		{"id": "n2", "status": "draft", "title": "unannounced", "body": "DRAFT-SECRET"},
	})
	return ch
}

func assertIDOnly(t *testing.T, label string, got map[string]any, id string) {
	t.Helper()
	if len(got) != 1 || got["id"] != id {
		t.Fatalf("%s: response = %v, want only {id: %s}", label, got, id)
	}
}

func anon(r *http.Request) *http.Request { return r }

func w2Err[T any](_ T, err error) error { return err }

func w2Must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); mustNoErr(t, err); return v }
}

// --- Section 1: AfterList row-count guard ---

var w2ListCountChanges = []string{"drop", "drop-all", "append", "append-empty"}

func w2ResizingListHandler(t *testing.T, change string) *CrudHandler {
	t.Helper()
	ch, dbc := setupHookableHandler(t)
	if change != "append-empty" {
		mustExec(t, dbc, `INSERT INTO notes (id, owner, body) VALUES ('n1','alice','one'), ('n2','alice','two'), ('n3','bob','three')`)
	}
	var calls int
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		calls++
		p := data.(*hook.ListPayload)
		switch change {
		case "drop":
			p.Results = p.Results[:len(p.Results)-1]
		case "drop-all":
			p.Results = nil
		default:
			p.Results = append(p.Results, map[string]any{"id": "extra", "owner": "alice", "body": "added"})
		}
		return nil
	})
	t.Cleanup(func() {
		if calls != 1 {
			t.Errorf("AfterList ran %d times, want 1", calls)
		}
	})
	return ch
}

func w2CheckHTTPListCount(t *testing.T, query string) {
	t.Helper()
	for _, change := range w2ListCountChanges {
		t.Run(change, func(t *testing.T) {
			ch := w2ResizingListHandler(t, change)
			var logs bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(prev) })
			rec := doHTTP(t, ch.List(), http.MethodGet, "/notes"+query, nil, asUser("alice"))
			wantStatus(t, rec, http.StatusInternalServerError)
			w2ContainsAll(t, logs.String(), "after-list", "row count")
			assertBodyNotContains(t, rec, `"data"`, "afterlist", "refused hook returned rows")
			assertBodyNotContains(t, rec, "row count", "afterlist", "refused hook leaked internal diagnostics")
		})
	}
}

func TestHTTPListRejectsRowCountChange(t *testing.T) { w2CheckHTTPListCount(t, "") }
func TestCursorRejectsRowCountChange(t *testing.T)   { w2CheckHTTPListCount(t, "?cursor=&limit=2") }

func w2CheckRowCountErr(t *testing.T, label string, empty bool, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "after-list") || !strings.Contains(err.Error(), "row count") || !empty {
		t.Fatalf("%s = (empty=%v, err=%v), want row-count refusal", label, empty, err)
	}
}

func TestListAllRejectsRowCountChange(t *testing.T) {
	for _, change := range w2ListCountChanges {
		t.Run(change, func(t *testing.T) {
			rows, err := w2ResizingListHandler(t, change).ListAll(WithReadHooks(context.Background()), ListOptions{})
			w2CheckRowCountErr(t, "ListAll", rows == nil, err)
		})
	}
}

func TestTypedFindRejectsRowCountChange(t *testing.T) {
	for _, change := range w2ListCountChanges {
		t.Run(change, func(t *testing.T) {
			rows, err := NewTypedQuery[struct{ ID string }](w2ResizingListHandler(t, change)).Find(WithReadHooks(context.Background()))
			w2CheckRowCountErr(t, "Find", rows == nil, err)
		})
	}
}

// --- Section 2: Blank write refusal, open-read/gated-write, CanReadScoped, RequireRead ---

func w2AccessPosts(t *testing.T, a entity.AccessControl) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := entity.EntityConfig{
		Name: "posts", Table: "posts", Fields: []schema.Field{strField("title")},
		Exposure: &entity.ExposureConfig{CRUD: new(true), Access: a},
	}.WithTimestamps(false)
	ch, dbc := newTestHandler(t, cfg, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`)
	mustExec(t, dbc, `INSERT INTO posts (id, title) VALUES ('p1','hello')`)
	return ch, dbc
}

func w2AdminCtx(t *testing.T) context.Context {
	t.Helper()
	p := access.NewRolePolicy()
	mustNoErr(t, p.Grant("admin", access.Wildcard))
	return access.WithRoles(access.WithPolicy(context.Background(), p), []string{"admin"})
}

func w2PostOpStatus(t *testing.T, ch *CrudHandler, ctx context.Context, op string) int {
	t.Helper()
	spec := map[string]struct {
		m, p, b string
		h       http.HandlerFunc
	}{
		"list":   {http.MethodGet, "/api/posts", "", ch.List()},
		"create": {http.MethodPost, "/api/posts", `{"title":"x"}`, ch.Create()},
		"update": {http.MethodPut, "/api/posts/p1", `{"title":"y"}`, ch.Update()},
		"delete": {http.MethodDelete, "/api/posts/p1", "", ch.Delete()},
	}[op]
	return doHTTP(t, spec.h, spec.m, spec.p, spec.b, withPathID("p1"), withCtx(func(context.Context) context.Context { return ctx })).Code
}

func TestBlankWriteRefused(t *testing.T) {
	ch, _ := w2AccessPosts(t, entity.AccessControl{Read: "posts:read"})
	for _, op := range []string{"create", "update", "delete"} {
		if got := w2PostOpStatus(t, ch, context.Background(), op); got != http.StatusForbidden {
			t.Errorf("SECURITY: anonymous %s with blank perm = %d, want 403", op, got)
		}
		if got := w2PostOpStatus(t, ch, w2AdminCtx(t), op); got != http.StatusForbidden {
			t.Errorf("SECURITY: wildcard admin %s with blank perm = %d, want 403", op, got)
		}
	}
}

func TestBlankReadStaysOpen(t *testing.T) {
	ch, _ := w2AccessPosts(t, entity.AccessControl{Create: "posts:write"})
	if got := w2PostOpStatus(t, ch, context.Background(), "list"); got != http.StatusOK {
		t.Errorf("anonymous list with blank Read = %d, want 200", got)
	}
}

func TestAnyoneOpensWrite(t *testing.T) {
	ch, dbc := w2AccessPosts(t, entity.AccessControl{Read: "posts:read", Create: entity.Anyone})
	if got := w2PostOpStatus(t, ch, context.Background(), "create"); got != http.StatusCreated {
		t.Errorf("anonymous create with Create: Anyone = %d, want 201", got)
	}
	w2RowCount(t, dbc, "posts", "", 2)
	ch, _ = w2AccessPosts(t, entity.AccessControl{Read: entity.Anyone, Create: "posts:write"})
	if got := w2PostOpStatus(t, ch, context.Background(), "list"); got != http.StatusOK {
		t.Errorf("anonymous list with Read: Anyone = %d, want 200", got)
	}
}

func TestElevationLiftsBlankWrite(t *testing.T) {
	ch, _ := w2AccessPosts(t, entity.AccessControl{Read: "posts:read"})
	if got := w2PostOpStatus(t, ch, WithElevation(context.Background(), "posts"), "update"); got != http.StatusOK {
		t.Errorf("elevated update with blank perm = %d, want 200", got)
	}
}

func TestBlankWriteRefusalNamesNoSentinel(t *testing.T) {
	ch, _ := w2AccessPosts(t, entity.AccessControl{Read: "posts:read"})
	if p, params := (&transitionDeniedError{perm: ch.permissionForOp(opUpdate)}).Phrased(); p != reasonOpRefused || params != nil {
		t.Fatalf("transition refusal = %v %v, want reasonOpRefused", p, params)
	}
	for _, op := range []crudOp{opUpdate, opDelete} {
		if err := ch.errForbiddenOp(op); !errors.Is(err, ErrForbidden) || strings.Contains(err.Error(), permRefused) {
			t.Fatalf("restore/purge refusal = %v, want ErrForbidden without %q", err, permRefused)
		}
	}
}

func w2OpenReadGatedWrite(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := entity.EntityConfig{
		Name: "posts", Table: "posts", Fields: []schema.Field{strField("title")},
		Exposure: &entity.ExposureConfig{CRUD: new(true), Access: entity.AccessControl{Read: "", Create: "posts:write", Update: "posts:write", Delete: "posts:admin"}},
	}.WithTimestamps(false)
	return newTestHandler(t, cfg, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`)
}

func TestOpenReadGatedWrite_AnonymousListAllowed(t *testing.T) {
	ch, dbc := w2OpenReadGatedWrite(t)
	mustExec(t, dbc, `INSERT INTO posts (id, title) VALUES ('p1','hello')`)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/posts", nil), http.StatusOK)
}

func TestOpenReadGatedWrite_AnonymousCreateDenied(t *testing.T) {
	ch, dbc := w2OpenReadGatedWrite(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/api/posts", `{"title":"anon"}`), http.StatusForbidden)
	w2RowCount(t, dbc, "posts", "", 0)
}

func TestOpenReadGatedWrite_AnonymousUpdateDenied(t *testing.T) {
	ch, dbc := w2OpenReadGatedWrite(t)
	mustExec(t, dbc, `INSERT INTO posts (id, title) VALUES ('p1','original')`)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/api/posts/p1", `{"title":"overwritten"}`, withPathID("p1")), http.StatusForbidden)
	if title := w2QueryStr(t, dbc, `SELECT title FROM posts WHERE id='p1'`); title != "original" {
		t.Errorf("anonymous Update rewrote row to %q", title)
	}
}

func TestOpenReadGatedWrite_AnonymousDeleteDenied(t *testing.T) {
	ch, dbc := w2OpenReadGatedWrite(t)
	mustExec(t, dbc, `INSERT INTO posts (id, title) VALUES ('p1','keep me')`)
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/api/posts/p1", nil, withPathID("p1")), http.StatusForbidden)
	w2RowCount(t, dbc, "posts", "id = 'p1'", 1)
}

func TestOpenReadGatedWrite_AnonymousCreateDeniedWithPolicyInstalled(t *testing.T) {
	ch, dbc := w2OpenReadGatedWrite(t)
	policy := access.NewRolePolicy()
	mustNoErr(t, policy.Grant("admin", access.Wildcard))
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/api/posts", `{"title":"anon"}`,
		withCtx(func(ctx context.Context) context.Context {
			return access.WithRoles(access.WithPolicy(ctx, policy), nil)
		}))
	wantStatus(t, rec, http.StatusForbidden)
	w2RowCount(t, dbc, "posts", "", 0)
}

func TestCanReadScoped_PostureMatrix(t *testing.T) {
	bg := context.Background()
	for _, tc := range []struct {
		name  string
		cfg   entity.EntityConfig
		ctx   context.Context
		want  bool
		check func(*testing.T, *CrudHandler)
	}{
		{"default posture refuses anon", entity.EntityConfig{}, bg, false, func(t *testing.T, ch *CrudHandler) {
			if !ch.CanRead(bg) {
				t.Error("CanRead is RBAC-only and should pass on default posture")
			}
		}},
		{"public allows anon", entity.EntityConfig{Exposure: &entity.ExposureConfig{Public: true}}, bg, true, nil},
		{"blank Read beside write perms allows anon", entity.EntityConfig{Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Create: "things:write", Update: "things:write", Delete: "things:admin"}}}, bg, true, nil},
		{"gated Read refuses without perm", entity.EntityConfig{Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "things:read"}}}, bg, false, func(t *testing.T, ch *CrudHandler) {
			if !ch.CanReadScoped(withPermission(bg, "things:read")) {
				t.Error("CanReadScoped refused caller holding things:read")
			}
		}},
		{"owner-scoped refuses missing owner", entity.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "owner_id"}}, bg, false, nil},
		{"multi-tenant refuses missing tenant", entity.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true}, Exposure: &entity.ExposureConfig{Public: true}}, bg, false, func(t *testing.T, ch *CrudHandler) {
			if !ch.CanReadScoped(tenant.SetTenantID(bg, "acme")) {
				t.Error("CanReadScoped refused caller with tenant id")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := thingsHandler(t, tc.cfg)
			if got := ch.CanReadScoped(tc.ctx); got != tc.want {
				t.Errorf("CanReadScoped = %v, want %v", got, tc.want)
			}
			if tc.check != nil {
				tc.check(t, ch)
			}
		})
	}
}

func TestCanReadRecordScoped_ConsultsThePerRecordDecider(t *testing.T) {
	cfg := entity.EntityConfig{Name: "projects", Table: "projects", Fields: []schema.Field{strField("name")}, Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "projects:read"}}}.WithTimestamps(false)
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT)`)
	ctx := access.WithDecider(withPermission(context.Background(), "projects:read"), func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
		if ref.ID == "denied" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	})
	if !ch.CanReadScoped(ctx) || !ch.CanReadRecordScoped(ctx, "allowed") || ch.CanReadRecordScoped(ctx, "denied") {
		t.Fatal("CanReadRecordScoped did not honor per-record decider")
	}
}

func TestCanReadScoped_IgnoresCrossOwnerMarker(t *testing.T) {
	ch, _ := newTestHandler(t, scopedEntity("docs", "owner_id", false, false), `CREATE TABLE docs (id TEXT PRIMARY KEY, owner_id TEXT)`)
	if ch.CanReadScoped(owner.AllowCrossOwner(context.Background())) {
		t.Error("CanReadScoped honoured owner.AllowCrossOwner")
	}
}

func w2AssertRequireReadMatchesList(t *testing.T, ch *CrudHandler, ctx context.Context, wantStatus int, wantReason string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/things", nil).WithContext(ctx)
	gate, list := httptest.NewRecorder(), httptest.NewRecorder()
	if ch.RequireRead(gate, req) {
		t.Fatal("RequireRead admitted a caller the list route refuses")
	}
	if gate.Code != wantStatus || !strings.Contains(gate.Body.String(), wantReason) {
		t.Errorf("RequireRead = %d %s, want %d containing %q", gate.Code, gate.Body.String(), wantStatus, wantReason)
	}
	ch.List()(list, req)
	if list.Code != gate.Code || list.Body.String() != gate.Body.String() {
		t.Errorf("RequireRead %d %s != List %d %s", gate.Code, gate.Body.String(), list.Code, list.Body.String())
	}
}

func TestRequireReadRefusesAsListRoute(t *testing.T) {
	for _, c := range []struct {
		name   string
		cfg    entity.EntityConfig
		status int
		reason string
	}{
		{"missing owner", entity.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "owner_id"}}, http.StatusUnauthorized, ""},
		{"missing tenant", entity.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true}, Exposure: &entity.ExposureConfig{Public: true}}, http.StatusUnauthorized, "tenant"},
		{"missing session", entity.EntityConfig{}, http.StatusUnauthorized, ""},
		{"missing permission", entity.EntityConfig{Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "things:read"}}}, http.StatusForbidden, "things:read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w2AssertRequireReadMatchesList(t, thingsHandler(t, c.cfg), context.Background(), c.status, c.reason)
		})
	}
	t.Run("admitted caller", func(t *testing.T) {
		ch := thingsHandler(t, entity.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true}, Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "things:read"}}})
		ctx := withPermission(tenant.SetTenantID(context.Background(), "acme"), "things:read")
		rec := httptest.NewRecorder()
		if !ch.RequireRead(rec, httptest.NewRequest(http.MethodGet, "/api/things", nil).WithContext(ctx)) || rec.Body.Len() != 0 {
			t.Fatalf("RequireRead refused admitted caller or wrote body: %d %s", rec.Code, rec.Body.String())
		}
	})
}

// --- Section 3: Default auth, Permission gate, Decider consult, Gate order ---

func w2PlainNotes(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("title")}}.WithTimestamps(false),
		`CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT)`)
}

func TestAnonymousCreateRejectedByDefault(t *testing.T) {
	ch, dbc := w2PlainNotes(t)
	if rec := doHTTP(t, ch.Create(), http.MethodPost, "/api/notes", `{"title":"hi"}`); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous Create = %d, want 401/403", rec.Code)
	}
	w2RowCount(t, dbc, "notes", "", 0)
}

func TestAnonymousListRejectedByDefault(t *testing.T) {
	ch, _ := w2PlainNotes(t)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/notes", nil), http.StatusUnauthorized)
}

func TestAuthenticatedCreateAllowedByDefault(t *testing.T) {
	ch, _ := w2PlainNotes(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/api/notes", `{"title":"hi"}`, asUser("u1")), http.StatusCreated)
}

func TestPublicEntityOpensReadAndWrite(t *testing.T) {
	cfg := entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("title")}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false)
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/posts", nil), http.StatusOK)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/api/posts", `{"title":"hi"}`), http.StatusCreated)
}

func TestOwnerFieldUnaffectedByDefaultGate(t *testing.T) {
	ch, _ := newTestHandler(t, scopedEntity("notes", "user_id", false, false, strField("title")),
		`CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT, title TEXT)`)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/api/notes", `{"title":"hi"}`), http.StatusUnauthorized)
}

func TestAccessEntityUnaffectedByDefaultGate(t *testing.T) {
	ch, _ := setupPermissionedHandler(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/api/docs", `{"body":"x"}`), http.StatusForbidden)
}

func TestSSEStricterThanBlankReadAccess(t *testing.T) {
	cfg := entity.EntityConfig{Name: "sse_posts", Table: "posts", Fields: []schema.Field{strField("title")}, Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Create: "posts:create"}}}.WithTimestamps(false)
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`)
	ch.Events = event.NewEventBus()
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	wantStatus(t, doHTTP(t, ch.EventStream(), http.MethodGet, "/api/posts/_events", nil, withCtx(func(context.Context) context.Context { return ctx })), http.StatusUnauthorized)
}

func TestPermissionGate_ListDeniedWithoutPermission(t *testing.T) {
	ch, dbc := setupPermissionedHandler(t)
	mustExec(t, dbc, `INSERT INTO docs (id, body) VALUES ('d1','secret')`)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/api/docs", nil)
	wantStatus(t, rec, http.StatusForbidden)
	assertBodyNotContains(t, rec, "secret", "perm-gate", "denied List leaked row")
}

func TestPermissionGate_ListAllowedWithPermission(t *testing.T) {
	ch, dbc := setupPermissionedHandler(t)
	mustExec(t, dbc, `INSERT INTO docs (id, body) VALUES ('d1','hello')`)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/docs", nil, withPerm("docs:read")), http.StatusOK)
}

func TestPermissionGate_CreateNeedsWritePermission(t *testing.T) {
	ch, _ := setupPermissionedHandler(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/api/docs", `{"body":"x"}`, withPerm("docs:read")), http.StatusForbidden)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/api/docs", `{"body":"x"}`, withPerm("docs:write")), http.StatusCreated)
}

func w2RunCancelledEvents(t *testing.T, ch *CrudHandler, opts ...reqOpt) *httptest.ResponseRecorder {
	t.Helper()
	ch.Events = event.NewEventBus()
	opts = append(opts, withCtx(func(ctx context.Context) context.Context { c, cancel := context.WithCancel(ctx); cancel(); return c }))
	return doHTTP(t, ch.EventStream(), http.MethodGet, "/api/docs/_events", nil, opts...)
}

func TestPermissionGate_EventsDeniedNoPerm(t *testing.T) {
	ch, _ := setupPermissionedHandler(t)
	rec := w2RunCancelledEvents(t, ch, asUser("u1"))
	wantStatus(t, rec, http.StatusForbidden)
	assertBodyNotContains(t, rec, "subscribed", "perm-gate", "denied _events opened stream")
}

func TestPermissionGate_EventsAllowedWithPerm(t *testing.T) {
	ch, _ := setupPermissionedHandler(t)
	if rec := w2RunCancelledEvents(t, ch, asUser("u1"), withPerm("docs:read")); rec.Code == http.StatusForbidden {
		t.Fatalf("_events with docs:read = 403, want stream opened")
	}
}

func TestDeciderConsult_GetSeesEntityAndID(t *testing.T) {
	ch, _ := setupPermissionedHandler(t)
	cd := &capturingDecider{ret: access.DecisionAbstain}
	doHTTP(t, ch.Get(), http.MethodGet, "/api/docs/42", nil, withPerm("docs:read"), withPathID("42"), withDecider(cd.fn))
	if !cd.seen || cd.cap != "docs:read" || cd.ref.Type != "docs" || cd.ref.ID != "42" {
		t.Fatalf("decider saw seen=%v cap=%q ref=%+v, want true docs:read {docs 42}", cd.seen, cd.cap, cd.ref)
	}
}

func TestDeciderConsult_ListSeesEmptyID(t *testing.T) {
	ch, _ := setupPermissionedHandler(t)
	cd := &capturingDecider{ret: access.DecisionAbstain}
	doHTTP(t, ch.List(), http.MethodGet, "/api/docs", nil, withPerm("docs:read"), withDecider(cd.fn))
	if !cd.seen || cd.ref.Type != "docs" || cd.ref.ID != "" {
		t.Fatalf("decider saw seen=%v ref=%+v, want true {docs ''}", cd.seen, cd.ref)
	}
}

func TestDeciderConsult_DenyBlocksGrantedUpdate(t *testing.T) {
	ch, _ := setupPermissionedHandler(t)
	cd := &capturingDecider{ret: access.DecisionDeny}
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/api/docs/42", "", withHeader("Content-Type", "application/json"), withPerm("docs:write"), withPathID("42"), withDecider(cd.fn)), http.StatusForbidden)
}

func TestDeciderConsult_AllowPermitsUngatedRead(t *testing.T) {
	ch, dbc := setupPermissionedHandler(t)
	mustExec(t, dbc, `INSERT INTO docs (id, body) VALUES ('d1','ok')`)
	cd := &capturingDecider{ret: access.DecisionAllow}
	if rec := doHTTP(t, ch.Get(), http.MethodGet, "/api/docs/d1", nil, withPerm("docs:nopenope"), withPathID("d1"), withDecider(cd.fn)); rec.Code == http.StatusForbidden {
		t.Fatalf("Get with Allow decider = 403: %s", rec.Body.String())
	}
}

func TestDeciderConsult_NoDeciderUnchanged(t *testing.T) {
	ch, _ := setupPermissionedHandler(t)
	if rec := doHTTP(t, ch.List(), http.MethodGet, "/api/docs", nil, withPerm("docs:read")); rec.Code == http.StatusForbidden {
		t.Fatalf("List with docs:read = 403")
	}
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/docs", nil, withPerm("docs:other")), http.StatusForbidden)
}

func TestCrossOwnerReadHonorsDecider(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	deny := func(_ context.Context, _ []string, cap access.Permission, ref access.Ref) access.Decision {
		if cap == access.Permission("tickets:read:all") && ref.Type == "ctickets" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	ctx := access.WithDecider(ctxWithGrant(signedIn("alice"), "tickets:read:all"), deny)
	for _, row := range w2Must(ch.ListAll(ctx, ListOptions{}))(t) {
		if row["user_id"] == "bob" {
			t.Errorf("SECURITY: [cross-owner-decider] ListAll returned bob's row: %v", row)
		}
	}
	if row, err := ch.GetOne(ctx, "t-b", nil); err == nil {
		t.Errorf("SECURITY: [cross-owner-decider] GetOne returned bob's row: %v", row)
	}
}

func w2GateOrderWorld(t *testing.T) *CrudHandler {
	t.Helper()
	ch, dbc := statesScopedWorld(t, &entity.ScopeConfig{OwnerField: "user_id"}, "user_id TEXT NOT NULL")
	mustExec(t, dbc, `INSERT INTO invoices (id, number, status, user_id) VALUES ('i1', 'n', 'draft', 'alice')`)
	return ch
}

func w2AssertGateFirst(t *testing.T, name, method, body string, h http.HandlerFunc) {
	t.Helper()
	var ref string
	for _, s := range [][3]string{
		{"json", "application/json", ""}, {"text/plain", "text/plain", ""},
		{"no content type", "", ""}, {"cross-site multipart", "multipart/form-data; boundary=x", "cross-site"},
	} {
		req := httptest.NewRequest(method, "/invoices/i1", strings.NewReader(body))
		if s[1] != "" {
			req.Header.Set("Content-Type", s[1])
		}
		if s[2] != "" {
			req.Header.Set("Sec-Fetch-Site", s[2])
		}
		req.SetPathValue("id", "i1")
		req.SetPathValue("key", "issue")
		rr := httptest.NewRecorder()
		h(rr, req)
		if s[0] == "json" {
			ref = rr.Body.String()
			wantStatus(t, rr, http.StatusUnauthorized)
			continue
		}
		if rr.Code != http.StatusUnauthorized || rr.Body.String() != ref {
			t.Errorf("SECURITY: anonymous %s with %s = %d (%s), want 401 (%s)", name, s[0], rr.Code, strings.TrimSpace(rr.Body.String()), strings.TrimSpace(ref))
		}
	}
}

func TestScopeGateRunsBeforeShapeChecks(t *testing.T) {
	ch := w2GateOrderWorld(t)
	for _, s := range []struct {
		name, method, body string
		h                  http.HandlerFunc
	}{
		{"create", http.MethodPost, `{"number":"n"}`, ch.Create()},
		{"update", http.MethodPatch, `{"number":"n"}`, ch.Update()},
		{"batch create", http.MethodPost, `{"items":[{"number":"n"}]}`, ch.BatchCreate()},
		{"batch update", http.MethodPatch, `{"items":[{"id":"i1","number":"n"}]}`, ch.BatchUpdate()},
		{"batch delete", http.MethodDelete, `{"ids":["i1"]}`, ch.BatchDelete()},
		{"transition", http.MethodPost, ``, ch.Transition()},
	} {
		w2AssertGateFirst(t, s.name, s.method, s.body, s.h)
	}
}

func TestEventsGatePrecedesBusCheck(t *testing.T) {
	ch := w2GateOrderWorld(t)
	wantStatus(t, doHTTP(t, ch.EventStream(), http.MethodGet, "/invoices/_events", nil), http.StatusUnauthorized)
}

// --- Section 4: Body keys, limits, content-type, null bodies, UTF-8, text, int64, decimal ---

func w2RejectMapKeyCollision(t *testing.T, body string) {
	t.Helper()
	t.Run("create", func(t *testing.T) {
		ch, _ := setupCamelDocsHandler(t)
		wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/api/reddocs", body, asUser("alice")), http.StatusBadRequest)
	})
	t.Run("update", func(t *testing.T) {
		ch, dbc := setupCamelDocsHandler(t)
		mustExec(t, dbc, `INSERT INTO reddocs (id, body_text) VALUES ('d1','orig')`)
		wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/api/reddocs/d1", body, asUser("alice"), withPathID("d1")), http.StatusBadRequest)
	})
}

func TestMapBodyRejectsDuplicateKeys(t *testing.T) {
	w2RejectMapKeyCollision(t, `{"body_text":"wire-form","body_text":"raw-form"}`)
}

func TestMapBodyRejectsCaseFoldedKeys(t *testing.T) {
	w2RejectMapKeyCollision(t, `{"bodyText":"wire-form","body_text":"raw-form"}`)
}

func TestBatchItemsRejectFoldedKeys(t *testing.T) {
	ch, dbc := setupCamelDocsHandler(t)
	mustExec(t, dbc, `INSERT INTO reddocs (id, body_text) VALUES ('d1','orig'), ('d2','orig')`)
	wantStatus(t, doHTTP(t, ch.BatchCreate(), http.MethodPost, "/api/reddocs/_batch", `{"items":[{"bodyText":"wire-form","body_text":"raw-form"}]}`, asUser("alice")), http.StatusBadRequest)
	wantStatus(t, doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/api/reddocs/_batch", `{"items":[{"id":"d1","bodyText":"wire-form","body_text":"raw-form"}]}`, asUser("alice"), withPathID("d1")), http.StatusBadRequest)
	w2RowCount(t, dbc, "reddocs", "body_text IN ('wire-form','raw-form')", 0)
}

func TestBodyRefusesNestedDuplicateKey(t *testing.T) {
	ch, _ := edgeOwned(t, "docs", schema.Field{Name: "doc", Type: schema.JSON})
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/docs", `{"doc":{"role":"user","role":"admin"}}`, asUser("alice")), http.StatusBadRequest)
}

func w2OversizedPosts(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := entity.EntityConfig{
		Name: "posts", Table: "posts",
		Fields: []schema.Field{{Name: "id", Type: schema.String, AutoGenerate: schema.AutoUUID}, strField("title")},
	}.WithTimestamps(false)
	return newTestHandler(t, cfg, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`)
}

func w2OversizedVal() string { return strings.Repeat("A", 2<<20) }

func TestCreate_RejectsOversizedJSONBody(t *testing.T) {
	ch, _ := w2OversizedPosts(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/posts", map[string]string{"title": w2OversizedVal()}, asUser("u1")), http.StatusRequestEntityTooLarge)
}

func TestBatchCreate_RejectsOversizedJSONBody(t *testing.T) {
	ch, _ := w2OversizedPosts(t)
	wantStatus(t, doHTTP(t, ch.BatchCreate(), http.MethodPost, "/posts/_batch", map[string]any{"items": []map[string]string{{"title": w2OversizedVal()}}}, asUser("u1")), http.StatusRequestEntityTooLarge)
}

func TestBatchUpdate_RejectsOversizedJSONBody(t *testing.T) {
	ch, dbc := w2OversizedPosts(t)
	seedRows(t, dbc, "posts", []map[string]any{{"id": "post-1", "title": "safe"}})
	wantStatus(t, doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/posts/_batch", map[string]any{"items": []map[string]string{{"id": "post-1", "title": w2OversizedVal()}}}, asUser("u1")), http.StatusRequestEntityTooLarge)
}

func TestBatchDelete_RejectsOversizedJSONBody(t *testing.T) {
	ch, _ := w2OversizedPosts(t)
	wantStatus(t, doHTTP(t, ch.BatchDelete(), http.MethodDelete, "/posts/_batch", map[string]any{"ids": []string{"post-" + w2OversizedVal()}}, asUser("u1")), http.StatusRequestEntityTooLarge)
}

func TestJSONSurfacesRejectNonJSONContentType(t *testing.T) {
	surfaces := []struct {
		name, method, path, body string
		serve                    func(*CrudHandler) http.HandlerFunc
	}{
		{"create", http.MethodPost, "/posts", `{"title":"hello"}`, (*CrudHandler).Create},
		{"update", http.MethodPatch, "/posts/p1", `{"title":"changed"}`, (*CrudHandler).Update},
		{"batch create", http.MethodPost, "/posts/_batch", `{"items":[{"title":"hello"}]}`, (*CrudHandler).BatchCreate},
		{"batch update", http.MethodPatch, "/posts/_batch", `{"items":[{"id":"p1","title":"changed"}]}`, (*CrudHandler).BatchUpdate},
		{"batch delete", http.MethodDelete, "/posts/_batch", `{"ids":["p1"]}`, (*CrudHandler).BatchDelete},
	}
	cts := [][2]string{{"text/plain", "text/plain"}, {"form-urlencoded", "application/x-www-form-urlencoded"}, {"missing", ""}}
	for _, s := range surfaces {
		for _, ct := range cts {
			t.Run(s.name+"/"+ct[0], func(t *testing.T) {
				ch, dbc := newTestHandler(t, makeEntityConfig("posts", "posts", "", []schema.Field{strField("title")}), `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`)
				seedRows(t, dbc, "posts", []map[string]any{{"id": "p1", "title": "hello"}})
				req := withTestUser(httptest.NewRequest(s.method, s.path, strings.NewReader(s.body)), "u1")
				if ct[1] != "" {
					req.Header.Set("Content-Type", ct[1])
				}
				req.SetPathValue("id", "p1")
				rec := httptest.NewRecorder()
				s.serve(ch)(rec, req)
				assertStatus(t, rec, http.StatusUnsupportedMediaType, "content-type", s.name+" accepted "+ct[0])
			})
		}
	}
}

func TestHTTPWritesRejectNullObjects(t *testing.T) {
	installOwnerExtractor(t)
	for _, tc := range []struct {
		name, method, path, body, detail string
		h                                func(*CrudHandler) http.HandlerFunc
	}{
		{"create", http.MethodPost, "/reddocs", "null", "the body must be a JSON object", (*CrudHandler).Create},
		{"update", http.MethodPatch, "/reddocs/d1", "null", "the body must be a JSON object", (*CrudHandler).Update},
		{"batch create", http.MethodPost, "/reddocs/_batch", `{"items":[{},null]}`, "items[1]:", (*CrudHandler).BatchCreate},
		{"batch update", http.MethodPatch, "/reddocs/_batch", `{"items":[{"id":"d1"},null]}`, "items[1]:", (*CrudHandler).BatchUpdate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, dbc := setupCamelDocsHandler(t)
			seedRows(t, dbc, "reddocs", []map[string]any{{"id": "d1", "body_text": "original"}})
			ch.Hooks = hook.NewHookRegistry()
			calls := 0
			prepare := func(_ context.Context, p any) error {
				calls++
				p.(map[string]any)["body_text"] = "hook value"
				return nil
			}
			ch.Hooks.RegisterHook(hook.BeforeCreate, prepare)
			ch.Hooks.RegisterHook(hook.BeforeUpdate, prepare)
			rec := doHTTP(t, tc.h(ch), tc.method, tc.path, tc.body, asUser("u1"), withPathID("d1"))
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.detail) {
				t.Errorf("null write = %d %s, want 400 %q", rec.Code, rec.Body, tc.detail)
			}
			if calls != 0 {
				t.Errorf("null write ran %d hooks, want 0", calls)
			}
			w2RowCount(t, dbc, "reddocs", "", 1)
		})
	}
}

func TestMCPCreateAllowsOmittedArguments(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCamelDocsHandler(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+ch.mcpBase(), ch.Create())
	got, err := ch.createTool(mux)(ctxWithUser("u1"), nil)
	row, _ := got.(map[string]any)
	if id, _ := row["id"].(string); err != nil || id == "" {
		t.Fatalf("MCP create with omitted args = (%v, %v)", got, err)
	}
}

func TestJSONBodyRefusesBadUTF8(t *testing.T) {
	ch, dbc := newTestHandler(t, entity.EntityConfig{Name: "utf_items", Table: "utf_items", Fields: []schema.Field{strField("title")}}.WithTimestamps(false),
		`CREATE TABLE utf_items (id TEXT PRIMARY KEY, title TEXT)`)
	ch.JSONCase = CaseCamel
	routes := router.New()
	RegisterCrudRoutes(routes, ch, "/utf_items")
	id := w2Must(ch.CreateOne(ctxWithUser("alice"), map[string]any{"title": "kept"}))(t)["id"].(string)
	for _, tc := range [][3]string{
		{http.MethodPost, "/utf_items", "{\"title\":\"a\xff\xfeb\"}"},
		{http.MethodPatch, "/utf_items/" + id, "{\"title\":\"short\xe2\x82\"}"},
		{http.MethodPut, "/utf_items/" + id, "{\"title\":\"bad\xc0\xaf\"}"},
		{http.MethodPost, "/utf_items/_batch", "{\"items\":[{\"title\":\"a\xffb\"}]}"},
	} {
		if rec := doRouter(t, routes, tc[0], tc[1], tc[2], asUser("alice")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "json_not_utf8") {
			t.Errorf("%s %s = %d %s, want 400 json_not_utf8", tc[0], tc[1], rec.Code, rec.Body)
		}
	}
	w2RowCount(t, dbc, "utf_items", "", 1)
	if title := w2QueryStr(t, dbc, `SELECT title FROM utf_items`); title != "kept" {
		t.Fatalf("title after refused writes = %q, want kept", title)
	}
}

func w2CheckBadText(t *testing.T, routes http.Handler, field, ct string, body []byte) {
	t.Helper()
	rec := doRouter(t, routes, http.MethodPost, "/text_items", body, asUser("alice"), withHeader("Content-Type", ct))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"`+field+`"`) || !strings.Contains(rec.Body.String(), "invalid_text") {
		t.Errorf("unstorable text = %d %s, want 400 naming %s", rec.Code, rec.Body, field)
	}
}

func w2JSONBadText(t *testing.T, field, value string) (string, []byte) {
	t.Helper()
	var input any = value
	if field == "payload" {
		input = map[string]any{"nested": []any{value}}
	}
	return "application/json", w2Must(json.Marshal(map[string]any{field: input}))(t)
}

func w2MultipartBadText(t *testing.T, field, value string) (string, []byte) {
	t.Helper()
	if field == "payload" {
		value = `{"nested":["a\u0000b"]}`
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	mustNoErr(t, w.WriteField(field, value))
	mustNoErr(t, w.Close())
	return w.FormDataContentType(), buf.Bytes()
}

func TestTextWritesRefuseBadBytes(t *testing.T) {
	cfg := entity.EntityConfig{
		Name: "text_items", Table: "text_items",
		Fields: []schema.Field{strField("title"), {Name: "body_text", Type: schema.Text}, {Name: "payload", Type: schema.JSON}},
	}.WithTimestamps(false)
	ch, dbc := newTestHandler(t, cfg, `CREATE TABLE text_items (id TEXT PRIMARY KEY, title TEXT, body_text TEXT, payload TEXT)`)
	ch.JSONCase = CaseCamel
	routes := router.New()
	RegisterCrudRoutes(routes, ch, "/text_items")
	for _, field := range []string{"title", "bodyText", "payload"} {
		ct, body := w2JSONBadText(t, field, "a\x00b")
		t.Run(field+"/json/nul", func(t *testing.T) { w2CheckBadText(t, routes, field, ct, body) })
		for _, val := range []string{"a\x00b", "bad\xff", "short\xe2\x82"} {
			mct, mbody := w2MultipartBadText(t, field, val)
			t.Run(field+"/multipart/"+url.QueryEscape(val), func(t *testing.T) { w2CheckBadText(t, routes, field, mct, mbody) })
		}
	}
	w2RowCount(t, dbc, "text_items", "", 0)
	row := w2Must(ch.CreateOne(ctxWithUser("alice"), map[string]any{"title": "valid café", "body_text": "line\n\ttwo"}))(t)
	mustErr(t, w2Err(ch.UpdateOne(ctxWithUser("alice"), row["id"].(string), map[string]any{"body_text": "a\x00b"})))
	mustErr(t, w2Err(ch.UpsertOne(ctxWithUser("alice"), map[string]any{"id": row["id"], "title": "a\x00b"})))
	var title, bodyText string
	mustNoErr(t, dbc.QueryRow(`SELECT title, body_text FROM text_items`).Scan(&title, &bodyText))
	if title != "valid café" || bodyText != "line\n\ttwo" {
		t.Fatalf("refusal changed row: %q %q", title, bodyText)
	}
}

const w2BigSent = int64(9007199254740993)

func w2IntLedger(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, makeEntityConfig("wire_ledger", "wire_ledger", "", []schema.Field{intField("amount")}),
		`CREATE TABLE wire_ledger (id TEXT PRIMARY KEY, amount INTEGER)`)
}

func w2StoredAmount(t *testing.T, dbc *sql.DB) int64 {
	t.Helper()
	var got int64
	mustNoErr(t, dbc.QueryRow("SELECT amount FROM wire_ledger LIMIT 1").Scan(&got))
	return got
}

func w2IntViaHTTP(t *testing.T, name, method, path, body string, serve func(*CrudHandler) http.HandlerFunc, ok int, opts ...reqOpt) {
	t.Helper()
	ch, dbc := w2IntLedger(t)
	if method == http.MethodPatch {
		seedRows(t, dbc, "wire_ledger", []map[string]any{{"id": "r1", "amount": 1}})
	}
	rr := doHTTP(t, serve(ch), method, path, body, append([]reqOpt{asUser("alice")}, opts...)...)
	if rr.Code == http.StatusBadRequest {
		return
	}
	wantStatus(t, rr, ok)
	if got := w2StoredAmount(t, dbc); got != w2BigSent {
		t.Errorf("SECURITY: [int-precision] %s persisted %d, want %d", name, got, w2BigSent)
	}
}

func TestIntJSONRoundTripsOrRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body string
		serve                    func(*CrudHandler) http.HandlerFunc
		ok                       int
		opts                     []reqOpt
	}{
		{"http create", http.MethodPost, "/wire_ledger", `{"amount": 9007199254740993}`, (*CrudHandler).Create, http.StatusCreated, nil},
		{"http update", http.MethodPatch, "/wire_ledger/r1", `{"amount": 9007199254740993}`, (*CrudHandler).Update, http.StatusOK, []reqOpt{withPathID("r1")}},
		{"batch create item", http.MethodPost, "/wire_ledger/_batch", `{"items":[{"amount":9007199254740993}]}`, (*CrudHandler).BatchCreate, http.StatusOK, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { w2IntViaHTTP(t, tc.name, tc.method, tc.path, tc.body, tc.serve, tc.ok, tc.opts...) })
	}
	t.Run("in-process create with json-decoded body", func(t *testing.T) {
		ch, dbc := w2IntLedger(t)
		if _, err := ch.CreateOne(ctxWithUser("alice"), decodeBodyJSON[map[string]any](t, `{"amount": 9007199254740993}`)); err == nil {
			if got := w2StoredAmount(t, dbc); got != w2BigSent {
				t.Errorf("SECURITY: [int-precision] in-process persisted %d, want %d", got, w2BigSent)
			}
		}
	})
	for name, body := range map[string]string{
		"string spelling control": `{"amount": "9007199254740993"}`,
		"exact int64 literal":     `{"amount": 9007199254740993}`,
	} {
		t.Run(name, func(t *testing.T) {
			ch, dbc := w2IntLedger(t)
			wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/wire_ledger", body, asUser("alice")), http.StatusCreated)
			if got := w2StoredAmount(t, dbc); got != w2BigSent {
				t.Fatalf("stored %d, want %d", got, w2BigSent)
			}
		})
	}
}

func TestDecimalSumRejectsBadData(t *testing.T) {
	for _, value := range []string{"not-a-number", "1e1001", "1/3"} {
		t.Run(value, func(t *testing.T) {
			dbc := openTestDB(t, `CREATE TABLE totals (id TEXT, amount TEXT)`)
			mustExec(t, dbc, `INSERT INTO totals VALUES ('invalid', ?)`, value)
			def := entity.Define("totals", entity.EntityConfig{Fields: []schema.Field{{Name: "amount", Type: schema.Decimal, RawType: "TEXT"}}}.WithTimestamps(false))
			if total, err := NewCrudHandler(def, dbc).SumAll(context.Background(), "amount", ListOptions{}); err == nil {
				t.Fatalf("stored %q summed to %q without refusal", value, total)
			}
		})
	}
}

func TestDecimalWritePastColumnRefused(t *testing.T) {
	cfg := entity.EntityConfig{
		Name: "ledger", Table: "ledger",
		Fields: []schema.Field{{Name: "amount", Type: schema.Decimal}, {Name: "rate", Type: schema.Decimal, RawType: "NUMERIC(6,2)"}},
	}.WithTimestamps(false)
	ch, dbc := newTestHandler(t, cfg, `CREATE TABLE ledger (id TEXT PRIMARY KEY, amount DECIMAL(19,4), rate NUMERIC(6,2))`)
	r := router.New()
	RegisterCrudRoutes(r, ch, "/ledger")
	for _, c := range [][3]string{
		{`{"amount":"1e-1001"}`, "amount", "decimal_exponent"}, {`{"amount":"1e1001"}`, "amount", "decimal_exponent"},
		{`{"amount":"1e16"}`, "amount", "decimal_integer_digits"}, {`{"amount":"12345678901234567"}`, "amount", "decimal_integer_digits"},
		{`{"amount":"1.23456"}`, "amount", "decimal_fraction_digits"}, {`{"rate":"12345.5"}`, "rate", "decimal_integer_digits"},
		{`{"rate":"1.234"}`, "rate", "decimal_fraction_digits"},
	} {
		rec := doRouter(t, r, http.MethodPost, "/ledger", c[0], asUser("alice"))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"`+c[1]+`"`) || !strings.Contains(rec.Body.String(), c[2]) {
			t.Errorf("create %s = %d %s, want 400 %s/%s", c[0], rec.Code, rec.Body, c[1], c[2])
		}
	}
	wantStatus(t, doRouter(t, r, http.MethodPost, "/ledger", `{"amount":"99999999999.1234","rate":"9999.99"}`, asUser("alice")), http.StatusCreated)
	id := w2QueryStr(t, dbc, `SELECT id FROM ledger`)
	if rec := doRouter(t, r, http.MethodPatch, "/ledger/"+id, `{"amount":"0.00001"}`, asUser("alice")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "decimal_fraction_digits") {
		t.Errorf("update 0.00001 = %d %s", rec.Code, rec.Body)
	}
	wantStatus(t, doRouter(t, r, http.MethodPatch, "/ledger/"+id, `{"amount":"1.23450000"}`, asUser("alice")), http.StatusOK)
	if amount := w2QueryStr(t, dbc, `SELECT CAST(amount AS TEXT) FROM ledger WHERE id = ?`, id); amount != "1.2345" {
		t.Errorf("stored amount = %q, want 1.2345", amount)
	}
}

// --- Section 5: In-process scoping, ambient tx events, field-cache race, cache-control ---

func TestCrud_AnonymousOwnerCreateRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := newTestHandler(t, scopedEntity("notes", "user_id", false, false, strField("title")),
		`CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT, title TEXT)`)
	w2WantErrIs(t, w2Err(ch.CreateOne(context.Background(), map[string]any{"title": "hi"})), errOwnerRequired, "CreateOne")
	w2WantErrIs(t, w2Err(ch.BatchCreateMany(context.Background(), []map[string]any{{"title": "hi"}})), errOwnerRequired, "BatchCreateMany")
}

func TestCrud_MissingTenantContextRejects(t *testing.T) {
	ch, dbc := setupTenantInProcHandler(t)
	ctx := context.Background()
	mustErr(t, w2Err(ch.GetOne(ctx, "doc-a", nil)))
	if rows, err := ch.ListAll(ctx, ListOptions{}); err == nil && len(rows) > 0 {
		t.Fatalf("ListAll without tenant context returned rows: %+v", rows)
	}
	if n, err := ch.CountAll(ctx, ListOptions{}); err == nil && n != 0 {
		t.Fatalf("CountAll without tenant context returned %d", n)
	}
	mustErr(t, w2Err(ch.UpdateOne(ctx, "doc-a", map[string]any{"title": "tampered"})))
	mustErr(t, ch.DeleteOne(ctx, "doc-a"))
	mustErr(t, w2Err(ch.BatchUpdateMany(ctx, []string{"doc-a"}, []map[string]any{{"title": "x"}})))
	mustErr(t, w2Err(ch.BatchDeleteMany(ctx, []string{"doc-a"})))
	w2RowCount(t, dbc, "docs", "", 2)
}

func TestCrud_MissingOwnerContextRejects(t *testing.T) {
	installOwnerExtractor(t)
	ch, dbc := setupOwnerReadInProcHandler(t)
	ctx := context.Background()
	w2WantErrIs(t, w2Err(ch.GetOne(ctx, "note-b", nil)), errOwnerRequired, "GetOne")
	w2WantErrIs(t, w2Err(ch.ListAll(ctx, ListOptions{})), errOwnerRequired, "ListAll")
	w2WantErrIs(t, w2Err(ch.CountAll(ctx, ListOptions{})), errOwnerRequired, "CountAll")
	w2WantErrIs(t, w2Err(ch.UpdateOne(ctx, "note-b", map[string]any{"title": "pwned"})), errOwnerRequired, "UpdateOne")
	w2WantErrIs(t, ch.DeleteOne(ctx, "note-b"), errOwnerRequired, "DeleteOne")
	w2WantErrIs(t, w2Err(ch.BatchUpdateMany(ctx, []string{"note-b"}, []map[string]any{{"title": "x"}})), errOwnerRequired, "BatchUpdateMany")
	w2WantErrIs(t, w2Err(ch.BatchDeleteMany(ctx, []string{"note-b"})), errOwnerRequired, "BatchDeleteMany")
	w2RowCount(t, dbc, "onotes", "", 2)
	if title := w2QueryStr(t, dbc, "SELECT title FROM onotes WHERE id = $1", "note-b"); title != "Beta" {
		t.Fatalf("bob's row mutated; title=%q", title)
	}
}

func TestParseScopedFilters_CapsInListSize(t *testing.T) {
	vals := strings.Repeat("v|", maxScopedINEntries) + "v"
	if _, err := parseScopedFilters("id_in="+vals, nil, "comments"); err == nil {
		t.Fatalf("parseScopedFilters accepted IN list of %d entries (cap %d)", maxScopedINEntries+1, maxScopedINEntries)
	}
}

func w2AssertNoEvent(t *testing.T, got <-chan event.Event, wait time.Duration, msg string) {
	t.Helper()
	select {
	case ev := <-got:
		t.Fatalf("%s: %v", msg, ev.Data)
	case <-time.After(wait):
	}
}

func TestAmbientTxRollbackWithholdsEvents(t *testing.T) {
	ch, dbc := covNotesHandler(t)
	got := subscribeEvents(t, ch, event.EntityCreated)
	tx := w2Must(dbc.Begin())(t)
	ctx := db.WithTx(context.Background(), tx)
	w2Must(ch.CreateOne(ctx, map[string]any{"title": "phantom"}))(t)
	mustErr(t, w2Err(ch.CreateOne(ctx, map[string]any{"body": "no title"})))
	mustNoErr(t, tx.Rollback())
	w2RowCount(t, dbc, "notes", "", 0)
	w2AssertNoEvent(t, got, time.Second, "SECURITY: [event-integrity] EntityCreated delivered for rolled-back write")
}

func TestAmbientTxRollbackWithholdsUpdateEvents(t *testing.T) {
	ch, dbc := covNotesHandler(t)
	created := w2Must(ch.CreateOne(context.Background(), map[string]any{"title": "original"}))(t)
	id := created[ch.convertKey(ch.PrimaryKey[0])]
	got := subscribeEvents(t, ch, event.EntityUpdated)
	tx := w2Must(dbc.Begin())(t)
	w2Must(ch.UpdateOne(db.WithTx(context.Background(), tx), fmt.Sprint(id), map[string]any{"title": "phantom-edit"}))(t)
	mustNoErr(t, tx.Rollback())
	if title := w2QueryStr(t, dbc, "SELECT title FROM notes WHERE id = ?", id); title != "original" {
		t.Fatalf("rollback failed: title = %q, want original", title)
	}
	w2AssertNoEvent(t, got, time.Second, "SECURITY: [event-integrity] EntityUpdated delivered for rolled-back edit")
}

func TestAmbientTxCommitEmitsEvents(t *testing.T) {
	ch, dbc := covNotesHandler(t)
	got := subscribeEvents(t, ch, event.EntityCreated)
	tx := w2Must(dbc.Begin())(t)
	w2Must(ch.CreateOne(db.WithTx(context.Background(), tx), map[string]any{"title": "durable"}))(t)
	mustNoErr(t, tx.Commit())
	w2RowCount(t, dbc, "notes", "", 1)
	select {
	case ev := <-got:
		if data, ok := ev.Data.(map[string]any); !ok || data[eventKeyEntity] != "notes" {
			t.Errorf("EntityCreated payload malformed: %v", ev.Data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EntityCreated not delivered after ambient tx commit")
	}
	w2AssertNoEvent(t, got, 200*time.Millisecond, "duplicate EntityCreated delivered")
}

func TestAmbientTxQueuePublishesOnDrainOnly(t *testing.T) {
	ch, dbc := covNotesHandler(t)
	got := subscribeEvents(t, ch, event.EntityCreated)
	tx := w2Must(dbc.Begin())(t)
	ctx, queue := db.WithTxQueue(context.Background(), tx)
	w2Must(ch.CreateOne(ctx, map[string]any{"title": "queued"}))(t)
	mustNoErr(t, tx.Commit())
	w2AssertNoEvent(t, got, 300*time.Millisecond, "EntityCreated published before queue drained")
	queue.RunAfterCommit()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("EntityCreated not delivered after queue drained")
	}
}

func TestAmbientFallbackEmitsNothing(t *testing.T) {
	ch, dbc := covNotesHandler(t)
	got := subscribeEvents(t, ch, event.EntityCreated)
	tx := w2Must(dbc.Begin())(t)
	defer tx.Rollback()
	ctx := db.WithTx(context.Background(), tx)
	txCh := *ch
	txCh.DB = tx
	txCh.EmitEvent(ctx, event.EntityCreated, map[string]any{"id": "r1", "title": "x"})
	ch.EmitEvent(ctx, event.EntityCreated, map[string]any{"title": "no id here"})
	w2AssertNoEvent(t, got, 300*time.Millisecond, "unconfirmable emission published before transaction ended")
}

func TestInTxRollsBackWhenFnPanics(t *testing.T) {
	ch, dbc := covNotesHandler(t)
	dbc.SetMaxOpenConns(1)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic did not propagate out of inTx")
			}
		}()
		_ = ch.inTx(context.Background(), func(context.Context, *CrudHandler) error { panic("boom inside the transaction") })
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var n int
	if err := dbc.QueryRowContext(ctx, "SELECT COUNT(*) FROM notes").Scan(&n); err != nil {
		t.Fatalf("connection still held after panicking fn: %v", err)
	}
}

func TestFieldMutationDuringServeIsRaceFree(t *testing.T) {
	ch, _ := newTestHandler(t, makeEntityConfig("race_notes", "race_notes", "user_id", []schema.Field{
		strField("user_id", true), strField("title"), strField("body"),
	}), `CREATE TABLE race_notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, body TEXT)`)
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				if rr := doHTTP(t, ch.List(), http.MethodGet, "/race_notes?fields=title", nil, asUser("alice")); rr.Code != http.StatusOK {
					t.Errorf("SECURITY: [field-cache] list = %d (%s) during unrelated Hidden mutation", rr.Code, rr.Body.String())
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			ch.Entity.Config.Fields[3].Hidden = !ch.Entity.Config.Fields[3].Hidden
		}
	}()
	time.Sleep(1200 * time.Millisecond)
	stop.Store(true)
	wg.Wait()
}

func w2AssertNoStore(t *testing.T, rec *httptest.ResponseRecorder, label string) {
	t.Helper()
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("SECURITY: [crud-rest-cachectl] %s carries Cache-Control %q, want no-store", label, cc)
	}
}

func w2CursorQueryFromLink(link string) string {
	if !strings.Contains(link, "cursor=") {
		return ""
	}
	i, j := strings.IndexByte(link, '<'), strings.IndexByte(link, '>')
	if i < 0 || j <= i {
		return ""
	}
	u := link[i+1 : j]
	if k := strings.IndexByte(u, '?'); k >= 0 {
		return u[k:]
	}
	return ""
}

func TestCrudRedScopedRowsNoStore(t *testing.T) {
	ch, dbc := newTestHandler(t, makeEntityConfig("notes", "notes", "user_id", []schema.Field{strField("user_id", true), strField("title")}),
		`CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`)
	mustExec(t, dbc, `INSERT INTO notes (id, user_id, title) VALUES ('a1','alice','alice-note'), ('b1','bob','bob-note')`)
	list := doHTTP(t, ch.List(), http.MethodGet, "/notes", nil, asUser("alice"))
	wantStatus(t, list, http.StatusOK)
	if !strings.Contains(list.Body.String(), "alice-note") || strings.Contains(list.Body.String(), "bob-note") {
		t.Fatalf("setup broken: list is not owner-scoped: %s", list.Body.String())
	}
	w2AssertNoStore(t, list, "GET /notes")
	one := doHTTP(t, ch.Get(), http.MethodGet, "/notes/a1", nil, asUser("alice"), withPathID("a1"))
	wantStatus(t, one, http.StatusOK)
	w2AssertNoStore(t, one, "GET /notes/a1")
	if q := w2CursorQueryFromLink(list.Header().Get("Link")); q != "" {
		w2AssertNoStore(t, doHTTP(t, ch.List(), http.MethodGet, "/notes"+q, nil, asUser("alice")), "cursor "+q)
	}
}

// --- Section 6: Hidden-row writes honour BeforeGet read hooks ---

func w2CheckHiddenRecordWrite(t *testing.T, name, method, body string, h func(*CrudHandler) http.HandlerFunc, wantVisible int) {
	t.Helper()
	notes := hookScopedNotes(t, teamScope("a"))
	at := func(id string) (int, string) {
		return serveWrite(t, h(notes), method, "/notes/"+id, body, map[string]string{"id": id})
	}
	hCode, hBody := at("n2")
	if hCode != http.StatusNotFound {
		t.Errorf("SECURITY: %s hidden row = %d %s, want 404", name, hCode, hBody)
	}
	if got := noteBody(t, notes.DB, "n2"); got != "B-NOTE-SECRET" {
		t.Errorf("SECURITY: %s wrote hidden row: body now %q", name, got)
	}
	if mCode, mBody := at("n404"); mCode != hCode || mBody != hBody {
		t.Errorf("SECURITY: hidden (%d %s) != missing (%d %s)", hCode, hBody, mCode, mBody)
	}
	if wantVisible == 0 {
		return
	}
	if code, resp := at("n1"); code != wantVisible {
		t.Errorf("%s visible row = %d %s, want %d", name, code, resp, wantVisible)
	}
	if got := noteBody(t, notes.DB, "n1"); got == "A-NOTE" {
		t.Errorf("%s visible row wrote nothing", name)
	}
}

func TestHiddenRowRecordWritesAnswer404(t *testing.T) {
	for _, w := range []struct {
		name, method, body string
		h                  func(*CrudHandler) http.HandlerFunc
		ok                 int
	}{
		{"put", http.MethodPut, `{"body":"OVERWRITTEN"}`, (*CrudHandler).Update, http.StatusOK},
		{"patch", http.MethodPatch, `{"body":"OVERWRITTEN"}`, (*CrudHandler).Update, http.StatusOK},
		{"patch invalid body", http.MethodPatch, `{"body":12}`, (*CrudHandler).Update, 0},
		{"delete", http.MethodDelete, ``, (*CrudHandler).Delete, http.StatusNoContent},
	} {
		t.Run(w.name, func(t *testing.T) { w2CheckHiddenRecordWrite(t, w.name, w.method, w.body, w.h, w.ok) })
	}
}

func TestHiddenRowWriteHookErrorFailsClosed(t *testing.T) {
	notes := hookScopedNotes(t, func(context.Context, any) error { return errors.New("no read") })
	code, body := serveWrite(t, notes.Update(), http.MethodPatch, "/notes/n1", `{"body":"OVERWRITTEN"}`, map[string]string{"id": "n1"})
	if code != http.StatusNotFound || noteBody(t, notes.DB, "n1") != "A-NOTE" {
		t.Errorf("SECURITY: update under refusing BeforeGet = %d %s, body=%q", code, body, noteBody(t, notes.DB, "n1"))
	}
	code, body = serveWrite(t, notes.Delete(), http.MethodDelete, "/notes/n1", "", map[string]string{"id": "n1"})
	if code != http.StatusNotFound || noteBody(t, notes.DB, "n1") != "A-NOTE" {
		t.Errorf("SECURITY: delete under refusing BeforeGet = %d %s, body=%q", code, body, noteBody(t, notes.DB, "n1"))
	}
}

func w2CheckHiddenBatch(t *testing.T, name, method string, h func(*CrudHandler) http.HandlerFunc, body func(string) string) {
	t.Helper()
	notes := hookScopedNotes(t, teamScope("a"))
	hCode, hBody := serveWrite(t, h(notes), method, "/notes/_batch", body("n2"), nil)
	if hCode != http.StatusBadRequest {
		t.Errorf("SECURITY: %s hidden row = %d %s, want 400", name, hCode, hBody)
	}
	if got := noteBody(t, notes.DB, "n2"); got != "B-NOTE-SECRET" {
		t.Errorf("SECURITY: %s wrote hidden row: %q", name, got)
	}
	if got := noteBody(t, notes.DB, "n1"); got != "A-NOTE" {
		t.Errorf("%s committed visible item despite later failure: %q", name, got)
	}
	if mCode, mBody := serveWrite(t, h(notes), method, "/notes/_batch", body("n404"), nil); mCode != hCode || mBody != hBody {
		t.Errorf("SECURITY: hidden (%d %s) != missing (%d %s)", hCode, hBody, mCode, mBody)
	}
	if code, resp := serveWrite(t, h(notes), method, "/notes/_batch", body("n3"), nil); code != http.StatusOK {
		t.Errorf("%s visible rows = %d %s, want 200", name, code, resp)
	}
}

func TestHiddenRowBatchWritesFailLikeMissing(t *testing.T) {
	for _, b := range []struct {
		name, method string
		h            func(*CrudHandler) http.HandlerFunc
		body         func(string) string
	}{
		{"batch update", http.MethodPatch, (*CrudHandler).BatchUpdate, func(id string) string {
			return `{"items":[{"id":"n1","body":"A-EDITED"},{"id":"` + id + `","body":"OVERWRITTEN"}]}`
		}},
		{"batch delete", http.MethodDelete, (*CrudHandler).BatchDelete, func(id string) string { return `{"ids":["n1","` + id + `"]}` }},
	} {
		t.Run(b.name, func(t *testing.T) { w2CheckHiddenBatch(t, b.name, b.method, b.h, b.body) })
	}
}

func w2AssertState(t *testing.T, dbc *sql.DB, id, want, msg string) {
	t.Helper()
	if st, _ := readStateInvoice(t, dbc, id); st != want {
		t.Errorf("%s: state=%q, want %q", msg, st, want)
	}
}

func TestHiddenRowTransitionAnswers404(t *testing.T) {
	ch, dbc := statesWorld(t)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok {
			p.AddWhere("number <> $1", "row hidden")
		}
		return nil
	})
	seedStateInvoice(t, dbc, "hidden", "draft", nil)
	seedStateInvoice(t, dbc, "shown", "draft", nil)
	r := statesRouter(ch)
	move := func(id string) (int, string) {
		rec := doRouter(t, r, http.MethodPost, "/invoices/"+id+"/transitions/issue", nil, withHeader("Content-Type", "application/json"))
		return rec.Code, rec.Body.String()
	}
	hCode, hBody := move("hidden")
	if hCode != http.StatusNotFound {
		t.Errorf("SECURITY: hidden transition = %d %s, want 404", hCode, hBody)
	}
	w2AssertState(t, dbc, "hidden", "draft", "SECURITY: hidden row moved")
	if mCode, mBody := move("missing"); mCode != hCode || mBody != hBody {
		t.Errorf("SECURITY: hidden (%d %s) != missing (%d %s)", hCode, hBody, mCode, mBody)
	}
	if code, body := move("shown"); code != http.StatusOK {
		t.Errorf("visible move = %d %s, want 200", code, body)
	}
	w2AssertState(t, dbc, "shown", "open", "visible row did not move")
	w2WantErrIs(t, w2Err(ch.RunTransition(WithReadHooks(context.Background()), "hidden", "issue")), errNotFound, "in-proc RunTransition hidden")
	w2AssertState(t, dbc, "hidden", "draft", "in-proc RunTransition moved hidden")
	ch.Entity.MarkAudited()
	override := WithStateOverride(WithReadHooks(context.Background()), "repair")
	w2WantErrIs(t, w2Err(ch.UpdateOne(override, "hidden", map[string]any{"status": "void"})), errNotFound, "state override hidden")
	w2AssertState(t, dbc, "hidden", "draft", "state override wrote hidden")
	w2Must(ch.UpdateOne(override, "shown", map[string]any{"status": "void"}))(t)
	w2Must(ch.RunTransition(context.Background(), "hidden", "issue"))(t)
}

func w2CheckHiddenInProc(t *testing.T, call func(*CrudHandler, context.Context, string) error) {
	t.Helper()
	notes := hookScopedNotes(t, teamScope("a"))
	hooked := WithReadHooks(context.Background())
	hErr := call(notes, hooked, "n2")
	w2WantErrIs(t, hErr, errNotFound, t.Name()+" hidden")
	if got := noteBody(t, notes.DB, "n2"); got != "B-NOTE-SECRET" {
		t.Errorf("SECURITY: %s wrote hidden row: %q", t.Name(), got)
	}
	if mErr := call(notes, hooked, "n404"); mErr == nil || hErr == nil || mErr.Error() != hErr.Error() {
		t.Errorf("SECURITY: hidden (%v) != missing (%v)", hErr, mErr)
	}
	mustNoErr(t, call(notes, hooked, "n1"))
	mustNoErr(t, call(notes, context.Background(), "n2"))
}

func TestHiddenRowInProcessWritesHonourReadHooks(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(*CrudHandler, context.Context, string) error
	}{
		{"UpdateOne", func(ch *CrudHandler, ctx context.Context, id string) error {
			return w2Err(ch.UpdateOne(ctx, id, map[string]any{"body": "OVERWRITTEN"}))
		}},
		{"DeleteOne", (*CrudHandler).DeleteOne},
		{"UpdateTarget", func(ch *CrudHandler, ctx context.Context, id string) error { return w2Err(ch.UpdateTarget(ctx, id)) }},
		{"BatchUpdateMany", func(ch *CrudHandler, ctx context.Context, id string) error {
			return w2Err(ch.BatchUpdateMany(ctx, []string{id}, []map[string]any{{"body": "OVERWRITTEN"}}))
		}},
		{"BatchDeleteMany", func(ch *CrudHandler, ctx context.Context, id string) error {
			return w2Err(ch.BatchDeleteMany(ctx, []string{id}))
		}},
	} {
		t.Run(c.name, func(t *testing.T) { w2CheckHiddenInProc(t, c.call) })
	}
}

func w2HiddenSoftDeleteSetup(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, dbc := setupSoftDeleteWorld(t)
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok {
			p.AddWhere("title NOT LIKE $1", "row hidden%")
		}
		return nil
	})
	seedInvoice(t, dbc, "hidden-trashed", "alice", "2026-01-01T00:00:00Z")
	seedInvoice(t, dbc, "hidden-live", "alice", nil)
	seedInvoice(t, dbc, "shown-trashed", "alice", "2026-01-01T00:00:00Z")
	seedInvoice(t, dbc, "shown-live", "alice", nil)
	return ch, dbc
}

func w2CheckHiddenSoftDelete(t *testing.T, name, target, other, visible string, call func(*CrudHandler, context.Context, string) error, done func(*testing.T, *sql.DB, string) bool) {
	t.Helper()
	ch, dbc := w2HiddenSoftDeleteSetup(t)
	ctx := WithReadHooks(ctxWithUser("alice"))
	hErr := call(ch, ctx, target)
	w2WantErrIs(t, hErr, errNotFound, name+" hidden")
	if done(t, dbc, target) {
		t.Errorf("SECURITY: %s took effect on hidden row", name)
	}
	w2WantErrIs(t, call(ch, ctx, other), errNotFound, name+" other hidden")
	if mErr := call(ch, ctx, "missing"); mErr == nil || mErr.Error() != hErr.Error() {
		t.Errorf("SECURITY: hidden (%v) != missing (%v)", hErr, mErr)
	}
	mustNoErr(t, call(ch, ctx, visible))
	if !done(t, dbc, visible) {
		t.Errorf("%s visible row took no effect", name)
	}
}

func TestHiddenRowRestorePurgeAnswerNotFound(t *testing.T) {
	for _, op := range []struct {
		name, target, other, visible string
		call                         func(*CrudHandler, context.Context, string) error
		done                         func(*testing.T, *sql.DB, string) bool
	}{
		{"RestoreOne", "hidden-trashed", "hidden-live", "shown-trashed", (*CrudHandler).RestoreOne,
			func(t *testing.T, dbc *sql.DB, id string) bool { return rowDeletedAt(t, dbc, "invoices", id) }},
		{"PurgeOne", "hidden-trashed", "hidden-live", "shown-trashed", (*CrudHandler).PurgeOne,
			func(t *testing.T, dbc *sql.DB, id string) bool {
				return rowCount(t, dbc, "invoices", "id = '"+id+"'") == 0
			}},
		{"DeleteOne (soft)", "hidden-live", "hidden-trashed", "shown-live", (*CrudHandler).DeleteOne,
			func(t *testing.T, dbc *sql.DB, id string) bool { return !rowDeletedAt(t, dbc, "invoices", id) }},
	} {
		t.Run(op.name, func(t *testing.T) {
			w2CheckHiddenSoftDelete(t, op.name, op.target, op.other, op.visible, op.call, op.done)
		})
	}
}

func TestHiddenRowCheckKeepsWriteScope(t *testing.T) {
	ch, dbc := setupSoftDeleteWorld(t)
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok {
			p.AddWhere("title NOT LIKE $1", "row hidden%")
		}
		return nil
	})
	seedInvoice(t, dbc, "bobs", "bob", nil)
	seedInvoice(t, dbc, "trashed", "alice", "2026-01-01T00:00:00Z")
	ctx := WithReadHooks(ctxWithUser("alice"))
	invalid := func(id string) error { return w2Err(ch.UpdateOne(ctx, id, map[string]any{"title": 12})) }
	missing := invalid("missing")
	w2WantErrIs(t, missing, errNotFound, "invalid missing")
	for _, id := range []string{"bobs", "trashed"} {
		if err := invalid(id); err == nil || err.Error() != missing.Error() {
			t.Errorf("SECURITY: invalid update of %s = %v, missing = %v", id, err, missing)
		}
	}
}

func TestHiddenRowUpsertRefusedAsForeign(t *testing.T) {
	notes := hookScopedNotes(t, teamScope("a"))
	hooked := WithReadHooks(context.Background())
	w2WantErrIs(t, w2Err(notes.UpsertOne(hooked, map[string]any{"id": "n2", "team_id": "a", "body": "OVERWRITTEN"})), errUpsertForeignRow, "upsert hidden")
	if got := noteBody(t, notes.DB, "n2"); got != "B-NOTE-SECRET" {
		t.Errorf("SECURITY: upsert wrote hidden row: %q", got)
	}
	var team string
	if err := notes.DB.QueryRowContext(context.Background(), `SELECT team_id FROM notes WHERE id = 'n2'`).Scan(&team); err != nil || team != "b" {
		t.Errorf("SECURITY: upsert moved hidden row's team: %q %v", team, err)
	}
	w2Must(notes.UpsertOne(hooked, map[string]any{"id": "n1", "body": "A-UPSERTED"}))(t)
	if got := noteBody(t, notes.DB, "n1"); got != "A-UPSERTED" {
		t.Errorf("upsert visible wrote %q", got)
	}
	w2Must(notes.UpsertOne(hooked, map[string]any{"id": "n9", "team_id": "a", "body": "NEW"}))(t)
	w2Must(notes.UpsertOne(context.Background(), map[string]any{"id": "n2", "body": "B-UPSERTED"}))(t)
}

// --- Section 7: Error leaks, IDOR/streaming/nested filters, logscrub, mass assignment, projection, sort ---

func w2SeededPosts(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, dbc := newTestHandler(t, makeEntityConfig("posts", "posts", "", []schema.Field{strField("title")}),
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`)
	seedRows(t, dbc, "posts", []map[string]any{{"id": "p1", "title": "hello"}})
	return ch, dbc
}

func w2AssertNoDriverLeak(t *testing.T, label, body string, extra ...string) {
	t.Helper()
	lower := strings.ToLower(body)
	for _, bad := range append([]string{"database is closed", "sql:"}, extra...) {
		if strings.Contains(lower, bad) {
			t.Fatalf("SECURITY: [%s] leaked raw driver text (%q): %s", label, bad, body)
		}
	}
}

func TestList_CountQueryErrorDoesNotLeakDriverText(t *testing.T) {
	ch, dbc := w2SeededPosts(t)
	_ = dbc.Close()
	w2AssertNoDriverLeak(t, "crud-error", doHTTP(t, ch.List(), http.MethodGet, "/posts", nil).Body.String())
}

func TestCursorListErrorDoesNotLeakDriverText(t *testing.T) {
	ch, dbc := w2SeededPosts(t)
	_ = dbc.Close()
	w2AssertNoDriverLeak(t, "crud-error", doHTTP(t, ch.List(), http.MethodGet, "/posts?cursor=", nil).Body.String(), "query failed:", "scan failed:")
}

func TestGet_QueryErrorDoesNotLeakDriverText(t *testing.T) {
	ch, dbc := w2SeededPosts(t)
	_ = dbc.Close()
	w2AssertNoDriverLeak(t, "crud-error", doHTTP(t, ch.Get(), http.MethodGet, "/posts/p1", nil, withPathID("p1")).Body.String())
}

func w2AssertHookErrNotLeaked(t *testing.T, hookPoint hook.HookType, h func(*CrudHandler) http.HandlerFunc, path string, opts ...reqOpt) {
	t.Helper()
	ch, _ := w2SeededPosts(t)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hookPoint, func(context.Context, any) error { return errors.New("super-secret-hook-message") })
	rec := doHTTP(t, h(ch), http.MethodGet, path, nil, opts...)
	assertBodyNotContains(t, rec, "super-secret-hook-message", "crud-error", "hook leaked internal error")
}

func TestList_AfterListHookErrorDoesNotLeakMessage(t *testing.T) {
	w2AssertHookErrNotLeaked(t, hook.AfterList, (*CrudHandler).List, "/posts")
}

func TestGet_AfterGetHookErrorDoesNotLeakMessage(t *testing.T) {
	w2AssertHookErrNotLeaked(t, hook.AfterGet, (*CrudHandler).Get, "/posts/p1", withPathID("p1"))
}

func TestServeStreamingList_AnonymousOwnerScopedRequestReturnsNoRows(t *testing.T) {
	installOwnerExtractor(t)
	ch, dbc := setupOwnerScopedHandler(t)
	seedRow(t, dbc, "log-a1", "alice", "alice secret")
	seedRow(t, dbc, "log-b1", "bob", "bob secret")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/logs?stream=true", nil)
	ch.ServeStreamingList(context.Background(), rec, req, []string{"id", "user_id", "notes"}, nil, nil, nil, 1, 10, nil)
	if rec.Code != http.StatusUnauthorized {
		resp := decodeListResponse(t, rec.Body.String())
		if resp.Total != 0 || len(resp.Data) != 0 {
			t.Fatalf("SECURITY: [stream-owner] anonymous streaming list returned %d rows", len(resp.Data))
		}
	}
}

func TestServeStreamingList_DBErrorsDoNotLeakDriverText(t *testing.T) {
	installOwnerExtractor(t)
	ch, dbc := setupOwnerScopedHandler(t)
	seedRow(t, dbc, "log-a1", "alice", "alice secret")
	req := withTestUser(httptest.NewRequest(http.MethodGet, "/api/logs?stream=true", nil), "alice")
	_ = dbc.Close()
	rec := httptest.NewRecorder()
	ch.ServeStreamingList(context.Background(), rec, req, []string{"id", "user_id", "notes"}, nil, nil, nil, 1, 10, nil)
	w2AssertNoDriverLeak(t, "stream-error", rec.Body.String())
}

func w2AssertUnsafeNested(t *testing.T, label string, rel entity.Relation, field, val string) {
	t.Helper()
	if sqlStr, _ := buildExistsSubquery("posts", []string{"id"}, nestedFilter{Relation: rel, Field: field, Op: filter.OpEq, Value: val}); strings.Contains(sqlStr, "OR 1=1") {
		t.Fatalf("SECURITY: [nested-filter] %s embeds attacker field verbatim: %s", label, sqlStr)
	}
}

func TestNestedFilter_ManyToOneRejectsUnsafeFieldName(t *testing.T) {
	w2AssertUnsafeNested(t, "many-to-one", entity.Relation{Type: entity.RelManyToOne, Entity: "users", ForeignKey: []string{"author_id"}}, "name OR 1=1 --", "alice")
}

func TestNestedFilter_HasManyRejectsUnsafeFieldName(t *testing.T) {
	w2AssertUnsafeNested(t, "has-many", entity.Relation{Type: entity.RelHasMany, Entity: "comments", ForeignKey: []string{"post_id"}}, "body OR 1=1 --", "x")
}

func TestNestedFilter_ManyToManyRejectsUnsafeFieldName(t *testing.T) {
	w2AssertUnsafeNested(t, "many-to-many", entity.Relation{
		Type: entity.RelManyToMany, Entity: "tags", ForeignKey: []string{"tag_id"},
		Through: "post_tags", LocalKey: "post_id", ForeignKeyTarget: "id",
	}, "label OR 1=1 --", "x")
}

func TestStreamDirectWithHooksRefuses(t *testing.T) {
	installOwnerExtractor(t)
	ch, dbc := setupOwnerScopedHandler(t)
	dbc.SetMaxOpenConns(1)
	seedRow(t, dbc, "log-a1", "alice", "alice secret")
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		p, _ := data.(*hook.ListPayload)
		for i := range p.Results {
			delete(p.Results[i], "notes")
		}
		return nil
	})
	req := withTestUser(httptest.NewRequest(http.MethodGet, "/logs?stream=true", nil), "alice")
	rec := httptest.NewRecorder()
	ch.ServeStreamingList(req.Context(), rec, req, []string{"id", "user_id", "notes"}, nil, nil, nil, 1, 10, nil)
	wantStatus(t, rec, http.StatusBadRequest)
	assertBodyNotContains(t, rec, "alice secret", "stream-hook", "AfterList redaction bypassed by direct streaming")
}

func TestLogfScrubsControlBytes(t *testing.T) {
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) }()
	logf("crud: get query failed: %v", errors.New("invalid input syntax for type uuid: \"\x1b[2J\nFORGED\""))
	got := strings.TrimSuffix(buf.String(), "\n")
	if strings.ContainsAny(got, "\x1b\n\r") || !strings.Contains(got, "%1b[2J%0aFORGED") {
		t.Fatalf("log line = %q, want controls percent-encoded", got)
	}
}

func TestCrudLogsOnlyThroughLogf(t *testing.T) {
	files, err := filepath.Glob("*.go")
	mustNoErr(t, err)
	raw := regexp.MustCompile(`\blog\.(Printf|Println|Print)\(`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "logscrub.go" {
			continue
		}
		src, err := os.ReadFile(f)
		mustNoErr(t, err)
		for i, line := range strings.Split(string(src), "\n") {
			if raw.MatchString(line) {
				t.Errorf("%s:%d logs raw; use logf: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

func TestMassAssignment_FieldInjection(t *testing.T) {
	for _, tc := range [][3]string{
		{"user_id_injection", `{"content":"test","user_id":"victim"}`, "client sets user_id to victim"},
		{"role_injection", `{"content":"test","role":"admin"}`, "client injects role=admin"},
		{"nested_json_settings", `{"content":"test","settings":"{\"is_admin\":true}"}`, "nested JSON privilege escalation"},
	} {
		t.Run(tc[0], func(t *testing.T) {
			cfg := entity.EntityConfig{
				Table: "profiles", Fields: []schema.Field{strField("user_id", true), strField("content"), strField("role"), strField("settings")},
				Scope: &entity.ScopeConfig{OwnerField: "user_id"},
			}.WithTimestamps(false)
			ch, dbc := newTestHandler(t, cfg, `CREATE TABLE profiles (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, content TEXT, role TEXT, settings TEXT)`)
			rr := doHTTP(t, ch.Create(), http.MethodPost, "/profiles", tc[1], asUser("alice"))
			var storedOwner string
			err := dbc.QueryRow("SELECT user_id FROM profiles LIMIT 1").Scan(&storedOwner)
			if err != nil && err != sql.ErrNoRows {
				t.Fatalf("read user_id: %v", err)
			}
			if tc[0] == "user_id_injection" {
				if err == nil && storedOwner == "victim" {
					t.Errorf("SECURITY: [mass_assign] injected user_id persisted as %q", storedOwner)
				}
				assertBodyNotContains(t, rr, `"user_id":"victim"`, "mass_assign", tc[2])
			}
		})
	}
}

func w2ProjDocs(t *testing.T, extra ...schema.Field) (*CrudHandler, *sql.DB) {
	t.Helper()
	fields := append([]schema.Field{strField("user_id", true), strField("title")}, extra...)
	cols := "id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT"
	for _, f := range extra {
		cols += ", " + f.Name + " TEXT"
	}
	return newTestHandler(t, entity.EntityConfig{
		Table: "documents", Fields: fields, Scope: &entity.ScopeConfig{OwnerField: "user_id"},
	}.WithTimestamps(false), "CREATE TABLE documents ("+cols+")")
}

func TestProjection_HiddenFieldNotExposed(t *testing.T) {
	ch, dbc := w2ProjDocs(t, schema.Field{Name: "internal_notes", Type: schema.String, Hidden: true})
	seedRows(t, dbc, "documents", []map[string]any{{"id": "doc-1", "user_id": "alice", "title": "Public Doc", "internal_notes": "secret internal review"}})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/documents?fields=internal_notes", nil, asUser("alice"))
	assertBodyNotContains(t, rec, "secret internal review", "projection", "hidden field exposed via ?fields=")
}

func TestProjection_UnknownFieldReturnsError(t *testing.T) {
	ch, _ := w2ProjDocs(t)
	assertStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/documents?fields=nonexistent_col", nil, asUser("alice")), http.StatusBadRequest, "projection", "unknown field must return 400")
}

func TestProjection_WildcardDoesNotBypassOwnerScope(t *testing.T) {
	ch, dbc := w2ProjDocs(t)
	seedRows(t, dbc, "documents", []map[string]any{
		{"id": "doc-1", "user_id": "alice", "title": "Alice Doc"},
		{"id": "doc-2", "user_id": "bob", "title": "Bob Doc"},
	})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/documents?fields=title", nil)
	assertStatus(t, rec, http.StatusUnauthorized, "projection", "anonymous ?fields= bypassed owner scope")
	assertBodyNotContains(t, rec, "Alice Doc", "projection", "projection leaked data without auth")
}

func w2SortItems(t *testing.T, extra ...schema.Field) (*CrudHandler, *sql.DB) {
	t.Helper()
	fields := append([]schema.Field{strField("title")}, extra...)
	cols := "id TEXT PRIMARY KEY, title TEXT"
	for _, f := range extra {
		cols += ", " + f.Name + " TEXT"
	}
	return newTestHandler(t, makeEntityConfig("items", "items", "", fields), "CREATE TABLE items ("+cols+")")
}

func TestList_RejectsHiddenSort(t *testing.T) {
	ch, dbc := w2SortItems(t, schema.Field{Name: "api_key", Type: schema.String, Hidden: true})
	seedRows(t, dbc, "items", []map[string]any{{"id": "i-1", "title": "a", "api_key": "AAA"}, {"id": "i-2", "title": "b", "api_key": "BBB"}})
	if rec := doHTTP(t, ch.List(), http.MethodGet, "/items?sort=api_key", nil); rec.Code == http.StatusOK {
		t.Fatalf("List accepted sort on Hidden field (body=%s)", rec.Body)
	}
}

func TestList_RejectsUnknownSort(t *testing.T) {
	ch, dbc := w2SortItems(t)
	seedRows(t, dbc, "items", []map[string]any{{"id": "i-1", "title": "a"}})
	if rec := doHTTP(t, ch.List(), http.MethodGet, "/items?sort=password", nil); rec.Code == http.StatusOK {
		t.Fatalf("List accepted unknown sort field (body=%s)", rec.Body)
	}
}

func TestList_RejectsControlBytesInSort(t *testing.T) {
	ch, dbc := w2SortItems(t)
	seedRows(t, dbc, "items", []map[string]any{{"id": "i-1", "title": "a"}})
	for _, payload := range []string{"title\nadmin", "title\rprobe", "title\x00x", "title\x1b[0;31m"} {
		q := url.Values{"sort": {payload}}.Encode()
		if rec := doHTTP(t, ch.List(), http.MethodGet, "/items?"+q, nil); rec.Code == http.StatusOK {
			t.Fatalf("List accepted control-byte sort %q (body=%s)", payload, rec.Body)
		}
	}
}

// --- Section 8: NoQuery surfaces and redaction oracle ---

func w2DefineBad(t *testing.T, want, name string, cfg entity.EntityConfig) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("Define(%s) did not panic (want %q)", name, want)
		}
		if msg, ok := r.(string); !ok || !strings.Contains(msg, want) {
			t.Fatalf("panic = %v, want %q", r, want)
		}
	}()
	entity.Define(name, cfg)
}

func TestNoQueryAcrossRelationSurfaces(t *testing.T) {
	ch, _ := setupNoQueryRelated(t)
	for _, c := range [][2]string{
		{"nested_filter_eq", "/nq_posts?author.secret=SECRET-042"},
		{"nested_filter_like", "/nq_posts?author.secret_like=SECRET-0"},
		{"scoped_include_eq", "/nq_posts?include=author(secret=SECRET-042)"},
		{"scoped_include_like", "/nq_posts?include=author(secret_like=SECRET-0)"},
	} {
		t.Run(c[0], func(t *testing.T) {
			rec := doHTTP(t, ch.List(), http.MethodGet, c[1], nil, asUser("u1"))
			wantStatus(t, rec, http.StatusBadRequest)
			if !strings.Contains(rec.Body.String(), "secret") {
				t.Errorf("rejection should name the field: %s", rec.Body)
			}
		})
	}
}

func TestNoQueryStillReadableThroughInclude(t *testing.T) {
	ch, _ := setupNoQueryRelated(t)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/nq_posts?include=author", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("NoQuery field vanished from include payload: %s", rec.Body)
	}
}

func TestNoQueryAbsentFromAgentSurfaces(t *testing.T) {
	ch, _ := setupNoQueryRelated(t)
	authors := w2Must(ch.Registry.Get("nq_authors"))(t)
	t.Run("mcp_list_tool_schema", func(t *testing.T) {
		props, _ := listToolSchema(authors, nil)["properties"].(map[string]any)
		if _, ok := props["secret"]; ok {
			t.Error("MCP list tool advertises a filter arg for a NoQuery field")
		}
		if _, ok := props["name"]; !ok {
			t.Error("MCP list tool dropped a normal filterable field")
		}
	})
	t.Run("llm_md_filter_section", func(t *testing.T) {
		md := EntityLLMMD(authors)
		if !strings.Contains(md, "not filterable/sortable") {
			t.Error("llm.md field table does not flag the NoQuery column")
		}
		for line := range strings.SplitSeq(md, "\n") {
			if strings.Contains(line, "secret_like") {
				t.Errorf("llm.md advertises filter example on NoQuery field: %q", line)
			}
		}
	})
}

func TestNoQueryCursorFieldRejectedAtDefine(t *testing.T) {
	w2DefineBad(t, "cursor field", "nq_cursor_bad", entity.EntityConfig{
		Fields:     []schema.Field{{Name: "body", Type: schema.String, NoQuery: true}},
		Pagination: &entity.PaginationConfig{CursorField: "body"},
	})
}

func TestNoQuerySearchFieldRejectedAtDefine(t *testing.T) {
	w2DefineBad(t, "NoQuery", "nq_search_bad", entity.EntityConfig{
		Fields:       []schema.Field{{Name: "body", Type: schema.String, NoQuery: true}},
		SearchFields: []string{"body"},
	})
}

func TestNoQuerySurvivesDeclarationRoundTrip(t *testing.T) {
	orig := entity.EntityDeclaration{
		Name:   "cards",
		Fields: []entity.FieldDeclaration{{Name: "number", Type: "string", NoQuery: true}, {Name: "label", Type: "string"}},
	}
	blob := w2Must(json.Marshal(orig))(t)
	if !strings.Contains(string(blob), "no_query") {
		t.Fatalf("NoQuery has no JSON representation: %s", blob)
	}
	cfg := w2Must(decodeBodyJSON[entity.EntityDeclaration](t, string(blob)).Config())(t)
	for _, f := range cfg.Fields {
		if f.Name == "number" {
			if !f.NoQuery {
				t.Fatal("NoQuery lost converting declaration to EntityConfig")
			}
			return
		}
	}
	t.Fatalf("NoQuery field did not survive round trip: %#v", cfg.Fields)
}

func TestNoQueryPrimaryKeyRejectedAsDefaultCursor(t *testing.T) {
	w2DefineBad(t, "cursor field", "nq_pk_cursor", entity.EntityConfig{
		Fields: []schema.Field{{Name: "id", Type: schema.String, NoQuery: true}, strField("body")},
	})
}

func TestPlainEntityDefinesWithoutCursorPanic(t *testing.T) {
	edgeNoPanic(t, "Define plain entity with NoQuery non-PK", func() {
		entity.Define("nq_plain_ok", entity.EntityConfig{
			Fields: []schema.Field{strField("title"), {Name: "masked", Type: schema.String, NoQuery: true}},
		})
	})
}

func TestNoQueryPKRejectedAsCompositeTiebreak(t *testing.T) {
	w2DefineBad(t, "cursor field", "nq_composite_pk", entity.EntityConfig{
		Fields:     []schema.Field{{Name: "id", Type: schema.String, NoQuery: true}, {Name: "created_at", Type: schema.Timestamp}},
		Pagination: &entity.PaginationConfig{CursorFields: []string{"created_at"}},
	})
}

func TestCursorFieldNoQueryKeyPanics(t *testing.T) {
	w2DefineBad(t, `cursor field "id" is NoQuery`, "nq_single_cursor", entity.EntityConfig{
		Fields:     []schema.Field{{Name: "id", Type: schema.String, NoQuery: true}, intField("seq", true)},
		Pagination: &entity.PaginationConfig{CursorField: "seq"},
	})
}

func w2AddAfterGetMask(ch *CrudHandler) {
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok {
			if _, has := p.Result["body"]; has {
				p.Result["body"] = "REDACTED"
			}
		}
		return nil
	})
}

func w2SeedRedacted(t *testing.T, dbc *sql.DB) {
	t.Helper()
	mustExec(t, dbc, `INSERT INTO redacted_notes (id, owner, body) VALUES ('n1','alice','SECRET-042')`)
}

func TestNoQueryFieldStaysVisible(t *testing.T) {
	ch, dbc := setupRedactedHandler(t)
	w2SeedRedacted(t, dbc)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/redacted_notes?", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if resp := decodeJSON[ListResponse](t, rec); len(resp.Data) != 1 || resp.Data[0]["body"] != "REDACTED" {
		t.Fatalf("NoQuery field missing or unmasked: %v", resp.Data)
	}
}

func TestNoQueryFieldIsNotQueryable(t *testing.T) {
	ch, dbc := setupRedactedHandler(t)
	mustExec(t, dbc, `INSERT INTO redacted_notes (id, owner, body) VALUES ('n1','alice','SECRET-042'), ('n2','alice','aaa-first')`)
	for _, p := range [][2]string{
		{"eq", "body=SECRET-042"}, {"like", "body_like=SECRET-0"}, {"gt", "body_gt=SECRET-0"},
		{"in", "body_in=SECRET-042,x"}, {"sort", "sort=body"}, {"sort_desc", "sort=-body"},
	} {
		t.Run(p[0], func(t *testing.T) {
			wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/redacted_notes?"+p[1], nil, asUser("u1")), http.StatusBadRequest)
		})
	}
}

func TestNoQueryRejectionNamesTheField(t *testing.T) {
	ch, _ := setupRedactedHandler(t)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/redacted_notes?body=x", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusBadRequest)
	msg, _ := decodeJSON[map[string]any](t, rec)["error"].(string)
	if !strings.Contains(msg, "body") || !strings.Contains(msg, "cannot be") {
		t.Errorf("error %q should name field and say cannot be filtered", msg)
	}
}

func TestCursorPathRunsAfterList(t *testing.T) {
	ch, dbc := setupRedactedHandler(t)
	w2SeedRedacted(t, dbc)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/redacted_notes?cursor=&limit=10", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	assertBodyNotContains(t, rec, "SECRET-042", "redaction", "cursor list skipped AfterList")
}

func TestInProcessReadsRunReadHooks(t *testing.T) {
	ch, dbc := setupRedactedHandler(t)
	w2SeedRedacted(t, dbc)
	w2AddAfterGetMask(ch)
	ctx := WithReadHooks(ctxWithUser("u1"))
	if rows := w2Must(ch.ListAll(ctx, ListOptions{Limit: 10}))(t); len(rows) != 1 || rows[0]["body"] != "REDACTED" {
		t.Fatalf("SECURITY: ListAll = %v, want REDACTED", rows)
	}
	if one := w2Must(ch.GetOne(ctx, "n1", nil))(t); one["body"] != "REDACTED" {
		t.Errorf("SECURITY: GetOne = %q, want REDACTED", one["body"])
	}
}

func TestInProcessReadsAreRawByDefault(t *testing.T) {
	ch, dbc := setupRedactedHandler(t)
	w2SeedRedacted(t, dbc)
	if rows := w2Must(ch.ListAll(ctxWithUser("u1"), ListOptions{Limit: 10}))(t); len(rows) != 1 || rows[0]["body"] != "SECRET-042" {
		t.Errorf("in-process raw read = %v, want SECRET-042", rows)
	}
}

func TestReadHookErrorFailsClosed(t *testing.T) {
	ch, dbc := setupRedactedHandler(t)
	w2SeedRedacted(t, dbc)
	ch.Hooks.RegisterHook(hook.AfterList, func(context.Context, any) error { return errors.New("redactor unavailable") })
	if rows, err := ch.ListAll(WithReadHooks(ctxWithUser("u1")), ListOptions{Limit: 10}); err == nil {
		t.Errorf("SECURITY: failing AfterList returned %v instead of error", rows)
	}
}

func TestReadHookReadingOwnEntityDoesNotRecurse(t *testing.T) {
	ch, dbc := setupRedactedHandler(t)
	w2SeedRedacted(t, dbc)
	depth := 0
	ch.Hooks.RegisterHook(hook.AfterGet, func(ctx context.Context, _ any) error {
		depth++
		if depth > 5 {
			return errors.New("runaway recursion")
		}
		return w2Err(ch.GetOne(ctx, "n1", nil))
	})
	w2Must(ch.GetOne(WithReadHooks(ctxWithUser("u1")), "n1", nil))(t)
	if depth != 1 {
		t.Errorf("AfterGet ran %d times, want 1", depth)
	}
}

func TestWriteResponseIsRedacted(t *testing.T) {
	ch, dbc := setupRedactedHandler(t)
	w2AddAfterGetMask(ch)
	w2SeedRedacted(t, dbc)
	rec := doHTTP(t, ch.Update(), http.MethodPut, "/redacted_notes/n1", `{"owner":"alice"}`, asUser("u1"), withPathID("n1"))
	wantStatus(t, rec, http.StatusOK)
	assertBodyNotContains(t, rec, "SECRET-042", "redaction", "PUT response echoed unmasked field")
}

func TestEventDeliveryIsRedacted(t *testing.T) {
	ch, _ := setupRedactedHandler(t)
	w2AddAfterGetMask(ch)
	stored := map[string]any{"id": "n1", "owner": "alice", "body": "SECRET-042"}
	ev := event.Event{Type: event.EntityCreated, Data: ch.eventData(ctxWithUser("u1"), stored)}
	out := ch.redactEventRecord(withTestUser(httptest.NewRequest(http.MethodGet, "/redacted_notes/_events", nil), "u1"), ev)
	rec, _ := out.Data.(map[string]any)[eventKeyRecord].(map[string]any)
	if rec == nil || rec["body"] != "REDACTED" || stored["body"] != "SECRET-042" {
		t.Fatalf("SECURITY: event=%+v stored=%v, want body=REDACTED and untouched stored", out.Data, stored)
	}
}

func TestDeleteEventSurvivesRedaction(t *testing.T) {
	ch, _ := setupRedactedHandler(t)
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		p := data.(*hook.GetPayload)
		p.Result["body"] = p.Result["body"].(string)
		return nil
	})
	ev := event.Event{Type: event.EntityDeleted, Data: ch.eventData(ctxWithUser("u1"), map[string]any{"id": "n1"})}
	out := ch.redactEventRecord(withTestUser(httptest.NewRequest(http.MethodGet, "/redacted_notes/_events", nil), "u1"), ev)
	if rec, _ := out.Data.(map[string]any)[eventKeyRecord].(map[string]any); rec == nil || rec["id"] != "n1" {
		t.Errorf("delete event lost its id: %+v", out.Data)
	}
}

func TestResponseHookDoesNotMutateEventRecord(t *testing.T) {
	ch, _ := setupRedactedHandler(t)
	w2AddAfterGetMask(ch)
	stored := map[string]any{"id": "n1", "owner": "alice", "body": "SECRET-042"}
	body := w2Must(ch.runResponseHooks(withTestUser(httptest.NewRequest(http.MethodPut, "/redacted_notes/n1", nil), "u1"), stored))(t)
	if body["body"] != "REDACTED" || stored["body"] != "SECRET-042" {
		t.Errorf("body=%v stored=%v, want redacted copy & untouched stored", body, stored)
	}
}

func TestBatchResponsesAreRedacted(t *testing.T) {
	ch, dbc := setupRedactedHandler(t)
	w2AddAfterGetMask(ch)
	w2SeedRedacted(t, dbc)
	rec := doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/redacted_notes/_batch", `{"items":[{"id":"n1","owner":"alice"}]}`, asUser("u1"))
	assertBodyNotContains(t, rec, "SECRET-042", "redaction", "PATCH /_batch returned stored value")
}

func TestBatchResponseHookRunsOutsideTx(t *testing.T) {
	ch, dbc := setupRedactedHandler(t)
	dbc.SetMaxOpenConns(1)
	ch.Hooks.RegisterHook(hook.AfterGet, func(ctx context.Context, data any) error {
		var n int
		if err := dbc.QueryRowContext(ctx, `SELECT COUNT(*) FROM redacted_notes`).Scan(&n); err != nil {
			return err
		}
		if p := data.(*hook.GetPayload); p.Result["body"] != nil {
			p.Result["body"] = "REDACTED"
		}
		return nil
	})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- doHTTP(t, ch.BatchCreate(), http.MethodPost, "/redacted_notes/_batch", `{"items":[{"owner":"alice","body":"SECRET-042"}]}`, asUser("u1"))
	}()
	select {
	case rec := <-done:
		assertBodyNotContains(t, rec, "SECRET-042", "redaction", "batch response carried stored value")
	case <-time.After(5 * time.Second):
		t.Fatal("batch request hung: response hook ran inside write transaction")
	}
}

// --- Section 9: Offset ceiling, SSE idle reauth, query parity/undecodable, write read-back scope ---

func TestWithMaxOffsetBoundsList(t *testing.T) {
	ch, dbc := setupCamelDocsHandler(t)
	mustExec(t, dbc, `INSERT INTO reddocs (id, body_text) VALUES ('r1','x'), ('r2','y'), ('r3','z')`)
	ch.WithMaxOffset(1).WithMaxOffset(0)
	if got := ch.maxListOffset(); got != 1 {
		t.Fatalf("WithMaxOffset(0) changed ceiling to %d", got)
	}
	for _, tc := range []struct {
		path             string
		want, wantStream int
	}{
		{"/api/reddocs?offset=1&limit=1", http.StatusOK, http.StatusOK},
		{"/api/reddocs?offset=2&limit=1", http.StatusBadRequest, http.StatusBadRequest},
		{"/api/reddocs?cursor=&offset=2&limit=1", http.StatusOK, http.StatusBadRequest},
		{"/api/reddocs?page=3&limit=1", http.StatusBadRequest, http.StatusOK},
	} {
		wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, tc.path, nil, asUser("alice")), tc.want)
		rec := httptest.NewRecorder()
		sreq := withTestUser(httptest.NewRequest(http.MethodGet, tc.path, nil), "alice")
		ch.ServeStreamingList(sreq.Context(), rec, sreq, []string{"id", "body_text"}, nil, nil, nil, 1, 1, nil)
		wantStatus(t, rec, tc.wantStream)
	}
}

func TestDirectStreamBoundsActualPage(t *testing.T) {
	ch := pageOverflowHandler(t).WithMaxOffset(100)
	for _, tc := range []struct {
		name, query       string
		page, limit, want int
	}{
		{"deep page", "", 3, 100, http.StatusBadRequest},
		{"deep limit", "?page=2&limit=1", 2, 101, http.StatusBadRequest},
		{"invalid offset", "?offset=bad", 3, 100, http.StatusBadRequest},
		{"overflowing skip", "", int(^uint(0) >> 1), 100, http.StatusBadRequest},
		{"wire page ignored", "?page=1000", 1, 2, http.StatusOK},
		{"exact ceiling", "", 2, 100, http.StatusOK},
		{"wire offset wins", "?offset=0", 3, 100, http.StatusOK},
		{"huge wire offset", "?offset=99999999999999999999999", 1, 2, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := withTestUser(httptest.NewRequest(http.MethodGet, "/items"+tc.query, nil), "u1")
			rec := httptest.NewRecorder()
			ch.ServeStreamingList(req.Context(), rec, req, ch.visibleFields(), nil, nil, nil, tc.page, tc.limit, nil)
			wantStatus(t, rec, tc.want)
			if tc.want == http.StatusBadRequest && !strings.Contains(rec.Body.String(), "offset_too_large") {
				t.Errorf("stream body = %s, want offset_too_large", rec.Body)
			}
		})
	}
}

func TestEventStreamReauthInterval(t *testing.T) {
	ch := &CrudHandler{}
	if got := ch.eventStreamReauthInterval(); got != 30*time.Second {
		t.Fatalf("default = %v, want 30s", got)
	}
	ch.WithEventStreamReauth(500 * time.Millisecond)
	if got := ch.eventStreamReauthInterval(); got != 30*time.Second {
		t.Fatalf("sub-second must be ignored, got %v", got)
	}
	ch.WithEventStreamReauth(2 * time.Second)
	if got := ch.eventStreamReauthInterval(); got != 2*time.Second {
		t.Fatalf("2s must be honoured, got %v", got)
	}
}

func w2EventStreamSetup(t *testing.T) (*CrudHandler, *http.Request) {
	t.Helper()
	ch, _ := setupPermissionedHandler(t)
	ch.Events = event.NewEventBus()
	ch.WithEventStreamReauth(time.Second)
	req := grantReq(withTestUser(httptest.NewRequest(http.MethodGet, "/api/docs/_events", nil), "u1"), "docs:read")
	return ch, req
}

func TestEventStreamIdleTickerClosesOnRevoke(t *testing.T) {
	ch, req := w2EventStreamSetup(t)
	var denied atomic.Bool
	decider := func(_ context.Context, _ []string, cap access.Permission, ref access.Ref) access.Decision {
		if denied.Load() && cap == access.Permission("docs:read") && ref.Type == "docs" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	req = reqWithDecider(req, decider)
	sctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
	defer cancel()
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	start := time.Now()
	go func() { ch.EventStream()(rec, req.WithContext(sctx)); close(done) }()
	time.Sleep(200 * time.Millisecond)
	denied.Store(true)
	select {
	case <-done:
		if time.Since(start) > 5*time.Second {
			t.Fatalf("stream closed only after %v", time.Since(start))
		}
	case <-time.After(6 * time.Second):
		t.Fatal("SECURITY: [sse-stale-authz] idle stream stayed open after revocation")
	}
	assertBodyNotContains(t, rec, "heartbeat", "sse-stale-authz", "refused caller was sent heartbeat")
}

func TestEventStreamIdleHeartbeats(t *testing.T) {
	ch, req := w2EventStreamSetup(t)
	ctx, cancel := context.WithTimeout(req.Context(), 1500*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	ch.EventStream()(rec, req.WithContext(ctx))
	if !strings.Contains(rec.Body.String(), ": heartbeat\n\n") {
		t.Fatalf("idle stream wrote no heartbeat; body %q", rec.Body.String())
	}
}

type w2DeadOnHeartbeat struct{ *httptest.ResponseRecorder }

func (w w2DeadOnHeartbeat) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("heartbeat")) {
		return 0, errors.New("broken pipe")
	}
	return w.ResponseRecorder.Write(b)
}

func (w w2DeadOnHeartbeat) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func TestEventStreamClosesWhenAHeartbeatFails(t *testing.T) {
	ch, req := w2EventStreamSetup(t)
	ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
	defer cancel()
	ch.EventStream()(w2DeadOnHeartbeat{httptest.NewRecorder()}, req.WithContext(ctx))
	if ctx.Err() != nil {
		t.Fatal("stream stayed open after heartbeat failed to write")
	}
}

type w2FailingBody struct{ err error }

func (f w2FailingBody) Read([]byte) (int, error) { return 0, f.err }
func (w2FailingBody) Close() error               { return nil }

func TestDecodeJSONBodyReadErrors(t *testing.T) {
	var v map[string]any
	big := httptest.NewRequest(http.MethodPost, "/api/reddocs", nil)
	big.Body = w2FailingBody{errors.New("http: request body too large")}
	w2WantErrIs(t, decodeJSONBody(big, &v), errBodyTooLarge, "generic too-large error")
	broken := httptest.NewRequest(http.MethodPost, "/api/reddocs", nil)
	broken.Body = w2FailingBody{errors.New("connection reset")}
	err := decodeJSONBody(broken, &v)
	text, code := i18n.ErrorText(context.Background(), err, reasonInvalidBody)
	if err == nil || code != "invalid_body" || text != "invalid request body: the body could not be read" || strings.Contains(text, "connection reset") {
		t.Fatalf("read failure = %q (%q), want generic invalid_body", text, code)
	}
}

func TestWireKeyColumnBuildsCacheLazily(t *testing.T) {
	ch, _ := setupCamelDocsHandler(t)
	if got := ch.wireKeyColumn("bodyText"); got != "body_text" {
		t.Fatalf("wireKeyColumn(bodyText) = %q, want body_text", got)
	}
	if got := ch.wireKeyColumn("unknownKey"); got != "unknown_key" {
		t.Fatalf("wireKeyColumn(unknownKey) = %q, want unknown_key", got)
	}
}

type w2QuerySurface struct {
	name  string
	base  url.Values
	serve func(*CrudHandler, string) *httptest.ResponseRecorder
}

func w2CopyValues(base url.Values) url.Values {
	q := url.Values{}
	for k, v := range base {
		q[k] = append([]string(nil), v...)
	}
	return q
}

func w2CheckParityKey(t *testing.T, ch *CrudHandler, s w2QuerySurface, key string, pair [2]string) {
	t.Helper()
	q := w2CopyValues(s.base)
	for _, v := range pair {
		q.Set(key, v)
		wantStatus(t, s.serve(ch, q.Encode()), http.StatusOK)
	}
	q[key] = pair[:]
	want := "query_key_repeated"
	if key == "include" {
		want = "include_repeated"
	}
	t.Run("repeated", func(t *testing.T) {
		if rec := s.serve(ch, q.Encode()); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: %d %s, want 400 %s", q.Encode(), rec.Code, rec.Body, want)
		}
	})
	t.Run("undecodable", func(t *testing.T) {
		q.Del(key)
		if rec := s.serve(ch, q.Encode()+"&"+key+"=%ZZ"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "query_undecodable") {
			t.Fatalf("%s=%%ZZ: %d %s, want 400 query_undecodable", key, rec.Code, rec.Body)
		}
	})
}

func w2CheckParitySurface(t *testing.T, ch, host *CrudHandler, s w2QuerySurface, vals map[string][2]string) {
	t.Helper()
	for _, key := range singleValueQueryKeys {
		t.Run(key, func(t *testing.T) {
			pair, ok := vals[key]
			if !ok {
				t.Fatalf("no accepted values for control key %q", key)
			}
			w2CheckParityKey(t, ch, s, key, pair)
		})
	}
	t.Run("host_owned_q_may_repeat", func(t *testing.T) {
		q := w2CopyValues(s.base)
		q["q"] = []string{"red", "blue"}
		wantStatus(t, s.serve(host, q.Encode()), http.StatusOK)
	})
	t.Run("sort_may_repeat", func(t *testing.T) {
		q := w2CopyValues(s.base)
		q["sort"] = []string{"name", "-seq"}
		wantStatus(t, s.serve(ch, q.Encode()), http.StatusOK)
	})
}

func TestReadQueryParity(t *testing.T) {
	ch, _ := covItems(t, func(c *entity.EntityConfig) {
		c.SearchFields = []string{"name"}
		c.Pagination = &entity.PaginationConfig{CursorField: "seq", MaxListLimit: 500}
	}, 3)
	host, _ := covItems(t, func(c *entity.EntityConfig) {
		c.AllowedFilterParams = []string{"q"}
		c.Pagination = &entity.PaginationConfig{CursorField: "seq", MaxListLimit: 500}
	}, 3)
	listServe := func(h *CrudHandler, raw string) *httptest.ResponseRecorder {
		return doHTTP(t, h.List(), http.MethodGet, "/items?"+raw, nil, asUser("u1"))
	}
	surfaces := []w2QuerySurface{
		{name: "list", serve: listServe},
		{name: "cursor", base: url.Values{"cursor": {""}}, serve: listServe},
		{name: "stream", base: url.Values{"stream": {"true"}}, serve: listServe},
		{name: "direct_stream", serve: func(h *CrudHandler, raw string) *httptest.ResponseRecorder {
			req := withTestUser(httptest.NewRequest(http.MethodGet, "/items?"+raw, nil), "u1")
			rec := httptest.NewRecorder()
			h.ServeStreamingList(req.Context(), rec, req, []string{"id", "seq", "name"}, nil, nil, nil, 1, 10, nil)
			return rec
		}},
		{name: "get", serve: func(h *CrudHandler, raw string) *httptest.ResponseRecorder {
			return doHTTP(t, h.Get(), http.MethodGet, "/items?"+raw, nil, asUser("u1"), withPathID("a"))
		}},
	}
	vals := map[string][2]string{
		"cursor": {"", ""}, "direction": {"forward", "backward"}, "fields": {"name", "seq"},
		"include": {"", ""}, "limit": {"2", "3"}, "offset": {"0", "1"},
		"page": {"1", "2"}, "per_page": {"2", "3"}, "q": {"n", "other"},
		"stream": {"true", "false"}, "trashed": {"true", "false"},
		"where": {`{"field":"name","op":"eq","value":"n"}`, `{"field":"name","op":"eq","value":"other"}`},
	}
	for _, s := range surfaces {
		t.Run(s.name, func(t *testing.T) { w2CheckParitySurface(t, ch, host, s, vals) })
	}
}

func TestReadQueryListUsesEntryValues(t *testing.T) {
	for _, mode := range []string{"", "&cursor=", "&stream=true"} {
		t.Run(mode, func(t *testing.T) {
			ch, _ := covItems(t, func(c *entity.EntityConfig) {
				c.Pagination = &entity.PaginationConfig{CursorField: "seq", MaxListLimit: 500}
			}, 3)
			ch.Hooks = hook.NewHookRegistry()
			ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
				data.(*hook.ListPayload).Request.URL.RawQuery = "limit=1&direction=backward&offset=2&trashed=%ZZ"
				return nil
			})
			rec := doHTTP(t, ch.List(), http.MethodGet, "/items?limit=2"+mode, nil, asUser("u1"))
			wantStatus(t, rec, http.StatusOK)
			resp := decodeJSON[ListResponse](t, rec)
			if len(resp.Data) != 2 || resp.Data[0]["id"] != "a" || resp.Data[1]["id"] != "b" {
				t.Fatalf("downstream query changed after entry: %s", rec.Body)
			}
		})
	}
}

func w2CheckUndecodableList(t *testing.T, label string, mut func(*entity.EntityConfig)) {
	t.Helper()
	ch, _ := covItems(t, mut, 3)
	for _, q := range []string{
		"?cursor=%ZZ", "?cursor=abc%", "?cursor=abc&cursor=%ZZ", "?q=%ZZ", "?name=%ZZ",
		"?name=n%ZZ", "?name_like=x%", `?where={"field":"name","value":"x%ZZ"}`,
		"?name=n;x", "?na%ZZme=x", "?cursor=&direction=%ZZ", "?cursor=&direction=forward;x", "?stream=true&name=%ZZ",
	} {
		if rec := doHTTP(t, ch.List(), http.MethodGet, "/items"+q, nil, asUser("u1")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "query_undecodable") {
			t.Errorf("%s GET %s = %d %s, want 400 query_undecodable", label, q, rec.Code, rec.Body)
		}
	}
	for _, q := range []string{"", "?name=n", "?name=%6E", "?cursor=", "?name=a%3Bb"} {
		wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/items"+q, nil, asUser("u1")), http.StatusOK)
	}
}

func TestListRefusesUndecodableQuery(t *testing.T) {
	w2CheckUndecodableList(t, "offset", nil)
	w2CheckUndecodableList(t, "cursor", func(c *entity.EntityConfig) {
		if c.Pagination == nil {
			c.Pagination = &entity.PaginationConfig{}
		}
		c.Pagination.CursorField = "seq"
	})
}

func TestStreamListRefusesUndecodable(t *testing.T) {
	ch, _ := covItems(t, nil, 3)
	rec := httptest.NewRecorder()
	req := withTestUser(httptest.NewRequest(http.MethodGet, "/items?trashed=%ZZ", nil), "u1")
	ch.ServeStreamingList(req.Context(), rec, req, []string{"id", "name"}, nil, nil, nil, 1, 10, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "query_undecodable") {
		t.Errorf("ServeStreamingList ?trashed=%%ZZ = %d %s, want 400 query_undecodable", rec.Code, rec.Body)
	}
}

func TestGetRefusesUndecodableQuery(t *testing.T) {
	ch, dbc := newTestHandler(t, scopedEntity("items", "", false, true, strField("name")),
		`CREATE TABLE items (id TEXT PRIMARY KEY, name TEXT, deleted_at TEXT)`)
	seedRows(t, dbc, "items", []map[string]any{{"id": "a", "name": "n", "deleted_at": "2024-01-01T00:00:00Z"}})
	for _, q := range []string{"?fields=name%ZZ", "?include=x%ZZ", "?trashed=true%ZZ", "?trashed=true&x=%ZZ", "?trashed=true;x"} {
		if rec := doHTTP(t, ch.Get(), http.MethodGet, "/items/a"+q, nil, asUser("u1"), withPathID("a")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "query_undecodable") {
			t.Errorf("GET %s = %d %s, want 400 query_undecodable", q, rec.Code, rec.Body)
		}
	}
	wantStatus(t, doHTTP(t, ch.Get(), http.MethodGet, "/items/a?trashed=true&fields=name", nil, asUser("u1"), withPathID("a")), http.StatusOK)
}

func w2ContribOpt(perms ...access.Permission) reqOpt {
	return func(r *http.Request) {
		pol := access.NewRolePolicy()
		pol.Grant("contributor", perms...)
		*r = *withTestUser(r, "u-contrib").WithContext(access.WithRoles(access.WithPolicy(r.Context(), pol), []string{"contributor"}))
	}
}

func w2PatchNote(t *testing.T, ch *CrudHandler, id, body string, opts ...reqOpt) map[string]any {
	t.Helper()
	rec := doHTTP(t, ch.Update(), http.MethodPatch, "/notes/"+id, body, append([]reqOpt{withPathID(id)}, opts...)...)
	wantStatus(t, rec, http.StatusOK)
	return decodeSingleResponse(t, rec.Body.Bytes())
}

func TestUpdateHidesReadScopedRowAnon(t *testing.T) {
	ch := readBackNotes(t, nil)
	assertIDOnly(t, "anon PATCH draft", w2PatchNote(t, ch, "n2", `{"status":"draft"}`), "n2")
	if got := w2PatchNote(t, ch, "n1", `{"title":"public"}`); got["body"] != "pub" {
		t.Fatalf("anon PATCH published = %v, want full row", got)
	}
	if got := w2PatchNote(t, ch, "n2", `{"status":"draft"}`, asUser("u1")); got["body"] != "DRAFT-SECRET" {
		t.Fatalf("signed-in PATCH draft = %v, want full row", got)
	}
}

func TestUpdateHidesReadScopedRowRBAC(t *testing.T) {
	ch := readBackNotes(t, &entity.AccessControl{Read: "notes:read", Create: "notes:edit", Update: "notes:edit", Delete: "notes:edit"})
	assertIDOnly(t, "contributor PATCH draft", w2PatchNote(t, ch, "n2", `{"status":"draft"}`, w2ContribOpt("notes:read", "notes:edit")), "n2")
	if got := w2PatchNote(t, ch, "n2", `{"status":"draft"}`, w2ContribOpt("notes:read", "notes:edit", "notes:review")); got["body"] != "DRAFT-SECRET" {
		t.Fatalf("reviewer PATCH draft = %v, want full row", got)
	}
}

func TestBatchUpdateHidesReadScopedRow(t *testing.T) {
	ch := readBackNotes(t, nil)
	rec := doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/notes/_batch", `{"items":[{"id":"n1","title":"public"},{"id":"n2","status":"draft"}]}`)
	resp := decodeJSON[BatchResponse](t, rec)
	if !resp.Committed || resp.Results[0].Data["body"] != "pub" {
		t.Fatalf("batch = %+v", resp)
	}
	assertIDOnly(t, "batch items[1]", resp.Results[1].Data, "n2")
}

func TestInProcessWritesHideReadScopedRow(t *testing.T) {
	ch := readBackNotes(t, nil)
	ctx := context.Background()
	assertIDOnly(t, "UpdateOne", w2Must(ch.UpdateOne(ctx, "n2", map[string]any{"status": "draft"}))(t), "n2")
	assertIDOnly(t, "BatchUpdateMany", w2Must(ch.BatchUpdateMany(ctx, []string{"n2"}, []map[string]any{{"status": "draft"}}))(t)[0], "n2")
	assertIDOnly(t, "UpsertOne", w2Must(ch.UpsertOne(ctx, map[string]any{"id": "n2", "status": "draft"}))(t), "n2")
	if row := w2Must(ch.UpsertOne(ctxWithUser("u1"), map[string]any{"id": "n2", "status": "draft"}))(t); row["body"] != "DRAFT-SECRET" {
		t.Fatalf("signed-in UpsertOne = %v, want full row", row)
	}
}

func TestCreateHidesReadScopedRow(t *testing.T) {
	ch := readBackNotes(t, nil)
	post := func(id, status string) map[string]any {
		rec := doHTTP(t, ch.Create(), http.MethodPost, "/notes", `{"id":"`+id+`","status":"`+status+`","body":"b"}`)
		wantStatus(t, rec, http.StatusCreated)
		return decodeSingleResponse(t, rec.Body.Bytes())
	}
	assertIDOnly(t, "anon POST draft", post("c1", "draft"), "c1")
	if got := post("c2", "published"); got["body"] != "b" {
		t.Fatalf("anon POST published = %v, want full row", got)
	}
	resp := decodeJSON[BatchResponse](t, doHTTP(t, ch.BatchCreate(), http.MethodPost, "/notes/_batch", `{"items":[{"id":"c3","status":"published","body":"b"},{"id":"c4","status":"draft","body":"b"}]}`))
	if !resp.Committed || resp.Results[0].Data["body"] != "b" {
		t.Fatalf("batch create = %+v", resp)
	}
	assertIDOnly(t, "batch items[1]", resp.Results[1].Data, "c4")
	ctx := context.Background()
	assertIDOnly(t, "CreateOne", w2Must(ch.CreateOne(ctx, map[string]any{"id": "c5", "status": "draft", "body": "b"}))(t), "c5")
	assertIDOnly(t, "BatchCreateMany", w2Must(ch.BatchCreateMany(ctx, []map[string]any{{"id": "c6", "status": "draft", "body": "b"}}))(t)[0], "c6")
	if row := w2Must(ch.CreateOne(WithServerWrites(ctx), map[string]any{"id": "c7", "status": "draft", "body": "b"}))(t); row["body"] != "b" {
		t.Fatalf("CreateOne WithServerWrites = %v, want full row", row)
	}
}

func TestServerWritesReadBackFullRow(t *testing.T) {
	ch := readBackNotes(t, nil)
	ctx := WithServerWrites(context.Background())
	if row := w2Must(ch.UpdateOne(ctx, "n2", map[string]any{"status": "draft"}))(t); row["body"] != "DRAFT-SECRET" {
		t.Fatalf("UpdateOne WithServerWrites = %v", row)
	}
	if rows := w2Must(ch.BatchUpdateMany(ctx, []string{"n2"}, []map[string]any{{"status": "draft"}}))(t); rows[0]["body"] != "DRAFT-SECRET" {
		t.Fatalf("BatchUpdateMany WithServerWrites = %v", rows[0])
	}
	if row := w2Must(ch.UpsertOne(ctx, map[string]any{"id": "n2", "status": "draft"}))(t); row["body"] != "DRAFT-SECRET" {
		t.Fatalf("UpsertOne WithServerWrites = %v", row)
	}
}
