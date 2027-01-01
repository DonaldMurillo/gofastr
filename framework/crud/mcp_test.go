package crud

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"database/sql"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
)

func mountMCP(t *testing.T, ch *CrudHandler, path string, mws ...func(http.Handler) http.Handler) (*mcp.Server, *router.Router) {
	t.Helper()
	r := router.New()
	for _, mw := range mws {
		r.Use(mw)
	}
	RegisterCrudRoutes(r, ch, path)
	srv := mcp.NewServer()
	mustNoErr(t, RegisterEntityMCPTools(srv, ch, r))
	return srv, r
}

func mcpCallOK(t *testing.T, srv *mcp.Server, ctx context.Context, tool string, args map[string]any) any {
	t.Helper()
	out, err := srv.CallTool(ctx, tool, args)
	mustNoErr(t, err)
	return out
}

func mcpCallRaw(t *testing.T, srv *mcp.Server, ctx context.Context, tool, rawArgs string) mcp.Response {
	t.Helper()
	p, err := json.Marshal(map[string]any{"name": tool, "arguments": json.RawMessage(rawArgs)})
	mustNoErr(t, err)
	return srv.HandleRequest(ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: p})
}

func mcpAliceCtx() context.Context {
	orig, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	return handler.SetUser(mcp.WithRequest(context.Background(), orig), &testUser{id: "alice"})
}

func userAuthMW(resolve func(*http.Request) *testUser) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var u any
			if got := resolve(r); got != nil {
				u = got
			}
			next.ServeHTTP(w, r.WithContext(handler.SetUser(r.Context(), u)))
		})
	}
}

func sessionMW(cookieName string, users map[string]*testUser) func(http.Handler) http.Handler {
	return userAuthMW(func(r *http.Request) *testUser {
		if c, err := r.Cookie(cookieName); err == nil && c.Value != "" {
			return users[c.Value]
		}
		return nil
	})
}

func newMCPAuthEnv(t *testing.T, mws ...func(http.Handler) http.Handler) (*mcp.Server, *router.Router) {
	t.Helper()
	ch, db := setupSecurityTestHandler(t, makeEntityConfig("notes", "notes", "user_id", []schema.Field{
		strField("user_id", true), strField("body"),
	}), `CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, body TEXT)`)
	seedRows(t, db, "notes", []map[string]any{
		{"id": "n-alice", "user_id": "alice", "body": "alice secret"},
		{"id": "n-bob", "user_id": "bob", "body": "bob secret"},
	})
	return mountMCP(t, ch, "/notes", mws...)
}

func callListRows(t *testing.T, srv *mcp.Server, ctx context.Context) []map[string]any {
	t.Helper()
	rows, _ := mcpCallOK(t, srv, ctx, "notes_list", map[string]any{}).(map[string]any)["data"].([]any)
	out := make([]map[string]any, len(rows))
	for i, row := range rows {
		out[i] = row.(map[string]any)
	}
	return out
}

func TestEntityMCPToolsCarryHints(t *testing.T) {
	srv := mcp.NewServer()
	mustNoErr(t, RegisterEntityMCPTools(srv, NewCrudHandler(invoicesEntity(false), nil), router.New()))
	want := map[string][3]bool{
		"invoices_list": {true, false, true}, "invoices_get": {true, false, true},
		"invoices_create": {false, false, false}, "invoices_update": {false, true, true},
		"invoices_delete": {false, true, true}, "invoices_issue": {false, true, false},
		"invoices_pay": {false, true, false}, "invoices_void": {false, true, false},
	}
	tools := srv.ListTools()
	if len(tools) != len(want) {
		t.Fatalf("registered %d tools, want %d", len(tools), len(want))
	}
	for _, tool := range tools {
		w, ok := want[tool.Name]
		a := tool.Annotations
		if !ok || a == nil || a.ReadOnlyHint == nil || a.DestructiveHint == nil || a.IdempotentHint == nil || a.OpenWorldHint == nil {
			t.Errorf("%s: missing annotations %+v", tool.Name, a)
			continue
		}
		if got := [3]bool{*a.ReadOnlyHint, *a.DestructiveHint, *a.IdempotentHint}; got != w || *a.OpenWorldHint {
			t.Errorf("%s: hints=%v openWorld=%v, want %v false", tool.Name, got, *a.OpenWorldHint, w)
		}
	}
}

func TestMCPAuthenticatedListReturnsOwnerRows(t *testing.T) {
	srv, _ := newMCPAuthEnv(t, sessionMW("fastr_session", map[string]*testUser{"sess-alice": {id: "alice"}}))
	orig, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	orig.AddCookie(&http.Cookie{Name: "fastr_session", Value: "sess-alice"})
	ctx := handler.SetUser(mcp.WithRequest(context.Background(), orig), &testUser{id: "alice"})
	if rows := callListRows(t, srv, ctx); len(rows) != 1 || rows[0]["user_id"] != "alice" || rows[0]["body"] != "alice secret" {
		t.Fatalf("notes_list = %v", rows)
	}
	if got := mcpCallOK(t, srv, ctx, "notes_get", map[string]any{"id": "n-alice"}); got.(map[string]any)["body"] != "alice secret" {
		t.Errorf("notes_get = %v", got)
	}
}

func TestMCPRedispatchReattachesAPIKey(t *testing.T) {
	users := map[string]*testUser{"gfsk-alice": {id: "alice"}}
	srv, _ := newMCPAuthEnv(t, userAuthMW(func(r *http.Request) *testUser { return users[r.Header.Get("X-API-Key")] }))
	orig, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	orig.Header.Set("X-API-Key", "gfsk-alice")
	if rows := callListRows(t, srv, mcp.WithRequest(context.Background(), orig)); len(rows) != 1 || rows[0]["user_id"] != "alice" {
		t.Fatalf("API-key re-dispatch = %v", rows)
	}
}

