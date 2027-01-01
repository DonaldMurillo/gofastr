package main

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/sitesearch"
	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/componentstarter"
)

//gofastr:test-reads /gofastr.settings.yml

func TestInstallTargetMatchesRenderedRelease(t *testing.T) {
	old := siteVersion
	t.Cleanup(func() { siteVersion = old })
	siteVersion = "0.39.1"
	if got := siteInstallTarget(); got != "v0.39.1" {
		t.Fatalf("release install target = %q, want v0.39.1", got)
	}
	mustContain(t, "release home", string(heroSection()), "gofastr@v0.39.1")
	siteVersion = "dev"
	if got := siteInstallTarget(); got != "main" {
		t.Fatalf("development install target = %q, want main", got)
	}
	mustNotContain(t, "dev home", string(heroSection()), "vdev")
}

func TestSessionCookieIsBrowserUsableOverLocalhost(t *testing.T) {
	app := newTestApp(t)
	set := appServe(app, http.MethodGet, "/").Header().Get("Set-Cookie")
	mustContain(t, "loopback Set-Cookie", set, "gofastr-session=")
	mustNotContain(t, "loopback Set-Cookie", set, "__Host-", "Secure")
	if g := appServe(app, http.MethodGet, "/__gofastr/widgets?page=/"); g.Code != http.StatusUnauthorized {
		t.Fatalf("widgets without cookie: got %d, want 401", g.Code)
	}
}

func TestEveryDocSlugMapsToEmbeddedDoc(t *testing.T) {
	for _, it := range docIntents {
		for _, d := range it.Docs {
			if _, err := docs.Get(d.Slug); err != nil {
				t.Errorf("doc card %q (%s) has no embedded doc %q.md: %v", d.Title, it.Title, d.Slug, err)
			}
		}
	}
}

func TestEveryEmbeddedDocIsInCatalog(t *testing.T) {
	topics, err := docs.List()
	if err != nil {
		t.Fatalf("docs.List: %v", err)
	}
	for _, top := range topics {
		if top.Name != "README" {
			if _, _, ok := findDocEntry(top.Name); !ok {
				t.Errorf("embedded doc %q.md not in docIntents (links %s)", top.Name, docPagePath(top.Name))
			}
		}
	}
}

func TestDocCountMatchesCatalog(t *testing.T) {
	n := 0
	for _, it := range docIntents {
		n += len(it.Docs)
	}
	if n != docCount() {
		t.Fatalf("docCount()=%d, catalog has %d", docCount(), n)
	}
	mustContain(t, "/docs/", body(t, "/docs/"), itoa(docCount())+" docs · "+itoa(len(docIntents))+" topics")
}

func TestDocIndexCardsAreLinks(t *testing.T) {
	html := between(body(t, "/docs/"), "<article", "</article>")
	for _, it := range docIntents {
		for _, d := range it.Docs {
			mustContain(t, "/docs/", html, `href="`+docPagePath(d.Slug)+`"`)
		}
	}
}

func TestDocPageRendersEmbeddedMarkdown(t *testing.T) {
	mustContain(t, "/docs/entity-declarations", body(t, "/docs/entity-declarations"), `data-cui-comp="ui-markdown"`)
}

func TestPhilosophyContentsResolve(t *testing.T) {
	app := newTestApp(t)
	page := appBody(t, app, "/philosophy")
	for _, link := range []string{"/docs/runtime-contract#registered-behaviours", "/docs/plugin-platform#building-a-custom-ui-plugin"} {
		path, id, _ := strings.Cut(link, "#")
		if !strings.Contains(page, `href="`+link+`"`) || !strings.Contains(appBody(t, app, path), `id="`+id+`"`) {
			t.Errorf("missing extension guide link or destination %s", link)
		}
	}
	for _, id := range []string{"start-small", "building-applications", "owning-the-software-you-build", "running-on-small-hardware", "the-trade-offs"} {
		mustContain(t, "/philosophy", page, `href="#`+id+`"`, `id="`+id+`"`)
	}
	for _, id := range []string{"progressive-complexity", "render-driven-progressive-hydration", "optional-layers", "agents-building-and-using-the-app", "keeping-the-application-understandable", "introducing-complexity-gradually", "why-go"} {
		mustContain(t, "/philosophy", page, `id="`+id+`"`)
	}
}

func TestGetStartedRailAnchorsResolve(t *testing.T) {
	html := body(t, "/get-started")
	mustContain(t, "/get-started", html, `<nav aria-label="On this page"`, `id="gs-steps"`)
	mustNotContain(t, "/get-started", html, `>Step 01<`)
	for _, prev := range []string{"s1", "s2", "s3", "s4", "layout", "slider", "signal", "island", "s5", "s6"} {
		if strings.Count(html, `id="`+prev+`"`) != 1 || strings.Contains(html, `href="#`+prev+`"`) {
			t.Errorf("#%s should resolve only as a legacy bookmark", prev)
		}
	}
	for _, st := range gsPath {
		if !strings.Contains(html, `href="#`+st.ID+`">`+st.Label+`</a>`) || strings.Count(html, `id="`+st.ID+`"`) != 1 {
			t.Errorf("/get-started rail entry #%s does not resolve to a step section", st.ID)
		}
	}
}

func TestDocIndexRailAnchorsResolve(t *testing.T) {
	html := body(t, "/docs/")
	mustContain(t, "/docs/", html, `id="docs-sections"`)
	ids := []string{"all-az"}
	for _, it := range docIntents {
		ids = append(ids, it.Slug)
	}
	for _, id := range ids {
		mustContain(t, "/docs/", html, `href="#`+id+`"`, `id="`+id+`"`)
	}
}

func TestPageTitlesSingleSuffix(t *testing.T) {
	app := newTestApp(t)
	for _, path := range []string{"/", "/get-started", "/docs/", "/examples", "/kiln", "/philosophy", "/components/", "/components/button"} {
		if title := between(appBody(t, app, path), "<title>", "</title>"); strings.Count(title, "— GoFastr") != 1 {
			t.Errorf("%s title %q should have exactly one '— GoFastr'", path, title)
		}
	}
}

