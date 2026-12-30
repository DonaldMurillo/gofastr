package render_test

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/kiln/render"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestRenderNodeDiv(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind:  "div",
		Props: map[string]any{"id": "main", "class": "container"},
	})
	want := `<div id="main"></div>`
	if string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRenderNodeHeading(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind:  "heading",
		Props: map[string]any{"level": float64(2), "text": "Hello"},
	})
	if !strings.HasPrefix(string(got), "<h2") || !strings.Contains(string(got), "Hello") {
		t.Errorf("heading render = %q", got)
	}
}

func TestRenderNodeText(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind:  "text",
		Props: map[string]any{"value": "<script>alert(1)</script>"},
	})
	if strings.Contains(string(got), "<script>") {
		t.Errorf("text must escape: %q", got)
	}
	if !strings.Contains(string(got), "&lt;script&gt;") {
		t.Errorf("text not escaped: %q", got)
	}
}

func TestRenderNodeButton(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind:  "button",
		Props: map[string]any{"label": "Save", "id": "save-btn"},
	})
	if !strings.Contains(string(got), `<button`) || !strings.Contains(string(got), "Save") {
		t.Errorf("button render = %q", got)
	}
}

func TestRenderNodeLink(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind:  "link",
		Props: map[string]any{"href": "/posts", "text": "Posts"},
	})
	if !strings.Contains(string(got), `<a `) || !strings.Contains(string(got), `href="/posts"`) {
		t.Errorf("link render = %q", got)
	}
}

func TestRenderNodeImage(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind:  "image",
		Props: map[string]any{"src": "/cat.png", "alt": "a cat"},
	})
	if !strings.Contains(string(got), `<img`) || !strings.Contains(string(got), `src="/cat.png"`) {
		t.Errorf("image render = %q", got)
	}
}

func TestRenderNodeListUnordered(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind: "list",
		Children: []world.Node{
			{Kind: "text", Props: map[string]any{"value": "a"}},
			{Kind: "text", Props: map[string]any{"value": "b"}},
		},
	})
	s := string(got)
	if !strings.HasPrefix(s, "<ul") {
		t.Errorf("list should default to <ul>: %q", s)
	}
	if strings.Count(s, "<li") != 2 {
		t.Errorf("expected 2 <li…>: %q", s)
	}
}

func TestRenderNodeListOrdered(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind:  "list",
		Props: map[string]any{"ordered": true},
		Children: []world.Node{
			{Kind: "text", Props: map[string]any{"value": "a"}},
		},
	})
	if !strings.HasPrefix(string(got), "<ol") {
		t.Errorf("ordered list should be <ol>: %q", got)
	}
}

func TestRenderNodeChildren(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind: "div",
		Children: []world.Node{
			{Kind: "heading", Props: map[string]any{"level": float64(1), "text": "Title"}},
			{Kind: "paragraph", Children: []world.Node{
				{Kind: "text", Props: map[string]any{"value": "body"}},
			}},
		},
	})
	s := string(got)
	if !strings.Contains(s, "<h1") || !strings.Contains(s, "Title") {
		t.Errorf("missing heading: %q", s)
	}
	if !strings.Contains(s, "<p>") || !strings.Contains(s, "body") {
		t.Errorf("missing paragraph: %q", s)
	}
}

func TestRenderNodeUnknownKind(t *testing.T) {
	got := render.RenderNode(world.Node{Kind: "unknown_kind"})
	if !strings.Contains(string(got), "unknown_kind") {
		t.Errorf("unknown kind should leave a trace: %q", got)
	}
}

func TestRenderNodeAttrsEscape(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind:  "div",
		Props: map[string]any{"class": `evil"onclick="alert(1)`},
	})
	if strings.Contains(string(got), `onclick="alert(1)`) {
		t.Errorf("attrs not escaped: %q", got)
	}
}

