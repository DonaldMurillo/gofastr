package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	coreoa "github.com/DonaldMurillo/gofastr/core/openapi"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	openapipkg "github.com/DonaldMurillo/gofastr/framework/openapi"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func walkMap(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		m = getNestedMap(m, k)
	}
	return m
}

func postsNoTS(fields ...schema.Field) entity.EntityConfig {
	return entity.EntityConfig{Table: "posts", Fields: fields}.WithTimestamps(false)
}

func wantVersionConflict(t *testing.T, v1Cfg, v2Cfg entity.EntityConfig, wantSubstrs ...string) {
	t.Helper()
	msg, panicked := registerTwoVersions(t, v1Cfg, v2Cfg)
	wantTrue(t, panicked, "expected version conflict panic")
	for _, sub := range wantSubstrs {
		checkContains(t, msg, sub)
	}
}

func wantVersionAccepted(t *testing.T, v1Cfg, v2Cfg entity.EntityConfig) {
	t.Helper()
	msg, panicked := registerTwoVersions(t, v1Cfg, v2Cfg)
	checkFalsef(t, panicked, "unexpected version conflict panic: %s", msg)
}

func countEntityVersions(reg *Registry, name string) int {
	n := 0
	for _, e := range reg.AllSorted() {
		if e.Config.Name == name {
			n++
		}
	}
	return n
}

// WithAPIPrefix was applied to an entity's generated CRUD routes but not to
// its EntityConfig.Endpoints, so an app using both had its API silently split
// across two prefixes: /api/licenses for CRUD, /licenses/{id}/revoke for the
// custom endpoint. Endpoint.Path is documented as "relative to the entity
// table path", and under a prefix that table path is prefixed.
//
// Nothing reported the split. The route registered fine, just somewhere the
// author had no reason to look.
func TestAPIPrefixAppliesToRelativeEntityEndpoints(t *testing.T) {
	app := newPrefixEndpointApp(t, "/api")
	wantStatus(t, serveReq(t, app.Router(), "POST", "/api/licenses/abc/revoke", nil), http.StatusNoContent)
	checkTruef(t, serveReq(t, app.Router(), "POST", "/licenses/abc/revoke", nil).Code != http.StatusNoContent, "unprefixed endpoint still answers")
}

// An absolute Endpoint.Path is the documented escape hatch for mounting
// outside the entity namespace. It must keep bypassing the prefix.
func TestAPIPrefixSkipsAbsoluteEntityEndpoints(t *testing.T) {
	wantStatus(t, serveReq(t, newPrefixEndpointApp(t, "/api").Router(), "GET", "/health/licenses", nil), http.StatusNoContent)
}

// With no prefix configured, relative endpoints mount exactly where they
// always did.
func TestNoAPIPrefixLeavesEntityEndpointsAtRoot(t *testing.T) {
	wantStatus(t, serveReq(t, newPrefixEndpointApp(t, "").Router(), "POST", "/licenses/abc/revoke", nil), http.StatusNoContent)
}

func newPrefixEndpointApp(t *testing.T, prefix string) *App {
	t.Helper()
	var opts []AppOption
	if prefix != "" {
		opts = append(opts, WithAPIPrefix(prefix))
	}
	app := NewApp(opts...)
	app.Entity("licenses", entity.EntityConfig{
		Fields: strFields("name"),
		Endpoints: []entity.Endpoint{
			{Method: "POST", Path: "{id}/revoke", Name: "licenses_revoke", Public: true, Handler: http.HandlerFunc(noContent)},
			{Method: "GET", Path: "/health/licenses", Name: "licenses_health", Public: true, Handler: http.HandlerFunc(noContent)},
		},
	})
	return app
}

// #503: under WithAPIPrefix("/api") the /api/llm.md index linked each
// resource to /<table>/llm.md and listed its base path unprefixed, so an
// agent following the index landed on 404s. The index links must be the
// paths the routes are mounted at, and each link must answer.
func TestLLMIndexLinksUnderAPIPrefix(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := prefixedTicketsApp(t, db, "/api")
		app.Entity("reports", entity.EntityConfig{
			Fields: strFields("title"), Exposure: &entity.ExposureConfig{CRUD: new(false)},
			Endpoints: []entity.Endpoint{{Method: http.MethodGet, Path: "summary", Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}},
		})
		app.View(migrate.View{Name: "open_tickets", Select: "SELECT id, title FROM tickets", DependsOn: []string{"tickets"}, Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "title", Type: schema.String}}})
		defer covStartAndStop(t, app)()
		h := TestHarness(t, app)
		index := h.Get("/api/llm.md")
		wantEq(t, index.Status(), http.StatusOK)
		for _, want := range []string{"[tickets](/api/tickets/llm.md)", "[open_tickets](/api/open_tickets/llm.md)", "`/api/reports`", "`/api/tickets`"} {
			checkContains(t, index.Body(), want)
		}
		checkEq(t, h.Get("/api/tickets/llm.md").Status(), http.StatusUnauthorized)
		page := signedInGet(t, app, "/api/tickets/llm.md")
		for _, want := range []string{"Resource: `/api/tickets`", "### GET /api/tickets\n", "### POST /api/tickets/_batch"} {
			checkContains(t, page, want)
		}
		checkNotContains(t, page, "### GET /tickets")
		checkContains(t, signedInGet(t, app, "/api/open_tickets/llm.md"), "### GET /api/open_tickets\n")
	})
}

func signedInGet(t *testing.T, app *App, path string) string {
	t.Helper()
	rec := serveReq(t, app.Router(), http.MethodGet, path, nil, withCtx(func(c context.Context) context.Context {
		return handler.SetUser(c, struct{ ID string }{ID: "u1"})
	}))
	wantStatus(t, rec, http.StatusOK)
	return rec.Body.String()
}

// TestAPIPrefix_MCPToolsReachPrefixedRoutes verifies that entity MCP tools work
// when the app mounts CRUD under an API prefix (WithAPIPrefix). The MCP tool
// handlers dispatch in-process against the app router; if they build the bare
// "/table" path while the routes live at "/api/v1/table", every tool 404s.
func TestAPIPrefix_MCPToolsReachPrefixedRoutes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		app := NewApp(WithDB(db), WithAPIPrefix("/api/v1"))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{reqStr("title"), {Name: "body", Type: schema.Text}, strField("status")}, Exposure: &entity.ExposureConfig{MCP: true}})
		created := callMCPTool(t, app.MCP, "posts_create", map[string]any{"title": "Prefixed", "body": "via MCP under /api/v1", "status": "draft"}).(map[string]any)
		id, ok := created["id"].(string)
		wantTruef(t, ok && id != "", "create result missing id: %#v", created)
		data := callMCPTool(t, app.MCP, "posts_list", map[string]any{"limit": 10}).(map[string]any)["data"].([]any)
		wantEq(t, len(data), 1)
		wantAnyEq(t, callMCPTool(t, app.MCP, "posts_get", map[string]any{"id": id}).(map[string]any)["title"], "Prefixed")
	})
}

// servedOpenAPI boots app through the real Start path, /openapi.json is
// mounted there, not by Entity(), and returns the decoded document: the
// sorted path keys, the per-path documented methods, and the server URLs.
func servedOpenAPI(t *testing.T, app *App) (paths []string, methods map[string][]string, servers []string) {
	t.Helper()
	defer covStartAndStop(t, app)()
	resp := TestHarness(t, app).Get("/openapi.json")
	wantEq(t, resp.Status(), http.StatusOK)
	doc := unmarshalJSON[struct {
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}](t, []byte(resp.Body()))
	methods = make(map[string][]string, len(doc.Paths))
	for p, ops := range doc.Paths {
		paths = append(paths, p)
		for m := range ops {
			methods[p] = append(methods[p], strings.ToUpper(m))
		}
		sort.Strings(methods[p])
	}
	sort.Strings(paths)
	for _, s := range doc.Servers {
		servers = append(servers, s.URL)
	}
	return paths, methods, servers
}

// prefixedTicketsApp is the shape the 2026-07-26 backend eval exercised: an
// entity mounted under WithAPIPrefix, with the spec served publicly.
func prefixedTicketsApp(t *testing.T, db *sql.DB, prefix string) *App {
	t.Helper()
	opts := []AppOption{WithDB(db), WithPublicOpenAPI()}
	if prefix != "" {
		opts = append(opts, WithAPIPrefix(prefix))
	}
	app := NewApp(opts...)
	app.Entity("tickets", entity.EntityConfig{Table: "tickets", Fields: []schema.Field{reqStr("title")}}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	return app
}

// TestAPIPrefix_OpenAPIPathsMatchLiveRoutes is the regression net for the
// defect the 2026-07-26 Codex backend eval reproduced twice and ranked as its
// highest-value next move: "/openapi.json returned 200, but the document
// did not describe the live /api/tickets path".
//
// The spec used to key its paths relative to a servers[0].url of "/api", which
// is legal OpenAPI: servers + paths compose to the right URL. It is also the
// one form that misleads a consumer reading `paths` literally, and that
// consumer is the audience this framework is built for: the eval's agent AND
// its deterministic grader both concluded the document was wrong, and both
// were reading the document the way agents read documents.
//
// So the contract is now the blunt one: a path key IS the path you request.
// servers stays "/" so a servers-aware client still resolves the same URL.
func TestAPIPrefix_OpenAPIPathsMatchLiveRoutes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		paths, _, servers := servedOpenAPI(t, prefixedTicketsApp(t, db, "/api"))
		want := []string{"/api/tickets", "/api/tickets/_batch", "/api/tickets/_events", "/api/tickets/{id}"}
		checkTruef(t, slices.Equal(paths, want), "paths = %v, want %v", paths, want)
		checkTruef(t, slices.Equal(servers, []string{"/"}), "servers = %q, want [/]", servers)
	})
}

// An entity in the root group mounts at /items whatever the API prefix,
// so the spec, the handler's BasePath and the banner say /items too.
func TestRootGroupEntityIgnoresAPIPrefix(t *testing.T) {
	app := NewApp(WithDB(bannerTestDB(t)), WithAPIPrefix("/api"), WithoutDefaultMiddleware())
	app.GroupEntity(app.Group("/"), "items", entity.EntityConfig{
		Fields: strFields("title"), Exposure: &entity.ExposureConfig{Public: true},
		Endpoints: []entity.Endpoint{{Method: "GET", Path: "summary", Public: true, Handler: http.HandlerFunc(noContent)}},
	}.WithTimestamps(false))
	wantStatus(t, serveReq(t, app.Router(), http.MethodGet, "/items/summary", nil), http.StatusNoContent)
	paths := app.OpenAPISpec("").Build()["paths"].(map[string]map[string]any)
	for _, p := range []string{"/items", "/items/{id}", "/items/summary"} {
		checkMapKey(t, paths, p)
	}
	for p := range paths {
		checkFalsef(t, strings.HasPrefix(p, "/api/items"), "spec advertises unmounted %s", p)
	}
	checkEq(t, mustCrudHandler(t, app, "items").BasePath, "")
	var out bytes.Buffer
	app.startupOutput = &out
	app.printStartupBanner("127.0.0.1:8080", "tcp", "test", false, false, "")
	checkNotContains(t, out.String(), "/api/items")
}

// The documented path is not merely well-formed. It is reachable. This walks
// the spec and requests each key, so a path that is correct-looking but wrong
// (a missed segment, a stale plural) still fails.
func TestAPIPrefix_EveryDocumentedPathIsRoutable(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := prefixedTicketsApp(t, db, "/api")
		paths, methods, _ := servedOpenAPI(t, app)
		wantTrue(t, len(paths) > 0, "spec documented no paths")
		for _, p := range paths {
			reqPath := strings.ReplaceAll(p, "{id}", "1")
			for _, method := range methods[p] {
				ctx, cancel := context.WithTimeout(handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"}), 250*time.Millisecond)
				rec := serveReq(t, app.Router(), method, reqPath, "{}", withJSON(), withReqCtx(ctx))
				cancel()
				checkFalsef(t, rec.Code == http.StatusNotFound && !strings.Contains(p, "{id}"), "spec %s %q answered 404", method, reqPath)
			}
		}
	})
}

// Default (no prefix) is unchanged: bare paths, server "/". This is the guard
// that the fix above did not simply move the problem.
func TestAPIPrefix_DefaultOpenAPIPathsStayBare(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		paths, _, servers := servedOpenAPI(t, prefixedTicketsApp(t, db, ""))
		for _, p := range paths {
			checkTruef(t, strings.HasPrefix(p, "/tickets"), "unprefixed app documents %q", p)
		}
		checkTruef(t, slices.Equal(servers, []string{"/"}), "servers = %q, want [/]", servers)
	})
}