func TestMCPRedispatchPreservesEveryCookieField(t *testing.T) {
	srv, _ := newMCPAuthEnv(t, sessionMW("fastr_session", map[string]*testUser{"sess-alice": {id: "alice"}}))
	orig, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	orig.Header.Add("Cookie", "edge=blue")
	orig.Header.Add("Cookie", "fastr_session=sess-alice")
	if rows := callListRows(t, srv, mcp.WithRequest(context.Background(), orig)); len(rows) != 1 || rows[0]["user_id"] != "alice" {
		t.Fatalf("multi-cookie re-dispatch = %v", rows)
	}
}

func TestMCPRedispatchCopiesOnlyCredentialHeaders(t *testing.T) {
	trustMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Internal-Trust") != "" {
				r = r.WithContext(handler.SetUser(r.Context(), &testUser{id: "superuser"}))
			}
			next.ServeHTTP(w, r)
		})
	}
	srv, _ := newMCPAuthEnv(t, sessionMW("fastr_session", map[string]*testUser{"sess-alice": {id: "alice"}}), trustMW)
	orig, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	orig.Header.Add("Cookie", "fastr_session=sess-alice")
	orig.Header.Set("X-Internal-Trust", "1")
	if rows := callListRows(t, srv, mcp.WithRequest(context.Background(), orig)); len(rows) != 1 || rows[0]["user_id"] != "alice" {
		t.Fatalf("re-dispatch leaked trust header authority: %v", rows)
	}
}

func enrollmentsEntity() *entity.Entity {
	return entity.Define("enrollments", entity.EntityConfig{
		Table: "enrollments", PrimaryKey: []string{"student_id", "course_id"},
		Fields: []schema.Field{strField("student_id", true), strField("course_id", true), strField("grade")},
	}.WithTimestamps(false))
}

func TestMCPToolsTakeCompositeKey(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE enrollments (student_id TEXT NOT NULL, course_id TEXT NOT NULL, grade TEXT, PRIMARY KEY (student_id, course_id))`)
	ent := enrollmentsEntity()
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db)
	srv, _ := mountMCP(t, ch, "/enrollments")
	ctx, key := handler.SetUser(context.Background(), &testUser{id: "u1"}), map[string]any{"student_id": "s/1", "course_id": "c9"}
	mcpCallOK(t, srv, ctx, "enrollments_create", map[string]any{"student_id": "s/1", "course_id": "c9", "grade": "A"})
	mcpCallOK(t, srv, ctx, "enrollments_create", map[string]any{"student_id": "s/1", "course_id": "c8", "grade": "C"})
	if got := mcpCallOK(t, srv, ctx, "enrollments_get", key); got.(map[string]any)["grade"] != "A" {
		t.Fatalf("get = %v", got)
	}
	if _, err := srv.CallTool(ctx, "enrollments_get", map[string]any{"id": "s%2F1/c9"}); err == nil {
		t.Fatal("get by joined id succeeded")
	}
	if upd := mcpCallOK(t, srv, ctx, "enrollments_update", map[string]any{"student_id": "s/1", "course_id": "c9", "grade": "B"}); upd.(map[string]any)["grade"] != "B" {
		t.Fatalf("update = %v", upd)
	}
	if del := mcpCallOK(t, srv, ctx, "enrollments_delete", key).(map[string]any); del["deleted"] != true || del["student_id"] != "s/1" || del["course_id"] != "c9" {
		t.Fatalf("delete = %v", del)
	}
	if sib := mcpCallOK(t, srv, ctx, "enrollments_get", map[string]any{"student_id": "s/1", "course_id": "c8"}); sib.(map[string]any)["grade"] != "C" {
		t.Fatalf("sibling = %v", sib)
	}
	if req := idToolSchema(ch.Entity, nil, ch.toolKeyArgs())["required"].([]string); !slices.Equal(req, []string{"student_id", "course_id"}) {
		t.Errorf("required = %v", req)
	}
}

func TestLLMMDBatchItemNamesKey(t *testing.T) {
	doc := EntityLLMMD(enrollmentsEntity())
	if want := `"items": [ {"studentId": "...", "courseId": "...", "...": "..."} ]`; !strings.Contains(doc, want) || strings.Contains(doc, `{"id": "..."`) {
		t.Errorf("batch-update example lacks %s:\n%s", want, doc)
	}
}

func TestMCPKeyArgLeavesWritableIDField(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE items (slug TEXT PRIMARY KEY, id TEXT)`)
	ent := entity.Define("items", entity.EntityConfig{
		Table: "items", Fields: []schema.Field{strField("slug", true), strField("id")}, PrimaryKey: []string{"slug"},
	}.WithTimestamps(false))
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db)
	srv, _ := mountMCP(t, ch, "/items")
	ctx := handler.SetUser(context.Background(), &testUser{id: "u1"})
	mcpCallOK(t, srv, ctx, "items_create", map[string]any{"slug": "a", "id": "rest"})
	mcpCallOK(t, srv, ctx, "items_update", map[string]any{"slug": "a", "id": "mcp"})
	var id string
	if err := db.QueryRow(`SELECT id FROM items WHERE slug = 'a'`).Scan(&id); err != nil || id != "mcp" {
		t.Errorf("stored id = %q (%v)", id, err)
	}
	if req := updateToolSchema(ch.Entity, nil, ch.toolKeyArgs())["required"].([]string); !slices.Equal(req, []string{"slug"}) {
		t.Errorf("required = %v, want [slug]", req)
	}
}

func TestRedispatchCarriesEveryCredentialHeader(t *testing.T) {
	for _, name := range credheader.Names() {
		orig := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		orig.Header.Add(name, "")
		orig.Header.Add(name, "secret")
		ctx := mcp.WithRequest(context.Background(), orig)
		if !carriesRedispatchCredential(ctx) {
			t.Errorf("%s not detected", name)
		}
		var got []string
		_, err := runToolRequest(ctx, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			got = req.Header.Values(name)
			w.WriteHeader(http.StatusOK)
		}), http.MethodGet, "/x", nil)
		if mustNoErr(t, err); !slices.Equal(got, []string{"secret"}) {
			t.Errorf("%s carried %q, want [secret]", name, got)
		}
	}
	empty := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	empty.Header.Set("X-Other", "v")
	if carriesRedispatchCredential(mcp.WithRequest(context.Background(), empty)) {
		t.Error("non-credential header counted as credentialed")
	}
}

