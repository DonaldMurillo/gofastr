package main

// Regression tests for the product site. Two styles:
//   - bare-function tests over the catalogs/renderers (fast, deterministic)
//   - HTTP tests that drive setupServer().Router() like a real client
//
// These lock in the audit fixes: the /__gofastr 401 (session cookie over
// http://localhost), the embedded-markdown docs system, single-suffix
// titles, per-example snippets + source links, the real-path copy, the
// honest component labels, the 404 path echo, and the code-block changes.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// newTestApp boots the site via setupServer and wires app.Shutdown
// into t.Cleanup. setupServer starts background goroutines (notably
// the live-dashboard metric ticker, which runs every 700ms and only
// stops when app.Shutdown fires the OnStop hooks). Without this
// cleanup every helper invocation leaks a live ticker goroutine that
// keeps mutating the shared demo state across tests. main() drives
// the same lifecycle via Start + signal-handler Shutdown.
func newTestApp(t *testing.T) *framework.App {
	t.Helper()
	app := setupServer()
	t.Cleanup(func() {
		_ = app.Shutdown(context.Background())
	})
	// Start does this on a served site: batteries (site search) add
	// their routes here.
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	return app
}

// serve runs one request through the site's router and returns the recorder.
func serve(t *testing.T, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	app := newTestApp(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, target, nil)
	req.Host = "localhost:8083" // loopback origin → dev session cookie
	app.Router().ServeHTTP(rec, req)
	return rec
}

func body(t *testing.T, target string) string {
	t.Helper()
	rec := serve(t, http.MethodGet, target)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: got %d, want 200", target, rec.Code)
	}
	return rec.Body.String()
}

// Kept serial: mutates package-level siteVersion.
func TestInstallTargetMatchesRenderedRelease(t *testing.T) {
	old := siteVersion
	t.Cleanup(func() { siteVersion = old })

	siteVersion = "0.39.1"
	if got := siteInstallTarget(); got != "v0.39.1" {
		t.Fatalf("release install target = %q, want v0.39.1", got)
	}
	home := string(heroSection())
	if !strings.Contains(home, "gofastr@v0.39.1") {
		t.Fatalf("release homepage did not pin its install command: %s", home)
	}

	siteVersion = "dev"
	if got := siteInstallTarget(); got != "main" {
		t.Fatalf("development install target = %q, want main", got)
	}
	if strings.Contains(string(heroSection()), "vdev") {
		t.Fatal("development status must never render malformed vdev")
	}
}

// ── Keystone: the /__gofastr session cookie must round-trip over http
// ── localhost, or every island RPC + the SSE stream 401s. ──────────────

func TestSessionCookieIsBrowserUsableOverLocalhost(t *testing.T) {
	t.Parallel()
	// We assert the cookie ATTRIBUTES, not a Go-client round-trip: Go's
	// net/http cookiejar (unlike a browser) will happily send a Secure
	// cookie over http://127.0.0.1, so a round-trip test passes even with
	// the bug. A real browser drops the Secure/__Host- cookie over plain
	// http://localhost, which was the 401-storm cause, so the guard is
	// "loopback http must mint a non-Secure, non-__Host- cookie".
	rec := serve(t, http.MethodGet, "/")
	set := rec.Header().Get("Set-Cookie")
	if !strings.Contains(set, "gofastr-session=") {
		t.Fatalf("loopback page should mint a session cookie; got %q", set)
	}
	if strings.Contains(set, "__Host-") || strings.Contains(set, "Secure") {
		t.Fatalf("loopback http cookie must not be Secure/__Host- (a browser won't return it → 401 storm): %q", set)
	}

	// The gate still holds: no cookie → 401 (not wide open).
	g := httptest.NewRecorder()
	greq := httptest.NewRequest(http.MethodGet, "/__gofastr/widgets?page=/", nil)
	greq.Host = "localhost:8083"
	newTestApp(t).Router().ServeHTTP(g, greq)
	if g.Code != http.StatusUnauthorized {
		t.Fatalf("widgets without cookie: got %d, want 401", g.Code)
	}
}

// ── Docs: catalog ↔ embedded markdown integrity (no dead doc pages). ────