// Strict CSP rejects inline style="…" and on*="…" handlers. The
// renderer drops those props server-side so a legacy journal cannot
// poison the page. Typed design-system kinds own styling.
func TestRenderNodeDropsDangerousAttrs(t *testing.T) {
	cases := []struct {
		name string
		prop string
		val  any
	}{
		{"style", "style", "color:red;background:#000"},
		{"onclick", "onclick", "alert(1)"},
		{"onerror", "onerror", "alert(2)"},
		{"onmouseover", "onmouseover", "evil()"},
		{"srcdoc", "srcdoc", "<script>alert(3)</script>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := render.RenderNode(world.Node{
				Kind:  "section",
				Props: map[string]any{"id": "x", tc.prop: tc.val},
			})
			s := string(got)
			if strings.Contains(s, tc.prop+"=") {
				t.Errorf("dangerous attr %q leaked into output: %s", tc.prop, s)
			}
			// id should still pass through.
			if !strings.Contains(s, `id="x"`) {
				t.Errorf("safe attr id was unexpectedly dropped: %s", s)
			}
		})
	}
}

// Agent-authored class names would create a second styling surface. Kiln
// strips them from legacy worlds; current protocol calls reject them.
func TestRenderNodeDropsClassProp(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind:  "section",
		Props: map[string]any{"class": "kiln-section kiln-section-soft"},
	})
	if strings.Contains(string(got), `kiln-section`) {
		t.Errorf("class prop should be design-system-owned: %q", got)
	}
}

func TestRenderNodeUsesDesignSystemCard(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind: "card", Props: map[string]any{"heading": "Current", "variant": "outlined"},
		Children: []world.Node{{Kind: "paragraph", Props: map[string]any{"text": "Built from framework/ui"}}},
	})
	s := string(got)
	if !strings.Contains(s, `data-cui-comp="ui-card"`) || !strings.Contains(s, "Built from framework/ui") {
		t.Fatalf("card did not use current design-system component: %q", s)
	}
}

// TestLinkButtonUnknownVariantPrimary pins the site default: a
// link_button whose variant string is empty or unrecognised still
// renders the primary button.
func TestLinkButtonUnknownVariantPrimary(t *testing.T) {
	for _, variant := range []string{"", "bogus"} {
		got := render.RenderNode(world.Node{
			Kind:  "link_button",
			Props: map[string]any{"label": "Open", "href": "/x", "variant": variant},
		})
		if !strings.Contains(string(got), "fui-button--primary") {
			t.Errorf("variant %q must render the primary button: %q", variant, got)
		}
	}
}

// TestRawNodeDoesNotEmitUnescapedHTML asserts a `raw` node in untrusted IR
// (an agent-authored world.Node tree carries arbitrary Kind values, with no
// whitelist) cannot inject live <script>. The strict CSP blocks inline
// script in the browser, but the IR must not be a raw-HTML sink either.
// (finding k-raw-1)
func TestRawNodeDoesNotEmitUnescapedHTML(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind:  "raw",
		Props: map[string]any{"value": "<script>alert(1)</script>"},
	})
	if strings.Contains(string(got), "<script>alert(1)</script>") {
		t.Errorf("raw node leaked unescaped HTML: %q", got)
	}
}

// Design-system kinds must render wherever they appear, including inside
// semantic leaf containers, the leaf branch must not hand the whole subtree
// to core noderender, whose vocabulary has no typed kinds.
func TestRenderNodeCardInsideDiv(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind: "div",
		Children: []world.Node{
			{Kind: "card", Props: map[string]any{"heading": "Revenue"}},
		},
	})
	s := string(got)
	if !strings.Contains(s, `data-cui-comp="ui-card"`) || !strings.Contains(s, "Revenue") {
		t.Fatalf("card inside div vanished: %q", s)
	}
	if strings.Contains(s, "unknown kind") {
		t.Fatalf("leaf subtree fell through to core noderender: %q", s)
	}
}