func TestMCPWriteToolPassesCSRF(t *testing.T) {
	csrf := middleware.CSRF(middleware.CSRFConfig{HeaderName: "X-Csrf-Check", SecretKey: []byte("csrf-test-key-0123456789abcdef")}) // not-a-secret: test-only HMAC key
	srv, r := newMCPAuthEnv(t, csrf, sessionMW("fastr_session", map[string]*testUser{"sess-alice": {id: "alice"}}))
	var token *http.Cookie
	for _, c := range doRouter(t, r, http.MethodGet, "/notes", nil).Result().Cookies() {
		if c.Name == "csrf_token" {
			token = c
		}
	}
	if token == nil {
		t.Fatal("no CSRF cookie minted")
	}
	makeOuter := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		req.AddCookie(&http.Cookie{Name: "fastr_session", Value: "sess-alice"})
		req.AddCookie(token)
		req.Header.Set("X-Csrf-Check", token.Value)
		return req
	}
	call := func(outer *http.Request) error {
		_, err := srv.CallTool(handler.SetUser(mcp.WithRequest(context.Background(), outer), &testUser{id: "alice"}), "notes_create", map[string]any{"body": "hello"})
		return err
	}
	t.Run("verified outer request", func(t *testing.T) {
		var verified *http.Request
		csrf(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { verified = r })).ServeHTTP(httptest.NewRecorder(), makeOuter())
		if verified == nil {
			t.Fatal("outer /mcp refused by CSRF")
		}
		mustNoErr(t, call(verified))
	})
	t.Run("unverified outer request", func(t *testing.T) { mustErr(t, call(makeOuter())) })
}

type errorCounter struct{ n *atomic.Int32 }

func (errorCounter) Enabled(context.Context, slog.Level) bool { return true }
func (c errorCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError {
		c.n.Add(1)
	}
	return nil
}
func (c errorCounter) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c errorCounter) WithGroup(string) slog.Handler      { return c }

func mcpFilterListIDs(t *testing.T, srv *mcp.Server, ctx context.Context, rawArgs string) ([]string, bool) {
	t.Helper()
	resp := mcpCallRaw(t, srv, ctx, "mcp_docs_list", rawArgs)
	if resp.Error != nil {
		if resp.Error.Code != mcp.ErrInvalidParams || resp.Error.Message == "internal tool error" {
			t.Errorf("%s refused as %d %q", rawArgs, resp.Error.Code, resp.Error.Message)
		}
		return nil, false
	}
	out, err := json.Marshal(resp.Result)
	if mustNoErr(t, err); strings.Contains(string(out), `"isError":true`) {
		return nil, false
	}
	var ids []string
	for _, id := range []string{"pair", "one", "obj"} {
		if strings.Contains(string(out), `\"id\":\"`+id+`\"`) {
			ids = append(ids, id)
		}
	}
	return ids, true
}