// TestAPIPrefix_MountsEntityRoutesUnderPrefix verifies WithAPIPrefix("//api/./")
// moves the whole auto-CRUD surface (list/get/create + _batch + _events) under
// the prefix and leaves the bare path unrouted.
func TestAPIPrefix_MountsEntityRoutesUnderPrefix(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithAPIPrefix("//api/./"), WithoutDefaultMiddleware())
		app.Entity("posts", postsNoTS(reqStr("title")))
		mustAutoMigrate(t, db, app)
		userOpt := withCtx(func(c context.Context) context.Context { return handler.SetUser(c, struct{ ID string }{ID: "u1"}) })
		wantStatus(t, serveReq(t, app.Router(), http.MethodGet, "/api/posts", nil, userOpt), http.StatusOK)
		wantStatus(t, serveReq(t, app.Router(), http.MethodGet, "/posts", nil, userOpt), http.StatusNotFound)
		wantNeq(t, serveReq(t, app.Router(), http.MethodPost, "/api/posts/_batch", `{"items":[{"title":"a"}]}`, userOpt).Code, http.StatusNotFound)
		wantStatus(t, serveReq(t, app.Router(), http.MethodPost, "/posts/_batch", `{"items":[{"title":"a"}]}`, userOpt), http.StatusNotFound)
	})
}

// TestAPIPrefix_DefaultIsBareMount confirms the default (no prefix) is unchanged.
// Entities mount at /<table>, so this is not a breaking change.
func TestAPIPrefix_DefaultIsBareMount(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("posts", postsNoTS(reqStr("title")))
		mustAutoMigrate(t, db, app)
		_ = signedInGet(t, app, "/posts")
	})
}

func TestAPIPrefix_Normalization(t *testing.T) {
	for _, tc := range [][2]string{{"api", "/api"}, {"/api", "/api"}, {"/api/", "/api"}, {"//api//", "/api"}, {"/api//v1", "/api/v1"}, {"\\api\\./staging/../v1\x7f/", "/api/v1"}, {"/api/..", ""}, {"", ""}} {
		a := NewApp(WithAPIPrefix(tc[0]))
		checkEq(t, a.apiPrefix(), tc[1], tc[0])
		checkEq(t, a.entityMountPath("posts"), tc[1]+"/posts", tc[0])
	}
}

type screenRouteMountable struct{ patterns []string }

func (screenRouteMountable) Mount(*router.Router)      {}
func (m screenRouteMountable) RoutePatterns() []string { return m.patterns }

// TestEntityScreenCollisionMsg asserts that registering an entity whose
// CRUD mount path collides with an existing screen/route produces an
// actionable diagnostic that names the entity, the colliding path, and a
// fix, not the opaque "/foods/llm.md conflicts with pattern" mux panic.
func TestEntityScreenCollisionMsg(t *testing.T) {
	app := newSQLApp(t, sqltest.OpenMemory(t), WithoutDefaultMiddleware())
	app.Router().Get("/foods", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	err := app.TryEntity("foods", entity.EntityConfig{Table: "foods", Fields: []schema.Field{reqStr("name")}}.WithTimestamps(false))
	wantErr(t, err, "expected collision error")
	for _, want := range []string{"foods", "/foods"} {
		wantContains(t, err.Error(), want)
	}
	wantTruef(t, strings.Contains(err.Error(), "APIPrefix") || strings.Contains(err.Error(), "different"), "message %q lacks fix hint", err)
}

func TestEntityScreenCollisionMsgWhenScreenMountsSecond(t *testing.T) {
	app := newSQLApp(t, sqltest.OpenMemory(t), WithoutDefaultMiddleware())
	app.Entity("foods", entity.EntityConfig{Table: "foods", Fields: []schema.Field{reqStr("name")}}.WithTimestamps(false))
	msg := fmt.Sprint(mustPanic(t, func() { app.Mount(screenRouteMountable{patterns: []string{"/foods"}}) }))
	for _, want := range []string{"foods", "/foods", "APIPrefix"} {
		wantContains(t, msg, want)
	}
}

func displayCheckFields() []schema.Field {
	return []schema.Field{
		strField("title"),
		{Name: "status", Type: schema.Enum, Values: []string{"open", "paid"}},
		{Name: "rush", Type: schema.Bool},
		{Name: "frozen", Type: schema.Enum, Values: []string{"a", "b"}, ReadOnly: true},
		{Name: "secret", Type: schema.String, Hidden: true},
		{Name: "notes", Type: schema.String, NoQuery: true},
		{Name: "kind", Type: schema.Enum, Values: []string{"x", "y"}, NoQuery: true},
		strField("paid_on"),
	}
}

func tryDisplay(t *testing.T, d *entity.DisplayConfig) error {
	t.Helper()
	return atomicTestApp(t).TryEntity("invoices", EntityConfig{Fields: displayCheckFields(), Display: d})
}

func TestDisplayQueriesAcceptValid(t *testing.T) {
	mustf(t, tryDisplay(t, &entity.DisplayConfig{
		Views:  []entity.ListView{{Key: "open", Where: `status = "open" and rush = true`}},
		Fields: map[string]entity.FieldDisplay{"paid_on": {ShowWhen: `status in ["paid"]`}, "title": {ShowWhen: `rush = false`}, "notes": {ShowWhen: `kind = "x"`}},
	}), "valid display refused")
}

// A view's Sort is parsed with the same DSL ?sort= uses: a bad
// direction, an unknown or Hidden field, or a NoQuery field refuses the
// registration naming the view; a bare field (direction defaults to
// ASC) and a multi-key sort pass, matching the URL grammar.
func TestDisplayViewSortParsedByDSL(t *testing.T) {
	for _, s := range []string{"paid_on SIDEWAYS", "paid_on ASC extra", "paid_on ASC,", "nope ASC", "secret ASC", "notes ASC"} {
		wantErrContains(t, tryDisplay(t, &entity.DisplayConfig{Views: []entity.ListView{{Key: "open", Sort: s}}}), `display view "open" sort`)
	}
	for _, s := range []string{"paid_on", "paid_on desc", "paid_on DESC, title ASC"} {
		mustf(t, tryDisplay(t, &entity.DisplayConfig{Views: []entity.ListView{{Key: "open", Sort: s}}}), "valid sort %q refused", s)
	}
}

// GroupEntity runs the same Display boot check App.Entity runs: a bad
// view Where refuses the registration at the group call, naming the
// view, instead of failing at first screen render.
func TestGroupEntityRefusesBadViewWhere(t *testing.T) {
	app := atomicTestApp(t)
	msg := fmt.Sprint(mustPanic(t, func() {
		app.GroupEntity(app.Group("/billing"), "invoices", EntityConfig{Fields: displayCheckFields(), Display: &entity.DisplayConfig{Views: []entity.ListView{{Key: "open", Where: `nope = "x"`}}}})
	}))
	wantContains(t, msg, `display view "open" where`)
	wantContains(t, msg, "unknown")
}

func TestDisplayViewWhereRefused(t *testing.T) {
	for name, where := range map[string]string{"syntax": `status = `, "unknown": `nope = "x"`, "hidden": `secret = "x"`, "noquery": `notes = "x"`} {
		t.Run(name, func(t *testing.T) {
			err := tryDisplay(t, &entity.DisplayConfig{Views: []entity.ListView{{Key: "v", Where: where}}})
			wantErrContains(t, err, `display view "v" where`)
			wantErrContains(t, err, `entity "invoices"`)
		})
	}
}

func TestDisplayShowWhenRefused(t *testing.T) {
	for _, c := range []struct {
		name, show, want string
		hints            map[string]entity.FieldDisplay
	}{
		{"compound", `status = "paid" and rush = true`, "one `field = value`", nil},
		{"op", `status != "paid"`, "one `field = value`", nil},
		{"string", `title = "x"`, "must be an Enum or Bool", nil},
		{"readonly", `frozen = "a"`, "not an editable form field", nil},
		{"hidden", `secret = "x"`, "", nil},
		{"value", `status = "void"`, `"void" is not one of`, nil},
		{"listvalue", `status in ["paid", "void"]`, `"void" is not one of`, nil},
		{"self", `paid_on = "x"`, "cannot depend on itself", nil},
		{"blank", "  ", "is blank", nil},
		{"omit", `status = "paid"`, "not an editable form field", map[string]entity.FieldDisplay{"status": {Omit: true}}},
		{"locked", `status = "paid"`, "not an editable form field", map[string]entity.FieldDisplay{"status": {Locked: true}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			hints := map[string]entity.FieldDisplay{"paid_on": {ShowWhen: c.show}}
			for k, v := range c.hints {
				hints[k] = v
			}
			err := tryDisplay(t, &entity.DisplayConfig{Fields: hints})
			wantErrContains(t, err, "display fields[paid_on] show_when")
			wantErrContains(t, err, c.want)
		})
	}
}

func TestDisplayAutoControllerRefused(t *testing.T) {
	fields := append(displayCheckFields(), schema.Field{Name: "stage", Type: schema.Enum, Values: []string{"a"}, AutoGenerate: schema.AutoTimestamp})
	err := atomicTestApp(t).TryEntity("invoices", EntityConfig{Fields: fields, Display: &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"paid_on": {ShowWhen: `stage = "a"`}}}})
	wantErrContains(t, err, "not an editable form field")
}

// ValidateDisplay is the whole display boot check for a generator: the
// names entity.ValidateDisplay checks and the queries (a view's Where
// and Sort, a field's ShowWhen) only the framework can parse.
func TestValidateDisplayParsesQueries(t *testing.T) {
	mustf(t, ValidateDisplay("invoices", EntityConfig{Fields: displayCheckFields(), Display: &entity.DisplayConfig{Views: []entity.ListView{{Key: "open", Where: `status = "open"`, Sort: "title desc"}}}}), "valid display refused")
	for _, tc := range []struct {
		d    *entity.DisplayConfig
		want string
	}{
		{&entity.DisplayConfig{TitleFields: []string{"nope"}}, `"nope"`},
		{&entity.DisplayConfig{Views: []entity.ListView{{Key: "open", Where: `nope = 1`}}}, `view "open" where`},
		{&entity.DisplayConfig{Views: []entity.ListView{{Key: "open", Sort: "nope ASC"}}}, `view "open" sort`},
		{&entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"title": {ShowWhen: `nope = 1`}}}, "show_when"},
	} {
		checkErrContains(t, ValidateDisplay("invoices", EntityConfig{Fields: displayCheckFields(), Display: tc.d}), tc.want)
		checkErr(t, tryDisplay(t, tc.d), "App.Entity accepts what ValidateDisplay refuses")
	}
}

func TestEndpointRouteOptions(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, mount string
		opts                      crud.CrudRouteOptions
		ui, refused               bool
	}{
		{"events", "GET", "/v2/items/_events", "/v2/items", crud.CrudRouteOptions{}, true, true},
		{"bulk", "POST", "/v2/items/_bulk", "/v2/items", crud.CrudRouteOptions{}, true, true},
		{"picker", "POST", "/v2/items/_pick", "/v2/items", crud.CrudRouteOptions{}, true, true},
		{"without_ui", "POST", "/v2/items/_bulk", "/v2/items", crud.CrudRouteOptions{}, false, false},
		{"without_crud", "GET", "/v2/items/_events", "", crud.CrudRouteOptions{}, true, false},
		{"llm", "GET", "/v2/items/llm.md", "/v2/items", crud.CrudRouteOptions{}, false, true},
		{"without_llm", "GET", "/v2/items/llm.md", "/v2/items", crud.CrudRouteOptions{NoLLMMD: true}, false, false},
		{"composite_key", "GET", "/v2/items/{slug}/{code}", "/v2/items", crud.CrudRouteOptions{Key: []string{"parent", "child"}}, true, true},
		{"single_key", "GET", "/v2/items/{slug}/{code}", "/v2/items", crud.CrudRouteOptions{}, true, false},
		{"states", "POST", "/v2/items/{row}/transitions/{move}", "/v2/items", crud.CrudRouteOptions{States: &entity.StatesConfig{Transitions: []entity.Transition{{Key: "close", From: []string{"open"}, To: "closed"}}}}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateEntityEndpointRoutes(tc.mount, tc.opts, tc.ui, []Endpoint{{Method: tc.method, Path: tc.path}})
			wantEq(t, err != nil, tc.refused)
		})
	}
}

func TestEndpointRouteIndex(t *testing.T) {
	err := ValidateEntityEndpointRoutes("/api/items", crud.CrudRouteOptions{}, true, []Endpoint{{Method: "GET", Path: "/api/items/events/{id}"}, {Method: "GET", Path: "/api/items/{id}/history"}})
	var collision *EndpointRouteError
	wantTruef(t, errors.As(err, &collision) && collision.Index == 1 && strings.Contains(collision.Error(), "overlaps") && errors.Unwrap(collision) != nil, "got %v", err)
}

func TestEndpointRouteRefusesCRUDCollision(t *testing.T) {
	err := ValidateEntityEndpointRoutes("/api/items", crud.CrudRouteOptions{}, false, nil, router.RegisteredRoute{Method: "GET", Pattern: "/api/items/{slug}"})
	wantErrContains(t, err, "generated CRUD route")
	wantErrContains(t, err, "existing route")
}

func TestEndpointRouteRefusesMalformedPattern(t *testing.T) {
	for _, path := range []string{"/api/items/{", "/api/items/{id}/{id}", "relative"} {
		err := ValidateEntityEndpointRoutes("/api/items", crud.CrudRouteOptions{}, true, []Endpoint{{Method: "GET", Path: path}})
		var refusal *EndpointRouteError
		checkTruef(t, errors.As(err, &refusal) && refusal.Index == 0 && strings.Contains(err.Error(), "malformed route") && !strings.Contains(err.Error(), "overlaps"), "%q: %v", path, err)
	}
}