func TestEveryDocSlugMapsToEmbeddedDoc(t *testing.T) {
	t.Parallel()
	for _, it := range docIntents {
		for _, d := range it.Docs {
			if _, err := docs.Get(d.Slug); err != nil {
				t.Errorf("doc card %q (%s) has no embedded doc %q.md: %v", d.Title, it.Title, d.Slug, err)
			}
		}
	}
}

// TestEveryEmbeddedDocIsInCatalog is the reverse of the check above: the
// /docs/ "Every doc · A–Z" section links every embedded doc to /docs/<slug>,
// but only catalog (docIntents) slugs get a registered route. An embedded doc
// missing from the catalog therefore renders a live A–Z link to a 404, the
// exact drift that shipped agent-ready.md without a /docs/agent-ready page.
func TestEveryEmbeddedDocIsInCatalog(t *testing.T) {
	t.Parallel()
	topics, err := docs.List()
	if err != nil {
		t.Fatalf("docs.List: %v", err)
	}
	for _, top := range topics {
		if top.Name == "README" { // the docs folder's own index, not a page
			continue
		}
		if _, _, ok := findDocEntry(top.Name); !ok {
			t.Errorf("embedded doc %q.md is not in docIntents — the A–Z index links %s but no route is registered (404)", top.Name, docPagePath(top.Name))
		}
	}
}

func TestDocCountMatchesCatalog(t *testing.T) {
	t.Parallel()
	n := 0
	for _, it := range docIntents {
		n += len(it.Docs)
	}
	if n != docCount() {
		t.Fatalf("docCount()=%d but catalog has %d", docCount(), n)
	}
	html := body(t, "/docs/")
	want := itoa(docCount()) + " docs · " + itoa(len(docIntents)) + " topics"
	if !strings.Contains(html, want) {
		t.Fatalf("/docs/ header should contain %q", want)
	}
}

func TestDocIndexCardsAreLinks(t *testing.T) {
	t.Parallel()
	html := between(body(t, "/docs/"), "<article", "</article>")
	for _, it := range docIntents {
		for _, d := range it.Docs {
			if !strings.Contains(html, `href="`+docPagePath(d.Slug)+`"`) {
				t.Errorf("/docs/ missing link to %s", docPagePath(d.Slug))
			}
		}
	}
}