func TestRenderNodeLeafChildrenRenderOnce(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind: "div",
		Children: []world.Node{
			{Kind: "paragraph", Props: map[string]any{"text": "once"}},
		},
	})
	if n := strings.Count(string(got), "once"); n != 1 {
		t.Fatalf("leaf children rendered %d times, want 1: %q", n, got)
	}
}

func TestRenderNodeDropsNestedClassProp(t *testing.T) {
	got := render.RenderNode(world.Node{
		Kind: "div",
		Children: []world.Node{
			{Kind: "div", Props: map[string]any{"class": "kiln-rogue"}},
		},
	})
	if strings.Contains(string(got), "kiln-rogue") {
		t.Errorf("nested leaf kept agent-authored class: %q", got)
	}
}

func newTestApp(t *testing.T) (*framework.App, *sql.DB) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	return framework.NewApp(framework.WithDB(db)), db
}

func get(t *testing.T, h http.Handler, path string) (*http.Response, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

// An empty world registers no entity and leaves the app on the world's
// defaults: camelCase JSON, the "api" prefix, llm.md off.
func TestApplyEmptyWorld(t *testing.T) {
	app, _ := newTestApp(t)
	app.Config.APIPrefix = "stale"
	if err := render.Apply(app, world.New()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if n := len(app.Registry.All()); n != 0 {
		t.Errorf("empty world registered %d entities, want 0", n)
	}
	c := app.Config
	if c.JSONCase != framework.CaseCamel || c.APIPrefix != "api" || !c.NoLLMMD || c.DebugEndpoints {
		t.Errorf("config = {JSONCase:%q APIPrefix:%q NoLLMMD:%v DebugEndpoints:%v}, want {camelCase api true false}",
			c.JSONCase, c.APIPrefix, c.NoLLMMD, c.DebugEndpoints)
	}
}

func TestApplyAppConfig(t *testing.T) {
	app, _ := newTestApp(t)
	w := world.New()
	w.App.Name = "blog"
	w.App.JSONCase = "snake"
	w.App.DebugEndpoints = true
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if app.Config.Name != "blog" {
		t.Errorf("Name = %q, want blog", app.Config.Name)
	}
	if app.Config.JSONCase != framework.CaseSnake {
		t.Errorf("JSONCase = %q, want snake_case", app.Config.JSONCase)
	}
	if !app.Config.DebugEndpoints {
		t.Error("DebugEndpoints not propagated")
	}
}

func TestApplyEntityRegistersCRUDRoutes(t *testing.T) {
	app, db := newTestApp(t)
	w := world.New()
	w.Entities["posts"] = &world.Entity{
		Name: "posts",
		Fields: []world.Field{
			{Name: "title", Type: "string", Required: true},
			{Name: "body", Type: "text"},
		},
	}
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// Migrate the table so SELECT works against the freshly registered entity.
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	res, body := get(t, app.Router(), "/api/posts")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/posts status = %d, body = %q", res.StatusCode, body)
	}
	if !strings.Contains(body, "data") && !strings.HasPrefix(strings.TrimSpace(body), "[") {
		t.Errorf("GET /posts body unexpected: %q", body)
	}
}

func TestApplyEntityWithSeed(t *testing.T) {
	app, db := newTestApp(t)
	w := world.New()
	w.Entities["posts"] = &world.Entity{
		Name: "posts",
		Fields: []world.Field{
			{Name: "title", Type: "string", Required: true},
		},
	}
	w.Seeds = append(w.Seeds, &world.Seed{
		Entity: "posts",
		Rows:   []map[string]any{{"title": "hello"}, {"title": "world"}},
	})
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := render.ApplySeeds(db, w); err != nil {
		t.Fatalf("ApplySeeds: %v", err)
	}

	res, body := get(t, app.Router(), "/api/posts")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/posts status = %d, body = %q", res.StatusCode, body)
	}
	if !strings.Contains(body, "hello") || !strings.Contains(body, "world") {
		t.Errorf("seeded rows missing: %q", body)
	}
}