func TestExamplesHaveSourceLinksAndAnchors(t *testing.T) {
	html := body(t, "/examples")
	slugs := []string{"meridian", "site"}
	for _, slug := range slugs {
		mustContain(t, "/examples", html, `id="`+slug+`"`, "tree/main/examples/"+slug)
	}
	if got := len(exRowItems()); got != len(slugs) {
		t.Errorf("exRowItems has %d rows, want %d", got, len(slugs))
	}
	mustNotContain(t, "/examples", html, ">Serve<")
}

func TestHomeReadingLinks(t *testing.T) {
	mustContain(t, "/", body(t, "/"), `href="/philosophy/llm.md"`, `href="/philosophy"`, `href="/get-started"`, `href="/docs/browser-runtime"`)
}

func TestNotFoundEchoesRequestedPath(t *testing.T) {
	rec := serve(t, http.MethodGet, "/no-such-page-xyz")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
	mustContain(t, "404", rec.Body.String(), "/no-such-page-xyz")
	mustNotContain(t, "404", rec.Body.String(), "requested-but-missing", "a search box")
}

func TestNoFictionalUnderscorePaths(t *testing.T) {
	app := newTestApp(t)
	for _, path := range []string{"/", "/get-started", "/kiln", "/components/datatable"} {
		mustNotContain(t, path, appBody(t, app, path), "/_/")
	}
}

func TestKilnPanelPortIsConsistent(t *testing.T) {
	app := newTestApp(t)
	for _, path := range []string{"/", "/kiln"} {
		mustNotContain(t, path, appBody(t, app, path), "localhost:8080/_/kiln", "8080/_/kiln")
	}
}

func TestComponentDemoLabels(t *testing.T) {
	app := newTestApp(t)
	heading := func(label string) *regexp.Regexp {
		return regexp.MustCompile(`<h2[^>]*class="[^"]*\bfui-section__heading\b[^"]*"[^>]*>` + label + `</h2>`)
	}
	if p := appBody(t, app, "/components/lightbox"); heading("Note").MatchString(p) || !heading("Grouped thumbnails opening one viewer").MatchString(p) || !strings.Contains(p, `data-cui-open="guide-lightbox"`) {
		t.Error("Lightbox should render live guide section instead of wiring note")
	}
	if p := appBody(t, app, "/components/datatable"); heading("Note").MatchString(p) || !strings.Contains(p, `id="invoice-table"`) {
		t.Error("DataTable should render working invoice list instead of wiring note")
	}
	if p := appBody(t, app, "/components/button"); !heading("Local action").MatchString(p) || !strings.Contains(p, `>Add a seat<`) {
		t.Error("Button should open with working local action")
	}
}

func TestDocShellCollapsesOnMobile(t *testing.T) {
	mustContain(t, "/docs/entity-declarations", body(t, "/docs/entity-declarations"), `data-cui-scope="docsite-docpage"`)
}

func TestComponentPageHasSingleMain(t *testing.T) {
	app := newTestApp(t)
	for _, path := range []string{"/components/", "/components/button"} {
		if n := strings.Count(appBody(t, app, path), `id="main-content"`); n != 1 {
			t.Errorf("%s: got %d main-content, want 1", path, n)
		}
	}
	mustContain(t, "/components/button", appBody(t, app, "/components/button"), "Sidebar")
}

func TestComponentPackageLinks(t *testing.T) {
	for slug, want := range map[string]string{"button": "framework/ui", "modal": "core-ui/widget/preset", "pipelineimage": "framework/ui"} {
		if got := componentPkg(slug); got != want {
			t.Errorf("componentPkg(%s)=%q, want %q", slug, got, want)
		}
	}
	mustContain(t, "/components/modal", body(t, "/components/modal"), "pkg.go.dev/github.com/DonaldMurillo/gofastr/core-ui/widget/preset")
}

func TestWizardsCategoryHoldsOnlyWizards(t *testing.T) {
	for _, c := range componentCatalog {
		if c.Category == "Wizards" && c.Slug != "stepwizard" && c.Slug != "progresssteps" {
			t.Errorf("%q should not be in Wizards", c.Slug)
		}
		if c.Slug == "pipelineimage" && c.Category != "Media" {
			t.Errorf("pipelineimage in %q, want Media", c.Category)
		}
	}
}

func TestCodeBlockHasFunctionalCopyButton(t *testing.T) {
	out := string(codeBlock("x.go", []render.HTML{ln(kw("package"), render.Text(" main"))}))
	m := regexp.MustCompile(`data-hui-copy-target="(ui-code-block-\d+)"`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("missing copy target in %q", firstN(out, 300))
	}
	mustContain(t, "codeBlock", out, `id="`+m[1]+`"`, `class="fui-code-block__body"`, `<button`)
}

func TestBlankCodeLineGetsLineBox(t *testing.T) {
	mustContain(t, "blank ln", string(ln()), "\u200b")
}

func TestCodeBlockLineCountMatchesLines(t *testing.T) {
	mustContain(t, "line count", string(codeBlock("x.go", []render.HTML{ln(kw("a")), ln(), ln(kw("b"))})), "3 lines")
}