func catchAllFilesEndpoint(gotPath *string) entity.Endpoint {
	type fileInput struct {
		Path string `path:"path"`
	}
	return entity.Endpoint{
		Method: "GET", Path: "files/{path...}", Name: "posts_files", MCP: true, Public: true,
		Handler: http.HandlerFunc(noContent),
		MCPHandler: handler.ToolAdapter(func(_ context.Context, in fileInput) (string, error) {
			*gotPath = in.Path
			return in.Path, nil
		}),
	}
}

// R8-HD-03 (#669): an endpoint's MCP twin must accept what its HTTP route
// accepts. A catch-all route ({path...}) spans segments, so its twin's
// path parameter takes a slash-bearing value — while the route's
// sanitiser still refuses dot-dot segments, empty segments and control
// bytes, and a single-segment {id} route's twin stays strict.
func TestEndpointMCPTwinFollowsCatchAllRoute(t *testing.T) {
	var gotPath string
	app := newEndpointMCPApp(t, catchAllFilesEndpoint(&gotPath))
	resp := callMCPAs(t, app, context.Background(), "posts_files", map[string]any{"path": "docs/report.pdf"})
	wantTruef(t, resp.Error == nil, "catch-all twin refused valid path: %v", resp.Error)
	wantEq(t, gotPath, "docs/report.pdf")
	for name, p := range map[string]string{"dot-dot": "docs/../secret", "empty": "docs//report.pdf", "leading slash": "/etc/passwd", "NUL": "docs\x00.pdf"} {
		checkTruef(t, callMCPAs(t, app, context.Background(), "posts_files", map[string]any{"path": p}).Error != nil, "SECURITY: accepted %s", name)
	}
}

// A single-segment wildcard stays strict on its twin too, and a tool
// registered by hand (no route) keeps every path parameter strict.
func TestEndpointMCPTwinSingleSegmentStaysStrict(t *testing.T) {
	type idInput struct {
		ID string `path:"id"`
	}
	echo := handler.ToolAdapter(func(_ context.Context, in idInput) (string, error) { return in.ID, nil })
	app := newEndpointMCPApp(t, entity.Endpoint{Method: "GET", Path: "report/{id}", Name: "posts_report", MCP: true, Public: true, Handler: http.HandlerFunc(noContent), MCPHandler: echo})
	app.MCP.RegisterTool("hand_made", "no route", nil, echo)
	for _, tool := range []string{"posts_report", "hand_made"} {
		checkTruef(t, callMCPAs(t, app, context.Background(), tool, map[string]any{"id": "a/b"}).Error != nil, "SECURITY: %s accepted slash", tool)
	}
}

// A grouped endpoint's twin follows the catch-all under the group's prefix.
func TestGroupEndpointMCPTwinFollowsCatchAll(t *testing.T) {
	var gotPath string
	app := NewApp()
	app.GroupEntity(app.Group("/api"), "posts", entity.EntityConfig{Fields: strFields("title"), Endpoints: []entity.Endpoint{catchAllFilesEndpoint(&gotPath)}})
	resp := callMCPAs(t, app, context.Background(), "posts_files", map[string]any{"path": "docs/report.pdf"})
	wantTruef(t, resp.Error == nil, "grouped catch-all twin refused valid path: %v", resp.Error)
	wantEq(t, gotPath, "docs/report.pdf")
	checkTrue(t, callMCPAs(t, app, context.Background(), "posts_files", map[string]any{"path": "docs/../secret"}).Error != nil, "SECURITY: accepted dot-dot")
}

// An entity Endpoint declares one operation with two front doors: an HTTP
// handler that inherits the route's middleware chain, and an MCPHandler
// registered straight onto the MCP server. The MCP twin saw no middleware, so
// an endpoint behind auth.RequireRole("editor") was role-checked over HTTP and
// wide open over MCP.
//
// The twin now defaults to requiring an authenticated caller. An endpoint that
// really is public says so with Public.
func TestEndpointMCPTwinRequiresUserByDefault(t *testing.T) {
	app := newEndpointMCPApp(t, entity.Endpoint{Method: "POST", Path: "{id}/publish", Name: "posts_publish", MCP: true, Handler: http.HandlerFunc(noContent), MCPHandler: func(context.Context, map[string]any) (any, error) { return "published", nil }})
	wantTrue(t, callMCPAs(t, app, context.Background(), "posts_publish", map[string]any{}).Error != nil, "SECURITY: ran for anonymous caller")
	checkFalse(t, hasTool(toolNames(t, app, context.Background()), "posts_publish"), "SECURITY: gated twin listed to anonymous caller")
}

// The opt-out has to actually work, or hosts will reach for something worse.
func TestEndpointMCPPublicOptsOut(t *testing.T) {
	app := newEndpointMCPApp(t, entity.Endpoint{Method: "GET", Path: "{id}/preview", Name: "posts_preview", MCP: true, Public: true, Handler: http.HandlerFunc(noContent), MCPHandler: func(context.Context, map[string]any) (any, error) { return "preview", nil }})
	wantTrue(t, callMCPAs(t, app, context.Background(), "posts_preview", map[string]any{}).Error == nil, "Public endpoint refused anonymous caller")
	checkTrue(t, hasTool(toolNames(t, app, context.Background()), "posts_preview"), "Public endpoint missing from listing")
}

// A host that wants a stricter predicate than "any authenticated caller"
// supplies one, and it must win over the default.
func TestEndpointMCPGateOverridesDefault(t *testing.T) {
	var called bool
	app := newEndpointMCPApp(t, entity.Endpoint{
		Method: "POST", Path: "{id}/archive", Name: "posts_archive", MCP: true,
		MCPGate:    func(context.Context) error { called = true; return errAuthRequired },
		Handler:    http.HandlerFunc(noContent),
		MCPHandler: func(context.Context, map[string]any) (any, error) { return "archived", nil },
	})
	wantTrue(t, callMCPAs(t, app, context.Background(), "posts_archive", map[string]any{}).Error != nil, "custom MCPGate did not refuse")
	checkTrue(t, called, "custom MCPGate never ran")
}

func newEndpointMCPApp(t *testing.T, ep entity.Endpoint) *App {
	t.Helper()
	app := NewApp()
	app.Entity("posts", entity.EntityConfig{Fields: strFields("title"), Endpoints: []entity.Endpoint{ep}})
	return app
}

func hasTool(hay []string, needle string) bool { return slices.Contains(hay, needle) }

// Property (#669): an entity endpoint whose MCPHandler is mcp.Gated keeps
// its gate ahead of argument validation once the framework wraps it in the
// endpoint twin. A refused caller gets the unknown-tool answer whatever
// arguments it sends, so a missing or mistyped argument cannot confirm the
// tool exists or name its required fields. Root and grouped registration
// both wrap the handler, so both are covered.
func TestEndpointTwinKeepsGatedGate(t *testing.T) {
	for _, mode := range []struct {
		name string
		reg  func(*App, entity.EntityConfig)
	}{
		{"root", func(a *App, c entity.EntityConfig) { a.Entity("reports", c) }},
		{"group", func(a *App, c entity.EntityConfig) { a.GroupEntity(a.Group("/v2"), "reports", c) }},
	} {
		t.Run(mode.name, func(t *testing.T) {
			app, gateCalls := NewApp(WithoutDefaultMiddleware()), 0
			mode.reg(app, entity.EntityConfig{
				Exposure: &entity.ExposureConfig{CRUD: new(false)},
				Endpoints: []entity.Endpoint{{
					Name: "private_export", Method: "POST", Path: "export", MCP: true, Public: true,
					InputSchema: []schema.Field{reqStr("secret")},
					MCPHandler: mcp.Gated(
						func(context.Context) error { gateCalls++; return errors.New("private") },
						func(context.Context, map[string]any) (any, error) {
							t.Fatal("refused handler executed")
							return nil, nil
						},
					),
				}},
			}.WithTimestamps(false))
			call := func(args map[string]any) *mcp.RPCError {
				t.Helper()
				gateCalls = 0
				_, err := app.MCP.CallTool(context.Background(), "private_export", args)
				var rpc *mcp.RPCError
				wantTruef(t, errors.As(err, &rpc), "args %v: err = %v", args, err)
				wantEq(t, gateCalls, 1)
				return rpc
			}
			want := call(map[string]any{"secret": "valid"})
			wantEq(t, want.Code, mcp.ErrInvalidParams)
			for label, args := range map[string]map[string]any{"missing": {}, "mistyped": {"secret": 42}, "extra": {"secret": "valid", "extra": true}} {
				got := call(args)
				checkTruef(t, got.Code == want.Code && got.Message == want.Message, "%s = {%d %q}, want {%d %q}", label, got.Code, got.Message, want.Code, want.Message)
			}
		})
	}
}

// An endpoint's REST route sits under auth.RequireAPIScopes, which holds a
// token to "<table>:<verb>". The MCP twin is registered straight on the
// server, so a customers:read token called a posts endpoint twin its REST
// route refuses (2026-10-27 P35). The twin now asks for the same scope.
func TestEndpointMCPTwinRequiresTokenScope(t *testing.T) {
	ran := 0
	ok := func(context.Context, map[string]any) (any, error) { ran++; return "ok", nil }
	eps := []entity.Endpoint{
		{Method: "POST", Path: "{id}/publish", Name: "posts_publish", MCP: true, MCPHandler: ok},
		{Method: "get", Path: "{id}/preview", Name: "posts_preview", MCP: true, MCPHandler: ok},
		{Method: "POST", Path: "{id}/ping", Name: "posts_ping", MCP: true, Public: true, MCPHandler: ok},
		{Method: "POST", Path: "{id}/archive", Name: "posts_archive", MCP: true, MCPGate: func(context.Context) error { return nil }, MCPHandler: ok},
	}
	flat, grouped := NewApp(), NewApp()
	flat.Entity("posts", entity.EntityConfig{Fields: strFields("title"), Endpoints: eps})
	grouped.GroupEntity(grouped.Group("/api/v1"), "posts", entity.EntityConfig{Fields: strFields("title"), Endpoints: eps})
	user := handler.SetUser(context.Background(), &endpointScopeUser{id: "u1"})
	wrong, readOnly := access.WithHeldScopes(user, []string{"customers:*"}), access.WithHeldScopes(user, []string{"posts:read"})
	for name, a := range map[string]*App{"entity": flat, "group": grouped} {
		for _, tool := range []string{"posts_publish", "posts_preview", "posts_ping", "posts_archive"} {
			checkErr(t, callEndpointTool(a, wrong, tool), name+" "+tool+" ran for customers:*")
			checkFalse(t, hasTool(toolNames(t, a, wrong), tool), name+" "+tool+" listed for customers:*")
		}
		checkErr(t, callEndpointTool(a, readOnly, "posts_publish"), name+" POST ran for posts:read")
		wantNoErrf(t, callEndpointTool(a, readOnly, "posts_preview"), "%s GET posts:read", name)
		wantNoErrf(t, callEndpointTool(a, access.WithHeldScopes(user, []string{"posts:write"}), "posts_publish"), "%s POST posts:write", name)
		wantNoErrf(t, callEndpointTool(a, user, "posts_publish"), "%s unscoped session", name)
		wantNoErrf(t, callEndpointTool(a, context.Background(), "posts_ping"), "%s public anonymous", name)
	}
	checkEq(t, ran, 8)
}

func callEndpointTool(a *App, ctx context.Context, tool string) error {
	if err := a.MCP.HandleRequest(ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: json.RawMessage(`{"name":"` + tool + `","arguments":{}}`)}).Error; err != nil {
		return err
	}
	return nil
}

type endpointScopeUser struct{ id string }

func (u *endpointScopeUser) GetID() string { return u.id }