func TestMCPListToolFilterShapes(t *testing.T) {
	ch, db := setupSecurityTestHandler(t, makeEntityConfig("mcp_docs", "mcp_docs", "user_id", []schema.Field{
		strField("user_id", true), strField("name"), {Name: "payload", Type: schema.JSON},
	}), `CREATE TABLE mcp_docs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT, payload TEXT)`)
	seedRows(t, db, "mcp_docs", []map[string]any{
		{"id": "pair", "user_id": "alice", "name": "Doe, Jane", "payload": `[1,2]`},
		{"id": "one", "user_id": "alice", "name": "Doe", "payload": `[1]`},
		{"id": "obj", "user_id": "alice", "name": "Jane", "payload": `{"x":1}`},
	})
	srv, _ := mountMCP(t, ch, "/mcp_docs")
	var errCount atomic.Int32
	prev := slog.Default()
	slog.SetDefault(slog.New(errorCounter{n: &errCount}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	ctx := mcpAliceCtx()
	if ids, ok := mcpFilterListIDs(t, srv, ctx, `{"name_in": ["Doe", "Jane"]}`); !ok || !slices.Equal(ids, []string{"one", "obj"}) {
		t.Errorf("name_in = %v, %v", ids, ok)
	}
	for _, bad := range []string{
		`{"payload": [1, 2]}`, `{"payload": {"x": 1}}`, `{"payload": 3}`,
		`{"name_in": []}`, `{"name_in": ["Doe, Jane"]}`, `{"name": ["Doe", "Jane"]}`, `{"name": {"x": 1}}`,
	} {
		if ids, ok := mcpFilterListIDs(t, srv, ctx, bad); ok {
			t.Errorf("%s answered %v, want refusal", bad, ids)
		}
	}
	if resp := mcpCallRaw(t, srv, ctx, "mcp_docs_get", `{"id":""}`); resp.Error == nil || resp.Error.Code != mcp.ErrInvalidParams || !strings.Contains(resp.Error.Message, "must not be empty") {
		t.Errorf("empty id = %+v", resp.Error)
	}
	if n := errCount.Load(); n != 0 {
		t.Errorf("argument refusals logged %d Error records", n)
	}
}

func TestToolFilterValuesRefusesOffSchemaShapes(t *testing.T) {
	for _, tc := range []struct {
		key string
		in  bool
		v   any
	}{
		{"name", false, []any{"Doe", "Jane"}}, {"name", false, map[string]any{"x": 1.0}},
		{"name_in", true, []any{map[string]any{"x": 1.0}}}, {"name_in", true, map[string]any{"x": 1.0, "y": 2.0}},
	} {
		if vs, err := toolFilterValues(tc.key, tc.in, tc.v); err == nil {
			t.Errorf("%s = %#v sent as %q", tc.key, tc.v, vs)
		}
	}
	if vs, err := toolFilterValues("name_in", true, "Doe,Jane"); err != nil || !slices.Equal(vs, []string{"Doe,Jane"}) {
		t.Errorf("scalar _in = %q, %v", vs, err)
	}
}

func serialWidgetsEnt(extra ...schema.Field) *entity.Entity {
	fields := append(append([]schema.Field{{Name: "serial", Type: schema.Int, AutoGenerate: schema.AutoNone}}, extra...), strField("title"))
	return entity.Define("widgets", entity.EntityConfig{Name: "widgets", Table: "widgets", PrimaryKey: []string{"serial"}, Fields: fields}.WithTimestamps(false))
}

func TestMCPKeyArgsTypedFromKeyColumn(t *testing.T) {
	ent := serialWidgetsEnt()
	if got := idToolSchema(ent, nil, ent.KeyColumns())["properties"].(map[string]any)["serial"].(map[string]any)["type"]; got != "integer" {
		t.Fatalf("serial typed %v", got)
	}
	if got := idToolSchema(ent, nil, []string{"id"})["properties"].(map[string]any)["id"].(map[string]any)["type"]; got != "integer" {
		t.Fatalf("single {id} typed %v", got)
	}
}

func TestMCPKeyArgIdResolvesToKeyColumnNotIdField(t *testing.T) {
	if got := idToolSchema(serialWidgetsEnt(strField("id")), nil, []string{"id"})["properties"].(map[string]any)["id"].(map[string]any)["type"]; got != "integer" {
		t.Fatalf("{id} typed %v, want integer", got)
	}
}

func TestMCPKeyArgsMixedComposite(t *testing.T) {
	ent := entity.Define("pairs", entity.EntityConfig{Name: "pairs", Table: "pairs", PrimaryKey: []string{"n", "slug"}, Fields: []schema.Field{intField("n"), strField("slug")}}.WithTimestamps(false))
	props := idToolSchema(ent, nil, ent.KeyColumns())["properties"].(map[string]any)
	if props["n"].(map[string]any)["type"] != "integer" || props["slug"].(map[string]any)["type"] != "string" {
		t.Errorf("mixed composite props = %v", props)
	}
}

func TestMCPUpdateKeyArgsTypedFromKeyColumn(t *testing.T) {
	ent := serialWidgetsEnt()
	if got := updateToolSchema(ent, nil, (&CrudHandler{Entity: ent}).toolKeyArgs())["properties"].(map[string]any)["id"].(map[string]any)["type"]; got != "integer" {
		t.Fatalf("update id typed %v", got)
	}
}

func TestMCPListToolDocumentsPerPageOffset(t *testing.T) {
	ent := entity.Define("items", entity.EntityConfig{Name: "items", Table: "items", Fields: []schema.Field{{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID}, strField("title")}}.WithTimestamps(false))
	props := listToolSchema(ent, nil)["properties"].(map[string]any)
	for _, name := range []string{"per_page", "offset"} {
		if p, ok := props[name].(map[string]any); !ok || p["type"] != "integer" {
			t.Errorf("%s = %v, want integer", name, props[name])
		}
	}
}

func TestMCPIntegerKeyPathKeepsDigits(t *testing.T) {
	ch := &CrudHandler{Entity: serialWidgetsEnt()}
	path, args, err := ch.toolRecordPath(map[string]any{"id": float64(1234567)})
	if mustNoErr(t, err); path != ch.mcpBase()+"/1234567" || args["id"] != "1234567" {
		t.Fatalf("path=%q args=%v", path, args)
	}
}

func perRecord(_ context.Context, _ []string, _ access.Permission, r access.Ref) access.Decision {
	if r.ID == "shared" {
		return access.DecisionAllow
	}
	return access.DecisionDeny
}

func TestMCPRecordToolsCannotHitSiblingRoutes(t *testing.T) {
	db := setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT)`)
	mustExec(t, db, `INSERT INTO notes (id, title) VALUES ('n1', 'keep')`)
	ent := entity.Define("notes", entity.EntityConfig{
		Name: "notes", Table: "notes",
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
	}.WithTimestamps(false))
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db)
	r := router.New()
	RegisterCrudRoutes(r, ch, "/notes")

	dispatched := 0
	counting := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		dispatched++
		r.ServeHTTP(w, req)
	})
	srv := mcp.NewServer()
	mustNoErr(t, RegisterEntityMCPTools(srv, ch, counting))
	ctx := ctxWithUser("u1")

	cases := []struct {
		name string
		tool string
		args map[string]any
	}{
		{"get _events", "notes_get", map[string]any{"id": "_events"}},
		{"get llm.md", "notes_get", map[string]any{"id": "llm.md"}},
		{"get dotdot", "notes_get", map[string]any{"id": ".."}},
		{"get dot", "notes_get", map[string]any{"id": "."}},
		{"update _batch with items", "notes_update", map[string]any{"id": "_batch", "items": []any{map[string]any{"id": "n1", "title": "pwn"}}}},
		{"update _batch", "notes_update", map[string]any{"id": "_batch", "title": "x"}},
		{"delete _batch with ids", "notes_delete", map[string]any{"id": "_batch", "ids": []any{"n1"}}},
		{"delete _batch", "notes_delete", map[string]any{"id": "_batch"}},
		{"delete dotdot", "notes_delete", map[string]any{"id": ".."}},
	}
	for _, tc := range cases {
		before := dispatched
		if _, err := srv.CallTool(ctx, tc.tool, tc.args); err == nil {
			t.Errorf("SECURITY: %s succeeded unexpectedly", tc.name)
		}
		if dispatched != before {
			t.Errorf("SECURITY: %s reached the HTTP router instead of being refused upfront", tc.name)
		}
	}
	var title string
	if err := db.QueryRow(`SELECT title FROM notes WHERE id = 'n1'`).Scan(&title); err != nil || title != "keep" {
		t.Fatalf("SECURITY: note n1 mutated or deleted: title=%q err=%v", title, err)
	}

	redir := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/elsewhere", http.StatusMovedPermanently)
	})
	if _, err := runToolRequest(ctx, redir, http.MethodGet, "/notes/n1", nil); err == nil {
		t.Fatal("SECURITY: runToolRequest accepted a 3xx redirect as success")
	}
}

func TestMCPToolGateBranches(t *testing.T) {
	ent := entity.Define("notes", entity.EntityConfig{
		Name: "notes", Table: "notes", Fields: []schema.Field{strField("title")},
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Create: "notes:write", Update: "notes:write"}},
	})
	ch, policy := NewCrudHandler(ent, nil), access.NewRolePolicy()
	policy.Grant("editor", "notes:write")
	user := handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"})
	anonViewer := access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"viewer"})
	credReq := httptest.NewRequest("POST", "/mcp", nil)
	credReq.Header.Set("Cookie", "gofastr-session=s1")
	denyAll := func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionDeny
	}
	as := func(role string) context.Context {
		return access.WithRoles(access.WithPolicy(user, policy), []string{role})
	}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		op   crudOp
		item bool
		deny bool
	}{
		{"unresolved", context.Background(), opCreate, false, false},
		{"policy+creds no user", mcp.WithRequest(anonViewer, credReq), opCreate, false, false},
		{"cred-less judged", anonViewer, opCreate, false, true},
		{"bare req judged", mcp.WithRequest(anonViewer, httptest.NewRequest("POST", "/mcp", nil)), opCreate, false, true},
		{"cred-less ungated", anonViewer, opRead, false, false},
		{"ungated", as("viewer"), opRead, false, false},
		{"granted", as("editor"), opCreate, false, false},
		{"missing perm", as("viewer"), opCreate, false, true},
		{"no policy", user, opCreate, false, false},
		{"decider alone", access.WithDecider(user, denyAll), opCreate, false, true},
		{"item role judged", as("viewer"), opUpdate, true, true},
		{"item decider left", access.WithDecider(as("viewer"), perRecord), opUpdate, true, false},
		{"blank delete unresolved", context.Background(), opDelete, true, true},
		{"blank delete granted", as("editor"), opDelete, true, true},
		{"elevated deletes", WithElevation(context.Background(), "notes"), opDelete, true, false},
	} {
		err := ch.mcpToolGate(tc.op, tc.item, "")(tc.ctx)
		if tc.deny != (err != nil) || (err != nil && !errors.Is(err, errMCPToolForbidden)) {
			t.Errorf("SECURITY: [authz] %s: err=%v want deny=%v", tc.name, err, tc.deny)
		}
	}
	grouped := NewCrudHandler(ent, nil)
	grouped.MCPRouteScoped = true
	mustNoErr(t, grouped.mcpToolGate(opCreate, false, "notes:move")(as("viewer")))
}

func intReferenceEntities() (shops, tags, items *entity.Entity) {
	pub, inc := &entity.ExposureConfig{Public: true}, schema.Field{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}
	shops = entity.Define("shops", entity.EntityConfig{Fields: []schema.Field{inc, strField("name")}, Exposure: pub}.WithTimestamps(false))
	tags = entity.Define("tags", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("name")}, Exposure: pub}.WithTimestamps(false))
	items = entity.Define("items", entity.EntityConfig{
		Fields:   []schema.Field{inc, {Name: "shop_id", Type: schema.Relation, To: "shops"}, {Name: "tag_id", Type: schema.Relation, To: "tags"}, strField("title")},
		Exposure: pub,
	}.WithTimestamps(false))
	return shops, tags, items
}

func intReferenceMCP(t *testing.T, known ...string) (*mcp.Server, context.Context) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE shops (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)`, `CREATE TABLE tags (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, shop_id INTEGER, tag_id TEXT, title TEXT)`)
	shops, tags, items := intReferenceEntities()
	all, reg := map[string]*entity.Entity{"shops": shops, "tags": tags, "items": items}, stubRegistry{byName: map[string]*entity.Entity{}}
	for _, name := range known {
		reg.byName[name] = all[name]
	}
	r, srv := router.New(), mcp.NewServer()
	for _, e := range []*entity.Entity{shops, tags, items} {
		e.SetDB(db)
		ch := NewCrudHandler(e, db).WithJSONCase(CaseSnake)
		ch.Registry = reg
		RegisterCrudRoutes(r, ch, "/"+e.GetName())
		if e == items {
			mustNoErr(t, RegisterEntityMCPTools(srv, ch, r))
		}
	}
	for name, e := range all {
		reg.byName[name] = e
	}
	seedRows(t, db, "shops", []map[string]any{{"id": 1, "name": "s1"}, {"id": 2, "name": "s2"}})
	seedRows(t, db, "tags", []map[string]any{{"id": "red", "name": "Red"}})
	seedRows(t, db, "items", []map[string]any{{"id": 1, "shop_id": 1, "tag_id": "red", "title": "a"}, {"id": 2, "shop_id": 2, "tag_id": "red", "title": "b"}})
	return srv, handler.SetUser(context.Background(), &testUser{id: "u1"})
}

