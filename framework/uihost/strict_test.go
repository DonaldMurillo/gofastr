package uihost

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/axecov"
)

type routeMap = map[string]component.Component

// bareScreen renders content but declares no title, description, or SEO.
type bareScreen struct{}

func (s *bareScreen) Render() render.HTML { return html.Div(html.DivConfig{}, render.HTML("hi")) }

// describedScreen declares title + description via the metadata interfaces.
type describedScreen struct{}

func (s *describedScreen) Render() render.HTML                          { return html.Div(html.DivConfig{}, render.HTML("hi")) }
func (s *describedScreen) SetParams(map[string]string)                  {}
func (s *describedScreen) ScreenTitle(ctx context.Context) string       { return "Pricing" }
func (s *describedScreen) ScreenDescription(ctx context.Context) string { return "Plans and prices." }

type optedOutScreen struct{ tkTitled }

func (optedOutScreen) ScreenSEO(context.Context) SEO { return SEO{} }

type bareParamScreen struct{ bareScreen }

func (*bareParamScreen) SetParams(map[string]string) {}

type paramPathsScreen struct {
	describedScreen
	paths []map[string]string
}

func (s *paramPathsScreen) StaticPaths(context.Context) []map[string]string { return s.paths }

func strictSiteOptions() []Option {
	return []Option{
		WithStrict(),
		WithDescription("A demo app."),
		WithFavicon("/static/favicon.svg"),
		WithSitemap(SitemapConfig{BaseURL: "https://example.com"}),
		WithRobots(RobotsConfig{}),
	}
}

func applyOption(ds *UIHost, opt Option) { opt(ds) }

func mountPanic(t *testing.T, ds *UIHost) (msg string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			msg = r.(string)
		}
	}()
	ds.Mount(router.New())
	return ""
}

func wantMountOK(t *testing.T, ds *UIHost) {
	t.Helper()
	if msg := mountPanic(t, ds); msg != "" {
		t.Fatalf("unexpected strict panic:\n%s", msg)
	}
}

func strictApp(routes routeMap) *app.App {
	a := app.NewApp("demo")
	for _, p := range slices.Sorted(maps.Keys(routes)) {
		a.Register(p, routes[p], nil)
	}
	return a
}