func between(s, start, end string) string {
	_, rest, ok := strings.Cut(s, start)
	if !ok {
		return ""
	}
	out, _, _ := strings.Cut(rest, end)
	return out
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func checkDocTreeCounts(t *testing.T, seen map[string]int) {
	t.Helper()
	for _, e := range flatDocs() {
		if seen[docPagePath(e.Slug)] != 1 {
			t.Errorf("expected one link for %s", e.Slug)
		}
	}
	for _, e := range componentCatalog {
		if seen["/components/"+e.Slug] != 1 {
			t.Errorf("expected one component link for %s", e.Slug)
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
}

func checkReadingOrderPagers(t *testing.T, fetchPage func(string) string, itemHrefs []string) {
	t.Helper()
	for i, path := range []string{"/philosophy", "/get-started", "/docs/browser-runtime", "/docs/building-with-agents", "/docs/project-structure"} {
		if i >= len(itemHrefs) || itemHrefs[i] != path {
			t.Fatalf("reading order at %d: want %s", i, path)
		}
		page := fetchPage(path)
		mustNotContain(t, path, page, `aria-label="Mobile primary"`)
		mustContain(t, path, page, `aria-label="Documentation sections"`)
		_, pager, found := strings.Cut(page, `aria-label="Docs pages"`)
		pager, _, _ = strings.Cut(pager, "</nav>")
		if !found || (i+1 < len(itemHrefs) && !strings.Contains(pager, `href="`+itemHrefs[i+1]+`"`)) {
			t.Errorf("%s: missing reading path pager", path)
		}
	}
}

func TestDocumentationTree(t *testing.T) {
	menu := docsSectionMenuConfig()
	labels := []string{"Start here", "Building interfaces", "Components", "Headless", "Routing and handlers", "Data and entities", "Application services", "Working with agents", "Generators and tooling", "Testing and deployment", "Examples", "Plugins", "Reference", "Experimental"}
	if len(menu.Groups) != len(labels) {
		t.Fatalf("got %d groups, want %d", len(menu.Groups), len(labels))
	}
	for i, label := range labels {
		if menu.Groups[i].Label != label {
			t.Errorf("group %d: got %q, want %q", i, menu.Groups[i].Label, label)
		}
	}
	seen := map[string]int{}
	for _, g := range menu.Groups {
		for _, item := range g.Items {
			seen[item.Href]++
		}
	}
	if seen["/components/"] != 0 || menu.Groups[2].Href != "/components/" {
		t.Error("Components must link to gallery instead of listing it as child")
	}
	if seen["/headless/"] != 0 || menu.Groups[3].Href != "/headless/" {
		t.Error("Headless must link to primitives index instead of listing it as child")
	}
	checkDocTreeCounts(t, seen)
	app := newTestApp(t)
	fetchPage := func(path string) string { return appBody(t, app, path) }
	mustContain(t, "/docs/overview", fetchPage("/docs/overview"), `id="introduction"`)
	startHrefs := make([]string, len(menu.Groups[0].Items))
	for i, item := range menu.Groups[0].Items {
		startHrefs[i] = item.Href
	}
	checkReadingOrderPagers(t, fetchPage, startHrefs)
}

func TestGuideDemoFormActionsUseCatalogSlugs(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	actionRE := regexp.MustCompile(`action="(/__gallery/demo-form[^"]*)"`)
	checked := 0
	for _, entry := range componentCatalog {
		for _, m := range actionRE.FindAllStringSubmatch(appBody(t, app, "/components/"+entry.Slug), -1) {
			rawAction := strings.ReplaceAll(m[1], "&amp;", "&")
			u, err := url.Parse(rawAction)
			if err != nil {
				t.Errorf("/components/%s: invalid action URL %q: %v", entry.Slug, rawAction, err)
				continue
			}
			if slug := u.Query().Get("demo"); func() bool { _, ok := gallery.Lookup(slug); return !ok }() {
				t.Errorf("/components/%s: unknown gallery.Catalog slug %q in %q", entry.Slug, slug, rawAction)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one /__gallery/demo-form action")
	}
}

func TestTagDismissEndpointAndNoJS(t *testing.T) {
	app := newTestApp(t)
	p := appBody(t, app, "/components/tag?dismissed=beta")
	mustContain(t, "no-js tag dismiss", p, "Removed beta tag.")
	mustNotContain(t, "no-js tag dismiss", p, `id="guide-tag-dismiss-beta"`)
	rec := appServe(app, http.MethodPost, "/components/tag?dismissed=beta")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Removed beta tag.") {
		t.Fatalf("POST ?dismissed=beta: %d %q", rec.Code, rec.Body.String())
	}
	rec = appServe(app, http.MethodPost, "/components/tag")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="guide-tag-dismiss-beta"`) {
		t.Fatalf("POST /components/tag: %d %q", rec.Code, rec.Body.String())
	}
	mustNotContain(t, "POST /components/tag fragment", rec.Body.String(), `id="guide-tag-plain"`)
}

func TestSortableMoveOversizedBodyReturns413(t *testing.T) {
	app := newTestApp(t)
	big := strings.Repeat("a", 8<<10)
	for _, tc := range []struct{ path, ct, body string }{
		{"/__site/sortable/move", "application/x-www-form-urlencoded", "order=" + big},
		{"/__site/sortable/move?list=priorities", "application/json", `{"priorities":["` + big + `"]}`},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Host = "localhost:8083"
		req.Header.Set("Content-Type", tc.ct)
		app.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s (%s): status=%d, want 413", tc.path, tc.ct, rec.Code)
		}
	}
}

func TestSiteOriginIsTheBareDomain(t *testing.T) {
	u, err := url.Parse(publicURL())
	if err != nil {
		t.Fatalf("publicURL() %q: %v", publicURL(), err)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		t.Errorf("publicURL() %q must be bare origin", publicURL())
	}
}

func TestSiteOriginHostMatchesTheDeployment(t *testing.T) {
	u, err := url.Parse(publicURL())
	if err != nil {
		t.Fatalf("publicURL() %q: %v", publicURL(), err)
	}
	if u.Scheme != "https" || u.Host != "gofastr.dev" {
		t.Errorf("publicURL() = %q, want https://gofastr.dev", publicURL())
	}
}

func TestSiteOriginIsNotAPlaceholder(t *testing.T) {
	mustNotContain(t, "publicURL", strings.ToLower(publicURL()), "example.com", "localhost", "127.0.0.1", "todo", "changeme")
}

func TestExportDir_FlagWithSpace(t *testing.T) {
	if got := exportDir([]string{"--export", "/tmp/site"}); got != "/tmp/site" {
		t.Errorf("got %q, want /tmp/site", got)
	}
}
func TestExportDir_FlagEquals(t *testing.T) {
	if got := exportDir([]string{"--export=/tmp/site"}); got != "/tmp/site" {
		t.Errorf("got %q, want /tmp/site", got)
	}
}
func TestExportDir_Absent(t *testing.T) {
	if got := exportDir([]string{"--port", "8083"}); got != "" {
		t.Errorf("got %q, want empty", got)
	}
}
func TestExportDir_TrailingFlagWithoutValue(t *testing.T) {
	if got := exportDir([]string{"--export"}); got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

func TestSiteURLForListenAddr(t *testing.T) {
	for addr, want := range map[string]string{
		":8083": "http://localhost:8083", "127.0.0.1:10083": "http://127.0.0.1:10083",
		"0.0.0.0:8083": "http://localhost:8083", "[::]:8083": "http://localhost:8083", "[::1]:8083": "http://[::1]:8083",
	} {
		if got := siteURL(addr); got != want {
			t.Errorf("siteURL(%q) = %q, want %q", addr, got, want)
		}
	}
}

var idAttr = regexp.MustCompile(` id="([^"]+)"`)

func assertIndexLinks(t *testing.T, index string, want []string) {
	t.Helper()
	app := newTestApp(t)
	page, md := appBody(t, app, index), appBody(t, app, index+"llm.md")
	for _, p := range want {
		mustContain(t, index, page, `href="`+p+`"`)
		mustContain(t, index+"llm.md", md, "]("+p+")")
	}
	seen := map[string]bool{}
	for _, m := range idAttr.FindAllStringSubmatch(page, -1) {
		if seen[m[1]] {
			t.Errorf("%s repeats id %q", index, m[1])
		}
		seen[m[1]] = true
	}
}

func TestComponentIndexLinksEveryPage(t *testing.T) {
	var want []string
	for _, g := range componentGroups {
		for _, e := range g.Entries {
			want = append(want, "/components/"+e.Slug)
		}
	}
	assertIndexLinks(t, "/components/", want)
}

func TestHeadlessIndexLinksEveryPage(t *testing.T) {
	var want []string
	for _, g := range headlessGroups {
		for _, s := range g.Specs {
			want = append(want, headlessPath(s.Name))
		}
	}
	assertIndexLinks(t, "/headless/", want)
}

func TestProjectPagesRender(t *testing.T) {
	app := newTestApp(t)
	href := regexp.MustCompile(`href="([^"]*)"`)
	anchors := map[string]bool{}
	for path, want := range map[string]string{
		"/changelog": "Unreleased", "/roadmap": "v1.0.0", "/security": "Reporting a vulnerability",
		"/contributing": "Before sending a PR", "/license": "Permission is hereby granted",
		"/faq": "Which databases does it support?", "/cookies": "__Host-gofastr-session", "/examples": "Built with GoFastr",
	} {
		doc := appBody(t, app, path)
		mustContain(t, path, doc, want, `property="og:description"`)
		for _, m := range href.FindAllStringSubmatch(doc[strings.Index(doc, "<main"):], -1) {
			h := m[1]
			if h != "" && !strings.HasPrefix(h, "/") && !strings.HasPrefix(h, "#") && !strings.Contains(h, ":") {
				t.Errorf("GET %s: relative link %q", path, h)
			}
			if strings.HasPrefix(h, "/") && strings.Contains(h, "#") {
				anchors[h] = true
			}
		}
	}
	for h := range anchors {
		path, id, _ := strings.Cut(h, "#")
		mustContain(t, h, appBody(t, app, path), ` id="`+id+`"`)
	}
	for file, page := range map[string]string{"ROADMAP.md": "/roadmap", "LICENSE": "/license", "framework/docs/content/seo.md": "/docs/seo"} {
		if got, _ := siteHrefFrom(".", file); got != page {
			t.Errorf("siteHrefFrom(%s) = %q, want %q", file, got, page)
		}
	}
}

func ownPageSlugFor(path string) (string, bool) {
	for slug, p := range ownPageDocs {
		if p == path {
			return slug, true
		}
	}
	return "", false
}

func renderDocForLinkScan(t *testing.T, e docEntry, ownPages map[string]func() render.HTML) string {
	t.Helper()
	if page, own := ownPages[docPagePath(e.Slug)]; own {
		return string(page())
	}
	raw, err := renderDoc(e.Slug)
	if err != nil {
		t.Fatal(err)
	}
	return string((&DocPageScreen{Entry: e, body: raw}).Render())
}

func scanDocPageHref(t *testing.T, srcSlug, h string, fragments map[string][]string) int {
	t.Helper()
	path, frag, _ := strings.Cut(h, "#")
	if slug, own := ownPageSlugFor(path); own {
		if frag != "" {
			fragments[slug] = append(fragments[slug], frag)
		}
		return 1
	}
	switch {
	case strings.HasPrefix(h, "/docs/"):
		slug, frag, _ := strings.Cut(strings.TrimPrefix(h, "/docs/"), "#")
		if slug != "" && frag != "" {
			fragments[slug] = append(fragments[slug], frag)
		}
		if _, _, ok := findDocEntry(slug); slug != "" && (!ok || docPagePath(slug) != "/docs/"+slug) {
			t.Errorf("%s links %s, not a catalog page", srcSlug, h)
		}
		return 1
	case strings.HasPrefix(h, repoBlobURL):
		return 1
	case strings.HasPrefix(h, "#") && len(h) > 1:
		fragments[srcSlug] = append(fragments[srcSlug], h[1:])
	case strings.HasPrefix(h, "/"), h == "#", strings.Contains(h, ":"):
	default:
		t.Errorf("%s keeps relative link %q", srcSlug, h)
	}
	return 0
}

func TestDocPagesLinkSiblingPages(t *testing.T) {
	href := regexp.MustCompile(`href="([^"]*)"`)
	pages, fragments, rewrote := map[string]string{}, map[string][]string{}, 0
	ownPages := map[string]func() render.HTML{"/philosophy": (&PhilosophyScreen{}).Render, "/get-started": (&GetStartedScreen{}).Render}
	if len(ownPages) != len(ownPageDocs) {
		t.Fatalf("ownPageDocs has %d pages, scan renders %d", len(ownPageDocs), len(ownPages))
	}
	for _, e := range flatDocs() {
		out := renderDocForLinkScan(t, e, ownPages)
		pages[e.Slug] = out
		for _, m := range href.FindAllStringSubmatch(out, -1) {
			rewrote += scanDocPageHref(t, e.Slug, m[1], fragments)
		}
	}
	for slug, targets := range fragments {
		for _, target := range targets {
			mustContain(t, docPagePath(slug)+"#"+target, pages[slug], ` id="`+target+`"`)
		}
	}
	if rewrote == 0 {
		t.Fatal("corpus scan rewrote nothing")
	}
}

func TestSiteDocHref(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"entity-declarations.md", "/docs/entity-declarations"}, {"a2a.md#tasks", "/docs/a2a#tasks"},
		{"philosophy.md", "/philosophy"}, {"philosophy.md#start-small", "/philosophy#start-small"},
		{"get-started.md", "/get-started"}, {"get-started.md#update-an-island", "/get-started#update-an-island"},
		{"../../../ROADMAP.md", "/roadmap"}, {"../../../CHANGELOG.md#unreleased", "/changelog#unreleased"},
		{"../../uihost/uinoderender", repoBlobURL + "framework/uihost/uinoderender"},
		{"../../../battery/admin/", repoTreeURL + "battery/admin"}, {"../../../changelog/", repoTreeURL + "changelog"},
		{"../../../core-ui/ARCHITECTURE.md#islands", repoBlobURL + "core-ui/ARCHITECTURE.md#islands"},
		{"helpers.go", repoBlobURL + "framework/docs/content/helpers.go"},
		{"../../../../outside.md", ""}, {"/docs/a2a", ""}, {"#tasks", ""}, {"https://example.com/a.md", ""}, {"mailto:a@b.c", ""}, {"", ""},
	} {
		got, ok := siteDocHref(tc.in)
		if !ok {
			got = ""
		}
		if got != tc.want {
			t.Errorf("siteDocHref(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	got := siteDocLinks(string(ui.Markdown(ui.MarkdownConfig{Source: "[A](a2a.md) and `<a href=\"a2a.md\">`"})))
	if !strings.Contains(got, `href="/docs/a2a"`) || strings.Count(got, "/docs/a2a") != 1 {
		t.Errorf("rewrite touched quoted code or missed link:\n%s", got)
	}
}

func expandStaticRoutePath(routePath string, params map[string]string) string {
	parts := strings.Split(routePath, "/")
	for i, seg := range parts {
		if strings.HasPrefix(seg, ":") {
			if v, ok := params[coreapp.ParamName(seg)]; ok {
				parts[i] = v
			}
		}
	}
	return strings.Join(parts, "/")
}

func collectStaticRoutePaths(site *coreapp.App) []string {
	var got []string
	for _, r := range site.Routes() {
		screen, _, ok := site.Router.Resolve(r.Path)
		if !ok {
			continue
		}
		provider, ok := screen.Component.(coreapp.StaticPathsProvider)
		if !ok {
			continue
		}
		for _, params := range provider.StaticPaths(context.Background()) {
			got = append(got, expandStaticRoutePath(r.Path, params))
		}
	}
	sort.Strings(got)
	return got
}

func TestDocsCatchAllURLSetUnchanged(t *testing.T) {
	site := coreapp.NewApp("parity")
	group, _ := docsGroup()
	site.Router.ScreenGroup(group)
	var want []string
	for _, e := range flatDocs() {
		if path := docPagePath(e.Slug); strings.HasPrefix(path, "/docs/") {
			want = append(want, path)
		}
	}
	sort.Strings(want)
	if len(want) == 0 {
		t.Fatal("flatDocs is empty")
	}
	got := collectStaticRoutePaths(site)
	if len(got) != len(want) {
		t.Errorf("docs URL count: got %d, want %d", len(got), len(want))
	}
	for i := 0; i < len(want) && i < len(got); i++ {
		if got[i] != want[i] {
			t.Errorf("docs URL[%d]: got %q, want %q", i, got[i], want[i])
		}
	}
}

func TestDocsCatchAllUnknownSlug404s(t *testing.T) {
	site := coreapp.NewApp("parity")
	group, _ := docsGroup()
	site.Router.ScreenGroup(group)
	if _, err := site.RenderPageResult(context.Background(), "/docs/no-such-doc-xyz"); !errors.Is(err, coreapp.ErrNotFound) {
		t.Errorf("RenderPageResult error = %v, want ErrNotFound", err)
	}
	rec := serve(t, http.MethodGet, "/docs/no-such-doc-xyz")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/docs/no-such-doc-xyz: got %d, want 404", rec.Code)
	}
	mustContain(t, "404", rec.Body.String(), "/docs/no-such-doc-xyz")
}

func TestDocsCatchAllKnownSlugResolves(t *testing.T) {
	site := coreapp.NewApp("parity")
	group, _ := docsGroup()
	site.Router.ScreenGroup(group)
	doc := readingGroups["ui"].Items[0]
	_, entry, _ := findDocEntry(strings.TrimPrefix(doc.Href, "/docs/"))
	res, err := site.RenderPageResult(context.Background(), doc.Href)
	if err != nil {
		t.Fatalf("known slug %q: %v", entry.Slug, err)
	}
	if !strings.Contains(string(res.HTML), entry.Slug) && !strings.Contains(string(res.HTML), entry.Title) {
		t.Errorf("body missing %q/%q", entry.Slug, entry.Title)
	}
}

func TestOwnPageDocsHaveOneURL(t *testing.T) {
	app := newTestApp(t)
	for slug, page := range ownPageDocs {
		if _, _, ok := findDocEntry(slug); !ok {
			t.Errorf("ownPageDocs names %q, not a catalog doc", slug)
		}
		if rec := appServe(app, http.MethodGet, page); rec.Code != http.StatusOK {
			t.Errorf("%s: got %d, want 200", page, rec.Code)
		}
		if rec := appServe(app, http.MethodGet, "/docs/"+slug); rec.Code != http.StatusNotFound {
			t.Errorf("/docs/%s: got %d, want 404", slug, rec.Code)
		}
	}
}

func TestPresenceFanoutDocs(t *testing.T) {
	text := body(t, "/examples/presence")
	mustContain(t, "/examples/presence", text, "WithFanout", "no fanout")
	mustNotContain(t, "/examples/presence", text, "future work")
	_, entry, ok := findDocEntry("presence")
	if !ok {
		t.Fatal("presence catalog entry missing")
	}
	if strings.Contains(entry.Desc, "single-replica") || !strings.Contains(entry.Desc, "WithFanout") {
		t.Fatalf("presence catalog omits cross-replica support: %q", entry.Desc)
	}
}

func TestComponentCLISection(t *testing.T) {
	if got := len(componentstarter.Slugs()); got != len(gallery.Catalog) {
		t.Fatalf("got %d starters for %d gallery pages", got, len(gallery.Catalog))
	}
	for _, entry := range gallery.Catalog {
		page := string((&ComponentShowcaseScreen{Entry: entry}).Render())
		if strings.Count(page, `id="generate"`) != 1 || !strings.Contains(page, "gofastr new component "+entry.Slug) {
			t.Fatalf("%s: expected one CLI section with component command", entry.Slug)
		}
	}
}

func uiConfigComponentsInFile(t *testing.T, fset *token.FileSet, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filepath.Base(path), err)
	}
	var names []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !fn.Name.IsExported() || fn.Type.Params == nil || len(fn.Type.Params.List) == 0 {
			continue
		}
		if ident, ok := fn.Type.Params.List[0].Type.(*ast.Ident); ok && strings.HasSuffix(ident.Name, "Config") {
			names = append(names, fn.Name.Name)
		}
	}
	return names
}