func listedTitles(t *testing.T, out any) string {
	t.Helper()
	b, err := json.Marshal(out)
	mustNoErr(t, err)
	page := decodeBodyJSON[struct {
		Data []struct{ Title string } `json:"data"`
	}](t, string(b))
	titles := make([]string, len(page.Data))
	for i, row := range page.Data {
		titles[i] = row.Title
	}
	return strings.Join(titles, ",")
}

func assertIntRefListCases(t *testing.T, srv *mcp.Server, ctx context.Context, cases []struct {
	args map[string]any
	want string
}) {
	t.Helper()
	for _, c := range cases {
		if titles := listedTitles(t, mcpCallOK(t, srv, ctx, "items_list", c.args)); titles != c.want {
			t.Errorf("items_list %v = %q, want %q", c.args, titles, c.want)
		}
	}
}

func TestMCPToolsAcceptTheIntegerReferenceTheyReturn(t *testing.T) {
	srv, ctx := intReferenceMCP(t, "shops", "tags", "items")
	got := mcpCallOK(t, srv, ctx, "items_get", map[string]any{"id": float64(1)})
	if raw, _ := json.Marshal(got.(map[string]any)["shop_id"]); string(raw) != "1" {
		t.Fatalf("items_get shop_id = %s, want 1", raw)
	}
	mcpCallOK(t, srv, ctx, "items_update", map[string]any{"id": float64(1), "title": "renamed", "shop_id": float64(2)})
	mcpCallOK(t, srv, ctx, "items_create", map[string]any{"title": "new", "shop_id": float64(1)})
	mcpCallOK(t, srv, ctx, "items_create", map[string]any{"title": "loose", "shop_id": nil})
	mcpCallOK(t, srv, ctx, "items_update", map[string]any{"id": float64(2), "tag_id": "red"})
	assertIntRefListCases(t, srv, ctx, []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"shop_id": float64(1)}, "new"},
		{map[string]any{"shop_id": float64(2), "sort": "id"}, "renamed,b"},
		{map[string]any{"shop_id_ne": float64(2)}, "new"},
		{map[string]any{"shop_id_in": []any{float64(1), float64(2)}, "sort": "id"}, "renamed,b,new"},
		{map[string]any{"shop_id_gt": float64(1), "sort": "id"}, "renamed,b"},
	})
	for tool, args := range map[string]map[string]any{
		"items_update": {"id": float64(1), "shop_id": "1"},
		"items_create": {"title": "quoted", "shop_id": "1"},
		"items_list":   {"shop_id": "1"},
	} {
		if _, err := srv.CallTool(ctx, tool, args); err == nil || !strings.Contains(err.Error(), "expected type integer") {
			t.Errorf("%s accepted string shop_id (err %v)", tool, err)
		}
	}
	if _, err := srv.CallTool(ctx, "items_update", map[string]any{"id": float64(2), "tag_id": float64(7)}); err == nil {
		t.Errorf("items_update accepted number for text tag_id")
	}
}