func TestDocPageRendersEmbeddedMarkdown(t *testing.T) {
	t.Parallel()
	rec := serve(t, http.MethodGet, "/docs/entity-declarations")
	if rec.Code != http.StatusOK {
		t.Fatalf("/docs/entity-declarations: got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `data-cui-comp="ui-markdown"`) {
		t.Fatal("doc page should render markdown via ui.Markdown")
	}
}

func TestPhilosophyContentsResolve(t *testing.T) {
	t.Parallel()
	page := body(t, "/philosophy")
	for _, link := range []string{"/docs/runtime-contract#registered-behaviours", "/docs/plugin-platform#building-a-custom-ui-plugin"} {
		path, id, _ := strings.Cut(link, "#")
		if !strings.Contains(page, `href="`+link+`"`) || !strings.Contains(body(t, path), `id="`+id+`"`) {
			t.Errorf("missing extension guide link or destination %s", link)
		}
	}
	for _, id := range []string{"start-small", "building-applications", "owning-the-software-you-build", "running-on-small-hardware", "the-trade-offs"} {
		if !strings.Contains(page, `href="#`+id+`"`) || !strings.Contains(page, `id="`+id+`"`) {
			t.Errorf("missing heading or outline link for %s", id)
		}
	}
	for _, id := range []string{"progressive-complexity", "render-driven-progressive-hydration", "optional-layers", "agents-building-and-using-the-app", "keeping-the-application-understandable", "introducing-complexity-gradually", "why-go"} {
		if !strings.Contains(page, `id="`+id+`"`) {
			t.Errorf("lost existing bookmark #%s", id)
		}
	}
}

func TestGetStartedRailAnchorsResolve(t *testing.T) {
	t.Parallel()
	html := body(t, "/get-started")
	if !strings.Contains(html, `<nav aria-label="On this page"`) || strings.Contains(html, `>Step 01<`) {
		t.Error("expected the docs navigation outline and plain tutorial headings")
	}
	for _, previous := range []string{"s1", "s2", "s3", "s4", "layout", "slider", "signal", "island", "s5", "s6"} {
		if strings.Count(html, `id="`+previous+`"`) != 1 || strings.Contains(html, `href="#`+previous+`"`) {
			t.Errorf("#%s should resolve only as a legacy bookmark", previous)
		}
	}
	if !strings.Contains(html, `id="gs-steps"`) {
		t.Fatal("/get-started lost the #gs-steps bookmark")
	}
	for _, st := range gsPath {
		if !strings.Contains(html, `href="#`+st.ID+`">`+st.Label+`</a>`) || strings.Count(html, `id="`+st.ID+`"`) != 1 {
			t.Errorf("/get-started rail entry #%s does not resolve to a step section", st.ID)
		}
	}
}

// TestDocIndexRailAnchorsResolve: every intent-rail entry (and the A–Z
// entry) lands on a section of the same id inside the observed region.
func TestDocIndexRailAnchorsResolve(t *testing.T) {
	t.Parallel()
	html := body(t, "/docs/")
	if !strings.Contains(html, `id="docs-sections"`) {
		t.Fatal("/docs/ lost the #docs-sections region the rail observes")
	}
	ids := []string{"all-az"}
	for _, it := range docIntents {
		ids = append(ids, it.Slug)
	}
	for _, id := range ids {
		if !strings.Contains(html, `href="#`+id+`"`) || !strings.Contains(html, `id="`+id+`"`) {
			t.Errorf("/docs/ rail entry #%s does not resolve to a section", id)
		}
	}
}

// ── Titles: exactly one " — GoFastr" suffix (no doubling). ──────────────

func TestPageTitlesSingleSuffix(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/", "/get-started", "/docs/", "/examples", "/kiln", "/philosophy", "/components/", "/components/button"} {
		html := body(t, path)
		title := between(html, "<title>", "</title>")
		if strings.Count(title, "— GoFastr") != 1 {
			t.Errorf("%s title %q should have exactly one '— GoFastr'", path, title)
		}
	}
}

// ── Examples: distinct snippets, source links, no app.Serve. ────

func TestExamplesHaveSourceLinksAndAnchors(t *testing.T) {
	t.Parallel()
	html := body(t, "/examples")
	slugs := []string{"meridian", "site"}
	for _, slug := range slugs {
		if !strings.Contains(html, `id="`+slug+`"`) {
			t.Errorf("/examples missing anchor id=%q", slug)
		}
		if !strings.Contains(html, "tree/main/examples/"+slug) {
			t.Errorf("/examples missing source link for %q", slug)
		}
	}
	// The copy count derives from exRowItems, this pins the row set itself.
	if got := len(exRowItems()); got != len(slugs) {
		t.Errorf("exRowItems has %d rows, test expects %d — update both", got, len(slugs))
	}
	// The framework has no app.Serve, every snippet shows the real app.Start.
	if strings.Contains(html, ">Serve<") {
		t.Error("/examples shows the nonexistent app.Serve — the API is app.Start")
	}
}

func TestHomeReadingLinks(t *testing.T) {
	t.Parallel()
	page := body(t, "/")
	for _, path := range []string{"/philosophy/llm.md", "/philosophy", "/get-started", "/docs/browser-runtime"} {
		if !strings.Contains(page, `href="`+path+`"`) {
			t.Errorf("missing homepage link to %s", path)
		}
	}
}

// ── 404: echoes the real path, no placeholder, no false search box. ─────

func TestNotFoundEchoesRequestedPath(t *testing.T) {
	t.Parallel()
	rec := serve(t, http.MethodGet, "/no-such-page-xyz")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
	b := rec.Body.String()
	if !strings.Contains(b, "/no-such-page-xyz") {
		t.Error("404 should echo the requested path")
	}
	if strings.Contains(b, "requested-but-missing") {
		t.Error("404 still shows the hardcoded placeholder path")
	}
	if strings.Contains(b, "a search box") {
		t.Error("404 still promises a search box that doesn't exist")
	}
}