func TestComponentGalleryCoversUI(t *testing.T) {
	notShowcased := map[string]string{
		"AspectRatioComponent": "shown as AspectRatio (slug aspectratio)",
		"ConsentSettings":      "the cookie policy page's form, shown on the consentbanner page",
		"RatingInput":          "shown as Rating (slug rating)",
		"SignalToggle":         "shown as Toggle Switch (slug toggle)",
		"SkeletonAvatar":       "shown together as SkeletonPresets (slug skeleton)",
		"SkeletonCard":         "shown together as SkeletonPresets (slug skeleton)",
		"SkeletonRow":          "shown together as SkeletonPresets (slug skeleton)",
		"RadioGroup":           "grouped variant of Radio (slug radio)",
		"LinkButton":           "styling variant of Button/Link",
		"Responsive":           "layout utility wrapper, no standalone visual",
		"Section":              "semantic layout primitive, shown via layouts",
		"SidebarBody":          "internal building block of Sidebar",
		"DocLayout":            "full-page doc skeleton; shown in-context, not as a tile",
		"Video":                "needs a video file to play, and the repo ships none; a tile would show a player that cannot start",
		"ContentRow":           "page frame chrome; the site's components layout composes it, shown in-context on every components page",
		"SiteHeader":           "page chrome; shown on every site page",
		"SiteFooter":           "page chrome; shown on every site page",
		"SignOut":              "auth action button; needs an auth session to demo",
		"Control":              "builder half of FormField; cannot render outside a field's Input closure (its wiring comes from the field), shown via every typed-field and FormField tile",
		"InlineEdit":           "a table cell's editor: it posts to a record route, shown in context in the admin's entity lists",
		"Picker":               "searches a server endpoint for its rows, shown in context as the admin's relation fields",
		"ShortcutSheet":        "returns a (trigger, *widget.Builder) pair mounted once per app, shown in context as the admin's ? sheet",
		"SortableListItems":    "the rows-only fragment a 409 reconciliation returns; not a tile (shown via the sortablelist kanban demo's conflict path)",
		"DatePickerMonth":      "the month a DatePicker's island endpoint answers; not a tile (shown via the datepicker demo's month anchors)",
		"DataTableRows":        "prebuilt cell input to the same DataTable, documented on the datatable page",
		"MarkdownHTML":         "Markdown for prose that is already HTML, documented on the markdown page",
		"RepeaterAddButton":    "custom add-button helper for FormRepeater, shown and documented on the formrepeater page",
		"RepeaterRemoveButton": "custom remove-button helper for FormRepeater, shown and documented on the formrepeater page",
		"FileTrigger":          "standalone native label trigger for FileUpload, shown and documented on the fileupload page",
	}
	for _, name := range strings.Fields("Button Card Cluster Collapsible Container DataTable Grid Hero Markdown Stack StatCard StatStrip StatusBadge ToggleAction") {
		notShowcased[name+"Node"] = "streaming render.Node counterpart of " + name
	}
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, " ", "")) }
	shown := map[string]bool{}
	for _, e := range componentCatalog {
		shown[norm(e.Name)] = true
	}
	uiDir := filepath.Join("..", "..", "framework", "ui")
	entries, err := os.ReadDir(uiDir)
	if err != nil {
		t.Fatalf("read framework/ui: %v", err)
	}
	fset := token.NewFileSet()
	var missing []string
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".go") || strings.HasSuffix(de.Name(), "_test.go") {
			continue
		}
		for _, name := range uiConfigComponentsInFile(t, fset, filepath.Join(uiDir, de.Name())) {
			if !shown[norm(name)] && notShowcased[name] == "" {
				missing = append(missing, name)
			}
		}
	}
	if len(missing) > 0 {
		t.Errorf("framework/ui components not in gallery or allow-list: %v", missing)
	}
}