func noContent(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

// An Endpoint's HTTP route carries the gates the entity's CRUD routes
// apply: an identity unless the endpoint is Public, and no forgeable
// cross-site write. Before, the route served whatever reached it, so an
// endpoint on an entity whose CRUD answered 401 was open to anyone.
func TestEndpointRouteGates(t *testing.T) {
	eps := []entity.Endpoint{
		{Method: "POST", Path: "{id}/revoke", Name: "revoke", Handler: http.HandlerFunc(noContent)},
		{Method: "GET", Path: "stats", Name: "stats", Handler: http.HandlerFunc(noContent)},
		{Method: "POST", Path: "{id}/ping", Name: "ping", Public: true, Handler: http.HandlerFunc(noContent)},
	}
	plain, grouped := NewApp(), NewApp()
	plain.Entity("licenses", entity.EntityConfig{Fields: strFields("name"), Endpoints: eps})
	grouped.GroupEntity(grouped.Group("/v1", routegroup.WithMCPNamespace("v1")), "licenses", entity.EntityConfig{Fields: strFields("name"), Endpoints: eps})
	for name, c := range map[string]struct {
		method, path, ctype, site string
		user                      bool
		want                      int
	}{
		"anonymous":           {"POST", "/licenses/a/revoke", "application/json", "", false, 401},
		"anonymous read":      {"GET", "/licenses/stats", "", "", false, 401},
		"signed in":           {"POST", "/licenses/a/revoke", "application/json", "", true, 204},
		"public":              {"POST", "/licenses/a/ping", "application/json", "", false, 204},
		"cross-site form":     {"POST", "/licenses/a/revoke", "text/plain", "cross-site", true, 403},
		"cross-site bodyless": {"POST", "/licenses/a/ping", "", "cross-site", false, 403},
		"cross-site json":     {"POST", "/licenses/a/revoke", "application/json", "cross-site", true, 204},
		"cross-site read":     {"GET", "/licenses/stats", "", "cross-site", true, 204},
		"same-origin form":    {"POST", "/licenses/a/revoke", "text/plain", "same-origin", true, 204},
	} {
		var opts []reqOpt
		if c.ctype != "" {
			opts = append(opts, withHeader("Content-Type", c.ctype))
		}
		if c.site != "" {
			opts = append(opts, withHeader("Sec-Fetch-Site", c.site))
		}
		if c.user {
			opts = append(opts, withCtx(func(ctx context.Context) context.Context { return handler.SetUser(ctx, "u1") }))
		}
		checkStatus(t, serveReq(t, plain.Router(), c.method, c.path, "{}", opts...), c.want)
		checkStatus(t, serveReq(t, grouped.Router(), c.method, "/v1"+c.path, "{}", opts...), c.want)
		_ = name
	}
	rec := serveReq(t, plain.Router(), "GET", "/licenses/stats", nil, withCtx(func(ctx context.Context) context.Context { return handler.SetUser(ctx, "u1") }))
	checkEq(t, rec.Header().Get("Cache-Control"), "no-store")
}

// An Endpoint answers to its entity's scope, "<table>:<verb>", the one its
// MCP twin checks. Registered on the bare router, a relative endpoint on a
// table named v1 (/v1/refresh) carried no resource, so RequireAPIScopes
// fell back to the path and read the version-shaped v1 as a version,
// asking for refresh:write.
func TestEndpointsNameTheirTable(t *testing.T) {
	eps := []entity.Endpoint{{Method: "POST", Path: "refresh", Name: "refresh", Handler: http.HandlerFunc(noContent)}}
	plain, grouped := NewApp(), NewApp()
	plain.Entity("v1", entity.EntityConfig{Fields: strFields("name"), Endpoints: eps})
	grouped.GroupEntity(grouped.Group("/v2"), "v3", entity.EntityConfig{Fields: strFields("name"), Endpoints: eps})
	for path, app := range map[string]*App{"/v1/refresh": plain, "/v2/v3/refresh": grouped} {
		var got string
		app.Use(func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, _ = router.RouteResource(r.Context())
				w.WriteHeader(http.StatusNoContent)
			})
		})
		serveReq(t, app.Router(), http.MethodPost, path, nil)
		parts := strings.Split(path, "/")
		checkEq(t, got, parts[len(parts)-2], path)
	}
}

// TestEntityCRUDMountedTracksTheMount pins the exported predicate the
// route-advertising surfaces are documented to use (sdkdocs.Config's
// CRUDMounted, repolint's crud-exposure-rederived message, sdk.md). The
// #358 rework deleted the export while all three references stood, so the
// documented wiring did not compile for one release — this test is the
// symbol's existence proof as much as its behavior pin.
func TestEntityCRUDMountedTracksTheMount(t *testing.T) {
	off := false
	define := func() (*entity.Entity, *entity.Entity) {
		return entity.Define("posts", postsNoTS(strField("title"))),
			entity.Define("drafts", entity.EntityConfig{Table: "drafts", Exposure: &entity.ExposureConfig{CRUD: &off}, Fields: strFields("title")}.WithTimestamps(false))
	}
	auto, _ := define()
	noDB := NewApp()
	noDB.Registry.Register(auto)
	wantFalse(t, noDB.EntityCRUDMounted(auto), "DB-less app reported CRUD mounted")
	forEachDialect(t, func(t *testing.T, dbc *sql.DB, _ Dialect) {
		auto, disabled := define()
		app := NewApp(WithDB(dbc))
		app.Registry.Register(auto)
		app.Registry.Register(disabled)
		wantTrue(t, app.EntityCRUDMounted(auto), "auto entity must report mounted")
		wantFalse(t, app.EntityCRUDMounted(disabled), "CRUD=false entity must not report mounted")
		app.Registry.Register(entity.Define("users", entity.EntityConfig{Table: "users", Fields: []schema.Field{strField("name"), {Name: "active", Type: schema.Bool}}}.WithTimestamps(false)))
		app.View(activeUsersView())
		viewEnt, err := app.Registry.Get("active_users")
		mustf(t, err, "view entity not registered")
		wantTrue(t, app.EntityCRUDMounted(viewEnt), "columned view must report mounted")
	})
}

// Issue #174, the reported case verbatim: a JSON field whose Default is not
// JSON used to be accepted at registration and then 500 on any create that
// omitted the field (Postgres JSONB rejects `draft`) while silently storing
// the garbage on SQLite. It must be refused at registration instead, naming
// the field.
func TestEntityRejectsMalformedJSONDefault(t *testing.T) {
	app := atomicTestApp(t)
	err := app.TryEntity("things", EntityConfig{Fields: []schema.Field{reqStr("name"), {Name: "flags", Type: schema.JSON, Default: "draft"}}})
	wantErrContains(t, err, "flags")
	checkErrContains(t, err, "Default")
	checkErr(t, err2(app.Registry.Get("things")), "rejected entity remained in registry")
}

// Entity is the panicking variant; TryEntity callers get the error. Both must
// fail the same declaration.
func TestEntityPanicsOnMalformedDefault(t *testing.T) {
	mustPanicContains(t, "flags", func() {
		atomicTestApp(t).Entity("things", EntityConfig{Fields: []schema.Field{{Name: "flags", Type: schema.JSON, Default: "draft"}}})
	})
}

func TestEntityEndpointsJoinRegistration(t *testing.T) {
	app := NewApp()
	app.EntityEndpoints("licenses", entity.Endpoint{Method: "POST", Path: "{id}/revoke", Name: "revoke_license", Public: true, Handler: http.HandlerFunc(noContent)})
	app.Entity("licenses", entity.EntityConfig{Fields: strFields("name")})
	wantStatus(t, serveReq(t, app.Router(), "POST", "/licenses/abc/revoke", nil), http.StatusNoContent)
	ent, _ := app.Registry.Get("licenses")
	wantTruef(t, len(ent.Config.Endpoints) == 1 && ent.Config.Endpoints[0].Name == "revoke_license", "endpoints = %+v", ent.Config.Endpoints)
	mustf(t, app.checkQueuedEndpointsClaimed(), "queued endpoints unclaimed")
}

func TestEntityEndpointsAfterRegistrationPanics(t *testing.T) {
	app := NewApp()
	app.Entity("licenses", entity.EntityConfig{Fields: strFields("name")})
	mustPanic(t, func() {
		app.EntityEndpoints("licenses", entity.Endpoint{Method: "POST", Path: "{id}/revoke", Handler: http.HandlerFunc(noContent)})
	})
}

// A queued endpoint that collides is refused with the entity, and stays
// queued for the corrected retry.
func TestEntityEndpointsCollisionKeepsQueue(t *testing.T) {
	app := NewApp()
	app.EntityEndpoints("licenses", entity.Endpoint{Method: "POST", Path: "{id}/revoke", Handler: http.HandlerFunc(noContent)})
	app.Router().Handle("POST", "/licenses/{id}/revoke", http.HandlerFunc(noContent))
	wantErrContains(t, app.TryEntity("licenses", entity.EntityConfig{Fields: strFields("name")}), "revoke")
	wantEq(t, len(app.pendingEndpoints["licenses"]), 1)
}

func TestStartRefusesUnclaimedEndpoints(t *testing.T) {
	app := NewApp()
	app.EntityEndpoints("licences", entity.Endpoint{Method: "POST", Path: "{id}/revoke", Handler: http.HandlerFunc(noContent)})
	wantErrContains(t, app.Start("127.0.0.1:0"), "licences")
}

// buildSpecForBlogApp returns the OpenAPI spec map for an app with two
// related entities so tests can assert on includes, batch paths, etc.
func buildSpecForBlogApp(t *testing.T) map[string]any {
	t.Helper()
	app := NewApp()
	app.Registry.Register(entity.Define("posts", entity.EntityConfig{
		Table: "posts", Fields: []schema.Field{reqStr("title"), {Name: "body", Type: schema.Text}},
		Relations: []entity.Relation{entity.HasMany("comments", "comments", "post_id"), entity.BelongsTo("author", "users", "author_id")},
	}))
	app.Registry.Register(entity.Define("users", entity.EntityConfig{Table: "users", Fields: []schema.Field{reqStr("name")}}))
	return buildDocAsAny(EntityOpenAPI(app.Registry, "Blog API", "1.0.0"))
}

// findParameter returns the parameter map with the given name, or nil if absent.
func findParameter(params []any, name string) map[string]any {
	for _, p := range params {
		if m, ok := p.(map[string]any); ok && m["name"] == name {
			return m
		}
	}
	return nil
}

func TestOpenAPI_AddsCursorPageSchema(t *testing.T) {
	wantMapKey(t, walkMap(buildSpecForBlogApp(t), "components", "schemas"), "postsCursorPage")
}

func TestOpenAPI_AddsBatchResponseSchema(t *testing.T) {
	schemas := walkMap(buildSpecForBlogApp(t), "components", "schemas")
	wantMapKey(t, schemas, "BatchResponse")
	wantMapKey(t, schemas, "BatchResult")
}

func TestOpenAPI_ListDeclaresCursorParams(t *testing.T) {
	params, _ := walkMap(buildSpecForBlogApp(t), "paths", "/posts", "get")["parameters"].([]any)
	for _, name := range []string{"cursor", "direction", "include"} {
		wantTruef(t, findParameter(params, name) != nil, "missing query param %q", name)
	}
}

func TestOpenAPI_ListResponseIsOneOf(t *testing.T) {
	s := walkMap(buildSpecForBlogApp(t), "paths", "/posts", "get", "responses", "200", "content", "application/json", "schema")
	oneOf, ok := s["oneOf"].([]any)
	wantTruef(t, ok && len(oneOf) == 2, "expected 2-variant oneOf, got %v", s)
}

func TestOpenAPI_GetDeclaresIncludeWithRelationNames(t *testing.T) {
	params, _ := walkMap(buildSpecForBlogApp(t), "paths", "/posts/{id}", "get")["parameters"].([]any)
	inc := findParameter(params, "include")
	wantFalse(t, inc == nil, "missing include param")
	desc, _ := inc["description"].(string)
	for _, want := range []string{"comments", "author"} {
		checkContains(t, desc, want)
	}
}

func TestOpenAPI_BatchPathsArePresent(t *testing.T) {
	paths := getNestedMap(buildSpecForBlogApp(t), "paths")
	batch, ok := paths["/posts/_batch"].(map[string]any)
	wantTruef(t, ok, "missing /posts/_batch in %v", mapKeys(paths))
	for _, m := range []string{"post", "patch", "delete"} {
		checkMapKey(t, batch, m)
	}
}

func TestOpenAPI_BatchCreateRequestBodyShape(t *testing.T) {
	props := walkMap(buildSpecForBlogApp(t), "paths", "/posts/_batch", "post", "requestBody", "content", "application/json", "schema", "properties")
	items, ok := props["items"].(map[string]any)
	wantTruef(t, ok && items["type"] == "array", "expected array items prop, got %v", props)
}

func TestOpenAPI_ErrorResponsesReferenceErrorSchema(t *testing.T) {
	doc := buildSpecForBlogApp(t)
	wantAnyEq(t, walkMap(doc, "paths", "/posts", "post", "responses", "400", "content", "application/json", "schema")["$ref"], "#/components/schemas/Error")
	wantAnyEq(t, walkMap(doc, "paths", "/posts/{id}", "get", "responses", "404", "content", "application/json", "schema")["$ref"], "#/components/schemas/Error")
}

func TestViewMountReportsReadOnly(t *testing.T) {
	app := newSQLApp(t, memDB(t), WithoutDefaultMiddleware())
	app.View(migrate.View{Name: "events_view", Select: "SELECT 'a' AS id", Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}}})
	view, err := app.Registry.Get("events_view")
	must(t, err)
	wantTrue(t, app.EntityCRUDMounted(view) && app.EntityReadOnlyMounted(view), "view must report mounted read-only")
	writable := entity.Define("events", entity.EntityConfig{Fields: strFields("title")})
	app.Registry.Register(writable)
	wantFalse(t, app.EntityReadOnlyMounted(writable), "writable entity reported read-only")
	wantFalse(t, NewApp().EntityReadOnlyMounted(writable), "unmounted entity reported read-only")
}