// ── Route convention: copy uses real paths, never the fictional /_/ . ───

func TestNoFictionalUnderscorePaths(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/", "/get-started", "/kiln", "/components/datatable"} {
		if strings.Contains(body(t, path), "/_/") {
			t.Errorf("%s still references a fictional /_/ path", path)
		}
	}
}

func TestKilnPanelPortIsConsistent(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/", "/kiln"} {
		b := body(t, path)
		if strings.Contains(b, "localhost:8080/_/kiln") || strings.Contains(b, "8080/_/kiln") {
			t.Errorf("%s references the wrong kiln port", path)
		}
	}
}

// ── Components: honest Live/Note labels + real package links. ───────────

func TestComponentDemoLabels(t *testing.T) {
	t.Parallel()
	labelPattern := func(label string) *regexp.Regexp {
		// The demo sits in a ui.Section whose heading names it.
		return regexp.MustCompile(`<h2[^>]*class="[^"]*\bfui-section__heading\b[^"]*"[^>]*>` + label + `</h2>`)
	}
	if page := body(t, "/components/lightbox"); labelPattern("Note").MatchString(page) || !labelPattern("Grouped thumbnails opening one viewer").MatchString(page) || !strings.Contains(page, `data-cui-open="guide-lightbox"`) {
		t.Error("Lightbox should render its live guide section instead of a wiring note")
	}
	if page := body(t, "/components/datatable"); labelPattern("Note").MatchString(page) || !strings.Contains(page, `id="invoice-table"`) {
		t.Error("DataTable should render the working invoice list instead of a wiring note")
	}
	if page := body(t, "/components/button"); !labelPattern("Local action").MatchString(page) || !strings.Contains(page, `>Add a seat<`) {
		t.Error("Button should open with a working local action")
	}
}

func TestDocShellCollapsesOnMobile(t *testing.T) {
	t.Parallel()
	// /docs/<slug> pages render the site's docpage package, whose owned
	// sheet owns the nav-rail + content grid AND its mobile collapse in
	// lockstep with SectionMenu's 900px swap. Here we just confirm the
	// doc page actually mounts that owner.
	if !strings.Contains(body(t, "/docs/entity-declarations"), `data-cui-scope="docsite-docpage"`) {
		t.Fatal("a /docs/<slug> page should render the docpage owned style")
	}
}

func TestComponentPageHasSingleMain(t *testing.T) {
	t.Parallel()
	// Component pages compose a group (sidebar) layout inside the default
	// (header/footer) layout. Both used to emit <main id="main-content">,
	// producing a duplicate id + two landmarks. There must be exactly one.
	for _, path := range []string{"/components/", "/components/button"} {
		n := strings.Count(body(t, path), `id="main-content"`)
		if n != 1 {
			t.Errorf("%s should have exactly one <main id=main-content>, got %d", path, n)
		}
	}
	// Sanity: the group sidebar survived the de-duplication.
	if !strings.Contains(body(t, "/components/button"), "Sidebar") {
		t.Error("component page lost its sidebar")
	}
}

func TestComponentPackageLinks(t *testing.T) {
	t.Parallel()
	if got := componentPkg("button"); got != "framework/ui" {
		t.Errorf("componentPkg(button)=%q", got)
	}
	if got := componentPkg("modal"); got != "core-ui/widget/preset" {
		t.Errorf("componentPkg(modal)=%q", got)
	}
	if got := componentPkg("pipelineimage"); got != "framework/ui" {
		t.Errorf("componentPkg(pipelineimage)=%q", got)
	}
	if !strings.Contains(body(t, "/components/modal"), "pkg.go.dev/github.com/DonaldMurillo/gofastr/core-ui/widget/preset") {
		t.Error("modal page should link to its real package docs")
	}
}

func TestWizardsCategoryHoldsOnlyWizards(t *testing.T) {
	t.Parallel()
	for _, c := range componentCatalog {
		if c.Category == "Wizards" && c.Slug != "stepwizard" && c.Slug != "progresssteps" {
			t.Errorf("%q should not be in Wizards", c.Slug)
		}
		if c.Slug == "pipelineimage" && c.Category != "Media" {
			t.Errorf("pipelineimage should be in Media, got %q", c.Category)
		}
	}
}