func TestPublicMCPListsFrameworkDocsTools(t *testing.T) {
	fwApp := newTestApp(t)
	ready, startErr := make(chan string, 1), make(chan error, 1)
	fwApp.OnReady(func(addr string) { ready <- addr })
	go func() { startErr <- fwApp.Start("127.0.0.1:0") }()
	var base string
	select {
	case addr := <-ready:
		base = "http://" + addr
	case err := <-startErr:
		t.Fatalf("site exited early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("site did not start")
	}
	post := func(payload string) string {
		resp, err := http.Post(base+"/mcp", "application/json", strings.NewReader(payload))
		if err != nil {
			t.Fatalf("POST /mcp: %v", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /mcp = %d: %s", resp.StatusCode, b)
		}
		return string(b)
	}
	mustContain(t, "initialize", post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"site-test","version":"0"}}}`), `"result"`)
	mustContain(t, "tools/list", post(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`), `"framework_docs_list"`, `"framework_docs_get"`, `"framework_docs_search"`, `"app_routes"`)
}

func TestSiteRadioProductionCatalog(t *testing.T) {
	t.Setenv("GOFASTR_RADIO_BASE_URL", "")
	prev := siteOrigin
	t.Cleanup(func() { siteOrigin = prev })
	siteOrigin = "https://gofastr.dev"
	app := newTestApp(t)
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		app.Router().ServeHTTP(w, httptest.NewRequest(http.MethodGet, siteOrigin+path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d", path, w.Code)
		}
		return w
	}
	resp := get("/radio/manifest.json")
	if got := resp.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", got)
	}
	var manifest struct {
		Tracks []struct{ ID, Title, Src, Vibe, Duration string }
		Icons  map[string]json.RawMessage
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Tracks) != 21 || len(manifest.Icons["play"]) == 0 {
		t.Fatalf("got %d tracks and %d icons", len(manifest.Tracks), len(manifest.Icons))
	}
	const base = "https://media.gofastr.dev/radio/tracks/"
	seen := map[string]bool{}
	for i, tr := range manifest.Tracks {
		if tr.ID == "" || seen[tr.ID] || tr.Title == "" || tr.Vibe == "" || tr.Duration == "" || !strings.HasPrefix(tr.Src, base) || !strings.HasSuffix(tr.Src, "-"+tr.ID+".mp3") {
			t.Errorf("invalid track %d: %+v", i+1, tr)
		}
		seen[tr.ID] = true
	}
	if manifest.Tracks[3].Src != base+"04-jagged-teeth.mp3" {
		t.Errorf("unexpected fourth song %q", manifest.Tracks[3].Src)
	}
	for _, demo := range siteradio.Catalog() {
		if got := get(siteradio.TrackURL(demo)).Header().Get("Content-Type"); got != "audio/mpeg" {
			t.Errorf("demo %s Content-Type = %q", demo.ID, got)
		}
	}
	policy := get("/docs/static-export").Header().Get("Content-Security-Policy")
	mustContain(t, "CSP", policy, "media-src 'self' "+base, "default-src 'self'", "require-trusted-types-for 'script'")
	if strings.Count(policy, "media.gofastr.dev") != 1 {
		t.Errorf("unexpected media.gofastr.dev count in %q", policy)
	}
	assertMainLayoutRadioVisibility(t, true)
	assertMainLayoutRadioVisibility(t, false)
}

