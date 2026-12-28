package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/openapi"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	openapi2 "github.com/DonaldMurillo/gofastr/framework/openapi"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/casing"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var (
	oaUUIDRe    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	oaOKHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
)

func oaHasKeys[K comparable, V any](t testing.TB, m map[K]V, keys ...K) {
	t.Helper()
	for _, k := range keys {
		checkMapKey(t, m, k)
	}
}
func oaNoKeys[K comparable, V any](t testing.TB, m map[K]V, keys ...K) {
	t.Helper()
	for _, k := range keys {
		checkNoMapKey(t, m, k)
	}
}
func oaHasAll(t testing.TB, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		checkContains(t, s, sub)
	}
}
func oaNoAll(t testing.TB, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		checkNotContains(t, s, sub)
	}
}
func oaPath(m map[string]any, keys ...string) map[string]any {
	cur := m
	for _, k := range keys {
		if cur, _ = cur[k].(map[string]any); cur == nil {
			return nil
		}
	}
	return cur
}

func oaProps(doc map[string]any, name string) map[string]any {
	return oaPath(doc, "components", "schemas", name, "properties")
}
func oaReqSchema(doc map[string]any, path, method string) map[string]any {
	return oaPath(doc, "paths", path, method, "requestBody", "content", "application/json", "schema")
}
func oaRespSchema(doc map[string]any, path, method, status string) map[string]any {
	return oaPath(doc, "paths", path, method, "responses", status, "content", "application/json", "schema")
}
func oaHasResp(doc map[string]any, path, method, status string) bool {
	_, ok := oaPath(doc, "paths", path, method, "responses")[status]
	return ok
}
func oaOpt(typ string) []string { return []string{typ, "null"} }
func oaDef(name string, fields ...schema.Field) *entity.Entity {
	return entity.Define(name, entity.EntityConfig{Table: name, Fields: fields})
}
func oaSend(as *TestApp, method, path, ct, body string) *TestResponse {
	return as.Request(method, path, strings.NewReader(body)).WithHeader("Content-Type", ct).Execute()
}
func oaWantResp(t *testing.T, doc map[string]any, path, method, status string) {
	t.Helper()
	wantTruef(t, oaHasResp(doc, path, method, status), "spec missing %s %s %s response", method, path, status)
}

func oaParamMap(doc map[string]any, path, method string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, p := range oaSlice(oaPath(doc, "paths", path, method), "parameters") {
		if pm, ok := p.(map[string]any); ok {
			if name, ok := pm["name"].(string); ok {
				out[name] = pm
			}
		}
	}
	return out
}
func oaHasPathParam(doc map[string]any, path, method, name string) bool {
	pm := oaParamMap(doc, path, method)[name]
	return pm != nil && pm["in"] == "path" && pm["required"] == true
}

func oaCheckRequired(t *testing.T, s map[string]any, want ...string) {
	t.Helper()
	raw := oaSlice(s, "required")
	got := make([]string, len(raw))
	for i, v := range raw {
		got[i], _ = v.(string)
	}
	wantTruef(t, len(got) == len(want), "expected %d required %v, got %d: %v", len(want), want, len(got), got)
	for _, w := range want {
		oaAssertContains(t, "required", got, w)
	}
}
func oaSpecFor(title, version string, ents ...*entity.Entity) map[string]any {
	app := NewApp()
	for _, e := range ents {
		app.Registry.Register(e)
	}
	return buildDocAsAny(EntityOpenAPI(app.Registry, title, version))
}
func oaDecode[T any](t testing.TB, resp *TestResponse) T {
	t.Helper()
	var v T
	mustf(t, resp.JSON(&v), "parse response")
	return v
}
func oaDataMap(t testing.TB, resp *TestResponse) (map[string]any, map[string]any) {
	t.Helper()
	env := oaDecode[map[string]any](t, resp)
	data, _ := env["data"].(map[string]any)
	return env, data
}
func oaPostData(t testing.TB, ta *TestApp, path string, body any) map[string]any {
	t.Helper()
	resp := ta.Post(path, body)
	resp.AssertStatus(t, http.StatusCreated)
	_, data := oaDataMap(t, resp)
	return data
}
func oaAssertFields(t *testing.T, prefix string, m, want map[string]any) {
	t.Helper()
	for k, v := range want {
		assertEqual(t, prefix+"."+k, v, m[k])
	}
}
func oaCheckProps(t *testing.T, props map[string]any, want map[string]map[string]any) {
	t.Helper()
	for field, w := range want {
		oaCheckProp(t, props, field, w)
	}
}
func oaWithServer(t *testing.T, fn func(t *testing.T, app *App, ta *TestApp, specDoc map[string]any)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, _ *sql.DB, dialect Dialect) {
		app, specDoc, cleanup := setupOpenAPIServer(t, dialect)
		defer cleanup()
		ta := harnessAs(t, app, "u1")
		defer ta.Close()
		fn(t, app, ta, specDoc)
	})
}

// Pins the read-scope disclosure on /openapi.json and
// /api/docs/openapi.json, decided Q7 of the 2026-09-05 adversarial pass
// (round 4): the spec inherits the SAME per-request read-scope filter
// /api/llm.md runs. Fixed by Spec.RequestView (core/openapi): the
// framework's entity spec attaches a per-request view that rebuilds the
// document keeping only entities crud's CanReadScoped admits for the
// caller; coreoa.Handler (the auth-gated default, and DocsHandler's
// gated nested spec route) serves that view. WithPublicOpenAPI stays
// the full-disclosure opt-in (PublicHandler ignores RequestView).
// Family: F17 Authorization at derived surfaces
// Property: a derived documentation surface (the OpenAPI spec) must not
// disclose an entity's schema to an authenticated caller who holds no
// read grant for it, the same per-request filter /api/llm.md runs.
// Surfaces: framework/app.go's /openapi.json mount (coreoa.Handler over
// the single EntityOpenAPI spec) and core/openapi DocsHandler's nested
// spec route at /api/docs/openapi.json.
// Threat: an authenticated caller with no `orders:read` grant used to
// get 200 with the complete orders schema (component, paths, filter
// params) from /openapi.json, while List answers 403 and /api/llm.md
// hides the entity.
func TestOpenAPISpecHidesUngrantedEntities(t *testing.T) {
	app := NewApp(WithDB(bannerTestDB(t)))
	app.Entity("orders", entity.EntityConfig{Table: "orders", Fields: []schema.Field{{Name: "total", Type: schema.Int}, migStr("internal_note")}, Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}}}.WithTimestamps(false))
	app.Entity("products", entity.EntityConfig{Table: "products", Fields: []schema.Field{migStr("name")}}.WithTimestamps(false))
	app, cleanup := startApp(t, app)
	defer cleanup()
	ctx := access.WithRoles(access.WithPolicy(handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"}), access.NewRolePolicy()), []string{"staff"})
	for _, path := range []string{"/openapi.json", "/api/docs/openapi.json"} {
		rec := serveReq(t, app.router, http.MethodGet, path, nil, withReqCtx(ctx))
		wantStatus(t, rec, http.StatusOK)
		checkContains(t, rec.Body.String(), "products", path)
		oaNoAll(t, rec.Body.String(), "orders", "internal_note")
	}
}

// The /api/llm.md index links the page index only when the app serves one.
// /llm-pages.md is mounted by a UI host built with WithPublicLLMMD; an
// API-only app, or a host without the opt-in, answers 404 there.
func TestLLMIndexPagesLinkMatchesRoutes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		host     func() Mountable
		wantLink bool
	}{
		{"api only", func() Mountable { return nil }, false},
		{"host without page docs", func() Mountable { return uihost.New(pagesLinkCoreApp()) }, false},
		{"host with page docs", func() Mountable { return uihost.New(pagesLinkCoreApp(), uihost.WithPublicLLMMD()) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := []AppOption{WithPublicOpenAPI(), WithDB(bannerTestDB(t))}
			fw := NewApp(opts...)
			if h := tc.host(); h != nil {
				fw = NewUIHostApp(h, opts...)
			}
			fw.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migStr("title")}}.WithTimestamps(false))
			a, cleanup := startApp(t, fw)
			defer cleanup()
			index := serveReq(t, a.router, http.MethodGet, "/api/llm.md", nil)
			wantStatus(t, index, http.StatusOK)
			linked := strings.Contains(index.Body.String(), "/llm-pages.md")
			wantEq(t, linked, tc.wantLink, "index links /llm-pages.md")
			wantFalsef(t, linked && serveReq(t, a.router, http.MethodGet, "/llm-pages.md", nil).Code != http.StatusOK, "index links /llm-pages.md but it did not answer 200")
		})
	}
}

func pagesLinkCoreApp() *app.App {
	core := app.NewApp("pageslink")
	core.RegisterScreen(app.NewScreen("/", &isAgenticScreen{}).WithTitle("Home"), nil)
	return core
}

// The page index links /api/llm.md only when the app answers it: an app with
// no entities, or one with NoLLMMD, answers 404 there.
func TestLLMPagesAPILinkMatchesRoutes(t *testing.T) {
	for name, tc := range map[string]struct{ entity, noDocs, wantLink bool }{"with an entity": {entity: true, wantLink: true}, "no entities": {}, "NoLLMMD": {entity: true, noDocs: true}} {
		t.Run(name, func(t *testing.T) {
			fw := NewUIHostApp(uihost.New(pagesLinkCoreApp(), uihost.WithPublicLLMMD()), WithPublicOpenAPI(), WithDB(bannerTestDB(t)))
			fw.Config.NoLLMMD = tc.noDocs
			if tc.entity {
				fw.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migStr("title")}}.WithTimestamps(false))
			}
			a, cleanup := startApp(t, fw)
			defer cleanup()
			served := serveReq(t, a.router, http.MethodGet, "/api/llm.md", nil).Code == http.StatusOK
			linked := strings.Contains(serveReq(t, a.router, http.MethodGet, "/llm-pages.md", nil).Body.String(), "(/api/llm.md)")
			wantFalsef(t, linked != tc.wantLink || served != tc.wantLink, "linked=%v served=%v, want both %v", linked, served, tc.wantLink)
		})
	}
}

// llmmdApp builds an app with one entity so the /api/llm.md index route
// registers (hasAPI gates it on a non-empty registry). It attaches a DB:
// the index documents route reality (#266), and without a DB no entity
// has CRUD routes to document.
func llmmdApp(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	app := NewApp(append([]AppOption{WithDB(bannerTestDB(t))}, opts...)...)
	app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migStr("title")}}.WithTimestamps(false))
	return app
}

// TestLLMMD_PublicWhenPublicOpenAPI pins the banner's promise: the startup
// banner unmarks /api/llm.md when WithPublicOpenAPI() is set, so the route
// must actually serve anonymous requests then, llm.md derives from the same
// schema information as the OpenAPI spec and shares its exposure class.
func TestLLMMD_PublicWhenPublicOpenAPI(t *testing.T) {
	app, cleanup := startApp(t, llmmdApp(t, WithPublicOpenAPI()))
	defer cleanup()
	rec := serveReq(t, app.router, http.MethodGet, "/api/llm.md", nil)
	wantStatus(t, rec, http.StatusOK)
	checkContains(t, rec.Body.String(), "posts")
}

// TestLLMMD_GatedByDefault pins the secure default: without
// WithPublicOpenAPI() the schema index answers 401 to anonymous callers.
func TestLLMMD_GatedByDefault(t *testing.T) {
	app, cleanup := startApp(t, llmmdApp(t))
	defer cleanup()
	wantStatus(t, serveReq(t, app.router, http.MethodGet, "/api/llm.md", nil), http.StatusUnauthorized)
}