func mcpPropType(t *testing.T, props map[string]any, name string) string {
	t.Helper()
	p, ok := props[name].(map[string]any)
	if !ok {
		t.Fatalf("no %s prop", name)
	}
	v := p["type"]
	if strings.HasSuffix(name, "_in") {
		v = p["items"].(map[string]any)["type"]
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func TestMCPToolSchemasTypeAReferenceByItsTargetKey(t *testing.T) {
	shops, tags, items := intReferenceEntities()
	reg := stubRegistry{byName: map[string]*entity.Entity{"shops": shops, "tags": tags, "items": items}}
	for name, props := range map[string]map[string]any{
		"create": schemaProps(t, writeToolSchema(items, reg)),
		"update": schemaProps(t, updateToolSchema(items, reg, []string{"id"})),
	} {
		if mcpPropType(t, props, "shop_id") != `["integer","null"]` || mcpPropType(t, props, "tag_id") != `["string","null"]` {
			t.Errorf("%s ref schema mismatch", name)
		}
	}
	list := schemaProps(t, listToolSchema(items, reg))
	for _, tc := range [][2]string{
		{"shop_id", `"integer"`}, {"shop_id_ne", `"integer"`}, {"shop_id_in", `"integer"`},
		{"shop_id_gt", `"integer"`}, {"shop_id_lte", `"integer"`}, {"tag_id", `"string"`}, {"tag_id_in", `"string"`},
	} {
		if got := mcpPropType(t, list, tc[0]); got != tc[1] {
			t.Errorf("list %s = %s, want %s", tc[0], got, tc[1])
		}
	}
	if got := mcpPropType(t, schemaProps(t, writeToolSchema(items, nil)), "shop_id"); got != `["string","null"]` {
		t.Errorf("bare shop_id = %s", got)
	}
}

func TestMCPToolsTakeAnIntegerReferenceRegisteredBeforeItsTarget(t *testing.T) {
	srv, ctx := intReferenceMCP(t, "items")
	mcpCallOK(t, srv, ctx, "items_update", map[string]any{"id": float64(1), "shop_id": float64(2)})
	mcpCallOK(t, srv, ctx, "items_create", map[string]any{"title": "new", "shop_id": float64(2), "tag_id": "red"})
	mcpCallOK(t, srv, ctx, "items_create", map[string]any{"title": "loose", "shop_id": nil})
	if titles := listedTitles(t, mcpCallOK(t, srv, ctx, "items_list", map[string]any{"shop_id": float64(2), "sort": "id"})); titles != "a,b,new" {
		t.Errorf("titles = %q, want a,b,new", titles)
	}
	if _, err := srv.CallTool(ctx, "items_update", map[string]any{"id": float64(1), "shop_id": "nope"}); err == nil || !strings.Contains(err.Error(), "status 400") {
		t.Errorf("shop_id nope err = %v", err)
	}
	if _, err := srv.CallTool(ctx, "items_update", map[string]any{"id": float64(1), "shop_id": true}); err == nil || !strings.Contains(err.Error(), "expected type") {
		t.Errorf("shop_id true err = %v", err)
	}
}

func TestMCPListLimitMatchesRoute(t *testing.T) {
	for _, maximum := range []int{0, 3, 500, 2000} {
		cfg := makeEntityConfig("items", "items", "", []schema.Field{strField("name")})
		cfg.Pagination = &entity.PaginationConfig{MaxListLimit: maximum}
		_, want := ListLimits(maximum)
		if got := listToolSchema(entity.Define("items", cfg), nil)["properties"].(map[string]any)["limit"].(map[string]any)["maximum"]; got != want {
			t.Errorf("max %d: got %v want %d", maximum, got, want)
		}
	}
}

func registeredMCPNames(t *testing.T, ch *CrudHandler, r *router.Router) []string {
	t.Helper()
	var registered []string
	srv := mcp.NewServer()
	srv.SetRegisterHook(func(name string) { registered = append(registered, name) })
	mustNoErr(t, RegisterEntityMCPTools(srv, ch, r))
	return registered
}

func TestMCPToolNamesMatchRegistration(t *testing.T) {
	for _, tc := range []struct {
		name, ns string
		want     []string
	}{
		{"flat", "", []string{"widgets_list", "widgets_get", "widgets_create", "widgets_update", "widgets_delete"}},
		{"namespaced", "v1", []string{"v1.widgets.list", "v1.widgets.get", "v1.widgets.create", "v1.widgets.update", "v1.widgets.delete"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ent, db, r := covSimpleEntity(t)
			ch := NewCrudHandler(ent, db).WithJSONCase(CaseSnake)
			ch.MCPNamespace = tc.ns
			RegisterCrudRoutes(r, ch, "/widgets")
			if reg := registeredMCPNames(t, ch, r); !slices.Equal(reg, tc.want) || !slices.Equal(MCPToolNames(ch), tc.want) {
				t.Fatalf("registered=%v names=%v want=%v", reg, MCPToolNames(ch), tc.want)
			}
		})
	}
}

func TestMCPToolNamesListMoves(t *testing.T) {
	ch := NewCrudHandler(invoicesEntity(false), nil)
	want := []string{"invoices_list", "invoices_get", "invoices_create", "invoices_update", "invoices_delete", "invoices_issue", "invoices_pay", "invoices_void"}
	if !slices.Equal(MCPToolNames(ch), want) || !slices.Equal(registeredMCPNames(t, ch, router.New()), want) {
		t.Errorf("tool names mismatch: got %v", MCPToolNames(ch))
	}
}

func TestMCPToolNamesNil(t *testing.T) {
	if got := MCPToolNames(nil); got != nil {
		t.Errorf("MCPToolNames(nil) = %v, want nil", got)
	}
}

func newMCPLedger(t *testing.T, rows []map[string]any) (*mcp.Server, context.Context) {
	t.Helper()
	ch, db := setupSecurityTestHandler(t, makeEntityConfig("mcp_ledger", "mcp_ledger", "user_id", []schema.Field{
		strField("user_id", true), intField("amount"),
	}), `CREATE TABLE mcp_ledger (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, amount INTEGER)`)
	seedRows(t, db, "mcp_ledger", rows)
	srv, _ := mountMCP(t, ch, "/mcp_ledger")
	return srv, mcpAliceCtx()
}

func TestMCPNumericFilterMatchesStoredInt(t *testing.T) {
	srv, ctx := newMCPLedger(t, []map[string]any{
		{"id": "big", "user_id": "alice", "amount": int64(9007199254740993)},
		{"id": "small", "user_id": "alice", "amount": 7},
	})
	call := func(rawArgs string) string {
		resp := mcpCallRaw(t, srv, ctx, "mcp_ledger_list", rawArgs)
		if resp.Error != nil {
			t.Fatalf("tools/call %s: %+v", rawArgs, resp.Error)
		}
		b, err := json.Marshal(resp.Result)
		mustNoErr(t, err)
		return string(b)
	}
	if small := call(`{"amount": 7}`); !strings.Contains(small, `\"id\":\"small\"`) || strings.Contains(small, `\"id\":\"big\"`) {
		t.Fatalf("amount=7 mismatch: %s", small)
	}
	if big := call(`{"amount": 9007199254740993}`); !strings.Contains(big, `\"id\":\"big\"`) {
		t.Errorf("SECURITY: [mcp-number] big int lost precision: %s", big)
	}
}

func TestMCPToolResultKeepsBigInt(t *testing.T) {
	srv, ctx := newMCPLedger(t, []map[string]any{{"id": "big", "user_id": "alice", "amount": int64(9007199254740993)}})
	for _, tc := range [][2]string{{"mcp_ledger_get", `{"id": "big"}`}, {"mcp_ledger_list", `{}`}} {
		resp := mcpCallRaw(t, srv, ctx, tc[0], tc[1])
		if resp.Error != nil {
			t.Fatalf("%s: %+v", tc[0], resp.Error)
		}
		if out, err := json.Marshal(resp.Result); err != nil || !strings.Contains(string(out), `9007199254740993`) {
			t.Errorf("%s lost big int (%v): %s", tc[0], err, out)
		}
	}
}

func redispatchCapture(t *testing.T, orig *http.Request) *http.Request {
	t.Helper()
	var got *http.Request
	_, err := runToolRequest(mcp.WithRequest(context.Background(), orig), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.WriteHeader(http.StatusNoContent)
	}), http.MethodGet, "/api/notes", nil)
	mustNoErr(t, err)
	return got
}