func assertMainLayoutRadioVisibility(t *testing.T, visible bool) {
	t.Helper()
	docsLink := coreapp.NewOutlet("docs-link")
	layoutApp := coreapp.NewApp("GoFastr")
	layoutApp.SetDefaultLayout(mainLayout(docsLink, func() bool { return visible }))
	layoutApp.Register("/", coreapp.NewStaticComponent("ok"), nil)
	res, err := layoutApp.RenderPageResult(context.Background(), "/")
	if err != nil {
		t.Fatalf("RenderPageResult(visible=%v): %v", visible, err)
	}
	html := string(res.HTML)
	for _, marker := range []string{"data-site-radio", "data-site-radio-src"} {
		if strings.Contains(html, marker) != visible {
			t.Errorf("mainLayout(visible=%v) marker %q present = %v; want %v", visible, marker, !visible, visible)
		}
	}
}

func TestSearchTopResults(t *testing.T) {
	app := newTestApp(t)
	for q, want := range map[string]string{
		"form": "/components/form", "forms": "/components/form", "table": "/components/datatable",
		"data table": "/components/datatable", "datatable": "/components/datatable", "stack": "/components/stack",
		"cli": "/docs/cli", "sidebar": "/components/sidebar", "modal": "/components/modal",
		"button": "/components/button", "card": "/components/card", "hero": "/components/hero",
		"toast": "/components/toast", "tabs": "/components/tabs", "palette": "/components/commandpalette",
		"command palette": "/components/commandpalette", "auth": "/docs/auth", "migrations": "/docs/migrations",
		"theming": "/docs/theming", "theme": "/docs/theming", "search": "/docs/search",
		"site search": "/docs/site-search", "static export": "/docs/static-export", "deploy": "/docs/deploy",
		"dark mode": "/docs/theming", "pal": "/components/commandpalette", "datat": "/components/datatable",
	} {
		rec := appServe(app, http.MethodGet, sitesearch.Root+"query?limit=3&q="+url.QueryEscape(q))
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: %d %s", q, rec.Code, rec.Body)
		}
		var out struct{ Results []sitesearch.Result }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Results) == 0 || out.Results[0].URL != want {
			t.Errorf("%q: top=%+v, want %s", q, out.Results, want)
		}
	}
}