func TestMountLLMMDAndDebugRoutesRunsOnce(t *testing.T) {
	app := llmmdApp(t, WithoutDefaultMiddleware(), WithPublicOpenAPI())
	app.Config.DebugEndpoints = true
	wantTrue(t, app.MountLLMMDAndDebugRoutes(), "first call: hasLLMMD = false")
	wantTrue(t, app.MountLLMMDAndDebugRoutes(), "second call: hasLLMMD = false")
	_, hasLLMMD, err := app.finalizeRoutes()
	mustf(t, err, "finalizeRoutes")
	wantTrue(t, hasLLMMD, "finalizeRoutes: hasLLMMD = false")
	counts := map[string]int{}
	for _, r := range app.router.Routes() {
		if r.Method == http.MethodGet {
			counts[r.Pattern]++
		}
	}
	checkEq(t, counts["/api/llm.md"], 1, "/api/llm.md count")
	checkEq(t, counts["/.debug/stats"], 1, "/.debug/stats count")
	rec := serveReq(t, app.router, http.MethodGet, "/api/llm.md", nil)
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "posts")
}

func TestEntityLLMMD_BasicEntity(t *testing.T) {
	ent := entity.Define("posts", entity.EntityConfig{
		Fields:    []schema.Field{migReqStr("title"), {Name: "body", Type: schema.Text}, {Name: "status", Type: schema.Enum, Values: []string{"draft", "published"}}, {Name: "views", Type: schema.Int}},
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id"), entity.HasMany("comments", "comments", "post_id")},
	})
	oaHasAll(t, crud.EntityLLMMD(ent),
		"# posts", "`title`", "`body`", "`status`", "`views`", "string", "integer", "**required**", `draft\|published`,
		"GET /posts", "GET /posts/{id}", "POST /posts", "PUT /posts/{id}", "DELETE /posts/{id}",
		"POST /posts/_batch", "PATCH /posts/_batch", "DELETE /posts/_batch", "GET /posts/_events",
		"## Includes", "author", "comments", "_gt", "_like", "_in", "cursor", "totalPages",
	)
}

func TestEntityLLMMD_SoftDelete(t *testing.T) {
	checkContains(t, crud.EntityLLMMD(entity.Define("posts", entity.EntityConfig{Scope: &entity.ScopeConfig{SoftDelete: true}, Fields: []schema.Field{migReqStr("title")}})), "soft-delete")
}

func TestEntityLLMMD_CustomEndpoints(t *testing.T) {
	ent := entity.Define("posts", entity.EntityConfig{
		Fields:    []schema.Field{migStr("title")},
		Endpoints: []entity.Endpoint{{Method: "POST", Path: "{id}/publish", Description: "Publish a draft post"}, {Method: "GET", Path: "{id}/stats", Description: "View stats"}},
	})
	oaHasAll(t, crud.EntityLLMMD(ent), "## Custom Endpoints", "Publish a draft post", "View stats")
}

func TestEntityLLMMD_HiddenFieldsExcluded(t *testing.T) {
	md := crud.EntityLLMMD(entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{migStr("title"), {Name: "internal_flag", Type: schema.Bool, Hidden: true}}}))
	checkNotContains(t, md, "internal_flag")
	checkContains(t, md, "title")
}

func TestRegistryLLMMD_Index(t *testing.T) {
	reg := NewTestRegistry(t, "posts", entity.EntityConfig{Fields: []schema.Field{migStr("title")}}, "users", entity.EntityConfig{Fields: []schema.Field{migStr("email")}})
	oaHasAll(t, crud.RegistryLLMMD(reg, "Test App", nil, "/llm-pages.md"), "# Test App", "posts", "users", "/posts/llm.md", "/users/llm.md", "## Quick Reference", "/llm-pages.md")
}

func TestLLMMDHandler_HTTP(t *testing.T) {
	rec := serveReq(t, crud.LLMMDHandler(entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{migReqStr("title")}})), "GET", "/posts/llm.md", nil, withReqCtx(handler.SetUser(context.Background(), map[string]string{"id": "test-user"})))
	wantStatus(t, rec, 200)
	checkContains(t, rec.Header().Get("Content-Type"), "text/markdown")
	checkContains(t, rec.Body.String(), "# posts")
}

func TestRegisterCrudRoutesFunc_NoLLMMD(t *testing.T) {
	db := setupTestDB(t, DialectSQLite)
	defer db.Close()
	mux := router.New()
	wantFalse(t, crud.RegisterCrudRoutesFunc(mux, entity.Define("items", entity.EntityConfig{Fields: []schema.Field{migReqStr("name")}}), db, "/items", crud.CrudRouteOptions{NoLLMMD: true}) == nil, "expected non-nil handler")
	checkFalse(t, serveReq(t, mux, "GET", "/items/llm.md", nil).Code == 200, "expected /items/llm.md to NOT be registered with NoLLMMD=true")
}

func TestRegistryLLMMDHandler_HTTP(t *testing.T) {
	reg := NewTestRegistry(t, "posts", entity.EntityConfig{Fields: []schema.Field{migStr("title")}})
	rec := serveReq(t, crud.RegistryLLMMDHandler(reg, "Test", nil, ""), "GET", "/llm.md", nil, withReqCtx(handler.SetUser(context.Background(), map[string]string{"id": "test-user"})))
	wantStatus(t, rec, 200)
	checkContains(t, rec.Header().Get("Content-Type"), "text/markdown")
}

func TestEntityLLMMD_BatchSizeDocumented(t *testing.T) {
	checkContains(t, crud.EntityLLMMD(entity.Define("products", entity.EntityConfig{Fields: []schema.Field{migReqStr("name")}})), fmt.Sprintf("Maximum %d items per batch", crud.MaxBatchSize))
}

func TestEntityLLMMD_DefaultSanitized(t *testing.T) {
	md := crud.EntityLLMMD(entity.Define("items", entity.EntityConfig{Fields: []schema.Field{migStr("name"), {Name: "config", Type: schema.JSON, Default: map[string]any{"secret": "api-key-123"}}, {Name: "long", Type: schema.String, Default: strings.Repeat("x", 200)}}}))
	oaNoAll(t, md, "secret", "api-key", strings.Repeat("x", 200))
	checkContains(t, md, "default:")
}

func NewTestRegistry(t *testing.T, nameConfigs ...any) *Registry {
	t.Helper()
	wantTrue(t, len(nameConfigs)%2 == 0, "NewTestRegistry expects alternating name, config pairs")
	reg := NewRegistry()
	for i := 0; i < len(nameConfigs); i += 2 {
		name := nameConfigs[i].(string)
		mustf(t, reg.Register(entity.Define(name, nameConfigs[i+1].(entity.EntityConfig))), "failed to register entity %q", name)
	}
	return reg
}

// setupOpenAPIServer creates a full app with the given dialect, registers
// entities, generates the OpenAPI spec, and returns everything needed for
// conformance tests. Pass DialectSQLite or DialectPostgres; for dual-dialect
// tests use forEachDialect over the calling test.
func setupOpenAPIServer(t *testing.T, dialect Dialect) (*App, map[string]any, func()) {
	t.Helper()
	db := openTestDB(t, dialect)
	execSQL(t, db,
		`CREATE TABLE IF NOT EXISTS users (id TEXT PRIMARY KEY, name TEXT NOT NULL, email TEXT NOT NULL, role TEXT DEFAULT 'reader', created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE IF NOT EXISTS posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT DEFAULT '', status TEXT DEFAULT 'draft', author_id TEXT DEFAULT '', created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`,
		"INSERT INTO users (id, name, email, role) VALUES ('u1', 'Alice', 'alice@test.com', 'author')",
		"INSERT INTO posts (id, title, body, status, author_id) VALUES ('p1', 'Hello', 'World', 'published', 'u1')",
		"INSERT INTO posts (id, title, body, status, author_id) VALUES ('p2', 'Second', 'Post', 'draft', 'u1')",
	)
	app := NewApp(WithDB(db))
	usersEntity := oaDef("users", migReqStr("name"), migReqStr("email"), schema.Field{Name: "role", Type: schema.Enum, Values: []string{"admin", "author", "reader"}, Default: "reader"})
	postsEntity := oaDef("posts", migReqStr("title"), schema.Field{Name: "body", Type: schema.Text}, schema.Field{Name: "status", Type: schema.Enum, Values: []string{"draft", "published"}, Default: "draft"}, migStr("author_id"))
	app.Registry.Register(usersEntity)
	app.Registry.Register(postsEntity)
	crud.RegisterCrudRoutes(app.Router(), crud.NewCrudHandler(usersEntity, db), "/users")
	crud.RegisterCrudRoutes(app.Router(), crud.NewCrudHandler(postsEntity, db), "/posts")
	app.Router().Get("/openapi.json", openapi.PublicHandler(EntityOpenAPI(app.Registry, "Conformance API", "1.0.0")))
	ta := harnessAs(t, app, "u1")
	return app, oaDecode[map[string]any](t, ta.Get("/openapi.json")), func() { db.Close(); ta.Close() }
}

func oaResolveRef(specDoc, ref map[string]any) map[string]any {
	if refStr, ok := ref["$ref"].(string); ok {
		return oaPath(specDoc, "components", "schemas", strings.TrimPrefix(refStr, "#/components/schemas/"))
	}
	return ref
}
func oaCheckEnvelope(t *testing.T, specDoc map[string]any, path, method string, code int, resp *TestResponse) map[string]any {
	t.Helper()
	status := fmt.Sprint(code)
	oaWantResp(t, specDoc, path, method, status)
	resp.AssertStatus(t, code)
	envelope, data := oaDataMap(t, resp)
	for fieldName := range getNestedMap(oaResolveRef(specDoc, oaRespSchema(specDoc, path, method, status)), "properties") {
		checkMapKey(t, envelope, fieldName)
	}
	return data
}
func oaPickVariant(t *testing.T, specDoc, s map[string]any, prop string) map[string]any {
	t.Helper()
	oneOf := oaSlice(s, "oneOf")
	if oneOf == nil {
		return oaResolveRef(specDoc, s)
	}
	for _, raw := range oneOf {
		if v, ok := raw.(map[string]any); ok {
			if v = oaResolveRef(specDoc, v); getNestedMap(v, "properties")[prop] != nil {
				return v
			}
		}
	}
	t.Fatalf("oneOf did not contain a variant with property %q", prop)
	return nil
}
func oaCheckItemFields(t *testing.T, specDoc map[string]any, entityName string, item map[string]any) {
	t.Helper()
	for fieldName, propSpec := range oaProps(specDoc, entityName) {
		checkMapKey(t, item, fieldName)
		actual := item[fieldName]
		if actual == nil {
			continue
		}
		switch propSpec.(map[string]any)["type"] {
		case "string":
			_, ok := actual.(string)
			checkTruef(t, ok, "field %q: spec says string, got %T: %v", fieldName, actual, actual)
		case "integer":
			_, ok := actual.(float64)
			checkTruef(t, ok, "field %q: spec says integer, got %T: %v", fieldName, actual, actual)
		}
	}
}

func TestE2E_Conformance_ListPosts_ResponseMatchesSpec(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, ta *TestApp, specDoc map[string]any) {
		resp := ta.Get("/posts")
		resp.AssertStatus(t, http.StatusOK)
		body := oaDecode[map[string]any](t, resp)
		oaWantResp(t, specDoc, "/posts", "get", "200")
		s := oaPickVariant(t, specDoc, oaRespSchema(specDoc, "/posts", "get", "200"), "page")
		fields := []string{"data", "total", "page", "perPage", "totalPages"}
		oaHasKeys(t, getNestedMap(s, "properties"), fields...)
		oaHasKeys(t, body, fields...)
		_, totalOK := body["total"].(float64)
		checkTruef(t, totalOK, "total should be number, got %T", body["total"])
		data, ok := body["data"].([]any)
		wantTruef(t, ok, "data should be array, got %T", body["data"])
		_, pageOK := body["page"].(float64)
		checkTruef(t, pageOK, "page should be number, got %T", body["page"])
		if len(data) > 0 {
			oaCheckItemFields(t, specDoc, "posts", data[0].(map[string]any))
		}
	})
}