// ── Code block: real copy button + contiguous gutter (#13/#14). ─────────

func TestCodeBlockHasFunctionalCopyButton(t *testing.T) {
	t.Parallel()
	// The chrome + copy button now come from the framework's ui.CodeBlock; the
	// behaviour is unchanged, a real <button> that targets this block's own
	// <pre> by id through data-hui-copy-target (the feedback module's
	// [data-hui-copy] reader resolves it with getElementById).
	out := string(codeBlock("x.go", []render.HTML{ln(kw("package"), render.Text(" main"))}))
	m := regexp.MustCompile(`data-hui-copy-target="(ui-code-block-\d+)"`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("code block copy button should target its pre via data-hui-copy-target; got %q", firstN(out, 300))
	}
	if !strings.Contains(out, `id="`+m[1]+`"`) {
		t.Error("code block pre should carry the id the copy button targets")
	}
	if !strings.Contains(out, `class="fui-code-block__body"`) {
		t.Error("code block body should be the framework's fui-code-block__body pre")
	}
	if !strings.Contains(out, `<button`) {
		t.Error("copy affordance should be a real <button>, not a span")
	}
}

func TestBlankCodeLineGetsLineBox(t *testing.T) {
	t.Parallel()
	out := string(ln()) // blank source line
	if !strings.Contains(out, "\u200b") {
		t.Error("blank ln() should emit a zero-width space so its gutter number shows")
	}
}

func TestCodeBlockLineCountMatchesLines(t *testing.T) {
	t.Parallel()
	lines := []render.HTML{ln(kw("a")), ln(), ln(kw("b"))}
	out := string(codeBlock("x.go", lines))
	if !strings.Contains(out, "3 lines") {
		t.Errorf("line count should equal len(lines)=3; got %q", firstN(out, 200))
	}
}

// ── helpers ─────────────────────────────────────────────────────────────