func TestSearchPageAnswers(t *testing.T) {
	page := body(t, "/search?q=datatable")
	first := strings.Index(page, `class="fui-search-results__title"`)
	if first < 0 || !strings.Contains(page[first:min(len(page), first+120)], `/components/datatable`) {
		t.Error("DataTable is not first result on /search?q=datatable")
	}
	mustContain(t, "/search", page, `href="/search"`, `data-cui-open="site-command-palette"`)
}

var styleRegistryE2ESentinel = style.Contribute(func(ss *style.StyleSheet) {
	ss.Rule(".__test-style-registry-package-init-sentinel").Set("color", "{colors.primary}").End()
})

func TestStyleRegistry_PackageInitReachesAppCSS(t *testing.T) {
	_ = styleRegistryE2ESentinel
	if n := strings.Count(body(t, "/__gofastr/app.css"), ".__test-style-registry-package-init-sentinel"); n != 1 {
		t.Errorf("style.Contribute sentinel count in app.css = %d, want 1", n)
	}
}

func TestArchSSR_HiddenWidgetNotInlined(t *testing.T) {
	mustNotContain(t, "/components/modal", body(t, "/components/modal"), `data-cui-widget="site-demo-modal"`, `id="site-demo-modal-heading"`)
}

func TestArchSSR_DeepLinkWidgetInlined(t *testing.T) {
	mustContain(t, "deep-link modal", body(t, "/components/modal?modal=user-edit&user_id=42"),
		`data-cui-widget="site-demo-modal"`, `<dialog class="cui-widget cui-pos-center" data-cui-widget="site-demo-modal" open`)
}