func TestDefineEntityWithFields(t *testing.T) {
	e := entity.Define("users", entity.EntityConfig{
		Fields: []schema.Field{{Name: "name", Type: schema.String, Required: true, Max: new(float64(200))}, {Name: "email", Type: schema.String, Required: true, Unique: true}, {Name: "age", Type: schema.Int, Min: new(float64(0)), Max: new(float64(150))}},
	})
	checkEq(t, e.GetName(), "users")
	checkEq(t, e.GetTable(), "users")
	wantEq(t, len(e.GetFields()), 6)
	checkEq(t, e.GetFields()[0].Name, "id")
	checkTrue(t, e.Config.Timestamps != nil && *e.Config.Timestamps, "Timestamps should default to true")
}

func TestDefineEntityWithExplicitTable(t *testing.T) {
	checkEq(t, entity.Define("User", entity.EntityConfig{Table: "app_users"}).GetTable(), "app_users")
}

func TestDefineEntityTimestampsOptOut(t *testing.T) {
	e := entity.Define("logs", entity.EntityConfig{Fields: []schema.Field{{Name: "message", Type: schema.Text}}}.WithTimestamps(false))
	checkTrue(t, e.Config.Timestamps != nil && !*e.Config.Timestamps, "Timestamps should be false")
}

func TestGetEntityFromRegistry(t *testing.T) {
	reg, e := NewRegistry(), entity.Define("comments", entity.EntityConfig{Fields: []schema.Field{{Name: "body", Type: schema.Text, Required: true}}})
	must(t, reg.Register(e))
	got, err := reg.Get("comments")
	must(t, err)
	checkEq(t, got, e)
}

func TestGetEntityNotFound(t *testing.T) {
	checkErr(t, err2(NewRegistry().Get("nonexistent")), "expected error for missing entity")
}

func TestDuplicateNameReturnsError(t *testing.T) {
	reg := NewRegistry()
	must(t, reg.Register(entity.Define("tags", entity.EntityConfig{})))
	checkErr(t, reg.Register(entity.Define("tags", entity.EntityConfig{})), "expected duplicate error")
}

func TestRegistryAll(t *testing.T) {
	reg := NewRegistry()
	reg.Register(entity.Define("users", entity.EntityConfig{}))
	reg.Register(entity.Define("posts", entity.EntityConfig{}))
	all := reg.All()
	checkEq(t, len(all), 2)
	checkMapKey(t, all, "users")
	checkMapKey(t, all, "posts")
}

func TestAppFluentAPI(t *testing.T) {
	app := NewApp()
	res := app.Entity("articles", entity.EntityConfig{Fields: []schema.Field{reqStr("title"), {Name: "body", Type: schema.Text}, {Name: "author", Type: schema.Relation, To: "users"}}, Exposure: &entity.ExposureConfig{CRUD: new(true), MCP: true}})
	checkEq(t, res, app)
	e, err := app.Registry.Get("articles")
	must(t, err)
	checkEq(t, e.GetName(), "articles")
	checkEq(t, len(e.GetFields()), 6)
	checkTrue(t, *e.Config.Exposure.CRUD, "expected CRUD true")
	checkTrue(t, e.Config.Exposure.MCP, "expected MCP true")
}

func TestAppFluentChaining(t *testing.T) {
	app := NewApp()
	app.Entity("users", entity.EntityConfig{}).Entity("posts", entity.EntityConfig{}).Entity("comments", entity.EntityConfig{})
	checkEq(t, len(app.Registry.All()), 3)
}

func TestAppWithDB(t *testing.T) {
	app := NewApp()
	app.Entity("items", entity.EntityConfig{})
	e, _ := app.Registry.Get("items")
	checkTrue(t, e.DB == nil, "expected DB nil")
}

func TestEntityValidation(t *testing.T) {
	for _, tt := range []struct {
		name    string
		ent     *entity.Entity
		wantErr bool
	}{
		{"valid entity", entity.Define("valid", entity.EntityConfig{Fields: strFields("name")}), false},
		{"empty name", &entity.Entity{}, true},
		{"no fields", entity.Define("empty", entity.EntityConfig{}), false},
		{"duplicate field name", entity.Define("dup", entity.EntityConfig{Fields: []schema.Field{intField("id")}}), false},
		{"relation without target", entity.Define("badrel", entity.EntityConfig{Fields: []schema.Field{{Name: "author", Type: schema.Relation}}}), true},
		{"relation with target", entity.Define("goodrel", entity.EntityConfig{Fields: []schema.Field{{Name: "author", Type: schema.Relation, To: "users"}}}), false},
	} {
		t.Run(tt.name, func(t *testing.T) { checkEq(t, tt.ent.Validate() != nil, tt.wantErr) })
	}
}

// bareEntityApp registers "posts" with NO Exposure block at all: the exact
// shape the report describes as "I declared no surface, so nothing should be
// published".
func bareEntityApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	createPostsTable(t, db)
	app := NewApp(WithDB(db))
	app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{reqStr("title"), {Name: "body", Type: schema.Text}}})
	return app
}

// Leg 1 of the report: an entity with no Exposure block still gets the full
// REST CRUD route set. This is the DEFAULT-ON half, and it is real.
func TestBareEntityMountsCRUDRoutes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := bareEntityApp(t, db)
		for _, pattern := range crud.CrudRoutePatterns("/posts") {
			method, path, ok := strings.Cut(pattern, " ")
			wantTruef(t, ok, "unparseable pattern %q", pattern)
			code := serveReq(t, app.Router(), method, strings.ReplaceAll(path, "{id}", "some-id"), `{"title":"x"}`).Code
			checkFalsef(t, code == http.StatusNotFound || code == http.StatusMethodNotAllowed, "%s %s = %d", method, path, code)
		}
	})
}

// Leg 2 of the report: those default-on routes are not an open door. Every
// verb must refuse an anonymous caller with 401 — the secure-by-default
// session gate in framework/crud (requireAuthenticated).
func TestBareEntityCRUDRefusesAnonymous(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := bareEntityApp(t, db)
		execSQL(t, db, "INSERT INTO posts (id, title, body) VALUES ('p1','seeded','b')")
		for _, c := range [][3]string{
			{http.MethodGet, "/posts", ""},
			{http.MethodGet, "/posts/p1", ""},
			{http.MethodPost, "/posts", `{"title":"anon"}`},
			{http.MethodPatch, "/posts/p1", `{"title":"anon"}`},
			{http.MethodDelete, "/posts/p1", ""},
		} {
			checkStatus(t, serveReq(t, app.Router(), c[0], c[1], c[2], withJSON()), http.StatusUnauthorized)
		}
		checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 1)
	})
}

// Leg 3 of the report: MCP tools. The claim is that a bare entity also gets
// MCP tools. Outside the dev loop it does not — Exposure.MCP is the only path.
func TestBareEntityRegistersNoMCPTools(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	t.Setenv("GOFASTR_ENV", "")
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		for _, tool := range bareEntityApp(t, db).MCP.ListTools() {
			checkFalsef(t, strings.HasPrefix(tool.Name, "posts_"), "SECURITY: bare entity registered %q", tool.Name)
		}
	})
}

// ...and the other side of that same guard: inside the dev loop every
// CRUD-enabled entity DOES get its data tools with no per-entity opt-in.
// That is deliberate (app.go: "Production keeps the explicit flag as the
// only path"), and it is what an observer running `gofastr dev` sees.
func TestDevModeAddsMCPToolsToBareEntity(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV_MCP", "")
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		var got int
		for _, tool := range bareEntityApp(t, db).MCP.ListTools() {
			if strings.HasPrefix(tool.Name, "posts_") {
				got++
			}
		}
		wantTrue(t, got > 0, "dev mode registered no entity MCP tools")
	})
}

// The dev-implied tools inherit the REST gate: an anonymous tools/call is
// refused. Without this, dev auto-registration would be a second, unguarded
// auth path onto the same data.
func TestDevMCPToolRefusesAnonymousCall(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV_MCP", "")
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := bareEntityApp(t, db)
		execSQL(t, db, "INSERT INTO posts (id, title, body) VALUES ('p1','seeded','b')")
		for _, call := range []struct {
			tool   string
			params map[string]any
		}{
			{"posts_list", map[string]any{"limit": 10}},
			{"posts_get", map[string]any{"id": "p1"}},
			{"posts_create", map[string]any{"title": "anon"}},
			{"posts_update", map[string]any{"id": "p1", "title": "anon"}},
			{"posts_delete", map[string]any{"id": "p1"}},
		} {
			_, err := app.MCP.CallTool(context.Background(), call.tool, call.params)
			checkErr(t, err, "SECURITY: anonymous MCP "+call.tool)
			if err != nil {
				checkTruef(t, strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "authentication required"), "%s: %v", call.tool, err)
			}
		}
		checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 1)
	})
}

// The opt-out that the report's author expected to be the default. This is
// the control for TestBareEntityMountsCRUDRoutes: it shows the 404 check
// there has teeth, and that CRUD:false really does mount nothing.
func TestExplicitCRUDFalseMountsNothing(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		app := NewApp(WithDB(db))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{reqStr("title")}, Exposure: noCRUDExp()})
		for _, pattern := range crud.CrudRoutePatterns("/posts") {
			method, path, ok := strings.Cut(pattern, " ")
			wantTruef(t, ok, "unparseable pattern %q", pattern)
			checkStatus(t, serveReq(t, app.Router(), method, strings.ReplaceAll(path, "{id}", "p1"), `{"title":"x"}`), http.StatusNotFound)
		}
		for _, tool := range app.MCP.ListTools() {
			checkFalsef(t, strings.HasPrefix(tool.Name, "posts_"), "CRUD:false registered %q", tool.Name)
		}
	})
}

// CRUD:false turns off the GENERATED surface. It does not touch
// Endpoints: those register unconditionally (framework/app.go, and the
// GroupEntity mirror), so an entity can have CRUD:false and still answer
// HTTP. Documenting CRUD:false as "no HTTP surface" without that caveat
// would be wrong, so pin the caveat.
func TestCRUDFalseStillServesEndpoints(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		app := NewApp(WithDB(db))
		app.Entity("posts", entity.EntityConfig{
			Table: "posts", Fields: []schema.Field{reqStr("title")}, Exposure: noCRUDExp(),
			Endpoints: []entity.Endpoint{{
				Method: http.MethodGet, Path: "stats", Name: "posts_stats", MCP: true, Public: true,
				Handler:    http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) }),
				MCPHandler: func(context.Context, map[string]any) (any, error) { return map[string]any{"ok": true}, nil },
			}},
		})
		checkStatus(t, serveReq(t, app.Router(), http.MethodGet, "/posts", nil), http.StatusNotFound)
		checkStatus(t, serveReq(t, app.Router(), http.MethodGet, "/posts/stats", nil), http.StatusOK)
		checkTrue(t, app.MCP.HasTool("posts_stats"), "endpoint MCP twin not registered")
	})
}

func securityExposureApp(t *testing.T) *App {
	t.Helper()
	app := NewApp()
	app.Entity("posts", postsNoTS(strField("title"), strField("secret")))
	return app
}

func wantExposureNoStore(t *testing.T, path string) {
	t.Helper()
	app, cleanup := startApp(t, securityExposureApp(t))
	defer cleanup()
	wantContains(t, serveReq(t, app.router, http.MethodGet, path, nil).Header().Get("Cache-Control"), "no-store")
}

func serveDebugStats(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	app := NewApp()
	app.registerDebugEndpoints()
	return serveReq(t, app.router, http.MethodGet, "/.debug/stats", nil)
}

func TestEntityLLMMDHandler_RequiresAuth(t *testing.T) {
	ent, err := securityExposureApp(t).Registry.Get("posts")
	must(t, err)
	wantStatus(t, serveReq(t, crud.LLMMDHandler(ent), http.MethodGet, "/posts/llm.md", nil), http.StatusUnauthorized)
}

func TestRegistryLLMMDHandler_RequiresAuth(t *testing.T) {
	wantStatus(t, serveReq(t, crud.RegistryLLMMDHandler(securityExposureApp(t).Registry, "Test App", nil, ""), http.MethodGet, "/api/llm.md", nil), http.StatusUnauthorized)
}

func TestDebugStatsEndpoint_RequiresAuth(t *testing.T) {
	wantStatus(t, serveDebugStats(t), http.StatusUnauthorized)
}

func TestOpenAPISpecHandler_RequiresAuth(t *testing.T) {
	spec := openapipkg.EntityOpenAPI(securityExposureApp(t).Registry, "Test App", "1.0.0", nil)
	wantStatus(t, serveReq(t, coreoa.Handler(spec), http.MethodGet, "/openapi.json", nil), http.StatusUnauthorized)
}

func TestDocsHandler_RequiresAuth(t *testing.T) {
	spec := openapipkg.EntityOpenAPI(securityExposureApp(t).Registry, "Test App", "1.0.0", nil)
	wantStatus(t, serveReq(t, coreoa.DocsHandler(spec, "/api/docs", false), http.MethodGet, "/api/docs/", nil), http.StatusUnauthorized)
}

func TestOpenAPIRoute_SetsNoStore(t *testing.T)       { wantExposureNoStore(t, "/openapi.json") }
func TestSwaggerUIRoute_SetsNoStore(t *testing.T)     { wantExposureNoStore(t, "/api/docs/") }
func TestRegistryLLMMDRoute_SetsNoStore(t *testing.T) { wantExposureNoStore(t, "/api/llm.md") }