func TestRedispatchKeepsCallerPeer(t *testing.T) {
	orig := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	orig.RemoteAddr = "203.0.113.7:5555"
	orig.Header.Add("X-Forwarded-For", "198.51.100.1")
	orig.Header.Add("X-Forwarded-For", "198.51.100.2")
	orig.Header.Set("X-Real-IP", "198.51.100.3")
	orig.Header.Set("X-Other", "dropped")
	got := redispatchCapture(t, orig)
	if got.RemoteAddr != orig.RemoteAddr || !slices.Equal(got.Header.Values("X-Forwarded-For"), []string{"198.51.100.1", "198.51.100.2"}) ||
		got.Header.Get("X-Real-IP") != "198.51.100.3" || got.Header.Get("X-Other") != "" {
		t.Errorf("peer headers mismatch: addr=%q xff=%v real=%q other=%q", got.RemoteAddr, got.Header.Values("X-Forwarded-For"), got.Header.Get("X-Real-IP"), got.Header.Get("X-Other"))
	}
}

func TestRedispatchKeepsCallerHost(t *testing.T) {
	orig := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	orig.Host = "acme.app.test"
	if got := redispatchCapture(t, orig); got.Host != orig.Host {
		t.Errorf("Host = %q, want %q", got.Host, orig.Host)
	}
}

func TestMCPWriteToolsMatchHTTP(t *testing.T) {
	ch, db := setupSecurityTestHandler(t, makeEntityConfig("mcp_policies", "mcp_policies", "user_id", []schema.Field{
		strField("user_id", true), strField("name", true), strField("note"),
		{Name: "level", Type: schema.Enum, Values: []string{"low", "high"}}, {Name: "features", Type: schema.JSON},
	}), `CREATE TABLE mcp_policies (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT NOT NULL, note TEXT, level TEXT, features TEXT)`)
	srv, _ := mountMCP(t, ch, "/mcp_policies")
	ctx := mcpAliceCtx()
	if resp := mcpCallRaw(t, srv, ctx, "mcp_policies_create", `{"name": "base", "features": ["sso", "audit"]}`); resp.Error != nil {
		t.Fatalf("create failed: %+v", resp.Error)
	}
	var id, own string
	if err := db.QueryRow(`SELECT id, user_id FROM mcp_policies`).Scan(&id, &own); err != nil || own != "alice" {
		t.Fatalf("stored row id=%q owner=%q err=%v", id, own, err)
	}
	if resp := mcpCallRaw(t, srv, ctx, "mcp_policies_update", `{"id": "`+id+`", "note": null, "level": null, "features": null}`); resp.Error != nil {
		t.Fatalf("update nulling optional fields: %+v", resp.Error)
	}
	refused := func(resp mcp.Response) bool {
		b, _ := json.Marshal(resp.Result)
		return resp.Error != nil || strings.Contains(string(b), `"isError":true`)
	}
	if !refused(mcpCallRaw(t, srv, ctx, "mcp_policies_create", `{"note": "x"}`)) || !refused(mcpCallRaw(t, srv, ctx, "mcp_policies_update", `{"id": "`+id+`", "name": null}`)) ||
		rowCount(t, db, "mcp_policies", "name IS NULL OR name = ''") != 0 {
		t.Errorf("missing/null required name was accepted or persisted")
	}
}