func TestE2E_Conformance_GetPost_ResponseMatchesSpec(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, ta *TestApp, specDoc map[string]any) {
		post := oaCheckEnvelope(t, specDoc, "/posts/{id}", "get", http.StatusOK, ta.Get("/posts/p1"))
		oaAssertFields(t, "post", post, map[string]any{"id": "p1", "title": "Hello", "body": "World", "status": "published", "authorId": "u1"})
	})
}

func TestE2E_Conformance_GetPost_NotFound(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, ta *TestApp, specDoc map[string]any) {
		oaWantResp(t, specDoc, "/posts/{id}", "get", "404")
		ta.Get("/posts/nonexistent").AssertStatus(t, http.StatusNotFound)
	})
}

func TestE2E_Conformance_CreatePost_ResponseMatchesSpec(t *testing.T) {
	oaWithServer(t, func(t *testing.T, app *App, ta *TestApp, specDoc map[string]any) {
		created := oaCheckEnvelope(t, specDoc, "/posts", "post", http.StatusCreated, ta.Post("/posts", map[string]string{"title": "New Post", "body": "Fresh content"}))
		assertEqual(t, "id type", "string", jsonType(created["id"]))
		assertEqual(t, "title type", "string", jsonType(created["title"]))
		assertEqual(t, "db title", "New Post", migQueryStr(t, app.DB, "SELECT title FROM posts WHERE id = $1", created["id"].(string)))
	})
}

func TestE2E_Conformance_CreatePost_Validation400(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, ta *TestApp, specDoc map[string]any) {
		oaWantResp(t, specDoc, "/posts", "post", "400")
		ta.Post("/posts", map[string]string{}).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, "validation")
	})
}

func TestE2E_Conformance_UpdatePost_ResponseMatchesSpec(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, ta *TestApp, specDoc map[string]any) {
		updated := oaCheckEnvelope(t, specDoc, "/posts/{id}", "put", http.StatusOK, ta.Put("/posts/p1", map[string]string{"id": "p1", "title": "Updated Title"}))
		assertEqual(t, "updated title", "Updated Title", updated["title"])
	})
}

func TestE2E_Conformance_DeletePost_ResponseMatchesSpec(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, ta *TestApp, specDoc map[string]any) {
		oaWantResp(t, specDoc, "/posts/{id}", "delete", "204")
		ta.Delete("/posts/p1").AssertStatus(t, http.StatusNoContent)
		ta.Get("/posts/p1").AssertStatus(t, http.StatusNotFound)
	})
}

func TestE2E_Conformance_DeletePost_NotFound404(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, ta *TestApp, specDoc map[string]any) {
		oaWantResp(t, specDoc, "/posts/{id}", "delete", "404")
		ta.Delete("/posts/nonexistent").AssertStatus(t, http.StatusNotFound)
	})
}

func TestE2E_Conformance_ListUsers_ResponseMatchesSpec(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, ta *TestApp, specDoc map[string]any) {
		resp := ta.Get("/users")
		resp.AssertStatus(t, http.StatusOK)
		data := oaDecode[map[string]any](t, resp)["data"].([]any)
		wantEq(t, len(data), 1)
		user, specProps := data[0].(map[string]any), oaProps(specDoc, "users")
		for fieldName := range specProps {
			checkMapKey(t, user, fieldName)
		}
		oaAssertFields(t, "user", user, map[string]any{"id": "u1", "name": "Alice", "email": "alice@test.com", "role": "author"})
		enumVals := oaSlice(getNestedMap(specProps, "role"), "enum")
		checkTruef(t, slices.Contains(enumVals, user["role"]), "role %v not in spec enum %v", user["role"], enumVals)
	})
}

func TestE2E_Conformance_PathParamsInSpec(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, _ *TestApp, specDoc map[string]any) {
		wantFalse(t, oaPath(specDoc, "paths", "/posts/{id}") == nil, "spec missing /posts/{id} path")
		for _, method := range []string{"get", "put", "delete"} {
			checkTruef(t, oaHasPathParam(specDoc, "/posts/{id}", method, "id"), "spec %s /posts/{id} missing required path param 'id'", method)
		}
	})
}

func jsonType(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case nil:
		return "null"
	default:
		return fmt.Sprintf("unknown(%T)", v)
	}
}

// TestOpenAPI_DeterministicAcrossBuilds pins that two identical registry
// constructions produce byte-identical /openapi.json output. Without
// sorted iteration, Go's randomised map walk yields a different ordering
// of tags / paths each run, that breaks ETag caching for clients, and
// breaks golden-file diffs for codegen consumers.
func TestOpenAPI_DeterministicAcrossBuilds(t *testing.T) {
	render := func() string {
		reg := NewRegistry()
		for _, n := range []string{"foxtrot", "alpha", "echo", "delta", "charlie", "bravo", "golf"} {
			must(t, reg.Register(entity.Define(n, entity.EntityConfig{Fields: []schema.Field{migReqStr("name")}})))
		}
		return string(mustMarshalJSON(t, openapi2.EntityOpenAPI(reg, "Test", "1.0.0", nil).Build()))
	}
	checkEq(t, render(), render(), "OpenAPI bytes across identical registry builds")
}

// buildDocAsAny serializes and deserializes the spec to normalize all nested
// types to map[string]any (avoids map[string]map[string]any assertion panics).
func buildDocAsAny(spec *openapi.Spec) map[string]any {
	raw, _ := json.Marshal(spec.Build())
	var doc map[string]any
	json.Unmarshal(raw, &doc)
	return doc
}

// getNestedMap extracts a nested map[string]any from a parent map.
func getNestedMap(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}
func oaSlice(m map[string]any, key string) []any { v, _ := m[key].([]any); return v }

func relationKeyAlt(prop map[string]any) map[string]any {
	if alts := oaSlice(prop, "anyOf"); len(alts) > 0 {
		if key, ok := alts[0].(map[string]any); ok {
			return key
		}
	}
	return prop
}
func oaCheckProp(t *testing.T, props map[string]any, field string, want map[string]any) {
	t.Helper()
	prop := relationKeyAlt(getNestedMap(props, field))
	if prop == nil {
		t.Errorf("field %q: missing property", field)
		return
	}
	oaAssertFields(t, field, prop, want)
}

func TestE2E_OpenAPI_SpecStructure(t *testing.T) {
	doc := oaSpecFor("Blog API", "1.0.0",
		oaDef("posts", migReqStr("title"), schema.Field{Name: "body", Type: schema.Text}),
		oaDef("comments", migReqStr("body"), schema.Field{Name: "post_id", Type: schema.Relation, To: "posts", Required: true}),
	)
	assertEqual(t, "openapi version", "3.1.0", doc["openapi"])
	info := getNestedMap(doc, "info")
	wantFalse(t, info == nil, "info should be a map")
	oaAssertFields(t, "info", info, map[string]any{"title": "Blog API", "version": "1.0.0"})
	tags := oaSlice(doc, "tags")
	wantEq(t, len(tags), 2)
	tagNames := []string{tags[0].(map[string]any)["name"].(string), tags[1].(map[string]any)["name"].(string)}
	oaAssertContains(t, "tag names", tagNames, "posts")
	oaAssertContains(t, "tag names", tagNames, "comments")
	oaHasKeys(t, getNestedMap(doc, "paths"), "/posts", "/posts/{id}", "/comments", "/comments/{id}")
}

func TestE2E_OpenAPI_EntitySchemaTypes(t *testing.T) {
	doc := oaSpecFor("Test", "1.0.0", oaDef("posts",
		schema.Field{Name: "title", Type: schema.String, Required: true, Max: new(float64(200))}, schema.Field{Name: "body", Type: schema.Text},
		schema.Field{Name: "status", Type: schema.Enum, Values: []string{"draft", "published"}}, schema.Field{Name: "views", Type: schema.Int},
		schema.Field{Name: "rating", Type: schema.Float}, schema.Field{Name: "featured", Type: schema.Bool},
		schema.Field{Name: "published_at", Type: schema.Timestamp}, schema.Field{Name: "author_id", Type: schema.Relation, To: "users"},
	))
	postsSchema := oaPath(doc, "components", "schemas", "posts")
	wantFalse(t, postsSchema == nil, "missing posts schema")
	oaCheckProps(t, getNestedMap(postsSchema, "properties"), map[string]map[string]any{
		"id": {"type": "string", "format": "uuid"}, "title": {"type": "string", "maxLength": float64(200)},
		"body": {"type": oaOpt("string"), "format": "textarea"}, "views": {"type": oaOpt("integer")},
		"rating": {"type": oaOpt("number")}, "featured": {"type": oaOpt("boolean")},
		"publishedAt": {"type": oaOpt("string"), "format": "date-time"},
		"authorId":    {"type": oaOpt("string"), "format": "uuid", "x-relation": "users"},
		"status":      {"enum": []any{"draft", "published", nil}},
	})
	oaCheckRequired(t, postsSchema, "title")
}

func TestE2E_OpenAPI_CRUDPaths(t *testing.T) {
	doc := oaSpecFor("Test", "1.0.0", oaDef("posts", migReqStr("title"), schema.Field{Name: "body", Type: schema.Text}))
	listGet := oaPath(doc, "paths", "/posts", "get")
	oaAssertFields(t, "list", listGet, map[string]any{"operationId": "list_posts", "summary": "List posts"})
	oaHasKeys(t, oaParamMap(doc, "/posts", "get"), "page", "limit", "sort")
	oaHasKeys(t, getNestedMap(listGet, "responses"), "200", "400")
	listPost := oaPath(doc, "paths", "/posts", "post")
	assertEqual(t, "create operationId", "create_posts", listPost["operationId"])
	rb := getNestedMap(listPost, "requestBody")
	wantFalse(t, rb == nil, "create should have requestBody")
	checkTrue(t, rb["required"] == true, "create requestBody should be required")
	oaHasKeys(t, getNestedMap(listPost, "responses"), "201", "400")
	for _, tc := range []struct {
		method, opID string
		codes        []string
	}{{"get", "get_posts", []string{"200", "404"}}, {"put", "update_posts", []string{"200", "400", "404"}}, {"delete", "delete_posts", []string{"204", "404"}}} {
		op := oaPath(doc, "paths", "/posts/{id}", tc.method)
		assertEqual(t, tc.method+" operationId", tc.opID, op["operationId"])
		oaHasKeys(t, getNestedMap(op, "responses"), tc.codes...)
	}
	checkTrue(t, oaHasPathParam(doc, "/posts/{id}", "get", "id"), "GET /posts/{id} should have path parameter 'id'")
}

func TestE2E_OpenAPI_CatchAllInput(t *testing.T) {
	doc := oaSpecFor("Test", "1", entity.Define("posts", entity.EntityConfig{
		Fields:    []schema.Field{migStr("title")},
		Endpoints: []entity.Endpoint{{Method: http.MethodGet, Path: "files/{path...}", Public: true, SDK: true, InputSchema: []schema.Field{migReqStr("path")}}},
	}))
	checkNoMapKey(t, getNestedMap(doc, "paths"), "/posts/files/{path...}")
	params := oaSlice(oaPath(doc, "paths", "/posts/files/{path}", "get"), "parameters")
	wantEq(t, len(params), 1)
	param := params[0].(map[string]any)
	oaAssertFields(t, "parameter", param, map[string]any{"name": "path", "in": "path", "required": true})
	assertEqual(t, "parameter type", "string", getNestedMap(param, "schema")["type"])
	desc, _ := param["description"].(string)
	checkContains(t, desc, "may contain slashes")
}