// A seed row's integer past 2^53, and a field default, arrive from the
// journal as a json.Number; each is stored as that integer, and the API
// serves it back with its digits.
func TestSeedKeepsBigIntegers(t *testing.T) {
	const exact = "9007199254740993"
	app, db := newTestApp(t)
	w := world.New()
	w.Entities["items"] = &world.Entity{Name: "items", Fields: []world.Field{
		{Name: "n", Type: "int"}, {Name: "m", Type: "int", Default: json.Number(exact)},
	}}
	w.Seeds = append(w.Seeds, &world.Seed{Entity: "items", Rows: []map[string]any{{"n": json.Number(exact)}}})
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := render.ApplySeeds(db, w); err != nil {
		t.Fatalf("ApplySeeds: %v", err)
	}
	var nKind, mKind string
	var n, m int64
	if err := db.QueryRow(`SELECT typeof(n), n, typeof(m), m FROM items`).Scan(&nKind, &n, &mKind, &m); err != nil {
		t.Fatal(err)
	}
	if nKind != "integer" || n != 9007199254740993 || mKind != "integer" || m != 9007199254740993 {
		t.Errorf("stored n = %s %d, m = %s %d, want integer %s for both", nKind, n, mKind, m, exact)
	}
	if _, body := get(t, app.Router(), "/api/items"); strings.Count(body, exact) != 2 {
		t.Errorf("GET /api/items = %s, want n and m %s", body, exact)
	}
}

func TestApplyPageRendersHTML(t *testing.T) {
	app, _ := newTestApp(t)
	w := world.New()
	w.Pages["/dashboard"] = &world.Page{
		Path:  "/dashboard",
		Title: "Dashboard",
		Type:  "page",
		Tree: world.Node{
			Kind: "div",
			Children: []world.Node{
				{Kind: "heading", Props: map[string]any{"level": float64(1), "text": "Welcome"}},
				{Kind: "paragraph", Children: []world.Node{
					{Kind: "text", Props: map[string]any{"value": "hi there"}},
				}},
			},
		},
	}
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	res, body := get(t, app.Router(), "/dashboard")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %q", res.StatusCode, body)
	}
	if !strings.Contains(body, "Welcome") || !strings.Contains(body, "hi there") {
		t.Errorf("page body missing expected content: %q", body)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	if !strings.Contains(body, "<!DOCTYPE html>") {
		t.Errorf("page should be wrapped in a full HTML document: %q", body)
	}
	if !strings.Contains(body, "/__gofastr/runtime.js") {
		t.Errorf("page should auto-inject the widget bootstrap script: %q", body)
	}
	// app.css arrives linked, or inline when the page's head fits the
	// first-paint budget.
	if !strings.Contains(body, "/__gofastr/app.css") && !strings.Contains(body, `<style id="cui-app-css">`) {
		t.Errorf("page should use the current UI host stylesheet: %q", body)
	}
	if strings.Contains(body, "/kiln/theme.css") || strings.Contains(body, "kiln-page") {
		t.Errorf("page should not use the removed bespoke Kiln page surface: %q", body)
	}
	if !strings.Contains(body, "Dashboard") {
		t.Errorf("page <title> should reflect page.Title: %q", body)
	}
}

func TestApplyPageAndEntityMayShareNameUnderAPIPrefix(t *testing.T) {
	app, _ := newTestApp(t)
	w := world.New()
	w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	w.Pages["/posts"] = &world.Page{Path: "/posts", Title: "Posts", Tree: world.Node{
		Kind: "page_header", Props: map[string]any{"title": "Posts"},
	}}
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	res, body := get(t, app.Router(), "/posts")
	if res.StatusCode != http.StatusOK || !strings.Contains(body, "Posts") {
		t.Fatalf("GET /posts status=%d body=%q", res.StatusCode, body)
	}
	res, _ = get(t, app.Router(), "/api/posts")
	if res.StatusCode == http.StatusNotFound {
		t.Fatal("entity CRUD route was not registered under /api")
	}
}