func TestMCPWriteOmitsScopeFields(t *testing.T) {
	cfg := makeEntityConfig("items", "items", "user_id", []schema.Field{strField("user_id", true), strField("tenant_id", true), strField("name", true)})
	cfg.Scope.MultiTenant = true
	ent := entity.Define("items", cfg)
	for _, update := range []bool{false, true} {
		props := bodyToolSchema(ent, nil, update)["properties"].(map[string]any)
		if props["user_id"] != nil || props["tenant_id"] != nil || props["name"] == nil {
			t.Errorf("update=%v: props=%v", update, props)
		}
	}
}

func TestMCPListToolRefusesUnadvertisedParams(t *testing.T) {
	ent := entity.Define("flags", entity.EntityConfig{Name: "flags", Table: "flags", Fields: []schema.Field{boolField("on"), {Name: "meta", Type: schema.JSON}}}.WithTimestamps(false))
	ls := listToolSchema(ent, nil)
	props, _ := ls["properties"].(map[string]any)
	desc, _ := props["on"].(map[string]any)["description"].(string)
	if ap, ok := ls["additionalProperties"].(bool); !ok || ap || props["meta"] != nil || strings.Contains(desc, "bracket form") {
		t.Fatalf("bad listToolSchema: %v", ls)
	}
	ch, called, query := &CrudHandler{Entity: ent}, false, ""
	r := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		called, query = true, req.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	})
	for _, bad := range []map[string]any{{"on_gt": true, "on": true}, {"meta": "x", "on": true}, {"q": "x", "on": true}, {"bogus": "y"}} {
		called = false
		if _, err := ch.listTool(r)(context.Background(), bad); err == nil || called {
			t.Fatalf("bad params %v: err=%v called=%v", bad, err, called)
		}
	}
	if _, err := ch.listTool(r)(context.Background(), map[string]any{"on": true}); err != nil || query != "on=true" {
		t.Fatalf("valid list: err=%v query=%q", err, query)
	}
}

func TestMCPDevImpliedMarksWriteToolsOnly(t *testing.T) {
	register := func(exp *entity.ExposureConfig) []string {
		ent := entity.Define("notes", entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("body")}, Exposure: exp}.WithTimestamps(false))
		srv := mcp.NewServer()
		mustNoErr(t, RegisterEntityMCPTools(srv, &CrudHandler{Entity: ent}, http.NewServeMux()))
		return srv.UnregisterDevImpliedTools()
	}
	if got, exp := strings.Join(register(nil), ","), register(&entity.ExposureConfig{MCP: true}); got != "notes_create,notes_delete,notes_update" || len(exp) != 0 {
		t.Fatalf("withdrawn nil=%q explicit=%v", got, exp)
	}
}

// The update tool takes the keys the create tool takes and the tools return.
// With StrictInput off it refused the camelCase key and the timestamps of a
// row it had just returned.
func TestMCPUpdateTakesRowCreateReturned(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE notes (id TEXT PRIMARY KEY, body_text TEXT, created_at TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	ent := entity.Define("notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{{Name: "body_text", Type: schema.String}}})
	ch := NewCrudHandler(ent, db).WithJSONCase(CaseCamel)
	ctx := handler.SetUser(context.Background(), &testUser{id: "u1"})
	r, srv := router.New(), mcp.NewServer()
	RegisterCrudRoutes(r, ch, "/notes")
	if err := RegisterEntityMCPTools(srv, ch, r); err != nil {
		t.Fatal(err)
	}
	out, err := srv.CallTool(ctx, "notes_create", map[string]any{"bodyText": "a"})
	if err != nil {
		t.Fatal(err)
	}
	row := out.(map[string]any)
	row["bodyText"] = "b"
	out, err = srv.CallTool(ctx, "notes_update", row)
	if err != nil {
		t.Fatalf("update with the row create returned: %v", err)
	}
	if got := out.(map[string]any)["bodyText"]; got != "b" {
		t.Errorf("bodyText after the update = %v, want b", got)
	}
}

// HTTP PATCH writes a visible CascadeWrite relation, so the update tool does too.
func TestMCPUpdateWritesNestedRelation(t *testing.T) {
	ctx := handler.SetUser(context.Background(), &testUser{id: "u1"})
	ch := setupStrictInputPosts(t, false)
	r, srv := router.New(), mcp.NewServer()
	RegisterCrudRoutes(r, ch, "/posts")
	if err := RegisterEntityMCPTools(srv, ch, r); err != nil {
		t.Fatal(err)
	}
	out, err := srv.CallTool(ctx, "posts_create", map[string]any{"title": "a", "author": map[string]any{"name": "Ada"}})
	if err != nil {
		t.Fatal(err)
	}
	id := out.(map[string]any)["id"]
	out, err = srv.CallTool(ctx, "posts_update", map[string]any{"id": id, "author": map[string]any{"name": "Bob"}})
	if err != nil {
		t.Fatalf("update with a nested author: %v", err)
	}
	if author, _ := out.(map[string]any)["author"].(map[string]any); author["name"] != "Bob" {
		t.Errorf("author after the update = %v, want Bob", out.(map[string]any)["author"])
	}
}