func between(s, start, end string) string {
	i := strings.Index(s, start)
	if i < 0 {
		return ""
	}
	s = s[i+len(start):]
	j := strings.Index(s, end)
	if j < 0 {
		return s
	}
	return s[:j]
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func TestDocumentationTree(t *testing.T) {
	t.Parallel()
	menu := docsSectionMenuConfig()
	labels := []string{"Start here", "Building interfaces", "Components", "Headless", "Routing and handlers", "Data and entities", "Application services", "Working with agents", "Generators and tooling", "Testing and deployment", "Examples", "Plugins", "Reference", "Experimental"}
	if len(menu.Groups) != len(labels) {
		t.Fatalf("got %d groups, want %d", len(menu.Groups), len(labels))
	}
	for index, label := range labels {
		if menu.Groups[index].Label != label {
			t.Errorf("group %d: got %q, want %q", index, menu.Groups[index].Label, label)
		}
	}
	seen := map[string]int{}
	for _, group := range menu.Groups {
		for _, item := range group.Items {
			seen[item.Href]++
		}
	}
	if seen["/components/"] != 0 || menu.Groups[2].Href != "/components/" {
		t.Error("Components must link to the gallery instead of listing it as a child")
	}
	if seen["/headless/"] != 0 || menu.Groups[3].Href != "/headless/" {
		t.Error("Headless must link to the primitives index instead of listing it as a child")
	}
	for _, entry := range flatDocs() {
		if seen[docPagePath(entry.Slug)] != 1 {
			t.Errorf("expected one link for %s", entry.Slug)
		}
	}
	for _, entry := range componentCatalog {
		if seen["/components/"+entry.Slug] != 1 {
			t.Errorf("expected one component link for %s", entry.Slug)
		}
	}
	for _, spec := range headless.Specs() {
		if seen[headlessPath(spec.Name)] != 1 {
			t.Errorf("expected one headless link for %s", spec.Name)
		}
	}
	for _, hub := range hubScreens() {
		if seen[hub.Path] != 1 {
			t.Errorf("expected one guide for %s", hub.Path)
		}
	}
	if !strings.Contains(body(t, "/docs/overview"), `id="introduction"`) {
		t.Error("lost the original Introduction bookmark")
	}
	for index, path := range []string{"/philosophy", "/get-started", "/docs/browser-runtime", "/docs/building-with-agents", "/docs/project-structure"} {
		items := menu.Groups[0].Items
		if index >= len(items) || items[index].Href != path {
			t.Fatalf("reading order at %d: want %s", index, path)
		}
		page := body(t, path)
		if strings.Contains(page, `aria-label="Mobile primary"`) || !strings.Contains(page, `aria-label="Documentation sections"`) {
			t.Errorf("%s: expected the unified docs tree", path)
		}
		_, pager, found := strings.Cut(page, `aria-label="Docs pages"`)
		pager, _, _ = strings.Cut(pager, "</nav>")
		if !found || (index+1 < len(items) && !strings.Contains(pager, `href="`+items[index+1].Href+`"`)) {
			t.Errorf("%s: missing reading path pager", path)
		}
	}
}

func TestGuideDemoFormActionsUseCatalogSlugs(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	actionRE := regexp.MustCompile(`action="(/__gallery/demo-form[^"]*)"`)
	checked := 0
	for _, entry := range componentCatalog {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/components/"+entry.Slug, nil)
		req.Host = "localhost:8083"
		app.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /components/%s: status %d", entry.Slug, rec.Code)
		}
		for _, match := range actionRE.FindAllStringSubmatch(rec.Body.String(), -1) {
			rawAction := strings.ReplaceAll(match[1], "&amp;", "&")
			u, err := url.Parse(rawAction)
			if err != nil {
				t.Errorf("/components/%s: invalid action URL %q: %v", entry.Slug, rawAction, err)
				continue
			}
			slug := u.Query().Get("demo")
			if _, ok := gallery.Lookup(slug); !ok {
				t.Errorf("/components/%s: action %q references unknown gallery.Catalog slug %q", entry.Slug, rawAction, slug)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one /__gallery/demo-form action across component pages")
	}
}

func TestTagDismissEndpointAndNoJS(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)

	// No-JS GET with ?dismissed=beta renders dismissed state.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/components/tag?dismissed=beta", nil)
	req.Host = "localhost:8083"
	app.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /components/tag?dismissed=beta: status %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Removed beta tag.") || strings.Contains(rec.Body.String(), `id="guide-tag-dismiss-beta"`) {
		t.Error("GET /components/tag?dismissed=beta should render the dismissed state without the beta tag")
	}

	// POST with ?dismissed=beta returns the dismissed fragment.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/components/tag?dismissed=beta", nil)
	req.Host = "localhost:8083"
	app.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Removed beta tag.") {
		t.Fatalf("POST /components/tag?dismissed=beta: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// POST without dismissed=beta returns only the dismissible region fragment (not the outer static tags).
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/components/tag", nil)
	req.Host = "localhost:8083"
	app.Router().ServeHTTP(rec, req)
	frag := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(frag, `id="guide-tag-dismiss-beta"`) {
		t.Fatalf("POST /components/tag: expected dismissible beta tag fragment, status=%d body=%q", rec.Code, frag)
	}
	if strings.Contains(frag, `id="guide-tag-plain"`) {
		t.Errorf("POST /components/tag returned outer stack instead of dismissible region fragment: %q", frag)
	}
}

func TestSortableMoveOversizedBodyReturns413(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	oversized := strings.Repeat("a", 8<<10)

	// Form-encoded body over 4 KiB on /__site/sortable/move.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/__site/sortable/move", strings.NewReader("order="+oversized))
	req.Host = "localhost:8083"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	app.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized form POST /__site/sortable/move: status=%d, want 413", rec.Code)
	}

	// JSON body over 4 KiB on /__site/sortable/move?list=priorities.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/__site/sortable/move?list=priorities", strings.NewReader(`{"priorities":["`+oversized+`"]}`))
	req.Host = "localhost:8083"
	req.Header.Set("Content-Type", "application/json")
	app.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized JSON POST /__site/sortable/move?list=priorities: status=%d, want 413", rec.Code)
	}
}