func TestE2E_OpenAPI_ResponseSchemaReferences(t *testing.T) {
	doc := oaSpecFor("Test", "1.0.0", oaDef("posts", migReqStr("title")))
	for _, tc := range []struct{ label, path, method, status string }{
		{"get 200", "/posts/{id}", "get", "200"}, {"create 201", "/posts", "post", "201"}, {"patch 200", "/posts/{id}", "patch", "200"},
	} {
		assertEqual(t, tc.label, "#/components/schemas/posts", oaPath(oaRespSchema(doc, tc.path, tc.method, tc.status), "properties", "data")["$ref"])
	}
	wantNoMapKey(t, oaReqSchema(doc, "/posts/{id}", "patch"), "required")
	oneOf := oaSlice(oaRespSchema(doc, "/posts", "get", "200"), "oneOf")
	wantFalse(t, oneOf == nil, "expected list 200 to be oneOf")
	wantTruef(t, slices.ContainsFunc(oneOf, func(v any) bool {
		m, _ := v.(map[string]any)
		return m["$ref"] == "#/components/schemas/postsListResponse"
	}), "expected postsListResponse in %v", oneOf)
}

func TestE2E_OpenAPI_ServeSpecViaHTTP(t *testing.T) {
	app := NewApp()
	app.Registry.Register(oaDef("posts", migReqStr("title"), schema.Field{Name: "body", Type: schema.Text}))
	app.Router().Get("/openapi.json", openapi.PublicHandler(EntityOpenAPI(app.Registry, "Blog API", "2.0.0")))
	ta := TestHarness(t, app)
	defer ta.Close()
	resp := ta.Get("/openapi.json")
	resp.AssertStatus(t, http.StatusOK)
	oaHasAll(t, resp.Body(), "Blog API", "2.0.0", "/posts")
	doc := oaDecode[map[string]any](t, resp)
	assertEqual(t, "openapi", "3.1.0", doc["openapi"])
	oaAssertFields(t, "info", getNestedMap(doc, "info"), map[string]any{"title": "Blog API", "version": "2.0.0"})
	oaHasKeys(t, oaPath(doc, "components", "schemas"), "posts", "postsListResponse", "Error")
	oaHasKeys(t, getNestedMap(doc, "paths"), "/posts", "/posts/{id}")
}

func TestE2E_OpenAPI_MultipleEntityTagsAndPaths(t *testing.T) {
	names := []string{"users", "posts", "comments", "tags"}
	ents := make([]*entity.Entity, len(names))
	for i, name := range names {
		ents[i] = oaDef(name, migReqStr("name"))
	}
	doc := oaSpecFor("Multi API", "1.0.0", ents...)
	wantEq(t, len(oaSlice(doc, "tags")), 4)
	paths := getNestedMap(doc, "paths")
	for _, name := range names {
		oaHasKeys(t, paths, "/"+name, "/"+name+"/{id}", "/"+name+"/_batch", "/"+name+"/_events")
	}
	checkEq(t, len(paths), 16, "path count")
}

func TestE2E_OpenAPI_FilterParameters(t *testing.T) {
	doc := oaSpecFor("Test", "1.0.0", oaDef("posts", migStr("title"), schema.Field{Name: "views", Type: schema.Int}, schema.Field{Name: "published", Type: schema.Bool}))
	paramMap := oaParamMap(doc, "/posts", "get")
	oaHasKeys(t, paramMap, "page", "limit", "sort", "id", "id_gt", "id_lt", "title", "title_like", "views", "views_gte", "published")
	assertEqual(t, "views type", "integer", getNestedMap(paramMap["views"], "schema")["type"])
	assertEqual(t, "published type", "boolean", getNestedMap(paramMap["published"], "schema")["type"])
}

func TestE2E_OpenAPI_SwaggerUI(t *testing.T) {
	app := NewApp()
	app.Registry.Register(oaDef("posts", migReqStr("title")))
	spec := EntityOpenAPI(app.Registry, "Blog", "1.0.0")
	app.Router().Use(stubAuthMiddleware)
	app.Router().Get("/api/docs/openapi.json", openapi.Handler(spec))
	app.Router().Get("/api/docs/", openapi.DocsHandler(spec, "/api/docs", false))
	ta := TestHarness(t, app)
	defer ta.Close()
	ta.Get("/api/docs/openapi.json").AssertStatus(t, http.StatusOK).AssertBodyContains(t, "Blog")
	ta.Get("/api/docs/").AssertStatus(t, http.StatusOK).AssertBodyContains(t, "OpenAPI")
}

func TestE2E_OpenAPI_EntityWithAllFieldTypes(t *testing.T) {
	doc := oaSpecFor("All Types", "1.0.0", oaDef("everything",
		schema.Field{Name: "name", Type: schema.String, Required: true, Min: new(float64(1)), Max: new(float64(255))}, schema.Field{Name: "content", Type: schema.Text},
		schema.Field{Name: "count", Type: schema.Int, Min: new(float64(0))}, schema.Field{Name: "score", Type: schema.Float, Min: new(float64(0)), Max: new(float64(100))},
		schema.Field{Name: "price", Type: schema.Decimal}, schema.Field{Name: "active", Type: schema.Bool},
		schema.Field{Name: "status", Type: schema.Enum, Values: []string{"active", "inactive", "pending"}}, schema.Field{Name: "created_at", Type: schema.Timestamp},
		schema.Field{Name: "birth_date", Type: schema.Date}, schema.Field{Name: "metadata", Type: schema.JSON},
		schema.Field{Name: "author_id", Type: schema.Relation, To: "users"}, schema.Field{Name: "tag_ids", Type: schema.Relation, To: "tags", Many: true},
		schema.Field{Name: "avatar", Type: schema.Image}, schema.Field{Name: "attachment", Type: schema.File},
	))
	eSchema := oaPath(doc, "components", "schemas", "everything")
	props := getNestedMap(eSchema, "properties")
	oaHasKeys(t, props, "id", "name", "content", "count", "score", "price", "active", "status", "createdAt", "birthDate", "metadata", "authorId", "tagIds", "avatar", "attachment")
	oaCheckProps(t, props, map[string]map[string]any{
		"id": {"type": "string", "format": "uuid"}, "name": {"minLength": float64(1), "maxLength": float64(255)},
		"content": {"type": oaOpt("string"), "format": "textarea"}, "count": {"type": oaOpt("integer"), "minimum": float64(0)},
		"score": {"type": oaOpt("number"), "minimum": float64(0), "maximum": float64(100)}, "price": {"type": oaOpt("string"), "format": "decimal"},
		"active": {"type": oaOpt("boolean")}, "createdAt": {"type": oaOpt("string"), "format": "date-time"},
		"birthDate": {"type": oaOpt("string"), "format": "date"}, "avatar": {"type": oaOpt("string"), "format": "uri"},
		"attachment": {"type": oaOpt("string"), "format": "binary"}, "authorId": {"type": oaOpt("string"), "format": "uuid", "x-relation": "users"},
		"tagIds": {"type": oaOpt("string"), "format": "uuid", "x-many": true},
	})
	oaCheckRequired(t, eSchema, "name")
}

// TestE2E_OpenAPI_FilterParameters_SnakeCase verifies that filter params are
// documented using raw field names (e.g. "created_at_gt") not camelCase
// ("createdAtGt"), since ParseFilters matches against schema field names.
func TestE2E_OpenAPI_FilterParameters_SnakeCase(t *testing.T) {
	doc := oaSpecFor("Test", "1.0.0", oaDef("orders", migStr("customer_name"), migStr("created_at"), schema.Field{Name: "total_price", Type: schema.Float}))
	paramMap := oaParamMap(doc, "/orders", "get")
	oaHasKeys(t, paramMap, "customer_name", "customer_name_like", "created_at", "created_at_gt", "created_at_gte", "created_at_lt", "created_at_lte", "total_price", "total_price_gt", "total_price_gte")
	oaNoKeys(t, paramMap, "customerName", "customerName_like", "createdAt", "createdAt_gt", "totalPrice")
	assertEqual(t, "total_price type", "number", getNestedMap(paramMap["total_price"], "schema")["type"])
	assertEqual(t, "customer_name type", "string", getNestedMap(paramMap["customer_name"], "schema")["type"])
}

func assertEqual(t *testing.T, label string, expected, actual any) {
	t.Helper()
	ej, _ := json.Marshal(expected)
	aj, _ := json.Marshal(actual)
	checkTruef(t, string(ej) == string(aj), "%s: expected %s, got %s", label, ej, aj)
}

func oaAssertContains(t *testing.T, label string, slice []string, item string) {
	t.Helper()
	checkTruef(t, slices.Contains(slice, item), "%s: expected to contain %q, got %v", label, item, slice)
}
func mapKeys(m map[string]any) []string  { return slices.Collect(maps.Keys(m)) }
func specKeys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }

func oaMatchCount(t *testing.T, specDoc map[string]any, oneOf []any, body any) int {
	t.Helper()
	n := 0
	for _, v := range oneOf {
		if schemaAccepts(t, specDoc, v.(map[string]any), body) {
			n++
		}
	}
	return n
}

func oaCheckCutKeys(t *testing.T, specDoc map[string]any, oneOf []any, reqURL string, obj map[string]any) {
	t.Helper()
	for key := range obj {
		cut := maps.Clone(obj)
		delete(cut, key)
		checkEq(t, oaMatchCount(t, specDoc, oneOf, cut), 0, reqURL+" without "+key)
	}
}

// The list route's 200 is oneOf [ListResponse, CursorPage]. oneOf means
// exactly one variant matches, and with no required keys an offset body
// also satisfied CursorPage, so a strict validator refused every list
// response. Each real body must satisfy exactly one variant.
func TestListBodiesMatchOneVariant(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, ta *TestApp, specDoc map[string]any) {
		oneOf := oaSlice(oaRespSchema(specDoc, "/posts", "get", "200"), "oneOf")
		wantFalse(t, oneOf == nil, "GET /posts 200 is not a oneOf")
		for _, reqURL := range []string{"/posts", "/posts?title=nobody", "/posts?cursor=", "/posts?cursor=&limit=1", "/posts?cursor=&title=nobody"} {
			resp := ta.Get(reqURL)
			resp.AssertStatus(t, http.StatusOK)
			body := oaDecode[any](t, resp)
			checkEq(t, oaMatchCount(t, specDoc, oneOf, body), 1, reqURL)
			oaCheckCutKeys(t, specDoc, oneOf, reqURL, body.(map[string]any))
		}
	})
}

// schemaAccepts is the JSON Schema subset the generated spec uses: $ref,
// type, enum, required, properties and items. Extra keys are allowed, as
// the spec does not close its objects.
func schemaAccepts(t *testing.T, specDoc, s map[string]any, v any) bool {
	t.Helper()
	s = oaResolveRef(specDoc, s)
	if typ, ok := s["type"]; ok && !jsonTypeIs(typ, v) {
		return false
	}
	if enum := oaSlice(s, "enum"); enum != nil && !slices.Contains(enum, v) {
		return false
	}
	if obj, ok := v.(map[string]any); ok {
		return schemaAcceptsObject(t, specDoc, s, obj)
	}
	if arr, ok := v.([]any); ok {
		items := getNestedMap(s, "items")
		return items == nil || !slices.ContainsFunc(arr, func(it any) bool { return !schemaAccepts(t, specDoc, items, it) })
	}
	return true
}

func schemaAcceptsObject(t *testing.T, specDoc, s, obj map[string]any) bool {
	t.Helper()
	for _, k := range oaSlice(s, "required") {
		if _, ok := obj[k.(string)]; !ok {
			return false
		}
	}
	for k, ps := range getNestedMap(s, "properties") {
		if pv, ok := obj[k]; ok && !schemaAccepts(t, specDoc, ps.(map[string]any), pv) {
			return false
		}
	}
	return true
}

func jsonTypeIs(typ, v any) bool {
	if list, ok := typ.([]any); ok {
		return slices.ContainsFunc(list, func(one any) bool { return jsonTypeIs(one, v) })
	}
	if typ == "integer" {
		f, ok := v.(float64)
		return ok && f == float64(int64(f))
	}
	return typ == jsonType(v)
}