func TestArchSSR_AutoMountWidgetInlined(t *testing.T) {
	app := newTestApp(t)
	for _, path := range []string{"/", "/get-started", "/components/", "/components/modal"} {
		mustContain(t, path, appBody(t, app, path), `data-cui-widget="site-toasts"`)
	}
}

func TestArchSSR_DeepLinkWidgetIsOpen(t *testing.T) {
	page := body(t, "/components/modal?modal=user-edit&user_id=42")
	idx := strings.Index(page, `data-cui-widget="site-demo-modal"`)
	if idx < 0 {
		t.Fatal("widget not in page")
	}
	tag := page[strings.LastIndex(page[:idx], "<") : idx+strings.Index(page[idx:], ">")+1]
	mustNotContain(t, "deep-link widget tag", tag, " hidden")
}

func TestArchSSR_BareURLHasNoHiddenWidgets(t *testing.T) {
	app := newTestApp(t)
	for _, path := range []string{"/components/modal", "/components/popover"} {
		mustNotContain(t, path, appBody(t, app, path),
			`data-cui-widget="site-demo-modal"`, `data-cui-widget="site-demo-drawer"`,
			`data-cui-widget="site-demo-bottomsheet"`, `data-cui-widget="site-demo-popover"`)
	}
}

func newSessionFetcher(t *testing.T, routes http.Handler) (func(path string) string, func() *http.Cookie) {
	t.Helper()
	var session *http.Cookie
	fetch := func(path string) string {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "localhost:8083"
		if session != nil {
			req.AddCookie(session)
		}
		routes.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d", path, rec.Code)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == "gofastr-session" {
				session = c
			}
		}
		return rec.Body.String()
	}
	return fetch, func() *http.Cookie { return session }
}

func TestArchSSR_ScopedWidgetsAbsentFromOtherPages(t *testing.T) {
	fetch, session := newSessionFetcher(t, newTestApp(t).Router())
	fetch("/")
	if session() == nil {
		t.Fatal("no runtime session cookie issued")
	}
	widgets := map[string]string{
		"site-demo-modal": "/components/modal", "site-demo-drawer": "/components/drawer",
		"site-demo-bottomsheet": "/components/bottomsheet", "site-demo-popover": "/components/popover",
		"guide-sidebar-drawer": "/components/sidebar", "guide-section-menu": "/components/section-menu",
		"ui-sidebar-drawer": "/components/sidebardrawertrigger",
	}
	for _, page := range []string{"/", "/components/modal", "/components/drawer", "/components/bottomsheet", "/components/popover", "/components/sidebar", "/components/section-menu", "/components/sidebardrawertrigger"} {
		catalog := fetch("/__gofastr/widgets?page=" + page)
		for name, showcase := range widgets {
			if got := strings.Contains(catalog, `"name":"`+name+`"`); got != (page == showcase) {
				t.Errorf("%s catalog contains %s = %v, want %v", page, name, got, page == showcase)
			}
		}
	}
	for _, page := range []string{"/components/modal", "/components/drawer"} {
		if got := strings.Contains(fetch(page+"?modal=user-edit&user_id=42"), `data-cui-widget="site-demo-modal"`); got != (page == "/components/modal") {
			t.Errorf("%s SSR deep-linked modal = %v", page, got)
		}
	}
	for _, page := range []string{"/", "/get-started", "/components/modal", "/components/drawer"} {
		mustContain(t, page, fetch(page), `data-cui-widget="site-toasts"`)
	}
}

func TestArchSSR_InlineLocationIsBeforeBodyClose(t *testing.T) {
	page := body(t, "/components/modal?modal=user-edit&user_id=42")
	wIdx, bClose := strings.Index(page, `data-cui-widget="site-demo-modal"`), strings.LastIndex(page, "</body>")
	if wIdx < 0 || bClose < 0 || wIdx > bClose {
		t.Fatalf("widget (%d) must appear before </body> (%d)", wIdx, bClose)
	}
}

func TestProjectPagesRenderTheirMarkdownOnce(t *testing.T) {
	read := 0
	s := newProjectDocScreen(projectPage{Path: "/x", File: "x.md", source: func(string) string { read++; return "# X\n\n## One\n\ntext\n\n## Two\n\ntext\n\n## Three\n\ntext\n" }})
	if read != 0 {
		t.Errorf("building the screen read its document %d times, want 0", read)
	}
	for range 2 {
		if s.Render() == "" || s.TOC() == "" {
			t.Fatal("the page or its outline is empty")
		}
	}
	if read != 1 {
		t.Errorf("two views read the document %d times, want 1", read)
	}
}