func TestDebugStatsEndpoint_DoesNotExposeProcessInternals(t *testing.T) {
	if rec := serveDebugStats(t); rec.Code == http.StatusOK {
		payload := decodeJSON[map[string]any](t, rec)
		wantTruef(t, payload["pid"] == nil && payload["goVersion"] == nil, "SECURITY: exposed internals: %v", payload)
	}
}

func TestDebugStatsEndpoint_SetsNoStore(t *testing.T) {
	wantContains(t, serveDebugStats(t).Header().Get("Cache-Control"), "no-store")
}

func TestStart_SetsHTTPServerTimeouts(t *testing.T) {
	app := NewApp()
	done := make(chan error, 1)
	go func() { done <- app.Start("127.0.0.1:0") }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
		<-done
	}()
	var srv *http.Server
	waitUntil(t, 2*time.Second, func() bool {
		app.serverMu.Lock()
		srv = app.server
		app.serverMu.Unlock()
		return srv != nil
	})
	wantFalse(t, srv == nil, "timed out waiting for app server to start")
	wantFalsef(t, srv.ReadHeaderTimeout == 0 || srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.IdleTimeout == 0, "SECURITY: zero timeouts: readHeader=%s read=%s write=%s idle=%s", srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	wantEq(t, srv.MaxHeaderValueCount, 0, "SECURITY: MaxHeaderValueCount overridden")
}

// The grouped Exposure sub-config is documented authoritative, so route/MCP
// wiring must read the normalized config, not the raw flat fields.
func TestExposureCRUDFalseSkipsRoutes(t *testing.T) {
	app := sqlTestApp(t, sqltest.OpenMemory(t), "widgets", entity.EntityConfig{Fields: strFields("name"), Exposure: noCRUDExp()}.WithTimestamps(false))
	for _, rt := range app.router.Routes() {
		wantFalsef(t, strings.HasPrefix(rt.Pattern, "/widgets"), "CRUD route mounted: %s", rt.Pattern)
	}
}

func TestExposureCRUDFalseSkipsGroupRoutes(t *testing.T) {
	app := newSQLApp(t, sqltest.OpenMemory(t), WithoutDefaultMiddleware())
	app.GroupEntity(app.Group("/internal"), "widgets", entity.EntityConfig{Fields: strFields("name"), Exposure: noCRUDExp()}.WithTimestamps(false))
	for _, rt := range app.router.Routes() {
		wantFalsef(t, strings.HasPrefix(rt.Pattern, "/internal/widgets"), "group CRUD route mounted: %s", rt.Pattern)
	}
}

func TestExposureMCPWithoutCRUDRejected(t *testing.T) {
	app := newSQLApp(t, sqltest.OpenMemory(t), WithoutDefaultMiddleware())
	wantErrContains(t, app.TryEntity("gadgets", entity.EntityConfig{Fields: strFields("name"), Exposure: &entity.ExposureConfig{MCP: true, CRUD: new(false)}}.WithTimestamps(false)), "MCP")
}

func groupTwoVersions(app *App, v1Cfg, v2Cfg entity.EntityConfig) {
	app.GroupEntity(app.Group("/api/v1"), "posts", v1Cfg)
	app.GroupEntity(app.Group("/api/v2"), "posts", v2Cfg)
}

func regTwoVersions(t *testing.T, v1Cfg, v2Cfg entity.EntityConfig) error {
	t.Helper()
	reg := NewRegistry()
	v1, v2 := entity.Define("records", v1Cfg.WithTimestamps(false)), entity.Define("records", v2Cfg.WithTimestamps(false))
	v1.Version, v2.Version = "/api/v1", "/api/v2"
	must(t, reg.Register(v1))
	return reg.Register(v2)
}

func registerTwoVersions(t *testing.T, v1Cfg, v2Cfg entity.EntityConfig) (msg string, panicked bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			if s, ok := r.(string); ok {
				msg = s
			} else if e, ok := r.(error); ok {
				msg = e.Error()
			}
		}
	}()
	groupTwoVersions(NewApp(WithoutDefaultMiddleware()), v1Cfg, v2Cfg)
	return "", false
}

func baseFields() []schema.Field { return strFields("title") }

// An index with no explicit Name is identified by its synthesised
// idx_<table>_<cols> name, so a divergence still has to be caught.
func TestVersionConflict_UnnamedIndexDiverges(t *testing.T) {
	wantVersionConflict(t,
		entity.EntityConfig{Table: "posts", Fields: baseFields(), Indices: []entity.Index{{Columns: []string{"title"}}}}.WithTimestamps(false),
		entity.EntityConfig{Table: "posts", Fields: baseFields(), Indices: []entity.Index{{Columns: []string{"title"}, Unique: true}}}.WithTimestamps(false),
		"title",
	)
}

func TestVersionConflict_IndexColumnsAndOrderDiverge(t *testing.T) {
	fields := strFields("title", "body")
	for _, tc := range []struct {
		name   string
		v1, v2 entity.Index
	}{
		{"different columns", entity.Index{Name: "idx_a", Columns: []string{"title"}}, entity.Index{Name: "idx_a", Columns: []string{"body"}}},
		{"different column ORDER", entity.Index{Name: "idx_a", Columns: []string{"title", "body"}}, entity.Index{Name: "idx_a", Columns: []string{"body", "title"}}},
		{"different column count", entity.Index{Name: "idx_a", Columns: []string{"title"}}, entity.Index{Name: "idx_a", Columns: []string{"title", "body"}}},
		{"different expression", entity.Index{Name: "idx_a", Expression: "lower(title)"}, entity.Index{Name: "idx_a", Expression: "upper(title)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantVersionConflict(t, entity.EntityConfig{Table: "posts", Fields: fields, Indices: []entity.Index{tc.v1}}.WithTimestamps(false), entity.EntityConfig{Table: "posts", Fields: fields, Indices: []entity.Index{tc.v2}}.WithTimestamps(false))
		})
	}
}

// An identical index in both versions is not a conflict, the guard must not
// reject the ordinary case of two versions declaring the same schema.
func TestVersionConflict_IdenticalIndexAccepted(t *testing.T) {
	cfg := entity.EntityConfig{Table: "posts", Fields: baseFields(), Indices: []entity.Index{{Name: "idx_a", Columns: []string{"title"}, Unique: true}}}.WithTimestamps(false)
	wantVersionAccepted(t, cfg, cfg)
}

// A foreign-key column pointing at two different targets emits one REFERENCES
// clause while the other version's runtime treats it as the other entity.
func TestVersionConflict_RelationTargetAndTypeDiverge(t *testing.T) {
	fk := []schema.Field{strField("title"), intField("owner_id")}
	for _, tc := range []struct {
		name   string
		v1, v2 entity.Relation
	}{
		{"different target entity", entity.BelongsTo("owner", "users", "owner_id"), entity.BelongsTo("owner", "teams", "owner_id")},
		{"different relation type", entity.BelongsTo("owner", "users", "owner_id"), entity.HasMany("owner", "users", "owner_id")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantVersionConflict(t, entity.EntityConfig{Table: "posts", Fields: fk, Relations: []entity.Relation{tc.v1}}.WithTimestamps(false), entity.EntityConfig{Table: "posts", Fields: fk, Relations: []entity.Relation{tc.v2}}.WithTimestamps(false))
		})
	}
}

// AutoGenerate reaches the column default, so a mismatch changes DDL.
func TestVersionConflict_AutoGenerateDiverges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		a, b   schema.AutoGenerate
		fldTyp schema.FieldType
	}{
		{"none vs uuid", schema.AutoNone, schema.AutoUUID, schema.String},
		{"none vs timestamp", schema.AutoNone, schema.AutoTimestamp, schema.Timestamp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantVersionConflict(t, postsNoTS(schema.Field{Name: "marker", Type: tc.fldTyp, AutoGenerate: tc.a}), postsNoTS(schema.Field{Name: "marker", Type: tc.fldTyp, AutoGenerate: tc.b}))
		})
	}
}

// GetVersioned / CrudHandlerForEntity are the accessors that exist BECAUSE
// Get is ambiguous under multiple versions. They are how a caller addresses
// one specific version, so their error paths matter as much as their happy
// paths, a caller that cannot distinguish "no such entity" from "no such
// version" will paper over a config mistake.
func TestRegistry_GetVersionedAndHandlerLookup(t *testing.T) {
	app, cfg := NewApp(WithoutDefaultMiddleware()), postsNoTS(strField("title"))
	groupTwoVersions(app, cfg, cfg)
	for _, ver := range []string{"/api/v1", "/api/v2"} {
		got, err := app.Registry.GetVersioned("posts", ver)
		mustf(t, err, "GetVersioned(%s)", ver)
		checkEq(t, got.Version, ver)
		checkErr(t, err2(app.CrudHandlerForEntity(got)), "no-DB error for "+ver)
	}
	checkErr(t, err2(app.Registry.GetVersioned("posts", "/api/v9")), "unregistered version")
	checkErr(t, err2(app.Registry.GetVersioned("posts", "")), "unversioned entity")
	checkErr(t, err2(app.Registry.GetVersioned("nope", "/api/v1")), "unknown entity")
	checkErr(t, err2(app.Registry.Get("posts")), "ambiguous Get")
	checkEq(t, len(app.Registry.All()), 1)
	checkEq(t, countEntityVersions(app.Registry, "posts"), 2)
}

// A column that is mandatory in one version and absent from the other cannot
// be satisfied through the older version's API, so registration refuses it.
// The escape hatch is a default or an auto-generated value.
func TestVersionConflict_MandatoryColumnExclusiveToOneVersion(t *testing.T) {
	wantVersionConflict(t, postsNoTS(strField("title")), postsNoTS(strField("title"), reqStr("summary")))
	wantVersionAccepted(t, postsNoTS(strField("title")), postsNoTS(strField("title"), schema.Field{Name: "uid", Type: schema.UUID, Required: true, AutoGenerate: schema.AutoUUID}))
}

// The remaining ways one shared column can diverge. Each reaches a distinct
// branch of the comparison and of the message builder, and every one of them
// changes the emitted DDL, so accepting any would make the live schema
// depend on which version the migrator happened to read first.
func TestVersionConflict_EveryColumnAttributeThatReachesDDL(t *testing.T) {
	for _, tc := range []struct {
		name   string
		v1, v2 schema.Field
	}{
		{"type", strField("c"), intField("c")},
		{"string max length", schema.Field{Name: "c", Type: schema.String, Max: new(100.0)}, schema.Field{Name: "c", Type: schema.String, Max: new(200.0)}},
		{"uniqueness", strField("c"), schema.Field{Name: "c", Type: schema.String, Unique: true}},
		{"nullability", strField("c"), schema.Field{Name: "c", Type: schema.String, Required: true, Default: "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) { wantVersionConflict(t, postsNoTS(tc.v1), postsNoTS(tc.v2), "c") })
	}
	for _, tc := range []struct {
		name string
		v2   schema.Field
	}{
		{"Hidden", schema.Field{Name: "c", Type: schema.String, Hidden: true}},
		{"WireName", schema.Field{Name: "c", Type: schema.String, WireName: "alias"}},
		{"ReadOnly", schema.Field{Name: "c", Type: schema.String, ReadOnly: true}},
	} {
		t.Run("wire-only/"+tc.name, func(t *testing.T) { wantVersionAccepted(t, postsNoTS(strField("c")), postsNoTS(tc.v2)) })
	}
}

// An index declared by only one version is additive, not a conflict, the
// same rule that lets one version add a column.
func TestVersionConflict_IndexOnlyInOneVersionIsAdditive(t *testing.T) {
	wantVersionAccepted(t, postsNoTS(strField("title")), entity.EntityConfig{Table: "posts", Fields: baseFields(), Indices: []entity.Index{{Name: "idx_only_v2", Columns: []string{"title"}}}}.WithTimestamps(false))
}

// sharedColumnApp mounts, at /v1 and /v2 alike, posts whose comments and likes
// both use post_id, and a tree whose children and parent both use parent_id.
func sharedColumnApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	cfg := func(table string, fields []schema.Field, rels ...entity.Relation) entity.EntityConfig {
		return entity.EntityConfig{Table: table, Fields: fields, Relations: rels, Exposure: pubExp()}.WithTimestamps(false)
	}
	child := []schema.Field{strField("title"), {Name: "post_id", Type: schema.Relation, To: "posts"}}
	node := []schema.Field{strField("title"), {Name: "parent_id", Type: schema.Relation, To: "nodes"}}
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	for _, v := range []string{"/v1", "/v2"} {
		g := app.Group(v)
		app.GroupEntity(g, "posts", cfg("posts", baseFields(), entity.HasMany("comments", "comments", "post_id"), entity.HasMany("likes", "likes", "post_id")))
		app.GroupEntity(g, "comments", cfg("comments", child, entity.BelongsTo("post", "posts", "post_id")))
		app.GroupEntity(g, "likes", cfg("likes", child, entity.BelongsTo("post", "posts", "post_id")))
		app.GroupEntity(g, "nodes", cfg("nodes", node, entity.HasMany("children", "nodes", "parent_id"), entity.BelongsTo("parent", "nodes", "parent_id")))
	}
	mustAutoMigrate(t, db, app)
	return app
}

// A has_many names a column of the child table, so two relations naming one
// column are not one relation: an entity that has both registers at two
// versions, migrates, and reads each of them at each version.
func TestVersionsShareRelationsNamingOneColumn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := sharedColumnApp(t, db)
		post := relID(t, app, "/v1/posts", map[string]any{"title": "p"})
		relDo(t, app, "", "POST", "/v1/comments", map[string]any{"title": "c", "post_id": post})
		relDo(t, app, "", "POST", "/v2/likes", map[string]any{"title": "l", "post_id": post})
		root := relID(t, app, "/v1/nodes", map[string]any{"title": "root"})
		leaf := relID(t, app, "/v2/nodes", map[string]any{"title": "leaf", "parent_id": root})
		checkTruef(t, serveKeyedAs(t, app, "", "POST", "/v1/nodes", map[string]any{"title": "x", "parent_id": "none"}).Code >= 400, "missing parent FK accepted")
		for _, v := range []string{"/v1", "/v2"} {
			for _, r := range [][3]string{{"/posts/" + post, "comments", "c"}, {"/posts/" + post, "likes", "l"}, {"/nodes/" + root, "children", "leaf"}} {
				wantRelList(t, relField(relDo(t, app, "", "GET", v+r[0]+"?include="+r[1], nil), r[1]), "title", r[2])
			}
			checkAnyEq(t, relField(relDo(t, app, "", "GET", v+"/nodes/"+leaf+"?include=parent", nil), "parent", "title"), "root")
		}
	})
}