// specCheck validates v against an OpenAPI 3.1 schema node, resolving local
// $refs against doc. It returns "" when v conforms, else the first JSON
// pointer that does not, with the reason.
func specCheck(doc, s map[string]any, v any, at string) string {
	if ref, ok := s["$ref"].(string); ok {
		if target := oaResolveRef(doc, s); target != nil {
			return specCheck(doc, target, v, at)
		}
		return at + ": unresolvable $ref " + ref
	}
	if typ, ok := s["type"]; ok && !jsonTypeIs(typ, v) {
		return fmt.Sprintf("%s: %#v is not of type %v", at, v, typ)
	}
	if enum := oaSlice(s, "enum"); enum != nil && !slices.Contains(enum, v) {
		return fmt.Sprintf("%s: %#v is not in enum %v", at, v, enum)
	}
	if c, ok := s["const"]; ok && c != v {
		return fmt.Sprintf("%s: %#v is not the const %#v", at, v, c)
	}
	if msg := specCheckCombinators(doc, s, v, at); msg != "" {
		return msg
	}
	return specCheckTyped(doc, s, v, at)
}

func specCheckCombinators(doc, s map[string]any, v any, at string) string {
	if one := oaSlice(s, "oneOf"); one != nil {
		if msg := specCheckOneOf(doc, one, v, at); msg != "" {
			return msg
		}
	}
	if anyOf := oaSlice(s, "anyOf"); anyOf != nil {
		if msg := specCheckAnyOf(doc, anyOf, v, at); msg != "" {
			return msg
		}
	}
	for i, part := range oaSlice(s, "allOf") {
		if msg := specCheck(doc, part.(map[string]any), v, fmt.Sprintf("%s(allOf[%d])", at, i)); msg != "" {
			return msg
		}
	}
	return ""
}

func specCheckOneOf(doc map[string]any, one []any, v any, at string) string {
	n, why := 0, []string(nil)
	for i, alt := range one {
		if msg := specCheck(doc, alt.(map[string]any), v, fmt.Sprintf("%s(oneOf[%d])", at, i)); msg == "" {
			n++
		} else {
			why = append(why, msg)
		}
	}
	if n != 1 {
		return fmt.Sprintf("%s: matches %d oneOf alternatives, want 1 (%s)", at, n, strings.Join(why, "; "))
	}
	return ""
}

func specCheckAnyOf(doc map[string]any, anyOf []any, v any, at string) string {
	var why []string
	for i, alt := range anyOf {
		msg := specCheck(doc, alt.(map[string]any), v, fmt.Sprintf("%s(anyOf[%d])", at, i))
		if msg == "" {
			return ""
		}
		why = append(why, msg)
	}
	return fmt.Sprintf("%s: matches no anyOf alternative (%s)", at, strings.Join(why, "; "))
}

func specCheckTyped(doc, s map[string]any, v any, at string) string {
	switch val := v.(type) {
	case string:
		return specCheckString(s, val, at)
	case float64:
		if n, ok := s["minimum"].(float64); ok && val < n {
			return fmt.Sprintf("%s: %v < minimum %v", at, val, n)
		}
		if n, ok := s["maximum"].(float64); ok && val > n {
			return fmt.Sprintf("%s: %v > maximum %v", at, val, n)
		}
	case map[string]any:
		return specCheckObject(doc, s, val, at)
	case []any:
		return specCheckArray(doc, s, val, at)
	}
	return ""
}

func specCheckString(s map[string]any, str, at string) string {
	switch s["format"] {
	case "date-time":
		if _, err := time.Parse(time.RFC3339, str); err != nil {
			return fmt.Sprintf("%s: %q is not an RFC 3339 date-time", at, str)
		}
	case "date":
		if _, err := time.Parse("2006-01-02", str); err != nil {
			return fmt.Sprintf("%s: %q is not a full-date", at, str)
		}
	case "uuid":
		if !oaUUIDRe.MatchString(str) {
			return fmt.Sprintf("%s: %q is not a uuid", at, str)
		}
	}
	if n, ok := s["maxLength"].(float64); ok && float64(len([]rune(str))) > n {
		return fmt.Sprintf("%s: %q is longer than %v", at, str, n)
	}
	if n, ok := s["minLength"].(float64); ok && float64(len([]rune(str))) < n {
		return fmt.Sprintf("%s: %q is shorter than %v", at, str, n)
	}
	return ""
}

func specCheckObject(doc, s, obj map[string]any, at string) string {
	for _, k := range oaSlice(s, "required") {
		if _, ok := obj[k.(string)]; !ok {
			return fmt.Sprintf("%s: required key %q missing (have %v)", at, k, specKeys(obj))
		}
	}
	props := getNestedMap(s, "properties")
	for k, pv := range obj {
		if msg := specCheckObjProp(doc, s, props, k, pv, at); msg != "" {
			return msg
		}
	}
	if n, ok := s["maxProperties"].(float64); ok && float64(len(obj)) > n {
		return fmt.Sprintf("%s: more than %v properties", at, n)
	}
	return ""
}

func specCheckObjProp(doc, s, props map[string]any, k string, pv any, at string) string {
	if ps, ok := props[k].(map[string]any); ok {
		return specCheck(doc, ps, pv, at+"/"+k)
	}
	switch ap := s["additionalProperties"].(type) {
	case bool:
		if !ap {
			return fmt.Sprintf("%s: key %q is not allowed", at, k)
		}
	case map[string]any:
		return specCheck(doc, ap, pv, at+"/"+k)
	}
	return ""
}

func specCheckArray(doc, s map[string]any, arr []any, at string) string {
	if items := getNestedMap(s, "items"); items != nil {
		for i, it := range arr {
			if msg := specCheck(doc, items, it, fmt.Sprintf("%s/%d", at, i)); msg != "" {
				return msg
			}
		}
	}
	if n, ok := s["maxItems"].(float64); ok && float64(len(arr)) > n {
		return fmt.Sprintf("%s: more than %v items", at, n)
	}
	return ""
}

func specOp(t *testing.T, doc map[string]any, path, method string) map[string]any {
	t.Helper()
	paths := getNestedMap(doc, "paths")
	item := getNestedMap(paths, path)
	wantFalsef(t, item == nil, "spec documents no path %s (have %v)", path, specKeys(paths))
	op := getNestedMap(item, method)
	wantFalsef(t, op == nil, "spec documents no %s %s", strings.ToUpper(method), path)
	return op
}

func conformsResponse(t *testing.T, doc map[string]any, path, method string, resp *TestResponse) {
	t.Helper()
	responses := getNestedMap(specOp(t, doc, path, method), "responses")
	status := fmt.Sprint(resp.Status())
	r := getNestedMap(responses, status)
	if r == nil {
		t.Errorf("%s %s answered %s, undocumented (have: %v); body %s", strings.ToUpper(method), path, status, specKeys(responses), resp.Body())
		return
	}
	content := getNestedMap(r, "content")
	if content == nil {
		checkTruef(t, strings.TrimSpace(resp.Body()) == "", "%s %s %s: spec declares no body, got %s", strings.ToUpper(method), path, status, resp.Body())
		return
	}
	media := getNestedMap(content, "application/json")
	if media == nil {
		return
	}
	var v any
	if err := json.NewDecoder(bytes.NewReader([]byte(resp.Body()))).Decode(&v); err != nil {
		t.Errorf("%s %s %s: body is not JSON: %v: %s", strings.ToUpper(method), path, status, err, resp.Body())
		return
	}
	if msg := specCheck(doc, media["schema"].(map[string]any), v, ""); msg != "" {
		t.Errorf("%s %s %s: response does not conform: %s\nbody: %s", strings.ToUpper(method), path, status, msg, resp.Body())
	}
}

func servedSpecApp(t *testing.T, db *sql.DB, app *App) map[string]any {
	t.Helper()
	mustAutoMigrate(t, db, app)
	t.Cleanup(covStartAndStop(t, app))
	return oaDecode[map[string]any](t, TestHarness(t, app).Get("/openapi.json"))
}

func oaCreateAndCheckGet(t *testing.T, ta *TestApp, doc map[string]any, path string, body any) {
	t.Helper()
	created := ta.Post(path, body)
	created.AssertStatus(t, http.StatusCreated)
	conformsResponse(t, doc, path, "post", created)
	_, data := oaDataMap(t, created)
	conformsResponse(t, doc, path+"/{id}", "get", ta.Get(path+"/"+data["id"].(string)))
}

// A snake_case app's routes send each field under its column name, and
// the document named them in camelCase: every response failed its own
// schema's required list, and a client built from it sent keys the
// routes do not read.
func TestOpenAPI_SnakeCaseAppDocumentsColumnKeys(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithConfig(AppConfig{JSONCase: CaseSnake}), WithDB(db), WithPublicOpenAPI())
		app.Entity("widgets", entity.EntityConfig{Table: "widgets", Fields: []schema.Field{migReqStr("display_name"), {Name: "alias_col", Type: schema.String, WireName: "aliasKey"}}})
		doc := servedSpecApp(t, db, app)
		oaHasKeys(t, oaProps(doc, "widgets"), "display_name", "created_at", "aliasKey")
		oaCreateAndCheckGet(t, harnessAs(t, app, "u1"), doc, "/widgets", map[string]any{"display_name": "w", "aliasKey": "a"})
	})
}

// A relation field holds the key of the record it names. The document
// typed every one as a uuid string, so a foreign key to an integer key
// (stored and answered as a JSON number) failed every read, and a client
// built from the document sent a string the create refuses; a key to a
// text slug carried a uuid format no value of it meets.
func TestOpenAPI_RelationFieldsTypedByTargetKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithPublicOpenAPI())
		app.Entity("counters", entity.EntityConfig{Table: "counters", Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, migReqStr("label")}})
		app.Entity("slugs", entity.EntityConfig{Table: "slugs", Fields: []schema.Field{migReqStr("id"), migStr("label")}})
		app.Entity("people", entity.EntityConfig{Table: "people", Fields: []schema.Field{migReqStr("name")}})
		app.Entity("gadgets", entity.EntityConfig{Table: "gadgets", Fields: []schema.Field{migReqStr("title"), {Name: "counter_id", Type: schema.Relation, To: "counters"}, {Name: "slug_id", Type: schema.Relation, To: "slugs"}, {Name: "owner_id", Type: schema.Relation, To: "people"}}})
		doc := servedSpecApp(t, db, app)
		oaCheckProp(t, oaProps(doc, "gadgets"), "ownerId", map[string]any{"format": "uuid"})
		ta := harnessAs(t, app, "u1")
		counter, person := oaPostData(t, ta, "/counters", map[string]any{"label": "c"}), oaPostData(t, ta, "/people", map[string]any{"name": "p"})
		ta.Post("/slugs", map[string]any{"id": "intro", "label": "s"}).AssertStatus(t, http.StatusCreated)
		body := map[string]any{"title": "g", "counterId": counter["id"], "slugId": "intro", "ownerId": person["id"]}
		checkEq(t, specCheck(doc, oaReqSchema(doc, "/gadgets", "post"), unmarshalJSON[any](t, mustMarshalJSON(t, body)), ""), "")
		oaCreateAndCheckGet(t, ta, doc, "/gadgets", body)
		oaCheckIntFilters(t, ta, doc, "/gadgets", "counter_id")
	})
}

func oaCheckIntFilters(t *testing.T, ta *TestApp, doc map[string]any, path, field string) {
	t.Helper()
	advertised := 0
	for name, pm := range oaParamMap(doc, path, "get") {
		if !strings.HasPrefix(name, field) {
			continue
		}
		advertised++
		if name == field {
			checkAnyEq(t, getNestedMap(pm, "schema")["type"], "integer")
		}
		resp := ta.Get(path + "?" + name + "=1")
		checkTruef(t, resp.Status() == http.StatusOK, "advertised filter ?%s=1 answered %d: %s", name, resp.Status(), resp.Body())
	}
	wantFalsef(t, advertised == 0, "the list documents no %s filter", field)
}