func strictHost(routes routeMap, extra ...Option) *UIHost {
	return New(strictApp(routes), append(strictSiteOptions(), extra...)...)
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func devAxeTempDir(t *testing.T, scanned ...string) string {
	t.Helper()
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GOFASTR_DEV", "1")
	for _, p := range scanned {
		if err := axecov.Record(".", p, "dark"); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type footerLink struct{ Label, Href string }

func chromeFooter(links ...footerLink) component.Component {
	var b strings.Builder
	b.WriteString(`<footer><nav aria-label="Legal"><p>Legal</p><ul>`)
	for _, l := range links {
		fmt.Fprintf(&b, `<li><a href=%q>%s</a></li>`, l.Href, l.Label)
	}
	b.WriteString(`</ul></nav></footer>`)
	return htmlComp(b.String())
}

func linkHost(t *testing.T, mkOpts func() []Option, chrome ...component.Component) *UIHost {
	t.Helper()
	a := strictApp(routeMap{"/": &describedScreen{}})
	a.SetDefaultLayout(footerLayout("marketing", chrome...))
	return New(a, mkOpts()...)
}

func footerHost(routes routeMap, links ...footerLink) *UIHost {
	a := strictApp(routes)
	a.SetDefaultLayout(footerLayout("marketing", chromeFooter(links...)))
	return New(a, strictSiteOptions()...)
}

func bootCheckPanic(t *testing.T, ds *UIHost, afterMount func(r *router.Router)) (msg string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			msg = r.(string)
		}
	}()
	r := router.New()
	ds.Mount(r)
	if afterMount != nil {
		afterMount(r)
	}
	ds.ValidateBoot()
	return ""
}

func wantBootOK(t *testing.T, ds *UIHost, afterMount func(*router.Router)) {
	t.Helper()
	if msg := bootCheckPanic(t, ds, afterMount); msg != "" {
		t.Fatalf("unexpected boot panic:\n%s", msg)
	}
}

func wantAxeDemanded(t *testing.T, route string, screen component.Component, scanned string) {
	t.Helper()
	devAxeTempDir(t, "/")
	routes := routeMap{"/": &describedScreen{}, route: screen}
	wantContains(t, mountPanic(t, strictHost(routes)), `axe coverage: screen "`+route+`"`)
	if err := axecov.Record(".", scanned, "dark"); err != nil {
		t.Fatal(err)
	}
	wantMountOK(t, strictHost(routes))
}

func TestStrictPassesOnCompleteApp(t *testing.T) {
	wantMountOK(t, strictHost(routeMap{"/": &describedScreen{}}))
}

func TestStrictFlagsScreenMissingTitleAndDescription(t *testing.T) {
	wantContains(t, mountPanic(t, strictHost(routeMap{"/bare": &bareScreen{}})), "/bare", "title", "description")
}

func TestStrictZeroValueScreenSEOOptsOutOfDescription(t *testing.T) {
	opt := &optedOutScreen{tkTitled: tkTitled{htmlComp: htmlComp("<div>hi</div>"), title: "Internal"}}
	wantMountOK(t, strictHost(routeMap{"/internal": opt}))
}

func TestStrictSkipsNonPageScreens(t *testing.T) {
	a := strictApp(routeMap{"/": &describedScreen{}})
	a.RegisterScreen(app.NewDialog("/confirm", &bareScreen{}), nil)
	wantMountOK(t, New(a, strictSiteOptions()...))
}

func TestStrictFlagsMissingSiteSurface(t *testing.T) {
	ds := New(strictApp(routeMap{"/": &describedScreen{}}), WithStrict())
	wantContains(t, mountPanic(t, ds), "description", "icon", "sitemap", "robots")
}

func TestStrictOffByDefault(t *testing.T) {
	wantMountOK(t, New(strictApp(routeMap{"/bare": &bareScreen{}})))
}

func TestStrictAxeCoverageEnforcedInDevOnly(t *testing.T) {
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	routes := routeMap{"/": &describedScreen{}, "/pricing": &describedScreen{}}
	t.Run("prod boot ignores the manifest", func(t *testing.T) {
		t.Chdir(t.TempDir())
		wantMountOK(t, strictHost(routes))
	})
	t.Run("dev with no manifest warns and serves", func(t *testing.T) {
		devAxeTempDir(t)
		buf := captureLog(t)
		wantMountOK(t, strictHost(routes))
		wantContains(t, buf.String(), "axe coverage unverified")
	})
	t.Run("dev with a gap names the uncovered route", func(t *testing.T) {
		devAxeTempDir(t, "/")
		msg := mountPanic(t, strictHost(routes))
		wantContains(t, msg, "/pricing")
		wantAbsent(t, msg, `"/" `)
	})
	t.Run("dev with full coverage passes", func(t *testing.T) {
		devAxeTempDir(t, "/", "/pricing")
		wantMountOK(t, strictHost(routes))
	})
}

func TestStrictConfigWarnLevelLogsAndServes(t *testing.T) {
	buf := captureLog(t)
	ds := New(strictApp(routeMap{"/bare": &bareScreen{}}), WithStrict(StrictConfig{
		ScreenTitles: StrictWarn, ScreenDescriptions: StrictWarn, SiteDescription: StrictWarn,
		SiteIcon: StrictWarn, Sitemap: StrictWarn, Robots: StrictWarn,
	}))
	wantMountOK(t, ds)
	wantContains(t, buf.String(), "/bare", "title", "description", "sitemap")
}

func TestStrictConfigOffLevelIsSilent(t *testing.T) {
	buf := captureLog(t)
	ds := New(strictApp(routeMap{"/bare": &bareScreen{}}), WithStrict(StrictConfig{
		ScreenTitles: StrictOff, ScreenDescriptions: StrictOff, SiteDescription: StrictOff,
		SiteIcon: StrictOff, Sitemap: StrictOff, Robots: StrictOff, AxeCoverage: StrictOff,
	}))
	wantMountOK(t, ds)
	wantAbsent(t, buf.String(), "strict")
}

func TestStrictConfigMixedLevelsSplitCorrectly(t *testing.T) {
	buf := captureLog(t)
	ds := strictHost(routeMap{"/bare": &bareScreen{}})
	applyOption(ds, WithStrict(StrictConfig{ScreenDescriptions: StrictWarn}))
	msg := mountPanic(t, ds)
	wantContains(t, msg, "title")
	wantAbsent(t, msg, "description")
	wantContains(t, buf.String(), "description")
}

func TestStrictConfigExemptScreens(t *testing.T) {
	ds := strictHost(routeMap{"/": &describedScreen{}, "/machine/feed": &bareScreen{}, "/internal/tools/report": &bareScreen{}})
	applyOption(ds, WithStrict(StrictConfig{ExemptScreens: []string{"/machine/feed", "/internal/*"}}))
	wantMountOK(t, ds)
}

func TestStrictConfigManifestMissingCanBeEnforced(t *testing.T) {
	devAxeTempDir(t)
	ds := strictHost(routeMap{"/": &describedScreen{}})
	applyOption(ds, WithStrict(StrictConfig{AxeManifestMissing: StrictAbsenceEnforce}))
	wantContains(t, mountPanic(t, ds), "manifest")
}

func TestStrictAxeCoverageSkipsScreenlessApp(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOFASTR_DEV", "1")
	a := app.NewApp("demo")
	a.RegisterScreen(app.NewDialog("/confirm", &bareScreen{}), nil)
	wantMountOK(t, New(a, strictSiteOptions()...))
}

func TestStrictAxeCoverageResolvesDynamicRoutes(t *testing.T) {
	devAxeTempDir(t, "/", "/docs/install")
	wantMountOK(t, strictHost(routeMap{"/": &describedScreen{}, "/docs/:slug": &paramPathsScreen{paths: []map[string]string{{"slug": "install"}}}}))
}

func TestWithStrictBareCallResetsRelaxedConfig(t *testing.T) {
	ds := New(strictApp(routeMap{"/": &describedScreen{}}),
		WithStrict(StrictConfig{SiteDescription: StrictOff, SiteIcon: StrictOff, Sitemap: StrictOff, Robots: StrictOff}),
		WithStrict(),
	)
	wantContains(t, mountPanic(t, ds), "robots")
}

func TestWithStrictRejectsMultipleConfigs(t *testing.T) {
	mustPanic(t, func() { WithStrict(StrictConfig{}, StrictConfig{}) })
}

func TestStrictFlagsInvalidSitemapBaseURL(t *testing.T) {
	newHost := func(base string) *UIHost {
		return New(strictApp(routeMap{"/": &describedScreen{}}),
			WithStrict(), WithDescription("A demo app."), WithFavicon("/favicon.svg"),
			WithSitemap(SitemapConfig{BaseURL: base}), WithRobots(RobotsConfig{}),
		)
	}
	for _, bad := range []string{"", "example.com", "ftp://example.com", "https://user:pw@example.com", "https://example.com?x=1", "https://example.com?", "https://example.com/app"} {
		wantContains(t, mountPanic(t, newHost(bad)), "BaseURL")
	}
	wantMountOK(t, newHost("https://example.com/"))
}

func TestStrictCorruptManifestFailsBoot(t *testing.T) {
	dir := devAxeTempDir(t)
	if err := os.MkdirAll(filepath.Join(dir, ".gofastr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, axecov.FileName), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantContains(t, mountPanic(t, strictHost(routeMap{"/": &describedScreen{}})), "manifest")
}

func TestStrictDynamicRouteWithoutStaticPathsWarnsNotDemands(t *testing.T) {
	devAxeTempDir(t, "/")
	buf := captureLog(t)
	wantMountOK(t, strictHost(routeMap{"/": &describedScreen{}, "/orders/:id": &describedScreen{}}))
	wantContains(t, buf.String(), "/orders/:id", "StaticPaths")
}

func TestStrictDynamicRouteWithEmptyStaticPathsWarnsNotDemands(t *testing.T) {
	devAxeTempDir(t, "/")
	buf := captureLog(t)
	wantMountOK(t, strictHost(routeMap{"/": &describedScreen{}, "/orders/:id": &paramPathsScreen{}}))
	wantContains(t, buf.String(), "/orders/:id")
}

func TestStrictDynamicRouteWithStaticPathsIsDemanded(t *testing.T) {
	devAxeTempDir(t, "/")
	ds := strictHost(routeMap{"/": &describedScreen{}, "/docs/:slug": &paramPathsScreen{paths: []map[string]string{{"slug": "install"}}}})
	wantContains(t, mountPanic(t, ds), "/docs/:slug")
}

func TestStrictChecksConstrainedRoutes(t *testing.T) {
	ds := strictHost(routeMap{"/": &describedScreen{}, "/notes/:id:int": &bareParamScreen{}})
	wantContains(t, mountPanic(t, ds), `"/notes/:id:int": no title`)
}

func TestStrictAxeDemandsConstrainedRoute(t *testing.T) {
	wantAxeDemanded(t, "/notes/:id:int", &paramPathsScreen{paths: []map[string]string{{"id": "1"}}}, "/notes/1")
}

func TestStrictAxeDemandsLiteralBraceRoute(t *testing.T) {
	wantAxeDemanded(t, "/lit/{x", &describedScreen{}, "/lit/{x")
}

func TestStrictFlagsChromeLinkToUnregisteredPath(t *testing.T) {
	ds := linkHost(t, strictSiteOptions, chromeFooter(footerLink{"Terms", "/terms"}, footerLink{"Privacy", "/privacy"}))
	wantContains(t, bootCheckPanic(t, ds, nil), "/terms", "/privacy", `layout "marketing" chrome`)
}

func TestStrictChromeLinkToRegisteredPathPasses(t *testing.T) {
	wantBootOK(t, footerHost(routeMap{"/": &describedScreen{}, "/terms": &describedScreen{}}, footerLink{"Terms", "/terms"}), nil)
}

func TestStrictChromeLinkExclusions(t *testing.T) {
	for _, tc := range []struct{ name, href string }{
		{"external https", "https://example.com/pricing"}, {"external http", "http://example.com"},
		{"mailto", "mailto:support@example.com"}, {"protocol-relative", "//cdn.example.com/terms"},
		{"pure fragment", "#top"}, {"query-only", "?tab=legal"},
		{"host infra endpoint", "/__gofastr/app.css"}, {"brace placeholder", "/docs/{slug}"},
		{"colon placeholder", "/users/:id"}, {"wildcard placeholder", "/files/:path*"},
		{"angle placeholder", "/report/<year>"}, {"relative reference", "terms"},
		{"dot-relative reference", "./terms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantBootOK(t, linkHost(t, strictSiteOptions, chromeFooter(footerLink{"X", tc.href})), nil)
		})
	}
}

func TestStrictChromeLinkStripsFragmentAndQueryBeforeResolving(t *testing.T) {
	wantBootOK(t, footerHost(routeMap{"/": &describedScreen{}, "/terms": &describedScreen{}},
		footerLink{"Terms", "/terms#privacy-policy"}, footerLink{"Terms", "/terms?lang=de"}), nil)
}

func TestStrictChromeLinkResolvesDynamicRoute(t *testing.T) {
	wantBootOK(t, footerHost(routeMap{
		"/": &describedScreen{}, "/docs/:slug": &paramPathsScreen{paths: []map[string]string{{"slug": "install"}}},
	}, footerLink{"Docs", "/docs/install"}), nil)
}

func TestStrictChromeLinkToStaticFilePasses(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "brochure.pdf"), []byte("%PDF"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantBootOK(t, linkHost(t, func() []Option { return append(strictSiteOptions(), WithStaticDir(dir)) }, chromeFooter()), nil)
}

func TestStrictChromeLinkToCoreRouterGETRoutePasses(t *testing.T) {
	ds := linkHost(t, strictSiteOptions, chromeFooter(footerLink{"Export", "/export.csv"}))
	wantBootOK(t, ds, func(r *router.Router) {
		r.GetFunc("/export.csv", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	})
}

func TestStrictChromeLinkToRouteRegisteredAfterMountPasses(t *testing.T) {
	ds := linkHost(t, strictSiteOptions, chromeFooter(footerLink{"Back office", "/admin"}))
	wantBootOK(t, ds, func(r *router.Router) {
		r.GetFunc("/admin", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	})
	wantContains(t, bootCheckPanic(t, linkHost(t, strictSiteOptions, chromeFooter(footerLink{"Back office", "/admin"})), nil), "/admin")
}

func TestStrictChromeLinkToConfiguredArtifactsPass(t *testing.T) {
	opts := func() []Option {
		return append(strictSiteOptions(), WithPWA(PWAConfig{}), WithAgentReady(AgentReadyConfig{Title: "Demo", Summary: "A demo app."}))
	}
	ds := linkHost(t, opts, chromeFooter(
		footerLink{"Site map", "/sitemap.xml"}, footerLink{"Robots", "/robots.txt"},
		footerLink{"Install", "/manifest.webmanifest"}, footerLink{"LLM index", "/llms.txt"},
	))
	wantBootOK(t, ds, nil)
}

func TestStrictChromeLinkToUnconfiguredArtifactIsFlagged(t *testing.T) {
	ds := linkHost(t, func() []Option {
		return []Option{
			WithStrict(), WithDescription("A demo app."), WithFavicon("/static/favicon.svg"),
			WithStrict(StrictConfig{Sitemap: StrictWarn, Robots: StrictWarn}),
		}
	}, chromeFooter(footerLink{"Site map", "/sitemap.xml"}))
	wantContains(t, bootCheckPanic(t, ds, nil), "/sitemap.xml")
}

func TestStrictInternalLinksRespectsLevel(t *testing.T) {
	newHost := func(level StrictLevel) *UIHost {
		return linkHost(t, func() []Option {
			return append(strictSiteOptions(), WithStrict(StrictConfig{InternalLinks: level}))
		}, chromeFooter(footerLink{"Terms", "/terms"}))
	}
	t.Run("warn logs and serves", func(t *testing.T) {
		buf := captureLog(t)
		wantBootOK(t, newHost(StrictWarn), nil)
		wantContains(t, buf.String(), "/terms", "check=internal-links")
	})
	t.Run("off is silent", func(t *testing.T) {
		buf := captureLog(t)
		wantBootOK(t, newHost(StrictOff), nil)
		wantAbsent(t, buf.String(), "internal")
	})
}

func TestStrictInternalLinksRespectsExemptScreens(t *testing.T) {
	mkOpts := func(exempt []string) func() []Option {
		return func() []Option { return append(strictSiteOptions(), WithStrict(StrictConfig{ExemptScreens: exempt})) }
	}
	wantBootOK(t, linkHost(t, mkOpts([]string{"/machine/*"}), chromeFooter(footerLink{"Feed", "/machine/feed"})), nil)
	wantContains(t, bootCheckPanic(t, linkHost(t, mkOpts(nil), chromeFooter(footerLink{"Feed", "/machine/feed"})), nil), "/machine/feed")
}

func TestStrictChromeRenderFailureContainedByBuild(t *testing.T) {
	a := strictApp(routeMap{"/": &describedScreen{}})
	panicHeader := fnComp(func(context.Context) render.HTML { panic("needs request context") })
	a.SetDefaultLayout(chromeTestLayout("marketing", panicHeader, nil, chromeFooter(footerLink{"Terms", "/terms"})))
	wantContains(t, bootCheckPanic(t, New(a, strictSiteOptions()...), nil), "/terms")
}

func TestStrictChecksContextAwareChrome(t *testing.T) {
	a := strictApp(routeMap{"/": &describedScreen{}})
	a.SetDefaultLayout(headerLayout("marketing", fnComp(func(context.Context) render.HTML {
		return `<nav><a href="/dashboard">Dashboard</a></nav>`
	})))
	wantContains(t, bootCheckPanic(t, New(a, strictSiteOptions()...), nil), "/dashboard")
}

func TestStrictChecksPerScreenLayoutChrome(t *testing.T) {
	a := strictApp(routeMap{"/": &describedScreen{}})
	a.Register("/app", &describedScreen{}, sidebarLayout("app", htmlComp(`<nav><a href="/admin/console">Console</a></nav>`)))
	wantContains(t, bootCheckPanic(t, New(a, strictSiteOptions()...), nil), "/admin/console")
}

func TestExtractChromeHrefsUnescapesEntities(t *testing.T) {
	got := extractChromeHrefs(`<footer><a href="/docs?a=1&amp;b=2">Query</a><a href="/legal&amp;terms">Path</a></footer>`)
	if want := []string{"/docs?a=1&b=2", "/legal&terms"}; !slices.Equal(got, want) {
		t.Fatalf("extractChromeHrefs = %v, want %v", got, want)
	}
}

func TestStrictChromeLinkEntityEscapedHrefResolves(t *testing.T) {
	link := footerLink{"Legal", "/legal&amp;terms"}
	wantBootOK(t, footerHost(routeMap{"/": &describedScreen{}, "/legal&terms": &describedScreen{}}, link), nil)
	wantContains(t, bootCheckPanic(t, footerHost(routeMap{"/": &describedScreen{}}, link), nil), "/legal&terms")
}

func TestStrictChromeLinkPercentEncodedNonASCIIResolves(t *testing.T) {
	wantBootOK(t, footerHost(routeMap{"/": &describedScreen{}, "/docs/café": &describedScreen{}},
		footerLink{"Café docs", "/docs/caf%C3%A9"}), nil)
}

func TestStrictChromeLinkMalformedEscapeIsFlaggedNotCrash(t *testing.T) {
	for _, href := range []string{"/bad%zz", "/trailing%"} {
		wantContains(t, bootCheckPanic(t, linkHost(t, strictSiteOptions, chromeFooter(footerLink{"Broken", href})), nil), href)
	}
}

func TestStrictChromeLinkToUIHostEndpointsPass(t *testing.T) {
	seed := sha256.Sum256([]byte("gofastr strict jwks signing fixture"))
	signer := ed25519.NewKeyFromSeed(seed[:])
	for _, tc := range []struct {
		name, href string
		opt        Option
	}{
		{"llm-pages index", "/llm-pages.md", WithPublicLLMMD()},
		{"llms-full corpus", "/llms-full.txt", WithAgentReady(AgentReadyConfig{Title: "Demo", Summary: "A demo app.", FullText: "# Full\n"})},
		{"agent card", "/.well-known/agent-card.json", WithAgentCard(AgentCardConfig{Name: "Demo", Description: "d"})},
		{"jwks", "/.well-known/jwks.json", WithAgentReady(AgentReadyConfig{
			BaseURL:   "https://demo.example",
			AgentCard: &AgentCardConfig{Name: "Demo", Description: "d", SigningKeys: []AgentCardSigningKey{{KeyID: "k1", Signer: signer}}},
		})},
	} {
		t.Run(tc.name+" enabled", func(t *testing.T) {
			wantBootOK(t, linkHost(t, func() []Option { return append(strictSiteOptions(), tc.opt) }, chromeFooter(footerLink{tc.name, tc.href})), nil)
		})
		t.Run(tc.name+" disabled", func(t *testing.T) {
			wantContains(t, bootCheckPanic(t, linkHost(t, strictSiteOptions, chromeFooter(footerLink{tc.name, tc.href})), nil), tc.href)
		})
	}
}

func TestStrictChromeLinkUnderCatchAllRoutePassesUnverified(t *testing.T) {
	ds := linkHost(t, strictSiteOptions, chromeFooter(footerLink{"Nowhere", "/definitely/missing"}))
	wantBootOK(t, ds, func(r *router.Router) {
		r.GetFunc("/{path...}", func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) })
	})
}

func TestExtractChromeHrefs(t *testing.T) {
	got := extractChromeHrefs(`<div><a class="x" href="/a">A</a><a href='/b'>B</a><span data-href="/c">C</span>` +
		`<svg xlink:href="/d"></svg><a href="/a">dup</a><a href="">empty</a></div>`)
	if want := []string{"/a", "/b"}; !slices.Equal(got, want) {
		t.Fatalf("extractChromeHrefs = %v, want %v", got, want)
	}
}