// Two versions still have to agree on what one owned column references, under
// whatever name each gives the relation.
func TestVersionsAgreeOnAnOwnedColumn(t *testing.T) {
	cfg := func(rels ...entity.Relation) entity.EntityConfig {
		return entity.EntityConfig{Table: "posts", Fields: strFields("title", "owner_id"), Relations: rels}.WithTimestamps(false)
	}
	replies := entity.HasMany("replies", "replies", "owner_id")
	unnamed := cfg(entity.ManyToMany("", "tags", "post_tags", "post_id", "tag_id"), entity.ManyToMany("", "users", "post_users", "post_id", "user_id"))
	wantVersionAccepted(t, unnamed, unnamed)
	wantVersionConflict(t, cfg(replies, entity.BelongsTo("owner", "users", "owner_id")), cfg(replies, entity.BelongsTo("team", "teams", "owner_id")))
}

// TestMultiVersionMigrate_UnionAddsV2Column proves Rule 1: a column only v2
// declares is created at boot because migrate builds the table schema from
// the union of every version's fields. Without the union, the column would
// never be created and v2's CRUD would hit a runtime SQL error.
func TestMultiVersionMigrate_UnionAddsV2Column(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.GroupEntity(app.Group("/api/v1", routegroup.WithMCPNamespace("v1")), "posts", postsNoTS(reqStr("title")))
		app.GroupEntity(app.Group("/api/v2", routegroup.WithMCPNamespace("v2")), "posts", postsNoTS(reqStr("title"), schema.Field{Name: "summary", Type: schema.Text}))
		mustAutoMigrate(t, db, app)
		live, err := migrate.ReadLiveColumns(context.Background(), db, "posts", dialect)
		mustf(t, err, "read live columns")
		checkMapKey(t, live, "summary")
		checkMapKey(t, live, "title")
	})
}

// TestMultiVersionMigrate_ConflictingColumnType proves Rule 2: two versions
// declaring the same column with incompatible physical definitions panic at
// registration, not at migrate time, with a message naming the entity,
// the table, the column, and both versions.
func TestMultiVersionMigrate_ConflictingColumnType(t *testing.T) {
	wantVersionConflict(t, postsNoTS(strField("summary")), postsNoTS(intField("summary")), "posts", "summary", "/api/v1", "/api/v2", "share one table")
}

// TestMultiVersionMigrate_ConflictingNullability proves that a nullability
// difference (Required) is a conflict, since NOT NULL is a physical constraint.
func TestMultiVersionMigrate_ConflictingNullability(t *testing.T) {
	wantVersionConflict(t, postsNoTS(strField("title")), postsNoTS(reqStr("title")), "title")
}

// TestMultiVersionMigrate_WireOnlyDifferencesRegisterFine proves that
// differences in Hidden, WireName, and field ordering are NOT conflicts.
// They are wire-level concerns that never reach the DDL. Both versions
// register without error and the shared table is migrated once.
func TestMultiVersionMigrate_WireOnlyDifferencesRegisterFine(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.GroupEntity(app.Group("/api/v1", routegroup.WithMCPNamespace("v1")), "posts", postsNoTS(reqStr("title"), schema.Field{Name: "body", Type: schema.Text, Hidden: true}))
		app.GroupEntity(app.Group("/api/v2", routegroup.WithMCPNamespace("v2")), "posts", postsNoTS(schema.Field{Name: "body", Type: schema.Text, WireName: "content"}, reqStr("title")))
		mustAutoMigrate(t, db, app)
		live, err := migrate.ReadLiveColumns(context.Background(), db, "posts", dialect)
		mustf(t, err, "read live columns")
		for _, col := range []string{"id", "title", "body"} {
			checkMapKey(t, live, col)
		}
	})
}

// TestMultiVersionMigrate_MigratesTableOnce proves the shared table is
// migrated exactly once, not once per version. We register two versions
// and confirm auto-migrate does not error on a duplicate CREATE TABLE or
// duplicate ADD COLUMN (which would happen if each version were migrated
// independently against the same table).
func TestMultiVersionMigrate_MigratesTableOnce(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, cfg := newSQLApp(t, db, WithoutDefaultMiddleware()), postsNoTS(strField("title"))
		app.GroupEntity(app.Group("/api/v1", routegroup.WithMCPNamespace("v1")), "posts", cfg)
		app.GroupEntity(app.Group("/api/v2", routegroup.WithMCPNamespace("v2")), "posts", cfg)
		mustAutoMigrate(t, db, app)
		mustAutoMigrate(t, db, app)
	})
}

// TestMultiVersionConflict_VersionedVsUnversioned proves the conflict check
// also fires when one version is registered via App.Entity (Version == "")
// and another via GroupEntity, both share the table when the name matches.
func TestMultiVersionConflict_VersionedVsUnversioned(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Entity("posts", postsNoTS(strField("title")))
	mustPanicContains(t, "title", func() { app.GroupEntity(app.Group("/api/v2"), "posts", postsNoTS(intField("title"))) })
}

// Two entities with DIFFERENT names but the SAME Table also share one DB
// table, so an incompatible column between them has exactly the same
// consequence as between two versions of one name: migrate emits DDL for the
// table twice and the surviving schema depends on map iteration order.
//
// This is the "distinct names, shared table" shape, the workaround people
// reached for before the registry became version-aware, so it stays reachable
// and has to be caught by the same rule.
func TestSharedTableConflict_DifferentNames(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Entity("posts", postsNoTS(strField("title")))
	msg := fmt.Sprint(mustPanic(t, func() { app.Entity("postsLegacy", postsNoTS(intField("title"))) }))
	checkContains(t, msg, "title")
	checkContains(t, msg, "posts")
}

// The benign side of the same rule: distinct names on distinct tables that
// happen to share a column name are unrelated and must register cleanly.
func TestSharedTableConflict_DistinctTablesUnaffected(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Entity("posts", postsNoTS(strField("title")))
	app.Entity("notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{intField("title")}}.WithTimestamps(false))
}

// Same entity name registered into two different groups (different versions)
// must NOT panic, that's the feature this work enables.
func TestMultiVersionSameNameNoPanic(t *testing.T) {
	app, cfg := NewApp(WithoutDefaultMiddleware()), entity.EntityConfig{Fields: strFields("title"), Exposure: noCRUDExp()}
	groupTwoVersions(app, cfg, cfg)
	wantErr(t, err2(app.Registry.Get("posts")), "expected ambiguity error")
	for _, ver := range []string{"/api/v1", "/api/v2"} {
		e, err := app.Registry.GetVersioned("posts", ver)
		must(t, err)
		checkEq(t, e.Version, ver)
	}
	checkEq(t, countEntityVersions(app.Registry, "posts"), 2)
}

// Two versions of the same entity with distinct MCP namespaces register
// non-colliding tools.
func TestMultiVersionMCPNamespacing(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		cfg := entity.EntityConfig{Table: "posts", Fields: strFields("title"), Exposure: &entity.ExposureConfig{MCP: true}}.WithTimestamps(false)
		app.GroupEntity(app.Group("/api/v1", routegroup.WithMCPNamespace("v1")), "posts", cfg)
		app.GroupEntity(app.Group("/api/v2", routegroup.WithMCPNamespace("v2")), "posts", cfg)
		tools := map[string]bool{}
		for _, tl := range app.MCP.ListTools() {
			tools[tl.Name] = true
		}
		for _, want := range []string{"v1.posts.list", "v1.posts.get", "v1.posts.create", "v2.posts.list", "v2.posts.get", "v2.posts.create"} {
			checkTruef(t, tools[want], "missing MCP tool %q", want)
		}
	})
}

// Version-aware OpenAPI: two versions of the same entity produce distinct
// paths, non-colliding schema component names, and per-version tags.
func TestVersionedOpenAPI(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.GroupEntity(app.Group("/api/v1", routegroup.WithOpenAPITag("v1")), "posts", entity.EntityConfig{Table: "posts", Fields: strFields("title")})
	app.GroupEntity(app.Group("/api/v2", routegroup.WithOpenAPITag("v2")), "posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{strField("title"), {Name: "summary", Type: schema.Text}}})
	doc := openapipkg.EntityOpenAPI(app.Registry, "Test", "1.0.0", nil).Build()
	paths, _ := doc["paths"].(map[string]map[string]any)
	checkMapKey(t, paths, "/api/v1/posts")
	checkMapKey(t, paths, "/api/v2/posts")
	schemas, _ := doc["components"].(map[string]any)["schemas"].(map[string]map[string]any)
	checkMapKey(t, schemas, "posts_api_v1")
	checkMapKey(t, schemas, "posts_api_v2")
	tagNames := map[string]bool{}
	for _, tm := range doc["tags"].([]map[string]any) {
		if n, ok := tm["name"].(string); ok {
			tagNames[n] = true
		}
	}
	checkTrue(t, tagNames["v1"] && tagNames["v2"], "missing v1/v2 tags")
}

// CrudHandlerForEntity is the versioned counterpart of CrudHandler(name):
// name lookup is ambiguous once two versions exist, so callers that already
// hold the entity must be able to reach ITS handler, not a representative's.
// Each version's handler has to carry its own BasePath, or MCP dispatch and
// anything else deriving a URL addresses the wrong mount point.
func TestMultiVersionCrudHandlerForEntity(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, cfg := newSQLApp(t, db, WithoutDefaultMiddleware()), postsNoTS(strField("title"))
		groupTwoVersions(app, cfg, cfg)
		for _, ver := range []string{"/api/v1", "/api/v2"} {
			ent, err := app.Registry.GetVersioned("posts", ver)
			must(t, err)
			ch, err := app.CrudHandlerForEntity(ent)
			must(t, err)
			checkEq(t, ch.BasePath, ver)
		}
		checkErr(t, err2(app.CrudHandler("posts")), "ambiguous CrudHandler")
		checkErr(t, err2(app.CrudHandlerForEntity(entity.Define("ghost", entity.EntityConfig{Table: "ghost", Fields: strFields("x")}.WithTimestamps(false)))), "unregistered entity")
	})
}

// TestUnion_RejectsSameNameDifferentTable (F5): two versions of one entity
// name MUST share one physical table. Registering /api/v1/posts on table
// "posts_v1" and /api/v2/posts on table "posts_v2" would make the name-union
// keep only the lex-first table and never create the other, every v2 request
// then hits a missing table.
func TestUnion_RejectsSameNameDifferentTable(t *testing.T) {
	wantVersionConflict(t, entity.EntityConfig{Table: "posts_v1", Fields: strFields("title")}.WithTimestamps(false), entity.EntityConfig{Table: "posts_v2", Fields: strFields("title")}.WithTimestamps(false))
}

// TestUnion_RejectsVersionExclusiveRequired (F6): a Required-no-default column
// added in v2 but absent in v1 creates a NOT NULL column the older version can
// never supply, every complete POST /api/v1/posts is rejected by the DB.
func TestUnion_RejectsVersionExclusiveRequired(t *testing.T) {
	wantVersionConflict(t, postsNoTS(reqStr("title")), postsNoTS(reqStr("title"), schema.Field{Name: "summary", Type: schema.Text, Required: true}), "summary")
}

// Two entities on tables that differ only by case share one physical
// table: AutoMigrate writes the name unquoted, so Postgres and SQLite fold
// both to widgets. The exact-match table compare skipped them, and the
// second entity reused the first one's VARCHAR(10) (2026-10-27 S8).
func TestUnion_FoldsTableCase(t *testing.T) {
	for _, tables := range [][2]string{{"widgets", "Widgets"}, {"Widgets", "widgets"}} {
		t.Run(tables[0]+"_then_"+tables[1], func(t *testing.T) {
			app := NewApp(WithoutDefaultMiddleware())
			app.Entity("widgets", entity.EntityConfig{Table: tables[0], Fields: []schema.Field{{Name: "title", Type: schema.String, Max: new(10.0)}}}.WithTimestamps(false))
			mustPanicContains(t, "title", func() {
				app.Entity("legacyWidgets", entity.EntityConfig{Table: tables[1], Fields: []schema.Field{{Name: "title", Type: schema.String, Max: new(200.0)}}}.WithTimestamps(false))
			})
		})
	}
}