// Every refusal a route answers is a response the document lists, in the
// body shape it sends. The CRUD writes answered 415 (a body that is not
// JSON), 413 (a body over the cap) and 409 (a unique value taken, a
// record still referenced) undocumented, and a declared endpoint's gate
// answered 401 and 403 while its operation listed 200 alone. Both answer
// in the one Error envelope (issue #652).
func TestOpenAPI_DocumentsEveryRefusalTheRoutesAnswer(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithPublicOpenAPI())
		app.Entity("people", entity.EntityConfig{Table: "people", Fields: []schema.Field{{Name: "email", Type: schema.String, Required: true, Unique: true}}, Endpoints: []entity.Endpoint{{Method: "GET", Path: "summary", Handler: oaOKHandler}, {Method: "POST", Path: "{id}/ping", Handler: oaOKHandler}}})
		app.Entity("pets", entity.EntityConfig{Table: "pets", Fields: []schema.Field{migReqStr("name"), {Name: "owner_id", Type: schema.Relation, To: "people", Required: true}}})
		doc := servedSpecApp(t, db, app)
		ta, anon := harnessAs(t, app, "u1"), TestHarness(t, app)
		pid := oaPostData(t, ta, "/people", map[string]any{"email": "a@x.test"})["id"].(string)
		ta.Post("/pets", map[string]any{"name": "rex", "ownerId": pid}).AssertStatus(t, http.StatusCreated)
		huge := `{"email":"` + strings.Repeat("a", 2<<20) + `"}`
		cases := []refusalCase{
			{"/people", "post", ta.Post("/people", map[string]any{"email": "a@x.test"}), http.StatusConflict},
			{"/people/{id}", "delete", ta.Delete("/people/" + pid), http.StatusConflict},
			{"/people/summary", "get", anon.Get("/people/summary"), http.StatusUnauthorized},
			{"/people/{id}/ping", "post", oaSend(anon, http.MethodPost, "/people/"+pid+"/ping", "application/json", "{}"), http.StatusUnauthorized},
			{"/people/{id}/ping", "post", ta.Request(http.MethodPost, "/people/"+pid+"/ping", strings.NewReader("x")).WithHeader("Content-Type", "text/plain").WithHeader("Sec-Fetch-Site", "cross-site").Execute(), http.StatusForbidden},
		}
		for _, w := range []struct{ spec, method, req, plain string }{
			{"/people", "post", "/people", `{"email":"b@x.test"}`}, {"/people/{id}", "put", "/people/" + pid, `{"email":"b@x.test"}`},
			{"/people/{id}", "patch", "/people/" + pid, `{"email":"b@x.test"}`}, {"/people/_batch", "post", "/people/_batch", `{"items":[]}`},
			{"/people/_batch", "patch", "/people/_batch", `{"items":[]}`}, {"/people/_batch", "delete", "/people/_batch", `{"ids":[]}`},
		} {
			m := strings.ToUpper(w.method)
			cases = append(cases,
				refusalCase{w.spec, w.method, oaSend(ta, m, w.req, "text/plain", w.plain), http.StatusUnsupportedMediaType},
				refusalCase{w.spec, w.method, oaSend(ta, m, w.req, "application/json", huge), http.StatusRequestEntityTooLarge},
			)
		}
		assertDocumented(t, doc, cases)
	})
}

type refusalCase struct {
	path, method string
	resp         *TestResponse
	want         int
}

func assertDocumented(t *testing.T, doc map[string]any, cases []refusalCase) {
	t.Helper()
	for _, c := range cases {
		if c.resp.Status() != c.want {
			t.Errorf("%s %s answered %d, want %d: %s", strings.ToUpper(c.method), c.path, c.resp.Status(), c.want, c.resp.Body())
			continue
		}
		conformsResponse(t, doc, c.path, c.method, c.resp)
	}
}

func refusalApp(t *testing.T, db *sql.DB) (*App, map[string]any) {
	t.Helper()
	app := NewApp(WithDB(db), WithPublicOpenAPI())
	app.Entity("vaults", entity.EntityConfig{Table: "vaults", Fields: []schema.Field{migReqStr("name")}})
	for _, name := range []string{"orders", "notes"} {
		app.Entity(name, entity.EntityConfig{
			Table: name, Scope: &entity.ScopeConfig{SoftDelete: true}, Exposure: &entity.ExposureConfig{Public: name == "notes"},
			Fields: []schema.Field{migReqStr("title"), {Name: "vault_id", Type: schema.Relation, To: "vaults"}, {Name: "status", Type: schema.Enum, Values: []string{"draft", "sent"}, Default: "draft", Required: true}},
			States: &entity.StatesConfig{Field: "status", Initial: []string{"draft"}, Transitions: []entity.Transition{{Key: "send", From: []string{"draft"}, To: "sent"}}},
		})
	}
	app.EntityUI(entityui.Extensions{})
	return app, servedSpecApp(t, db, app)
}

// The refusals an operation shares with its siblings were on some of them
// alone: a delete and a move answered an undocumented 400 (a hook's
// refusal, a missing id), the bulk routes an undocumented 401, and a
// public entity's reads and form posts an undocumented 403. A _batch 400
// that refused the envelope sent the Error body where the document
// promised only results.
func TestOpenAPI_DocumentsSiblingRefusals(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, doc := refusalApp(t, db)
		ta, anon := harnessAs(t, app, "u1"), TestHarness(t, app)
		crossSite := func(method, path string) *TestResponse {
			return anon.Request(method, path, strings.NewReader("--b--\r\n")).WithHeader("Content-Type", "multipart/form-data; boundary=b").WithHeader("Sec-Fetch-Site", "cross-site").Execute()
		}
		for _, name := range []string{"orders", "notes"} {
			oaCheckEntityRefusals(t, app, doc, ta, anon, name)
		}
		vault := oaPostData(t, ta, "/vaults", map[string]any{"name": "v"})
		note := oaPostData(t, ta, "/notes", map[string]any{"title": "b", "vaultId": vault["id"]})
		assertDocumented(t, doc, []refusalCase{
			{"/orders/_export.csv", "get", anon.Get("/orders/_export.csv"), http.StatusUnauthorized},
			{"/orders/_pick", "post", oaSend(anon, http.MethodPost, "/orders/_pick?field=vault_id", "application/json", `{}`), http.StatusUnauthorized},
			{"/notes", "get", anon.Get("/notes?include=vault_id"), http.StatusForbidden},
			{"/notes/{id}", "get", anon.Get("/notes/" + note["id"].(string) + "?include=vault_id"), http.StatusForbidden},
			{"/notes", "post", crossSite(http.MethodPost, "/notes"), http.StatusForbidden},
			{"/notes/{id}", "put", crossSite(http.MethodPut, "/notes/x"), http.StatusForbidden},
			{"/notes/{id}", "patch", crossSite(http.MethodPatch, "/notes/x"), http.StatusForbidden},
		})
	})
}

func oaCheckEntityRefusals(t *testing.T, app *App, doc map[string]any, ta, anon *TestApp, name string) {
	t.Helper()
	base := "/" + name
	rec := base + "/" + oaPostData(t, ta, base, map[string]any{"title": "a"})["id"].(string)
	for _, h := range []hook.HookType{hook.BeforeDelete, hook.BeforeUpdate} {
		app.HookRegistry(name).RegisterHook(h, func(context.Context, any) error { return errors.New("closed for the year") })
	}
	assertDocumented(t, doc, []refusalCase{
		{base + "/{id}", "delete", ta.Delete(rec), http.StatusBadRequest},
		{base + "/{id}", "delete", ta.Delete(base + "/%00"), http.StatusBadRequest},
		{base + "/{id}/transitions/send", "post", oaSend(ta, http.MethodPost, rec+"/transitions/send", "application/json", `{}`), http.StatusBadRequest},
		{base + "/_batch", "post", oaSend(ta, http.MethodPost, base+"/_batch", "application/json", `{"items":[]}`), http.StatusBadRequest},
		{base + "/_batch", "patch", oaSend(ta, http.MethodPatch, base+"/_batch", "application/json", `{"items":[]}`), http.StatusBadRequest},
		{base + "/_batch", "delete", oaSend(ta, http.MethodDelete, base+"/_batch", "application/json", `{"ids":[]}`), http.StatusBadRequest},
		{base + "/_batch", "delete", oaSend(ta, http.MethodDelete, base+"/_batch", "application/json", `{"ids":["x"]}`), http.StatusBadRequest},
		{base + "/_bulk", "post", oaSend(anon, http.MethodPost, base+"/_bulk", "application/json", `{"scope":"deleted","action":"restore","ids":["x"]}`), http.StatusUnauthorized},
	})
	for _, method := range []string{"post", "patch", "delete"} {
		checkContains(t, string(mustMarshalJSON(t, oaPath(specOp(t, doc, base+"/_batch", method), "responses", "400", "content"))), `"#/components/schemas/Error"`, method+" "+base+"/_batch 400")
	}
}

// A caller holding every stream seat gets 429 from _events, and a handler
// with no event bus 503; the document listed neither.
func TestOpenAPI_DocumentsEventStreamRefusals(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, doc := refusalApp(t, db)
		srv := httptest.NewServer(stubAuthMiddleware(app.Router()))
		t.Cleanup(srv.Close)
		for _, name := range []string{"orders", "notes"} {
			wantTruef(t, streamsRunOut(t, srv, "/"+name+"/_events"), "%s/_events never ran out of seats", name)
			oaHasKeys(t, getNestedMap(specOp(t, doc, "/"+name+"/_events", "get"), "responses"), "429", "503")
		}
	})
}

func streamsRunOut(t *testing.T, srv *httptest.Server, path string) bool {
	t.Helper()
	for range 64 {
		resp, err := srv.Client().Get(srv.URL + path)
		must(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })
		if resp.StatusCode == http.StatusTooManyRequests {
			return true
		}
	}
	return false
}

// ?where= narrows a list and ?trashed=true reads one soft-deleted record;
// the document named neither.
func TestOpenAPI_DocumentsWhereAndTrashedReads(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, doc := refusalApp(t, db)
		ta := harnessAs(t, app, "u1")
		id := oaPostData(t, ta, "/orders", map[string]any{"title": "keep"})["id"].(string)
		ta.Post("/orders", map[string]any{"title": "other"}).AssertStatus(t, http.StatusCreated)
		wantEq(t, oaDecode[struct{ Total int }](t, ta.Get("/orders?where="+url.QueryEscape(`{"field":"title","op":"eq","value":"keep"}`))).Total, 1)
		ta.Delete("/orders/"+id).AssertStatus(t, http.StatusNoContent)
		ta.Get("/orders/"+id).AssertStatus(t, http.StatusNotFound)
		ta.Get("/orders/"+id+"?trashed=true").AssertStatus(t, http.StatusOK)
		for _, c := range []struct {
			path, param string
			want        bool
		}{{"/orders", "where", true}, {"/vaults", "where", true}, {"/orders/{id}", "trashed", true}, {"/vaults/{id}", "trashed", false}} {
			_, got := oaParamMap(doc, c.path, "get")[c.param]
			checkEq(t, got, c.want, c.path+" ?"+c.param)
		}
	})
}