func TestApplyPageEscapesTitle(t *testing.T) {
	app, _ := newTestApp(t)
	w := world.New()
	w.Pages["/x"] = &world.Page{
		Path:  "/x",
		Title: `<script>alert(1)</script>`,
		Tree:  world.Node{Kind: "div"},
	}
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	_, body := get(t, app.Router(), "/x")
	if strings.Contains(body, "<script>alert(1)") {
		t.Errorf("title not escaped: %q", body)
	}
}

func TestApplyEntityFromJSONRoundTrip(t *testing.T) {
	// World.Entity must convert losslessly to framework.EntityDeclaration.
	app, _ := newTestApp(t)
	timestamps := true
	w := world.New()
	w.Entities["users"] = &world.Entity{
		Name:        "users",
		SoftDelete:  true,
		MultiTenant: true,
		Timestamps:  &timestamps,
		MCP:         true,
		Fields: []world.Field{
			{Name: "email", Type: "string", Required: true, Unique: true},
			{Name: "role", Type: "enum", Values: []string{"admin", "user"}, Default: "user"},
		},
	}
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got, err := app.Registry.Get("users")
	if err != nil || got == nil {
		t.Fatalf("entity not registered: %v", err)
	}
	if got.Config.Scope == nil || !got.Config.Scope.SoftDelete || !got.Config.Scope.MultiTenant {
		t.Fatalf("scope not converted to grouped config: %+v", got.Config.Scope)
	}
	if got.Config.Exposure == nil || !got.Config.Exposure.MCP || !got.Config.Exposure.Public {
		t.Fatalf("exposure not converted to grouped config: %+v", got.Config.Exposure)
	}
	if got.Config.Pagination == nil || got.Config.Timestamps == nil || !*got.Config.Timestamps {
		t.Fatalf("resolved config groups or timestamps missing: %+v", got.Config)
	}
}

// EntityDeclaration's custom JSON decoder accepts Kiln's versioned flat
// shape and moves those keys into the grouped declaration fields.
func TestWorldEntityMarshalsLikeDeclaration(t *testing.T) {
	w := &world.Entity{
		Name:   "posts",
		Fields: []world.Field{{Name: "title", Type: "string", Required: true}},
		MCP:    true,
	}
	buf, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decl framework.EntityDeclaration
	if err := json.Unmarshal(buf, &decl); err != nil {
		t.Fatalf("unmarshal as declaration: %v", err)
	}
	if decl.Name != "posts" || len(decl.Fields) != 1 || decl.Fields[0].Name != "title" {
		if decl.Exposure == nil || !decl.Exposure.MCP {
			t.Errorf("flat Kiln exposure did not normalize: %#v", decl.Exposure)
		}
		t.Errorf("declaration round-trip lost data: %#v", decl)
	}
}

func TestPageResponseHasStrictCSP(t *testing.T) {
	app, _ := newTestApp(t)
	w := world.New()
	w.Pages["/p"] = &world.Page{Path: "/p", Title: "P", Type: "page", Tree: world.Node{Kind: "div"}}
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	res, _ := get(t, app.Router(), "/p")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	csp := res.Header.Get("Content-Security-Policy")
	if csp == "" {
		t.Fatal("page response is missing Content-Security-Policy header")
	}
	if !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe-inline") {
		t.Errorf("CSP unexpected: %q", csp)
	}
}