// TestUnion_RejectsConflictingStringMax (F7): String.Max selects VARCHAR(n),
// which is DDL, not validation. v1 title Max 100 and v2 title Max 200 must
// conflict, otherwise the lex-first width wins and a valid v2 request longer
// than that width fails at Postgres.
func TestUnion_RejectsConflictingStringMax(t *testing.T) {
	wantVersionConflict(t, postsNoTS(schema.Field{Name: "title", Type: schema.String, Max: new(100.0)}), postsNoTS(schema.Field{Name: "title", Type: schema.String, Max: new(200.0)}), "title")
}

// TestUnion_RejectsConflictingNamedIndex (F8): a named index on the shared
// table must be identical across versions. v1 declares idx_posts_slug
// non-unique, v2 declares it UNIQUE, the merge would keep the first and
// silently violate v2's declared invariant.
func TestUnion_RejectsConflictingNamedIndex(t *testing.T) {
	wantVersionConflict(t,
		entity.EntityConfig{Table: "posts", Fields: strFields("slug"), Indices: []entity.Index{{Name: "idx_posts_slug", Columns: []string{"slug"}}}}.WithTimestamps(false),
		entity.EntityConfig{Table: "posts", Fields: strFields("slug"), Indices: []entity.Index{{Name: "idx_posts_slug", Columns: []string{"slug"}, Unique: true}}}.WithTimestamps(false),
		"idx_posts_slug",
	)
}

// TestUnion_RejectsConflictingForeignKey (F9): a foreign-key column must
// reference the same target across versions. v1 points owner_id at users, v2
// at teams, the DDL would reference whichever the merge saw first, silently
// mis-typing the other version's relation.
func TestUnion_RejectsConflictingForeignKey(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Entity("users", entity.EntityConfig{Table: "users", Fields: strFields("id")}.WithTimestamps(false))
	app.Entity("teams", entity.EntityConfig{Table: "teams", Fields: strFields("id")}.WithTimestamps(false))
	app.GroupEntity(app.Group("/api/v1"), "posts", entity.EntityConfig{Table: "posts", Fields: strFields("owner_id"), Relations: []entity.Relation{entity.BelongsTo("author", "users", "owner_id")}}.WithTimestamps(false))
	mustPanicContains(t, "owner_id", func() {
		app.GroupEntity(app.Group("/api/v2"), "posts", entity.EntityConfig{Table: "posts", Fields: strFields("owner_id"), Relations: []entity.Relation{entity.BelongsTo("author", "teams", "owner_id")}}.WithTimestamps(false))
	})
}

// TestUnion_RejectsMixedManagedUnmanaged (F10): versions of one entity name
// must agree on managed/unmanaged. An unmanaged representative suppresses
// migration for the whole union, so a managed version's columns would never
// be created.
func TestUnion_RejectsMixedManagedUnmanaged(t *testing.T) {
	wantVersionConflict(t, entity.EntityConfig{Table: "posts", Unmanaged: true, Fields: strFields("title")}.WithTimestamps(false), postsNoTS(strField("title")), "managed")
}

// TestUnion_RejectsMismatchedRowScopes (F12): MultiTenant, OwnerField and
// SoftDelete decide WHICH ROWS of the shared table a request may see or
// destroy, and each is enforced per-version at query time. An unscoped version
// beside a scoped one is a read of every tenant's (or every user's) rows
// through the weaker prefix; a hard-delete version physically removes rows the
// soft-delete version expects to be able to restore.
//
// Asserted at the Registry rather than through GroupEntity: Register is where
// checkVersionCompat runs, and the error carries more than the panic text.
func TestUnion_RejectsMismatchedRowScopes(t *testing.T) {
	titleOnly := strFields("title")
	withOwner := []schema.Field{strField("title"), {Name: "owner_id", Type: schema.String, Hidden: true}}
	for _, tc := range []struct {
		name, want string
		v1, v2     entity.EntityConfig
	}{
		{"tenant-scoped beside unscoped", "tenant scoping", entity.EntityConfig{Fields: titleOnly}, entity.EntityConfig{Fields: titleOnly, Scope: &entity.ScopeConfig{MultiTenant: true}}},
		{"soft-delete beside hard-delete", "delete semantics", entity.EntityConfig{Fields: titleOnly}, entity.EntityConfig{Fields: titleOnly, Scope: &entity.ScopeConfig{SoftDelete: true}}},
		{"owner-scoped beside unscoped", "owner scoping", entity.EntityConfig{Fields: withOwner}, entity.EntityConfig{Fields: withOwner, Scope: &entity.ScopeConfig{OwnerField: "owner_id"}}},
	} {
		t.Run(tc.name, func(t *testing.T) { wantErrContains(t, regTwoVersions(t, tc.v1, tc.v2), tc.want) })
	}
}

// The mirror of F12: versions that AGREE on all three still register.
func TestUnion_AcceptsMatchingRowScopes(t *testing.T) {
	cfg := entity.EntityConfig{Fields: []schema.Field{strField("title"), {Name: "owner_id", Type: schema.String, Hidden: true}}, Scope: &entity.ScopeConfig{MultiTenant: true, OwnerField: "owner_id", SoftDelete: true}}
	must(t, regTwoVersions(t, cfg, cfg))
}

// BenchmarkAppReader is one App.Reader per read, as a live sync makes one:
// a Get of one row and a 20-row List.
func BenchmarkAppReader(b *testing.B) {
	app, user, id := benchLedger(b)
	b.Run("get", func(b *testing.B) { benchRead(b, app, user, func(r *crud.Reader) error { return err2(r.Get(id)) }) })
	b.Run("list", func(b *testing.B) {
		benchRead(b, app, user, func(r *crud.Reader) error { return err2(r.List(crud.ListOptions{Limit: 20})) })
	})
}

// benchLedger is an app with 20 ledger rows, a signed-in caller and the
// last row's id.
func benchLedger(b *testing.B) (*App, context.Context, string) {
	b.Helper()
	db := sqltest.OpenMemory(b)
	app := sqlTestApp(b, db, "ledger", entity.EntityConfig{Table: "ledger", Fields: strFields("title")})
	mustAutoMigrate(b, db, app)
	user := handler.SetUser(context.Background(), &a2aTestUser{id: "u-alice"})
	var id string
	for range 20 {
		row, err := app.MustCrudHandler("ledger").CreateOne(user, map[string]any{"title": "t"})
		must(b, err)
		id, _ = row["id"].(string)
	}
	return app, user, id
}

// benchRead runs read through a new App.Reader of ledger per iteration.
func benchRead(b *testing.B, app *App, user context.Context, read func(*crud.Reader) error) {
	b.ReportAllocs()
	for b.Loop() {
		r, err := app.Reader(user, "ledger")
		must(b, err)
		must(b, read(r))
	}
}

// App.Reader reads an entity with CRUD off and Exposure.Reader under the gates its routes
// would run, reads through an App.InTx transaction, and projects the
// entity's events, while App.ProjectEvent keeps refusing that entity.
func TestAppReaderReadsAHeadlessEntity(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app := sqlTestApp(t, db, "ledger", entity.EntityConfig{Table: "ledger", Fields: strFields("title"), Exposure: &entity.ExposureConfig{CRUD: new(false), Reader: true}})
	mustAutoMigrate(t, db, app)
	user := handler.SetUser(context.Background(), &a2aTestUser{id: "u-alice"})
	anon, err := app.Reader(context.Background(), "ledger")
	must(t, err)
	checkErrIs(t, err2(anon.List(crud.ListOptions{})), crud.ErrForbidden)
	id := createAndRollBack(t, app, user)
	r, err := app.Reader(user, "ledger")
	must(t, err)
	checkTruef(t, crud.IsNotFound(err2(r.Get(id))), "Get after rollback should be not found")
	ev := event.Event{Type: event.EntityCreated, Data: map[string]any{event.DataKeyEntity: "ledger", "record": map[string]any{"id": "1", "title": "t"}}}
	_, ok := app.ProjectEvent(user, ev)
	checkFalse(t, ok, "App.ProjectEvent projected CRUD-off entity")
	_, ok = r.ProjectEvent(ev)
	checkTrue(t, ok, "Reader.ProjectEvent refused headless entity")
	_, ok = anon.ProjectEvent(ev)
	checkFalse(t, ok, "Reader.ProjectEvent projected for anonymous caller")
	checkErr(t, err2(app.Reader(user, "nope")), "unregistered entity")
	checkErr(t, err2(NewApp(WithoutDefaultMiddleware()).Reader(user, "ledger")), "no database")
}

// createAndRollBack creates a ledger row inside App.InTx, checks a Reader
// made in the transaction sees it, rolls back and returns its id.
func createAndRollBack(t *testing.T, app *App, user context.Context) string {
	t.Helper()
	var id string
	errRollback := errors.New("roll back")
	err := app.InTx(user, func(ctx context.Context, _ *sql.Tx) error {
		row, err := app.MustCrudHandler("ledger").CreateOne(ctx, map[string]any{"title": "pending"})
		if err != nil {
			return err
		}
		id, _ = row["id"].(string)
		r, err := app.Reader(ctx, "ledger")
		if err != nil {
			return err
		}
		wantNoErrf(t, err2(r.Get(id)), "Get inside tx")
		n, err := r.Count(crud.ListOptions{})
		checkTruef(t, err == nil && n == 1, "Count inside tx = %d, %v", n, err)
		return errRollback
	})
	wantErrIs(t, err, errRollback)
	return id
}

// App.Reader wires one read handler per registered entity however often it
// is called, and a hook registered after the first Reader still runs.
func TestAppReaderWiresOneHandlerPerEntity(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	for _, name := range []string{"ledger", "notes"} {
		app.Entity(name, entity.EntityConfig{Table: name, Fields: strFields("title")})
	}
	mustAutoMigrate(t, db, app)
	user := handler.SetUser(context.Background(), &a2aTestUser{id: "u-alice"})
	must(t, err2(app.MustCrudHandler("ledger").CreateOne(user, map[string]any{"title": "open"})))
	readLedger := func() int {
		t.Helper()
		r, err := app.Reader(user, "ledger")
		must(t, err)
		n, err := r.Count(crud.ListOptions{})
		must(t, err)
		return n
	}
	wantEq(t, readLedger(), 1)
	app.HookRegistry("ledger").RegisterHook(hook.BeforeList, afterListHook(func(p *hook.ListPayload) {
		p.Where = append(p.Where, hook.WhereClause{SQL: "title <> $1", Args: []any{"open"}})
	}))
	checkEq(t, readLedger(), 0)
	checkEq(t, readHandlersAfter(t, app, user, 50), 2)
}

// readHandlersAfter makes n Readers of each of ledger and notes and counts
// the read handlers app then holds.
func readHandlersAfter(t *testing.T, app *App, user context.Context, n int) int {
	t.Helper()
	for range n {
		for _, name := range []string{"ledger", "notes"} {
			must(t, err2(app.Reader(user, name)))
		}
	}
	app.readHandlersMu.RLock()
	defer app.readHandlersMu.RUnlock()
	return len(app.readHandlers)
}

// App.Reader refuses an entity whose CRUD routes mount in a route group,
// because the group's access and middleware run only on a request; the
// same entity registered with App.Entity, or grouped with CRUD off and
// Exposure.Reader, reads.
func TestAppReaderRefusesGroupMountedEntity(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	admin := app.Group("/admin")
	app.GroupEntity(admin, "audit_notes", entity.EntityConfig{Fields: strFields("body")}.WithTimestamps(false))
	app.GroupEntity(admin, "drafts", entity.EntityConfig{Fields: strFields("body"), Exposure: &entity.ExposureConfig{CRUD: new(false), Reader: true}}.WithTimestamps(false))
	app.Entity("notes", entity.EntityConfig{Fields: strFields("body")}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	user := handler.SetUser(context.Background(), &a2aTestUser{id: "u-alice"})
	checkErr(t, err2(app.Reader(user, "audit_notes")), "SECURITY: read group-mounted entity")
	for _, name := range []string{"drafts", "notes"} {
		r, err := app.Reader(user, name)
		if err == nil {
			_, err = r.List(crud.ListOptions{})
		}
		wantNoErrf(t, err, "App.Reader(%q)", name)
	}
}

func TestViewEventsUsesAppBus(t *testing.T) {
	app := newSQLApp(t, memDB(t), WithoutDefaultMiddleware())
	app.View(activeUsersView())
	ctx, cancel := context.WithCancel(handler.SetUser(context.Background(), "u1"))
	cancel()
	rec := serveReq(t, app.Router(), http.MethodGet, "/active_users/_events", nil, withReqCtx(ctx))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Header().Get("Content-Type"), "text/event-stream")
}