// ?include= is documented on every read, and crud answers it by putting
// the related record under the relation's key: for a belongs_to derived
// from a relation field that is the field's own key, so the uuid string
// the document promised became an object, and a has-many arrived under a
// key the document never named.
func TestOpenAPI_IncludedRelationsConformToSpec(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithPublicOpenAPI())
		app.Entity("people", entity.EntityConfig{Table: "people", Fields: []schema.Field{migReqStr("name")}, Relations: []entity.Relation{entity.HasMany("pets", "pets", "owner_id")}})
		app.Entity("pets", entity.EntityConfig{Table: "pets", Fields: []schema.Field{migReqStr("name"), {Name: "owner_id", Type: schema.Relation, To: "people", Required: true}}})
		doc := servedSpecApp(t, db, app)
		ta := harnessAs(t, app, "u1")
		pid := oaPostData(t, ta, "/people", map[string]any{"name": "Ann"})["id"].(string)
		petID := oaPostData(t, ta, "/pets", map[string]any{"name": "rex", "ownerId": pid})["id"].(string)
		withOwner := ta.Get("/pets/" + petID + "?include=owner_id")
		_, ownerData := oaDataMap(t, withOwner)
		_, isRecord := ownerData["ownerId"].(map[string]any)
		wantTruef(t, isRecord, "owner not included: %s", withOwner.Body())
		conformsResponse(t, doc, "/pets/{id}", "get", withOwner)
		conformsResponse(t, doc, "/pets/{id}", "get", ta.Get("/pets/"+petID))
		withPets := ta.Get("/people/" + pid + "?include=pets")
		_, petsData := oaDataMap(t, withPets)
		wantEq(t, len(oaSlice(petsData, "pets")), 1)
		conformsResponse(t, doc, "/people/{id}", "get", withPets)
		checkMapKey(t, oaProps(doc, "people"), "pets")
		checkFalse(t, specCheck(doc, oaReqSchema(doc, "/pets", "post"), map[string]any{"name": "x", "ownerId": map[string]any{"id": pid}}, "") == "", "create schema must reject related record object")
	})
}

func inputsApp(t *testing.T, db *sql.DB) (*TestApp, map[string]any) {
	t.Helper()
	app, off := NewApp(WithDB(db), WithPublicOpenAPI(), WithFileStorage(teststorage.New(t, t.TempDir()))), false
	closed, name := &entity.ExposureConfig{CRUD: &off}, []schema.Field{migReqStr("full_name")}
	app.Entity("people", entity.EntityConfig{Table: "people", Fields: name})
	app.Entity("secrets", entity.EntityConfig{Table: "secrets", Fields: name, Exposure: closed})
	app.Entity("post_editors", entity.EntityConfig{Table: "post_editors", Exposure: closed, Fields: []schema.Field{{Name: "post_id", Type: schema.Relation, To: "posts"}, {Name: "person_id", Type: schema.Relation, To: "people"}}})
	app.Entity("posts", entity.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			migReqStr("title"), {Name: "cover_art", Type: schema.Image, Required: true}, {Name: "notes", Type: schema.File},
			{Name: "stamp", Type: schema.File, ReadOnly: true}, {Name: "margin", Type: schema.Int, NoQuery: true},
			{Name: "author_id", Type: schema.Relation, To: "people"}, {Name: "secret_id", Type: schema.Relation, To: "secrets"},
		},
		Relations:           []entity.Relation{entity.BelongsTo("author", "people", "author_id"), entity.BelongsTo("secret", "secrets", "secret_id"), entity.ManyToMany("editors", "people", "post_editors", "post_id", "person_id")},
		AllowedFilterParams: []string{"campaign", "geo.near", "margin"},
	})
	return harnessAs(t, app, "u1"), servedSpecApp(t, db, app)
}

// The writes of an entity with file fields take a form, the only body that
// can carry a file, and the document offered JSON alone.
func TestOpenAPI_DocumentsTheFormBodyOfFileFields(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta, doc := inputsApp(t, db)
		files, values := map[string][2]string{"coverArt": {"a.png", pngBytes("x")}, "notes": {"n.txt", "plain"}}, map[string]string{"title": "hello"}
		created := sendForm(t, ta, http.MethodPost, "/posts", files, values)
		created.AssertStatus(t, http.StatusCreated)
		_, made := oaDataMap(t, created)
		wantFalsef(t, made["coverArt"] == "" || made["coverArt"] == nil, "the form stored no cover: %s", created.Body())
		assertFormBody(t, doc, "/posts", "post", []string{"coverArt", "notes"})
		for _, method := range []string{"put", "patch"} {
			sendForm(t, ta, strings.ToUpper(method), "/posts/"+made["id"].(string), files, values).AssertStatus(t, http.StatusOK)
			assertFormBody(t, doc, "/posts/{id}", method, []string{"coverArt", "notes"})
		}
		checkNoMapKey(t, oaPath(specOp(t, doc, "/people", "post"), "requestBody", "content"), "multipart/form-data")
	})
}

func sendForm(t *testing.T, ta *TestApp, method, path string, files map[string][2]string, values map[string]string) *TestResponse {
	t.Helper()
	body, ct := buildMultipartBody(t, files, values)
	return ta.Request(method, path, body).WithHeader("Content-Type", ct).Execute()
}

func assertFormBody(t *testing.T, doc map[string]any, path, method string, files []string) {
	t.Helper()
	content := oaPath(specOp(t, doc, path, method), "requestBody", "content")
	media := getNestedMap(content, "multipart/form-data")
	wantFalsef(t, media == nil, "%s %s documents no form body: %v", method, path, specKeys(content))
	form, asJSON := getNestedMap(media, "schema"), oaPath(content, "application/json", "schema")
	props := getNestedMap(form, "properties")
	checkTruef(t, slices.Equal(specKeys(props), specKeys(getNestedMap(asJSON, "properties"))), "%s %s form vs JSON fields mismatch", method, path)
	checkTruef(t, reflect.DeepEqual(form["required"], asJSON["required"]), "%s %s form vs JSON required mismatch", method, path)
	for _, f := range files {
		p := getNestedMap(props, f)
		checkFalsef(t, p["type"] != "string" || p["format"] != "binary", "%s %s form part %s = %v, want binary string", method, path, f, props[f])
	}
}

// A list narrows by a related record's fields and takes the keys the app
// allows, and the document named neither. A relation the route always
// refuses, and a key it does, stay out.
func TestOpenAPI_DocumentsRelationFiltersAndAllowedParams(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta, doc := inputsApp(t, db)
		annID := oaPostData(t, ta, "/people", map[string]any{"fullName": "ann"})["id"].(string)
		cover := map[string][2]string{"coverArt": {"a.png", pngBytes("x")}}
		for _, values := range []map[string]string{{"title": "a", "authorId": annID}, {"title": "b"}} {
			sendForm(t, ta, http.MethodPost, "/posts", cover, values).AssertStatus(t, http.StatusCreated)
		}
		for query, want := range map[string]int{
			"author.full_name=ann": http.StatusOK, "author.fullName_like=an": http.StatusOK, "include=author&campaign=x": http.StatusOK,
			"secret.full_name=ann": http.StatusForbidden, "include=secret": http.StatusForbidden, "editors.full_name=ann": http.StatusForbidden, "include=editors": http.StatusForbidden,
			"geo.near=1": http.StatusBadRequest, "margin=1": http.StatusBadRequest, "campaing=x": http.StatusBadRequest,
		} {
			ta.Get("/posts?"+query).AssertStatus(t, want)
		}
		wantEq(t, oaDecode[struct{ Total int }](t, ta.Get("/posts?author.fullName_like=an")).Total, 1)
		assertListInputs(t, doc)
	})
}

func assertListInputs(t *testing.T, doc map[string]any) {
	t.Helper()
	desc, _ := specOp(t, doc, "/posts", "get")["description"].(string)
	checkTruef(t, strings.Contains(desc, "<relation>.<field>") && strings.HasSuffix(desc, "Relations: author (people), author_id (people)."), "list description: %q", desc)
	params := oaParamMap(doc, "/posts", "get")
	checkMapKey(t, params, "campaign")
	incDesc, _ := params["include"]["description"].(string)
	checkTruef(t, strings.HasSuffix(incDesc, "Available: author, author_id."), "include = %q", incDesc)
	oaNoKeys(t, params, "geo.near", "margin")
	checkTrue(t, specOp(t, doc, "/people", "get")["description"] == nil, "list with no relation should have no description")
}

// TestOpenAPIOmitsNoQueryFilterParams pins that the published contract agrees
// with the parser. A NoQuery column belongs in the response schema, it is
// returned, just in whatever form a redaction hook leaves it, but must not
// appear as a filter parameter, or every generated SDK method and agent call
// built from the spec is a guaranteed 400.
func TestOpenAPIOmitsNoQueryFilterParams(t *testing.T) {
	reg := regOf(t, entity.Define("cards", entity.EntityConfig{Fields: []schema.Field{migStr("label"), {Name: "number", Type: schema.String, NoQuery: true}}}))
	raw := mustMarshalJSON(t, openapi2.EntityOpenAPI(reg, "Test", "1.0.0", nil).Build())
	params := oaParamMap(unmarshalJSON[map[string]any](t, raw), "/cards", "get")
	wantFalsef(t, len(params) == 0, "no list parameters in spec: %s", raw)
	for n := range params {
		checkFalsef(t, n == "number" || strings.HasPrefix(n, "number_"), "OpenAPI advertises NoQuery filter param %q", n)
	}
	checkMapKey(t, params, "label")
	checkContains(t, string(raw), `"number"`)
}

func oaCheckStoredNulls(t *testing.T, ta *TestApp, specDoc, single map[string]any, reqURL string, keys ...string) {
	t.Helper()
	got, row := oaDataMap(t, ta.Get(reqURL))
	for _, k := range keys {
		v, ok := row[k]
		wantFalsef(t, !ok || v != nil, "%s: %s = %v, want stored null", reqURL, k, v)
	}
	checkTruef(t, schemaAccepts(t, specDoc, single, got), "%s: read schema refuses stored row %v", reqURL, row)
}

// The route takes null for an optional field and stores it, so reads
// return null. The spec typed those fields without null, so a strict
// validator refused the request that set one and every read after it.
func TestSpecAcceptsNullOptionalFields(t *testing.T) {
	oaWithServer(t, func(t *testing.T, _ *App, ta *TestApp, specDoc map[string]any) {
		nulls := map[string]any{"title": "Hello", "body": nil, "status": nil, "authorId": nil}
		checkTrue(t, schemaAccepts(t, specDoc, oaReqSchema(specDoc, "/posts", "post"), nulls), "create schema refuses nulls")
		for _, method := range []string{"put", "patch"} {
			checkTruef(t, schemaAccepts(t, specDoc, oaReqSchema(specDoc, "/posts/{id}", method), nulls), "%s schema refuses nulls", method)
		}
		ta.Put("/posts/p1", nulls).AssertStatus(t, http.StatusOK)
		madeID := oaPostData(t, ta, "/posts", nulls)["id"].(string)
		single := oaRespSchema(specDoc, "/posts/{id}", "get", "200")
		for _, u := range []string{"/posts/p1", "/posts/" + madeID} {
			oaCheckStoredNulls(t, ta, specDoc, single, u, "body", "status", "authorId")
		}
		_, baseRow := oaDataMap(t, ta.Get("/posts/p1"))
		for _, k := range []string{"title", "id", "createdAt"} {
			row := maps.Clone(baseRow)
			row[k] = nil
			checkFalsef(t, schemaAccepts(t, specDoc, single, map[string]any{"data": row}), "read schema accepts null %s", k)
		}
	})
}

// startApp boots app on an ephemeral loopback port and returns it + a
// cleanup.
func startApp(t *testing.T, app *App) (*App, func()) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- app.Start("127.0.0.1:0") }()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		app.serverMu.Lock()
		srv := app.server
		app.serverMu.Unlock()
		if srv != nil {
			return app, func() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = app.Shutdown(ctx)
				<-done
			}
		}
		wantFalse(t, time.Now().After(deadline), "server did not start")
	}
}

func openapiApp(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	app := NewApp(opts...)
	app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migStr("title")}}.WithTimestamps(false))
	return app
}

// TestOpenAPI_GatedByDefault confirms the default: /openapi.json requires auth.
func TestOpenAPI_GatedByDefault(t *testing.T) {
	app, cleanup := startApp(t, openapiApp(t))
	defer cleanup()
	wantStatus(t, serveReq(t, app.router, http.MethodGet, "/openapi.json", nil), http.StatusUnauthorized)
}