func TestLayoutPropsMapToDesignSystemTokens(t *testing.T) {
	stack := func(prop, value string) string {
		return string(render.RenderNode(world.Node{Kind: "stack", Props: map[string]any{prop: value}}))
	}
	for value, want := range map[string]ui.Gap{"none": ui.GapNone, "xs": ui.GapXS, "sm": ui.GapSM, "md": ui.GapMD, "lg": ui.GapLG, "xl": ui.GapXL, "2xl": ui.Gap2XL, "huge": ui.GapMD} {
		if got := stack("gap", value); got != string(ui.Stack(ui.StackConfig{Gap: want, Align: ui.AlignStretch, Justify: ui.JustifyStart})) {
			t.Errorf("gap %q rendered %s", value, got)
		}
	}
	for value, want := range map[string]ui.Align{"start": ui.AlignStart, "center": ui.AlignCenter, "end": ui.AlignEnd, "baseline": ui.AlignBaseline, "sideways": ui.AlignStretch} {
		if got := stack("align", value); got != string(ui.Stack(ui.StackConfig{Gap: ui.GapMD, Align: want, Justify: ui.JustifyStart})) {
			t.Errorf("align %q rendered %s", value, got)
		}
	}
	for value, want := range map[string]ui.Justify{"center": ui.JustifyCenter, "end": ui.JustifyEnd, "between": ui.JustifyBetween, "around": ui.JustifyAround, "sideways": ui.JustifyStart} {
		if got := stack("justify", value); got != string(ui.Stack(ui.StackConfig{Gap: ui.GapMD, Align: ui.AlignStretch, Justify: want})) {
			t.Errorf("justify %q rendered %s", value, got)
		}
	}
	for value, want := range map[string]ui.StatusVariant{"success": ui.StatusSuccess, "warning": ui.StatusWarning, "danger": ui.StatusDanger, "neutral": ui.StatusNeutral, "loud": ui.StatusInfo} {
		got := render.RenderNode(world.Node{Kind: "callout", Props: map[string]any{"title": "T", "variant": value}})
		if got != ui.Callout(ui.CalloutConfig{Title: "T", Variant: want}, "") {
			t.Errorf("callout variant %q rendered %s", value, got)
		}
	}
	if stack("gap", "xs") == stack("gap", "xl") || stack("align", "start") == stack("align", "end") || stack("justify", "end") == stack("justify", "around") {
		t.Error("distinct layout values rendered the same markup")
	}
}

func TestEntityConfigCarriesRelationsIndicesAndAccess(t *testing.T) {
	e := &world.Entity{
		Name:   "posts",
		Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "author_id", Type: "uuid"}},
		Relations: []world.Relation{
			{Name: "author", To: "users", ForeignKey: "author_id"},
			{Name: "cover", Type: "Has_One", Entity: "images"},
			{Name: "comments", Type: "has_many", Entity: "comments"},
			{Name: "tags", Type: " many_to_many ", Entity: "tags", Through: "post_tags", LocalKey: "post_id", ForeignKeyTarget: "tag_id"},
		},
		Indices: []world.Index{{Name: "by_title", Columns: []string{"title"}, Unique: true}},
		Access:  &world.AccessDeclaration{Read: "public", Delete: "admin"},
	}
	cfg, err := render.EntityConfig(e)
	if err != nil {
		t.Fatalf("EntityConfig: %v", err)
	}
	want := []framework.Relation{
		{Type: framework.RelManyToOne, Name: "author", Entity: "users", ForeignKey: []string{"author_id"}},
		{Type: framework.RelHasOne, Name: "cover", Entity: "images"},
		{Type: framework.RelHasMany, Name: "comments", Entity: "comments"},
		{Type: framework.RelManyToMany, Name: "tags", Entity: "tags", Through: "post_tags", LocalKey: "post_id", ForeignKeyTarget: "tag_id"},
	}
	if !reflect.DeepEqual(cfg.Relations, want) {
		t.Errorf("relations = %+v\nwant %+v", cfg.Relations, want)
	}
	if len(cfg.Indices) != 1 || cfg.Indices[0].Name != "by_title" || !cfg.Indices[0].Unique || !reflect.DeepEqual(cfg.Indices[0].Columns, []string{"title"}) {
		t.Errorf("indices = %+v", cfg.Indices)
	}
	if got := cfg.Exposure.Access; got.Read != "public" || got.Delete != "admin" || got.Create != "" {
		t.Errorf("access = %+v", got)
	}
	e.Relations = []world.Relation{{Name: "x", Type: "sideways"}}
	if _, err := render.EntityConfig(e); err == nil || err.Error() != `unknown relation type "sideways"` {
		t.Errorf("unknown relation type: %v", err)
	}
}