// TestOpenAPI_PublicWhenOptedIn confirms WithPublicOpenAPI serves the spec
// unauthenticated, the fix for the quickstart curl that always 401'd.
func TestOpenAPI_PublicWhenOptedIn(t *testing.T) {
	app, cleanup := startApp(t, openapiApp(t, WithPublicOpenAPI()))
	defer cleanup()
	wantStatus(t, serveReq(t, app.router, http.MethodGet, "/openapi.json", nil), http.StatusOK)
}

// TestFieldToSchema_MarksReadOnly pins that any field the runtime
// refuses to accept on write (ReadOnly or AutoGenerate) is marked
// readOnly in the OpenAPI doc. Without this, generated SDKs propose
// writable bindings for fields the server will reject, and clients
// like Insomnia / Postman cheerfully send them.
func TestFieldToSchema_MarksReadOnly(t *testing.T) {
	for _, f := range []schema.Field{
		{Name: "title", Type: schema.String, ReadOnly: true}, {Name: "score", Type: schema.Int, ReadOnly: true},
		{Name: "meta", Type: schema.JSON, ReadOnly: true}, {Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID},
		{Name: "created_at", Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp}, {Name: "sequence", Type: schema.Int, AutoGenerate: schema.AutoIncrement},
	} {
		t.Run(f.Name, func(t *testing.T) { wantAnyEq(t, openapi.FieldToSchema(f)["readOnly"], true) })
	}
}

// TestEntityOpenAPI_PreservesReadOnly is the integration shape of the
// same contract: the readOnly marker survives the framework-level
// entity schema build, not just the per-field helper.
func TestEntityOpenAPI_PreservesReadOnly(t *testing.T) {
	for _, field := range []schema.Field{{Name: "title_lock", Type: schema.String, ReadOnly: true}, {Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID}} {
		t.Run(field.Name, func(t *testing.T) {
			app := NewApp(WithoutDefaultMiddleware())
			name := "ent_" + field.Name
			app.Entity(name, entity.EntityConfig{Table: name, Fields: []schema.Field{migStr("name"), field}}.WithTimestamps(false))
			prop := getNestedMap(oaProps(buildDocAsAny(openapi2.EntityOpenAPI(app.Registry, "Test", "1.0.0", nil)), name), casing.ToCamel(field.Name))
			wantFalsef(t, prop == nil, "property %q missing", field.Name)
			wantAnyEq(t, prop["readOnly"], true)
		})
	}
}

// A Relation column holds its target's key: an integer when the target
// is keyed by an AutoIncrement int (crud stores and answers it as a JSON
// number), text when the target is keyed by a code. The spec typed every
// Relation as a uuid string, so a strict client refused every row of an
// entity pointing at an integer-keyed table, and a generated client sent
// "7" where the route reads 7.
//
// The property: the row a route answers, and the body it accepts, pass the
// spec's schema for that entity, on both dialects.
func TestSpecTypesRelationByTargetKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, pub := NewApp(WithDB(db), WithPublicOpenAPI()), &entity.ExposureConfig{Public: true}
		app.Entity("rk_team", entity.EntityConfig{Table: "rk_teams", Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, migStr("name")}, Exposure: pub}.WithTimestamps(false))
		app.Entity("rk_currency", entity.EntityConfig{Table: "rk_currencies", Fields: []schema.Field{migReqStr("code")}, PrimaryKey: []string{"code"}, Exposure: pub}.WithTimestamps(false))
		app.Entity("rk_player", entity.EntityConfig{Table: "rk_players", Fields: []schema.Field{migStr("name"), {Name: "team_id", Type: schema.Relation, To: "rk_team"}, {Name: "currency_code", Type: schema.Relation, To: "rk_currency"}}, Exposure: pub}.WithTimestamps(false))
		doc := servedSpecApp(t, db, app)
		ta := TestHarness(t, app)
		defer ta.Close()
		comp, reqSchema := oaPath(doc, "components", "schemas", "rk_player"), oaReqSchema(doc, "/rk_players", "post")
		team := oaPostData(t, ta, "/rk_teams", map[string]any{"name": "Owls"})
		ta.Post("/rk_currencies", map[string]any{"code": "EUR"}).AssertStatus(t, http.StatusCreated)
		body := map[string]any{"name": "Ann", "teamId": team["id"], "currencyCode": "EUR"}
		checkTruef(t, schemaAccepts(t, doc, reqSchema, body), "create schema refuses %v", body)
		made := oaPostData(t, ta, "/rk_players", body)
		_, isNum := made["teamId"].(float64)
		wantTruef(t, isNum, "route answered teamId %T %v", made["teamId"], made["teamId"])
		checkTruef(t, schemaAccepts(t, doc, comp, made), "rk_player schema refuses %v", made)
		checkAnyEq(t, getNestedMap(oaParamMap(doc, "/rk_players", "get")["team_id"], "schema")["type"], "integer")
		checkFalse(t, getNestedMap(getNestedMap(comp, "properties"), "currencyCode")["format"] == "uuid", "currencyCode must not have format uuid")
	})
}

func oaServeAuthed(t *testing.T, h http.Handler, method, path, ct, body string) *httptest.ResponseRecorder {
	t.Helper()
	opts := []reqOpt{withReqCtx(handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"}))}
	if ct != "" {
		opts = append(opts, withHeader("Content-Type", ct))
	}
	return serveReq(t, h, method, path, body, opts...)
}

func oaExpectListed(t *testing.T, h http.Handler, doc map[string]any, method, path, spec, ct, body string, want int) {
	t.Helper()
	rec := oaServeAuthed(t, h, method, path, ct, body)
	wantStatus(t, rec, want)
	checkTruef(t, oaHasResp(doc, spec, asciicase.Lower(method), fmt.Sprint(rec.Code)), "%s %s answers %d; spec omits it", method, spec, rec.Code)
}

// The write routes answer 409 for a write that collides with a unique
// field or a client-supplied key, and 415 for a body without the JSON
// content type; neither was in the spec, so a generated client had no
// type for the field-naming 409 body. The list clamps ?limit to the
// entity's Pagination.MaxListLimit and defaults to the smaller of 20 and
// that cap, while the spec (and llm.md) said "default 20, max 100".
//
// The property: each status a route answers below is one the spec lists
// for that operation, and the documented limit is the one the list
// applies, on both dialects.
func TestSpecListsTheStatusesWritesAnswer(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, pub := NewApp(WithDB(db), WithPublicOpenAPI()), &entity.ExposureConfig{Public: true}
		app.Entity("sp_items", entity.EntityConfig{Table: "sp_items", Fields: []schema.Field{{Name: "code", Type: schema.String, Required: true, Unique: true}}, Pagination: &entity.PaginationConfig{MaxListLimit: 5}, Exposure: pub})
		app.Entity("sp_codes", entity.EntityConfig{Table: "sp_codes", Fields: []schema.Field{migReqStr("code")}, PrimaryKey: []string{"code"}, Exposure: pub}.WithTimestamps(false))
		doc := servedSpecApp(t, db, app)
		id := fmt.Sprint(decodeJSON[struct{ Data map[string]any }](t, oaServeAuthed(t, app.router, "POST", "/sp_items", "application/json", `{"code":"a"}`)).Data["id"])
		oaServeAuthed(t, app.router, "POST", "/sp_items", "application/json", `{"code":"b"}`)
		oaServeAuthed(t, app.router, "POST", "/sp_codes", "application/json", `{"code":"EUR"}`)
		for _, c := range []struct{ m, p, s, b string }{
			{"POST", "/sp_items", "/sp_items", `{"code":"a"}`}, {"PATCH", "/sp_items/" + id, "/sp_items/{id}", `{"code":"b"}`},
			{"PUT", "/sp_items/" + id, "/sp_items/{id}", `{"code":"b"}`}, {"POST", "/sp_codes", "/sp_codes", `{"code":"EUR"}`},
		} {
			oaExpectListed(t, app.router, doc, c.m, c.p, c.s, "application/json", c.b, http.StatusConflict)
		}
		for _, c := range []struct{ m, p, s string }{
			{"POST", "/sp_items", "/sp_items"}, {"PUT", "/sp_items/" + id, "/sp_items/{id}"}, {"PATCH", "/sp_items/" + id, "/sp_items/{id}"},
			{"POST", "/sp_items/_batch", "/sp_items/_batch"}, {"PATCH", "/sp_items/_batch", "/sp_items/_batch"}, {"DELETE", "/sp_items/_batch", "/sp_items/_batch"},
		} {
			oaExpectListed(t, app.router, doc, c.m, c.p, c.s, "text/plain", `{"code":"z"}`, http.StatusUnsupportedMediaType)
		}
		for i := range 6 {
			oaServeAuthed(t, app.router, "POST", "/sp_items", "application/json", fmt.Sprintf(`{"code":"x%d"}`, i))
		}
		list := decodeJSON[struct {
			PerPage int `json:"perPage"`
		}](t, oaServeAuthed(t, app.router, "GET", "/sp_items?limit=50", "", ""))
		limitParam := oaParamMap(doc, "/sp_items", "get")["limit"]
		d, _ := getNestedMap(limitParam, "schema")["default"].(float64)
		checkEq(t, int(d), 5, "spec limit default")
		desc, _ := limitParam["description"].(string)
		checkContains(t, desc, fmt.Sprintf("max %d", list.PerPage))
		checkContains(t, oaServeAuthed(t, app.router, "GET", "/sp_items/llm.md", "", "").Body.String(), "default 5, max 5")
	})
}

func oaProbeViewOps(t *testing.T, app *App, paths map[string]any, prefix string) map[string]bool {
	t.Helper()
	listed := map[string]bool{}
	for path, rawOps := range paths {
		if !strings.HasPrefix(path, prefix) {
			continue
		}
		for method := range rawOps.(map[string]any) {
			op := strings.ToUpper(method) + " " + path
			listed[op] = true
			if strings.HasSuffix(path, "/_events") {
				continue
			}
			body := `{"title":"t","items":[{"id":"x1","title":"t"}],"ids":["x1"]}`
			if method == "get" {
				body = ""
			}
			w := oaServeAuthed(t, app.router, strings.ToUpper(method), strings.ReplaceAll(path, "{id}", "x1"), "application/json", body)
			checkFalsef(t, w.Code == http.StatusMethodNotAllowed || (w.Code == http.StatusNotFound && !strings.Contains(path, "{id}")), "spec lists %s, server answered %d", op, w.Code)
		}
	}
	return listed
}

// App.View mounts a view's entity read-only (List, Get, _events), and
// llm.md says so (#358), but /openapi.json asked only whether CRUD was
// mounted, so it documented create, update, delete and the _batch family
// on every view. An SDK built from it shipped six calls that answer 405.
//
// The property: every operation the spec lists for the view is a route
// the server serves (no 404/405), and the read routes are still listed.
func TestSpecListsOnlyAViewsReadRoutes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := prefixedTicketsApp(t, db, "")
		app.View(migrate.View{Name: "open_tickets", Select: "SELECT id, title FROM tickets", DependsOn: []string{"tickets"}, Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "title", Type: schema.String}}})
		defer covStartAndStop(t, app)()
		doc := decodeJSON[map[string]any](t, serveReq(t, app.router, http.MethodGet, "/openapi.json", nil))
		listed := oaProbeViewOps(t, app, getNestedMap(doc, "paths"), "/open_tickets")
		for _, want := range []string{"GET /open_tickets", "GET /open_tickets/{id}", "GET /open_tickets/_events"} {
			checkTruef(t, listed[want], "spec dropped read route %s (listed %v)", want, listed)
		}
		for _, banned := range []string{"POST /open_tickets", "PUT /open_tickets/{id}", "PATCH /open_tickets/{id}", "DELETE /open_tickets/{id}", "POST /open_tickets/_batch"} {
			checkFalsef(t, listed[banned], "spec lists %s on a read-only view", banned)
		}
	})
}
