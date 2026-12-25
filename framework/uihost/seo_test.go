package uihost

import (
	"context"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/seo"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	xhtml "golang.org/x/net/html"
)

type plainComp struct{}

func (plainComp) Render() render.HTML         { return html.Div(html.DivConfig{}, render.Text("hi")) }
func (plainComp) SetParams(map[string]string) {}

// Zero-Render SEO mixins that compose cleanly with htmlComp.
type (
	seoDesc      string
	seoTitle     string
	seoCanon     string
	seoRobots    string
	seoHead      string
	seoHreflangs []HreflangLink
	seoSchema    []seo.Thing
	seoArticle   app.ArticleMeta
	seoBundle    SEO
	ctxDesc      func(context.Context) string
	ctxTitle     func(context.Context) string
)

func (d seoDesc) ScreenDescription(context.Context) string     { return string(d) }
func (t seoTitle) ScreenTitle(context.Context) string          { return string(t) }
func (c seoCanon) ScreenCanonical() string                     { return string(c) }
func (r seoRobots) ScreenRobots() string                       { return string(r) }
func (h seoHead) HeadHTML() string                             { return string(h) }
func (h seoHreflangs) ScreenHreflangs() []HreflangLink         { return h }
func (s seoSchema) ScreenSchema(context.Context) []seo.Thing   { return s }
func (a seoArticle) ScreenArticle() app.ArticleMeta            { return app.ArticleMeta(a) }
func (b seoBundle) ScreenSEO(context.Context) SEO              { return SEO(b) }
func (f ctxDesc) ScreenDescription(ctx context.Context) string { return f(ctx) }
func (f ctxTitle) ScreenTitle(ctx context.Context) string      { return f(ctx) }

type staticPathsComp struct {
	plainComp
	fn func(context.Context) []map[string]string
}

func (c *staticPathsComp) StaticPaths(ctx context.Context) []map[string]string { return c.fn(ctx) }

func newManyItems(n, calls *int) *staticPathsComp {
	return &staticPathsComp{fn: func(context.Context) []map[string]string {
		if calls != nil {
			*calls++
		}
		out := make([]map[string]string, *n)
		for i := range out {
			out[i] = map[string]string{"id": strconv.Itoa(i)}
		}
		return out
	}}
}

func seoServe(t *testing.T, comp component.Component, opts ...Option) string {
	t.Helper()
	a := app.NewApp("seo")
	a.SetDefaultLayout(bareLayout("main"))
	a.RegisterScreen(app.NewScreen("/", comp).WithTitle("Home"), nil)
	return get(New(a, opts...), "/").Body.String()
}

func renderHeadPage(t *testing.T, opts ...Option) string {
	t.Helper()
	return seoServe(t, htmlComp("<p>Home</p>"), opts...)
}

func renderScreenHeadPage(t *testing.T, head string) string {
	t.Helper()
	return seoServe(t, tkHead{htmlComp: "<div>SEO</div>", head: head})
}

func renderBundleSEOPage(t *testing.T, s SEO) string {
	t.Helper()
	return seoServe(t, tkSEO{htmlComp: "<div>SEO</div>", seo: s})
}

func seoPageBody(path string, comp component.Component, opts ...Option) string {
	a := app.NewApp("x")
	a.Register(path, comp, nil)
	return get(New(a, opts...), path).Body.String()
}

func wantAbsentFold(t *testing.T, got, sub string) {
	t.Helper()
	wantAbsent(t, strings.ToLower(got), strings.ToLower(sub))
}

// --- Sitemap & robots.txt ---

func TestSitemap404WithoutOption(t *testing.T) {
	wantNot200(t, get(newTestHost(map[string]component.Component{"/": &plainComp{}}), "/sitemap.xml"), "/sitemap.xml")
}

func TestSitemapXMLBasic(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": &plainComp{}, "/about": &plainComp{}},
		WithSitemap(SitemapConfig{BaseURL: "https://example.com"}))
	w := get(ds, "/sitemap.xml")
	wantStatus(t, w, http.StatusOK)
	wantHeaderContains(t, w, "Content-Type", "xml")
	wantHeadContains(t, w.Body.String(),
		`<?xml version="1.0" encoding="UTF-8"?>`, `xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"`,
		`<loc>https://example.com/</loc>`, `<loc>https://example.com/about</loc>`,
	)
}

func TestSitemapExpandsDynamicRoutes(t *testing.T) {
	prods := &staticPathsComp{fn: func(context.Context) []map[string]string {
		return []map[string]string{{"slug": "alpha"}, {"slug": "beta"}}
	}}
	ds := newTestHost(map[string]component.Component{"/": &plainComp{}, "/products/:slug": prods},
		WithSitemap(SitemapConfig{BaseURL: "https://example.com"}))
	body := getOK(t, ds, "/sitemap.xml")
	wantAbsent(t, body, ":slug")
	wantContains(t, body, "/products/alpha", "/products/beta")
}

func TestSitemapKeepsKeyOneSegment(t *testing.T) {
	keyed := &staticPathsComp{fn: func(context.Context) []map[string]string {
		return []map[string]string{{"id": "a/b"}, {"id": "c d"}}
	}}
	ds := newTestHost(map[string]component.Component{"/orders/:id": keyed}, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}))
	wantContains(t, getOK(t, ds, "/sitemap.xml"),
		"<loc>https://example.com/orders/a%2Fb</loc>", "<loc>https://example.com/orders/c%20d</loc>")
	wantStatus(t, get(ds, "/orders/a%2Fb"), http.StatusOK)
}

func TestSitemapSkipsDynamicWithoutStaticPaths(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": &plainComp{}, "/u/:id": &plainComp{}},
		WithSitemap(SitemapConfig{BaseURL: "https://example.com"}))
	wantAbsent(t, getOK(t, ds, "/sitemap.xml"), ":id", "/u/")
}

func TestSitemapExcludePaths(t *testing.T) {
	ds := newTestHost(map[string]component.Component{
		"/": &plainComp{}, "/admin": &plainComp{}, "/admin/users": &plainComp{}, "/about": &plainComp{},
	}, WithSitemap(SitemapConfig{BaseURL: "https://example.com", ExcludePaths: []string{"/admin"}}))
	body := getOK(t, ds, "/sitemap.xml")
	wantAbsent(t, body, "/admin")
	wantContains(t, body, "/about")
}

func TestSitemapOmitsPolicyGatedScreens(t *testing.T) {
	signedIn := app.PolicyFunc(func(ctx context.Context) app.Decision {
		if r := app.RequestFromContext(ctx); r != nil && r.Header.Get("X-Test-User") != "" {
			return decide.Allow()
		}
		return decide.Redirect("/login")
	})
	ds := newScreenHost([]*app.Screen{
		app.NewScreen("/app/dash", &plainComp{}).WithPolicy(signedIn),
		app.NewScreen("/app/blocked", &plainComp{}).WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return decide.Block(403) })),
	}, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}))
	for _, hdrs := range [][]string{nil, {"X-Test-User", "u1"}} {
		body := getOK(t, ds, "/sitemap.xml", hdrs...)
		wantContains(t, body, `<loc>https://example.com/</loc>`)
		wantAbsent(t, body, "/app/")
	}
}

func TestSitemapStaticPathsPerLocale(t *testing.T) {
	slugs := &staticPathsComp{fn: func(ctx context.Context) []map[string]string {
		if _, tag, _ := i18n.PathLocale(ctx); tag == "es" {
			return []map[string]string{{"slug": "acerca"}}
		}
		return []map[string]string{{"slug": "about"}}
	}}
	ds := newTestHost(map[string]component.Component{"/p/:slug": slugs}, WithSitemap(SitemapConfig{BaseURL: "https://x.test"}))
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	doc, _ := ds.SitemapXML("")
	wantContains(t, doc, "<loc>https://x.test/p/about</loc>", "<loc>https://x.test/es/p/acerca</loc>")
	wantAbsent(t, doc, "https://x.test/es/p/about", "https://x.test/p/acerca")
}

func localeReportSitemap(allow func(tag string) bool, prefixed ...string) string {
	a := app.NewApp("x")
	a.RegisterScreen(app.NewScreen("/report", htmlComp("report")).WithPolicy(app.PolicyFunc(func(ctx context.Context) app.Decision {
		if _, tag, _ := i18n.PathLocale(ctx); !allow(tag) {
			return app.Decision{Kind: app.DecisionBlock, Status: http.StatusNotFound}
		}
		return app.Decision{Kind: app.DecisionAllow}
	})), nil)
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://x.test"}))
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: prefixed})
	doc, _ := ds.SitemapXML("")
	return doc
}

func TestSitemapPolicyPerLocale(t *testing.T) {
	doc := localeReportSitemap(func(tag string) bool { return tag != "es" }, "es", "fr")
	wantAbsent(t, doc, "https://x.test/es/report")
	wantContains(t, doc, "<loc>https://x.test/report</loc>", "<loc>https://x.test/fr/report</loc>",
		`hreflang="fr" href="https://x.test/fr/report"`, `hreflang="x-default" href="https://x.test/report"`)
}

func TestSitemapXDefaultFollowsDefault(t *testing.T) {
	doc := localeReportSitemap(func(tag string) bool { return tag == "es" }, "es")
	wantContains(t, doc, "<loc>https://x.test/es/report</loc>")
	wantAbsent(t, doc, `href="https://x.test/report"`, "<loc>https://x.test/report<")
}

func sitemapRouter(items component.Component) (*UIHost, http.Handler) {
	ds := newTestHost(map[string]component.Component{"/items/:id": items}, WithSitemap(SitemapConfig{BaseURL: "https://x.test"}))
	r := router.New()
	ds.Mount(r)
	return ds, r
}

func TestSitemapSplitsPastURLCap(t *testing.T) {
	n := sitemapMaxURLs + 1
	_, h := sitemapRouter(newManyItems(&n, nil))
	index := getOK(t, h, "/sitemap.xml")
	wantContains(t, index, "<sitemapindex", "<loc>https://x.test/sitemap/1.xml</loc>", "<loc>https://x.test/sitemap/2.xml</loc>")
	wantAbsent(t, index, "<urlset", "/sitemap/3.xml")

	total := 0
	for i, want := range []int{sitemapMaxURLs, 1} {
		part := getOK(t, h, "/sitemap/"+strconv.Itoa(i+1)+".xml")
		wantPrefix(t, part, `<?xml`, "part")
		wantContains(t, part, "<urlset")
		got := strings.Count(part, "<url>")
		wantEqual(t, got, want, "part "+strconv.Itoa(i+1))
		total += got
	}
	wantEqual(t, total, sitemapMaxURLs+1, "total URLs")
	wantStatus(t, get(h, "/sitemap/3.xml"), http.StatusNotFound)
}

func TestSitemapSplitsPastByteCap(t *testing.T) {
	entry := func(name string) string { return name + strings.Repeat("_", 40-len(name)) }
	entries := []string{entry("ENTRY-A"), entry("ENTRY-B"), entry("ENTRY-C"), entry("ENTRY-D")}
	open := "<urlset>\n"
	limit := len(sitemapXMLHead) + len(open) + len(sitemapURLSetClose) + 80
	files := splitSitemap("https://x.test", "2026-10-30", open, entries, 10, limit)
	wantEqual(t, len(files), 3, "split file count")
	for _, f := range files[1:] {
		if len(f.Body) > limit {
			t.Errorf("%s is %d bytes, over %d cap", f.Path, len(f.Body), limit)
		}
	}
	wantContains(t, files[1].Body, "ENTRY-B")
	wantAbsent(t, files[1].Body, "ENTRY-C")
	wantContains(t, files[2].Body, "ENTRY-D")

	one := splitSitemap("https://x.test", "2026-10-30", open, entries[:2], 10, limit)
	wantEqual(t, len(one), 1, "at-cap file count")
	wantEqual(t, one[0].Path, "/sitemap.xml", "at-cap path")
	wantEqual(t, len(splitSitemap("https://x.test", "2026-10-30", open, entries[:1], 10, limit-80+10)), 1, "oversize file count")
}

func TestSitemapFilesKeepPerLocale(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/about": htmlComp("about")}, WithSitemap(SitemapConfig{BaseURL: "https://x.test"}))
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	var asked []string
	files, _ := ds.SitemapFiles("", func(p string) bool { asked = append(asked, p); return p != "/es/about" })
	wantContains(t, files[0].Body, "<loc>https://x.test/about</loc>", `hreflang="x-default" href="https://x.test/about"`)
	wantAbsent(t, files[0].Body, "https://x.test/es/about")
	wantEqual(t, slices.Contains(asked, "/es/about") && slices.Contains(asked, "/about"), true, "asked both locales")
}

func TestSitemapDevRendersEachTime(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV", "1")
	n, calls := 1, 0
	_, h := sitemapRouter(newManyItems(&n, &calls))
	getOK(t, h, "/sitemap.xml")
	getOK(t, h, "/sitemap.xml")
	wantEqual(t, calls, 2, "dev StaticPaths calls")
}

func TestSitemapRenderIsMemoised(t *testing.T) {
	n, calls := 2, 0
	ds, h := sitemapRouter(newManyItems(&n, &calls))
	getOK(t, h, "/sitemap.xml")
	getOK(t, h, "/sitemap.xml")
	wantEqual(t, calls, 1, "memoised calls")
	ds.sitemapMemo.at = time.Now().Add(-sitemapTTL - time.Second)
	n = 3
	doc := getOK(t, h, "/sitemap.xml")
	wantEqual(t, calls, 2, "expired calls")
	wantContains(t, doc, "https://x.test/items/2")
}

func TestRobotsDefaultsToAllow(t *testing.T) {
	wantContains(t, getOK(t, New(app.NewApp("x"), WithRobots(RobotsConfig{})), "/robots.txt"), "User-agent: *", "Allow: /")
}

func TestRobotsCustomRules(t *testing.T) {
	ds := New(app.NewApp("x"), WithRobots(RobotsConfig{
		UserAgent: "GPTBot", Disallow: []string{"/private", "/admin"}, CrawlDelay: 5, SitemapURL: "https://example.com/sitemap.xml",
	}))
	wantContains(t, getOK(t, ds, "/robots.txt"),
		"User-agent: GPTBot", "Disallow: /private", "Disallow: /admin", "Crawl-delay: 5", "Sitemap: https://example.com/sitemap.xml")
}

func TestRobotsDerivesSitemapFromBaseURL(t *testing.T) {
	ds := New(app.NewApp("x"), WithSitemap(SitemapConfig{BaseURL: "https://example.com"}), WithRobots(RobotsConfig{}))
	wantContains(t, getOK(t, ds, "/robots.txt"), "Sitemap: https://example.com/sitemap.xml")
}

func TestRobots404WithoutOption(t *testing.T) {
	wantNot200(t, get(New(app.NewApp("x")), "/robots.txt"), "/robots.txt")
}

// --- Hreflang, canonical, robots meta, JSON-LD, and ScreenSEO bundle ---

func TestHreflangEmitsAlternateLinks(t *testing.T) {
	body := seoPageBody("/about", struct {
		htmlComp
		seoHreflangs
	}{"<div>hi</div>", seoHreflangs{
		{Lang: "en", URL: "https://example.com/en/about"},
		{Lang: "es", URL: "https://example.com/es/about"},
		{Lang: "x-default", URL: "https://example.com/about"},
	}})
	wantHeadContains(t, body,
		`<link rel="alternate" hreflang="en" href="https://example.com/en/about">`,
		`<link rel="alternate" hreflang="es" href="https://example.com/es/about">`,
		`<link rel="alternate" hreflang="x-default" href="https://example.com/about">`,
	)
}

func TestCanonicalLink(t *testing.T) {
	body := seoPageBody("/", struct {
		htmlComp
		seoCanon
	}{"<div>hi</div>", "https://example.com/canonical-path"})
	wantHeadContains(t, body, `<link rel="canonical" href="https://example.com/canonical-path">`)
}

func TestScreenSchemaEmitsJSONLD(t *testing.T) {
	art := seo.NewArticle()
	art.Headline, art.URL = "Hello World", "https://example.com/posts/hello"
	body := seoPageBody("/post", struct {
		htmlComp
		seoSchema
	}{"<div>post</div>", seoSchema{art}})
	wantHeadContains(t, body, `<script type="application/ld+json">`, `"headline":"Hello World"`)
}

func TestSEOBundleEmitsAllTags(t *testing.T) {
	comp := tkSEO{htmlComp: "<div>hi</div>", seo: SEO{
		Description: "Bundle desc", Canonical: "https://example.com/c",
		Hreflangs: []HreflangLink{{Lang: "fr", URL: "https://example.com/fr"}},
		Robots:    "noindex", OG: &OG{Title: "OGT", Image: "/og.png"},
		Twitter: &TwitterCard{Card: "summary", Title: "TwT"}, Schema: []seo.Thing{seo.NewArticle()},
	}}
	wantHeadContains(t, seoPageBody("/", comp),
		`<meta name="description" content="Bundle desc">`, `<link rel="canonical" href="https://example.com/c">`,
		`<link rel="alternate" hreflang="fr" href="https://example.com/fr">`, `<meta name="robots" content="noindex">`,
		`<meta property="og:title" content="OGT">`, `<meta property="og:image" content="/og.png">`,
		`<meta name="twitter:card" content="summary">`, `<meta name="twitter:title" content="TwT">`,
		`<script type="application/ld+json">`, `"@type":"Article"`,
	)
}

func TestSEOBundleDescriptionOverrides(t *testing.T) {
	body := seoPageBody("/", struct {
		htmlComp
		seoDesc
		seoBundle
	}{"<div>hi</div>", "From describer", seoBundle{Description: "From bundle"}})
	wantHeadContains(t, body, `content="From bundle"`)
	wantHeadAbsent(t, body, `content="From describer"`)
}

func TestPerPageOGBeatsGlobal(t *testing.T) {
	comp := tkSEO{htmlComp: "<div>hi</div>", seo: SEO{OG: &OG{Title: "Per-page OG title"}}}
	body := strings.ReplaceAll(seoPageBody("/product", comp, WithOpenGraph(OG{Title: "Global site title", Description: "Global site desc"})), ` data-cui-page-meta=""`, "")
	wantContains(t, body, `content="Per-page OG title"`, `content="Global site desc"`)
	wantAbsent(t, body, `content="Global site title"`)
	wantEqual(t, strings.Count(body, `property="og:title"`), 1, "og:title count")
	if strings.Index(body, `content="Per-page OG title"`) > strings.Index(body, `content="Global site desc"`) {
		t.Error("site-wide og:description appears before per-page og:title")
	}
}

func TestSEOBundleFallsThroughEmptyFields(t *testing.T) {
	body := seoPageBody("/", struct {
		htmlComp
		seoDesc
		seoCanon
		seoBundle
	}{"<div>hi</div>", "fallback desc", "https://example.com/c-fallback", seoBundle{Robots: "noindex"}})
	wantHeadContains(t, body, `content="fallback desc"`, `href="https://example.com/c-fallback"`, `content="noindex"`)
}

func TestScreenRobotsEmitsMeta(t *testing.T) {
	body := seoPageBody("/draft", struct {
		htmlComp
		seoRobots
	}{"<div>hi</div>", "noindex,nofollow"})
	wantHeadContains(t, body, `<meta name="robots" content="noindex,nofollow">`)
}

func TestSEOBundleRobotsBeatsScreenRobots(t *testing.T) {
	body := seoPageBody("/", struct {
		htmlComp
		seoRobots
		seoBundle
	}{"<div>hi</div>", "from-interface", seoBundle{Robots: "noindex"}})
	wantHeadContains(t, body, `<meta name="robots" content="noindex">`)
	wantHeadAbsent(t, body, "from-interface")
}

func TestWithRobotsMetaGlobal(t *testing.T) {
	wantHeadContains(t, seoPageBody("/", &plainComp{}, WithRobotsMeta("noindex")), `<meta name="robots" content="noindex">`)
}

// --- Social tag overrides, og:title/description/image, resolvers, and edge cases ---

func TestSiteSocialOverrideReadsTheHeadAsHTML(t *testing.T) {
	site := []string{
		`<meta property="og:title" content="Site">`, `<meta property="og:type" content="website">`,
		`<meta name="twitter:card" content="summary">`, `<meta name="twitter:title" content="Site">`,
		`<meta property="og:image" content="https://x.test/i.png">`,
	}
	head := `<META PROPERTY='og:title' content='Page'><!-- <meta property="og:type" content="article"> -->` +
		`<meta name = "TWITTER:CARD" content="large"><meta property="twitter:title" content="Page"><meta content="x" property=og:image>`
	wantEqual(t, strings.Join(siteTagsNotOverridden(site, head), "\n"), `<meta property="og:type" content="website">`, "kept site tags")
}

func TestOGDescriptionFollowsThePage(t *testing.T) {
	page, bare := tkDesc{htmlComp: "<p>page</p>", desc: "Page text."}, tkDesc{htmlComp: "<p>page</p>"}
	own := struct {
		htmlComp
		seoDesc
		seoBundle
	}{"<p>page</p>", "Page text.", seoBundle{OG: &OG{Description: "Own card text."}}}

	ds := newTestHost(map[string]component.Component{"/page": page, "/bare": bare, "/own": own},
		WithDescription("Site text."), WithOpenGraph(OG{Title: "Site", Type: "website"}))
	for _, tc := range []struct {
		path, want string
		comp       component.Component
	}{
		{"/page", "Page text.", page}, {"/bare", "Site text.", bare}, {"/own", "Own card text.", own},
	} {
		head := strings.ReplaceAll(ds.screenHeadHTML(context.Background(), tc.path, tc.comp), ` data-cui-page-meta=""`, "")
		wantEqual(t, strings.Count(head, `property="og:description"`), 1, tc.path+" og:description")
		wantContains(t, head, `<meta property="og:description" content="`+tc.want+`">`)
	}
	wantContains(t, getOK(t, ds, "/page"), `property="og:description" content="Page text."`)

	plain := newTestApp("plain", map[string]component.Component{"/page": page})
	wantAbsent(t, New(plain, WithDescription("Site text.")).screenHeadHTML(context.Background(), "/page", page), "og:")
	for _, opts := range [][]Option{
		{WithDescription("Site text."), WithHeadHTML(`<meta property="og:title" content="Site">`)},
		{WithOpenGraph(OG{Title: "Site"}), WithHeadHTML(`<meta property="og:description" content="Host card.">`)},
	} {
		wantEqual(t, strings.Count(getOK(t, New(plain, opts...), "/page"), `property="og:description"`), 1, "head og:description")
	}
}

var (
	ogTitleRe = regexp.MustCompile(`property="og:title" content="([^"]*)"`)
	htmlTitRe = regexp.MustCompile(`<title>([^<]*)</title>`)
)

func ogTitlesIn(body string) []string {
	if !strings.Contains(body, `property="og:title"`) {
		body = stdhtml.UnescapeString(body)
	}
	var got []string
	for _, m := range ogTitleRe.FindAllStringSubmatch(body, -1) {
		got = append(got, stdhtml.UnescapeString(m[1]))
	}
	return got
}

func ogTitlesOf(t *testing.T, ds *UIHost, path string, partial bool) []string {
	t.Helper()
	if partial {
		return ogTitlesIn(get(ds, path, "X-Gofastr-Navigate", "1").Body.String())
	}
	return ogTitlesIn(get(ds, path).Body.String())
}

func titleOf(page string) string {
	if m := htmlTitRe.FindStringSubmatch(page); m != nil {
		return stdhtml.UnescapeString(m[1])
	}
	return ""
}

func resolvedScreen(runs *int) *app.Screen {
	order := app.NewKey[string]("order")
	comp := struct {
		htmlComp
		ctxTitle
		ctxDesc
	}{
		"<p>page</p>",
		func(ctx context.Context) string { v, _ := order.Get(ctx); return v },
		func(ctx context.Context) string {
			if v, err := order.Get(ctx); err == nil {
				return "About " + v
			}
			return "unresolved"
		},
	}
	return app.NewScreen("/order", comp).Resolve(order.From(func(context.Context) (string, error) { *runs++; return "Order 42", nil }))
}

func assertOGTitlePair(t *testing.T, label string, ds *UIHost, path, want string) {
	t.Helper()
	for _, partial := range []bool{false, true} {
		if got := ogTitlesOf(t, ds, path, partial); !slices.Equal(got, []string{want}) {
			t.Errorf("%s %s partial=%v: og:title = %q, want [%q]", label, path, partial, got, want)
		}
	}
}

func TestOGTitleFollowsThePage(t *testing.T) {
	a := app.NewApp("Site")
	a.Register("/page", tkTitled{htmlComp: "<p>page</p>", title: "Security"}, nil)
	a.Register("/bare", tkTitled{htmlComp: "<p>page</p>"}, nil)
	a.Register("/own", struct {
		htmlComp
		seoTitle
		seoBundle
	}{"<p>page</p>", "Security", seoBundle{OG: &OG{Title: "Own title"}}}, nil)
	a.Register("/quoted", tkTitled{htmlComp: "<p>page</p>", title: `5" <b>pipe</b>`}, nil)
	a.RegisterScreen(resolvedScreen(new(int)), nil)
	typed, raw := WithOpenGraph(OG{Title: "Typed", Type: "website"}), WithHeadHTML(`<meta property="og:title" content="Raw"><meta name="x" content="kept">`)

	for _, host := range []struct {
		name, site string
		opts       []Option
	}{
		{"typed", "Typed", []Option{typed}}, {"raw", "Raw", []Option{raw}}, {"both", "Raw", []Option{typed, raw}},
	} {
		ds := New(a, host.opts...)
		for path, want := range map[string]string{
			"/page": "Security — Site", "/bare": host.site, "/own": "Own title",
			"/quoted": `5" <b>pipe</b> — Site`, "/order": "Order 42 — Site",
		} {
			assertOGTitlePair(t, host.name, ds, path, want)
		}
	}
	wantEqual(t, len(ogTitlesOf(t, New(a), "/page", false)), 0, "no-OG og:title count")
}

func shareTitles(serve http.HandlerFunc, path string, partial bool) (status int, title string, og []string) {
	var hdrs []string
	if partial {
		hdrs = []string{"X-Gofastr-Navigate", "1", "X-Gofastr-From", "/"}
	}
	w := get(serve, path, hdrs...)
	if partial {
		title, _ = url.PathUnescape(w.Header().Get("X-Gofastr-Title"))
	} else {
		title = titleOf(w.Body.String())
	}
	return w.Code, title, ogTitlesIn(w.Body.String())
}

func checkRecoveryShareTitles(t *testing.T, name string) {
	t.Helper()
	a := app.NewApp(name)
	a.SetDefaultLayout(bareLayout("root"))
	a.Register("/", tkTitled{htmlComp: "<p>page</p>", title: "Home"}, nil)
	a.Register("/broken", fnComp(func(context.Context) render.HTML { panic("broken") }), nil)
	a.Register("/twice", struct {
		htmlComp
		seoTitle
		seoBundle
		seoHead
	}{"<p>page</p>", "Twice", seoBundle{OG: &OG{Title: "Own title"}},
		`<meta property="og:title" content="Raw own"><meta property="og:type" content="article">`}, nil)
	ds := New(a, WithOpenGraph(OG{Title: "Typed", Type: "website"}))
	gone := func(w http.ResponseWriter, r *http.Request) {
		ds.RenderScreen(w, r, tkTitled{htmlComp: "<p>page</p>", title: "Order gone & closed"}, ScreenResponse{Status: http.StatusGone})
	}
	okH := func(w http.ResponseWriter, r *http.Request) {
		ds.RenderScreen(w, r, tkTitled{htmlComp: "<p>page</p>", title: "Orders"}, ScreenResponse{})
	}
	for _, tc := range []struct {
		what, path string
		status     int
		serve      http.HandlerFunc
	}{
		{"missing", "/missing", http.StatusNotFound, ds.ServeHTTP},
		{"broken", "/broken", http.StatusInternalServerError, ds.ServeHTTP},
		{"RenderScreen gone", "/", http.StatusGone, gone},
		{"RenderScreen ok", "/", http.StatusOK, okH},
	} {
		for _, partial := range []bool{false, true} {
			status, title, got := shareTitles(tc.serve, tc.path, partial)
			if status != tc.status || title == "" || !slices.Equal(got, []string{title}) {
				t.Errorf("app %q %s partial=%v: status=%d og=%q want [%q]", name, tc.what, partial, status, got, title)
			}
		}
	}
	page, _ := ds.RenderStaticNotFoundPage(context.Background(), "/404")
	wantEqual(t, slices.Equal(ogTitlesIn(page), []string{titleOf(page)}), true, "exported 404 og:title")
	wantEqual(t, slices.Equal(ogTitlesOf(t, ds, "/twice", false), []string{"Own title"}), true, "/twice og:title")
}

func TestRecoveryPagesShareTheirOwnTitle(t *testing.T) {
	for _, name := range []string{"Site", ""} {
		checkRecoveryShareTitles(t, name)
	}
}

func TestOneOGTitleAtTheEdges(t *testing.T) {
	a := app.NewApp("Site")
	a.Register("/bare", tkTitled{htmlComp: "<p>page</p>"}, nil)
	a.Register("/article", struct {
		htmlComp
		seoTitle
		seoHead
	}{"<p>page</p>", "Release notes", `<meta property="og:title" content="What shipped"><meta property="og:image" content="/a.png"><meta property="og:image" content="/b.png">`}, nil, app.AsArticle())
	for _, tc := range []struct {
		what, path, want string
		opt              Option
	}{
		{"no site title", "/bare", "Site", WithOpenGraph(OG{Type: "website"})},
		{"repeated site title", "/bare", "Old", WithHeadHTML(`<meta property="og:title" content="Old"><meta property="og:title" content="New">`)},
		{"option given twice", "/bare", "New", func(ds *UIHost) { WithOpenGraph(OG{Title: "Old"})(ds); WithOpenGraph(OG{Title: "New"})(ds) }},
		{"article", "/article", "What shipped", WithOpenGraph(OG{Title: "Typed"})},
	} {
		assertOGTitlePair(t, tc.what, New(a, tc.opt), tc.path, tc.want)
	}
	wantEqual(t, strings.Count(getOK(t, New(a), "/article"), `property="og:image"`), 2, "article og:image count")
}

func TestHeadResolverSeesTheOverlay(t *testing.T) {
	origin := app.NewKey[string]("origin")
	a := app.NewApp("Site")
	a.RegisterScreen(app.NewScreen("/orders/42", struct {
		htmlComp
		seoTitle
		ctxDesc
	}{"<p>page</p>", "Order", func(ctx context.Context) string { s, _ := origin.Get(ctx); return "From " + s }}).
		Resolve(origin.From(func(ctx context.Context) (string, error) { return app.OverlayOriginFromContext(ctx), nil })), nil)
	res, err := a.RenderOverlayResult(context.Background(), "/orders/42", "/orders", app.ScreenDrawer)
	wantNoErr(t, err)
	ds := New(a)
	wantContains(t, ds.screenHeadHTML(ds.withOutcome(context.Background(), res), "/orders/42", res.Component), "From /orders")
}

func TestHeadReadsTheRoutesResolvers(t *testing.T) {
	a, runs := app.NewApp("Site"), 0
	a.RegisterScreen(resolvedScreen(&runs), nil)
	ds := New(a)
	for _, hdrs := range [][]string{nil, {"X-Gofastr-Navigate", "1"}} {
		runs = 0
		wantContains(t, stdhtml.UnescapeString(getOK(t, ds, "/order", hdrs...)), `name="description" content="About Order 42"`)
		wantEqual(t, runs, 1, "resolver runs")
	}
}

func TestLLMMDReadsTheRoutesResolvers(t *testing.T) {
	a, runs := app.NewApp("Site"), 0
	a.RegisterScreen(resolvedScreen(&runs), nil)
	body := getOK(t, New(a, WithPublicLLMMD()), "/order/llm.md")
	wantContains(t, body, `"About Order 42"`)
	wantAbsent(t, body, "unresolved")
	wantEqual(t, runs, 1, "resolver runs")
}

func TestLLMMDDescriptionSeesTheRouteMatch(t *testing.T) {
	order := app.NewKey[string]("order")
	a := app.NewApp("Site")
	comp := &struct {
		plainComp
		ctxDesc
	}{ctxDesc: func(ctx context.Context) string {
		if v, err := order.Get(ctx); err == nil {
			return "About " + v
		}
		return "unresolved"
	}}
	a.RegisterScreen(app.NewScreen("/orders/:id", comp).Resolve(order.From(func(ctx context.Context) (string, error) {
		m, _ := app.MatchFromContext(ctx)
		return "Order " + m.Param("id"), nil
	})), nil)
	wantContains(t, getOK(t, New(a, WithPublicLLMMD()), "/orders/42/llm.md"), `description: "About Order 42"`)
}

func assertSubCounts(t *testing.T, label, body string, want map[string]int) {
	t.Helper()
	for s, n := range want {
		wantEqual(t, strings.Count(body, s), n, label+" count("+s+")")
	}
}

func TestPageImageReplacesTheHostHeadsImage(t *testing.T) {
	body := seoPageBody("/page", tkSEO{htmlComp: "<p>page</p>", seo: SEO{OG: &OG{Image: "https://x.test/page.png"}}},
		WithHeadHTML(`<meta property="og:image" content="https://x.test/site.png"><meta property="og:image:width" content="10"><meta name="x" content="kept">`))
	assertSubCounts(t, "page image", body, map[string]int{
		"https://x.test/page.png": 1, "https://x.test/site.png": 0, "og:image:width": 0, `name="x" content="kept"`: 1,
	})
}

func TestPageReplacesTheSitesTwitterTags(t *testing.T) {
	a := app.NewApp("Site")
	a.Register("/page", struct {
		htmlComp
		seoDesc
		seoBundle
	}{"<p>page</p>", "Page text.", seoBundle{OG: &OG{Image: "https://x.test/page.png"}}}, nil)
	a.Register("/titled", tkTitled{htmlComp: "<p>page</p>", title: "Security"}, nil)
	a.Register("/bare", tkTitled{htmlComp: "<p>page</p>"}, nil)
	card := TwitterCard{Card: "summary", Title: "Site title", Description: "Site text", Image: "https://x.test/site.png"}
	og := OG{Description: "Site card", Type: "website"}
	for name, opts := range map[string][]Option{
		"typed": {WithTwitterCard(card), WithOpenGraph(og)},
		"raw":   {WithHeadHTML(strings.Join(append(twitterTags(card), ogTags(og)...), ""))},
	} {
		ds := New(a, opts...)
		for path, want := range map[string]map[string]int{
			"/page":   {"Site title": 1, "Site text": 0, "Site card": 0, "site.png": 0, `og:description" content="Page text."`: 1, "summary": 1},
			"/titled": {"Site title": 0, "Site text": 1, "Site card": 1, "site.png": 1, "summary": 1},
			"/bare":   {"Site title": 1, "Site text": 1, "Site card": 1, "site.png": 1, "summary": 1},
		} {
			assertSubCounts(t, name+" "+path, getOK(t, ds, path), want)
		}
	}
}

func assertTwitterFields(t *testing.T, label, body, title, desc string) {
	t.Helper()
	for field, val := range map[string]string{"title": title, "description": desc} {
		wantEqual(t, strings.Count(body, "twitter:"+field), 1, label+" twitter:"+field)
		wantContains(t, body, `name="twitter:`+field+`" content="`+val+`">`)
	}
	wantAbsent(t, body, `"og:`)
}

func TestTwitterOnlySiteSharesThePage(t *testing.T) {
	a := app.NewApp("Site")
	a.Register("/page", tkTitledDesc{htmlComp: "<p>page</p>", title: "Security", desc: "Page text."}, nil)
	a.Register("/bare", tkTitled{htmlComp: "<p>page</p>"}, nil)
	card := TwitterCard{Card: "summary", Title: "Site title", Description: "Site text"}
	for name, opts := range map[string][]Option{
		"typed": {WithTwitterCard(card)},
		"raw":   {WithHeadHTML(strings.Join(twitterTags(card), ""))},
	} {
		ds := New(a, opts...)
		assertTwitterFields(t, name+" /page", getOK(t, ds, "/page"), "Security — Site", "Page text.")
		assertTwitterFields(t, name+" /bare", getOK(t, ds, "/bare"), "Site title", "Site text")
	}
}

func TestImageAltStaysWithItsImage(t *testing.T) {
	pageOG := seoBundle{OG: &OG{Image: "https://x.test/page.png"}}
	ds := newTestHost(map[string]component.Component{
		"/alt": struct {
			htmlComp
			seoBundle
			seoHead
		}{"<p>page</p>", pageOG, `<meta property="og:image:alt" content="A chart">`},
		"/two": struct {
			htmlComp
			seoBundle
			seoHead
		}{"<p>page</p>", pageOG, `<meta property="og:image" content="/other.png"><meta property="og:image:alt" content="Other">`},
		"/bare": tkTitled{htmlComp: "<p>page</p>"},
	}, WithOpenGraph(OG{Image: "https://x.test/site.png"}), WithHeadHTML(`<meta property="og:image:alt" content="The site">`))
	re := regexp.MustCompile(`property="(og:image[^"]*)" content="([^"]*)"`)
	for path, want := range map[string]string{
		"/alt": "og:image https://x.test/page.png, og:image:alt A chart", "/two": "og:image https://x.test/page.png",
		"/bare": "og:image https://x.test/site.png, og:image:alt The site",
	} {
		var got []string
		for _, m := range re.FindAllStringSubmatch(getOK(t, ds, path), -1) {
			got = append(got, m[1]+" "+m[2])
		}
		wantEqual(t, strings.Join(got, ", "), want, path)
	}
}

func TestRemovedTagLeavesNoScript(t *testing.T) {
	for _, tag := range []string{`<meta property="og:title" content="x">`, `<meta name="description" content="x">`} {
		rest, _ := splitSocialTags("<" + tag + "script>alert(1)")
		rest, _ = scanDescriptions(rest, 0)
		wantAbsent(t, rest, "<script", tag)
	}
}

func TestArticleLeavesTheScreensOGAlone(t *testing.T) {
	own := &OG{Description: "Own"}
	wantEqual(t, mergeArticleOG(own, app.ArticleMeta{Headline: "News"}, nil).Title, "News", "merged Title")
	wantEqual(t, *own, OG{Description: "Own"}, "screen OG unchanged")
}

// --- Article SEO, partial head, and extended Open Graph ---

func sampleArticleComp() tkArticle {
	return tkArticle{
		htmlComp: "<h1>Hello</h1><p>The body.</p>",
		meta:     app.ArticleMeta{Headline: "Hello World", Author: "Ada Lovelace", DatePublished: "2026-08-01T00:00:00Z", Description: "A post."},
	}
}

func TestScreenArticleSynthesizesMetadata(t *testing.T) {
	wantHeadContains(t, seoPageBody("/post", sampleArticleComp()),
		"<article>", `"@type":"Article"`, `"headline":"Hello World"`, `"@type":"Person"`,
		`"name":"Ada Lovelace"`, `"datePublished":"2026-08-01T00:00:00Z"`, `"description":"A post."`,
		`<meta property="og:type" content="article">`, `<meta property="og:title" content="Hello World">`,
	)
}

func TestScreenArticleDoesNotDuplicateSchema(t *testing.T) {
	art := seo.NewArticle()
	art.Headline = "From Schema"
	body := seoPageBody("/p", struct {
		htmlComp
		seoArticle
		seoSchema
	}{"<p>x</p>", seoArticle{Headline: "From Meta"}, seoSchema{art}})
	wantEqual(t, strings.Count(body, `"@type":"Article"`), 1, "Article count")
	wantHeadContains(t, body, `"headline":"From Schema"`)
	wantHeadAbsent(t, body, `"headline":"From Meta"`)
}

func TestScreenArticleDoesNotDuplicatePointerSchema(t *testing.T) {
	explicit := seo.NewArticle()
	explicit.Headline = "From Pointer Schema"
	for _, tc := range []struct {
		name, wantHeadline, absentHeadline string
		comp                               component.Component
		opts                               []app.ScreenOption
	}{
		{"ScreenArticle with ScreenSchema pointer", `"headline":"From Pointer Schema"`, `"headline":"From Meta"`,
			struct {
				htmlComp
				seoArticle
				seoSchema
			}{"<p>x</p>", seoArticle{Headline: "From Meta"}, seoSchema{&explicit}}, nil},
		{"AsArticle with ScreenSEO pointer", `"headline":"From Pointer Schema"`, `"headline":"From Title"`,
			struct {
				htmlComp
				seoTitle
				seoBundle
			}{"<p>x</p>", "From Title", seoBundle{Schema: []seo.Thing{&explicit}}}, []app.ScreenOption{app.AsArticle()}},
		{"typed nil *seo.Article still synthesizes", `"headline":"From Meta"`, "",
			struct {
				htmlComp
				seoArticle
				seoSchema
			}{"<p>x</p>", seoArticle{Headline: "From Meta"}, seoSchema{(*seo.Article)(nil)}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app.NewApp("ptr-dup")
			a.Register("/p", tc.comp, nil, tc.opts...)
			body := getOK(t, New(a), "/p")
			wantEqual(t, strings.Count(body, `"@type":"Article"`), 1, "Article count")
			wantHeadContains(t, body, tc.wantHeadline)
			if tc.absentHeadline != "" {
				wantHeadAbsent(t, body, tc.absentHeadline)
			}
		})
	}
}

func TestScreenArticlePreservesExplicitOG(t *testing.T) {
	body := seoPageBody("/p", struct {
		htmlComp
		seoArticle
		seoBundle
	}{"<p>x</p>", seoArticle{Headline: "From Meta", Description: "From Meta Desc"}, seoBundle{OG: &OG{Type: "website", Title: "Custom Title"}}})
	wantHeadContains(t, body, `<meta property="og:type" content="website">`, `<meta property="og:title" content="Custom Title">`)
	wantHeadAbsent(t, body, `og:type" content="article"`)
}

func TestAsArticleDerivesFromScreenTitle(t *testing.T) {
	a := app.NewApp("plain")
	a.Register("/p", tkTitledDesc{htmlComp: "<h1>My Post</h1><p>The prose.</p>", title: "My Post", desc: "A normal screen turned article."}, nil, app.AsArticle())
	wantHeadContains(t, getOK(t, New(a), "/p"),
		"<article>", `"headline":"My Post"`, `"description":"A normal screen turned article."`,
		`<meta property="og:type" content="article">`, `<meta property="og:title" content="My Post">`,
	)
}

func TestArticleHeadlineTitlePanicServes(t *testing.T) {
	calls := 0
	a := app.NewApp("art-boom")
	a.SetDefaultLayout(bareLayout("art-boom"))
	a.Register("/p", struct {
		htmlComp
		ctxTitle
	}{"<p>The prose.</p>", func(context.Context) string {
		calls++
		if calls >= 2 {
			panic("test: article title boom")
		}
		return "Boom Post"
	}}, nil, app.AsArticle())
	var rec *httptest.ResponseRecorder
	noPanic(t, func() { rec = get(New(a), "/p") })
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "The prose.")
}

func TestArticleOGTypeReplacesSiteOGType(t *testing.T) {
	body := seoPageBody("/post", sampleArticleComp(),
		WithOpenGraph(OG{Type: "website", Title: "Site", Image: "https://x.test/i.png"}), WithTwitterCard(TwitterCard{Card: "summary"}))
	assertSubCounts(t, "article OG", body, map[string]int{`property="og:type"`: 1, `property="og:title"`: 1, `property="og:image"`: 1})
	wantHeadAbsent(t, body, `content="website"`, `content="Site"`)
	wantHeadContains(t, body, `name="twitter:card" content="summary"`)
}

func partialPageHead(t *testing.T, ds *UIHost, path string, comp component.Component) string {
	t.Helper()
	tag := ds.partialHead(context.Background(), path, "en", comp).String()
	z := xhtml.NewTokenizer(strings.NewReader(tag))
	z.Next()
	for _, a := range z.Token().Attr {
		if a.Key == "data-cui-page-head" {
			return a.Val
		}
	}
	t.Fatalf("partial head missing data-cui-page-head: %s", tag)
	return ""
}

func TestSiteSocialTagsRideThePartialHead(t *testing.T) {
	post, home := sampleArticleComp(), htmlComp("<p>Home</p>")
	ds := newTestHost(map[string]component.Component{"/post": post, "/": home},
		WithOpenGraph(OG{Type: "website", Title: "Site"}), WithTwitterCard(TwitterCard{Card: "summary"}))
	wantContains(t, partialPageHead(t, ds, "/", home),
		`<meta data-cui-page-meta="" property="og:type" content="website">`,
		`<meta data-cui-page-meta="" property="og:title" content="Site">`,
		`<meta data-cui-page-meta="" name="twitter:card" content="summary">`,
	)
	postHead := partialPageHead(t, ds, "/post", post)
	wantEqual(t, strings.Count(postHead, `property="og:type"`), 1, "post og:type count")
	wantHeadAbsent(t, postHead, `content="website"`)
	wantHeadContains(t, postHead, `name="twitter:card" content="summary"`)
	wantContains(t, getOK(t, ds, "/"), `<meta data-cui-page-meta="" property="og:type" content="website">`)
}

var socialHeads = []string{
	``, `<meta name="description" content="Ship: now"><link rel="canonical" href="https://x.test/a">`,
	`<meta property="og:title" content="T">`, `<META NAME = "TWITTER:CARD" content=x>`,
	`<meta property=" og:image ">`, `<meta property="&#111;g:title">`,
	`<meta name="tw` + "\u0130" + `tter:card">`, `<meta property="art` + "\u0130" + `cle:published_time" content="2026-01-01">`,
	`<meta property="article:tag" content="go">`, `<!-- <meta property="og:type"> -->`,
	`<meta property="blog:title">`, `<meta property="og` + "\r\n" + `:title">`, `<meta property="OG:TITLE" content="T">`,
}

func TestSocialKeyShortcutMissesNoTag(t *testing.T) {
	for _, head := range socialHeads {
		if keys := readSocialKeys(head); len(keys) > 0 && !mayHoldSocialKey(head) {
			t.Errorf("%q sets %v and shortcut skipped it", head, keys)
		}
	}
	if n := testing.AllocsPerRun(10, func() { socialKeys(socialHeads[1]) }); n != 0 {
		t.Errorf("non-social head allocated %v times", n)
	}
}

func FuzzSocialKeyShortcut(f *testing.F) {
	for _, head := range socialHeads {
		f.Add(head)
	}
	f.Fuzz(func(t *testing.T, head string) {
		if keys := readSocialKeys(head); len(keys) > 0 && !mayHoldSocialKey(head) {
			t.Fatalf("%q sets %v and shortcut skipped it", head, keys)
		}
	})
}

func TestOGSiteNameLocaleAndArticleTags(t *testing.T) {
	comp := tkSEO{htmlComp: "<p>post</p>", seo: SEO{OG: &OG{
		Title: "Post Title", Type: "article", SiteName: `Acme & "Friends"`, Locale: "en_US",
		Article: &OGArticle{
			PublishedTime: "2026-12-23T00:00:00Z", ModifiedTime: "2026-12-24T00:00:00Z",
			Author: `Ada <script>alert(1)</script>`, Tags: []string{"go", "", `web&"ssr"`},
		},
	}}}
	body := seoPageBody("/post", comp, WithHeadHTML(
		`<meta property="og:site_name" content="Site Default"><meta property="og:locale" content="fr_FR">`+
			`<meta property="article:published_time" content="2020-01-01"><meta property="article:author" content="Site Author">`,
	))
	wantHeadContains(t, body,
		`<meta property="og:site_name" content="Acme &amp; &#34;Friends&#34;">`, `<meta property="og:locale" content="en_US">`,
		`<meta property="article:published_time" content="2026-12-23T00:00:00Z">`, `<meta property="article:modified_time" content="2026-12-24T00:00:00Z">`,
		`<meta property="article:author" content="Ada &lt;script&gt;alert(1)&lt;/script&gt;">`,
		`<meta property="article:tag" content="go">`, `<meta property="article:tag" content="web&amp;&#34;ssr&#34;">`,
	)
	wantHeadAbsent(t, body, "Site Default", "fr_FR", "2020-01-01", "Site Author")
	wantEqual(t, strings.Count(body, `property="article:tag"`), 2, "article:tag count")
}

func TestScreenArticleDoesNotDuplicateBlogPosting(t *testing.T) {
	bpVal, bpPtr := seo.NewBlogPosting(), seo.NewBlogPosting()
	bpVal.Headline, bpPtr.Headline = "From BlogPosting", "From Pointer BlogPosting"
	for _, tc := range []struct {
		name  string
		thing seo.Thing
	}{{"value", bpVal}, {"pointer", &bpPtr}} {
		t.Run(tc.name, func(t *testing.T) {
			body := seoPageBody("/post", struct {
				htmlComp
				seoArticle
				seoSchema
			}{"<p>blog</p>", seoArticle{Headline: "From Meta"}, seoSchema{tc.thing}})
			wantHeadContains(t, body, `"@type":"BlogPosting"`)
			wantHeadAbsent(t, body, `"@type":"Article"`)
		})
	}
}

func TestWithOpenGraphSiteNameLocaleAndArticle(t *testing.T) {
	t.Run("escapes site_name, locale, modified_time, author, and tags", func(t *testing.T) {
		body := seoPageBody("/", htmlComp("<p>post</p>"), WithOpenGraph(OG{
			Title: "Home", SiteName: `Acme & "Co"`, Locale: `en_US"&<>`,
			Article: &OGArticle{PublishedTime: "2026-12-23T00:00:00Z", ModifiedTime: `2026-12-24"&<>`, Author: "Ada", Tags: []string{`go&"1"`, "ssr"}},
		}))
		wantHeadContains(t, body,
			`<meta property="og:site_name" content="Acme &amp; &#34;Co&#34;">`, `<meta property="og:locale" content="en_US&#34;&amp;&lt;&gt;">`,
			`<meta property="article:published_time" content="2026-12-23T00:00:00Z">`, `<meta property="article:modified_time" content="2026-12-24&#34;&amp;&lt;&gt;">`,
			`<meta property="article:author" content="Ada">`, `<meta property="article:tag" content="go&amp;&#34;1&#34;">`, `<meta property="article:tag" content="ssr">`,
		)
	})
	t.Run("keeps repeated article:author and article:tag in one markup", func(t *testing.T) {
		body := seoPageBody("/", htmlComp("<p>post</p>"), WithHeadHTML(
			`<meta property="article:author" content="Ada"><meta property="article:author" content="Grace">`+
				`<meta property="article:tag" content="go"><meta property="article:tag" content="ssr">`,
		))
		wantHeadContains(t, body,
			`<meta property="article:author" content="Ada">`, `<meta property="article:author" content="Grace">`,
			`<meta property="article:tag" content="go">`, `<meta property="article:tag" content="ssr">`,
		)
	})
}

// --- Organization JSON-LD ---

func TestOrganizationJSONLD_RenderShape(t *testing.T) {
	ds := newISOHost(WithOrganization(OrganizationConfig{
		Name: "Acme Test Co", URL: "https://acme.test", Email: "hello@acme.test",
		Address: PostalAddress{Street: "1 Test Way", Locality: "Testville", Region: "TS", Country: "US"},
		SameAs:  []string{"https://github.com/acme"},
	}))
	ld := ds.organizationJSONLD()
	wantPrefix(t, ld, `<script type="application/ld+json">`, "org JSON-LD")
	var doc map[string]any
	mustUnmarshalJSON(t, []byte(strings.TrimSuffix(strings.TrimPrefix(ld, `<script type="application/ld+json">`), "</"+"script>")), &doc)
	wantMapValues(t, doc, map[string]any{"@context": "https://schema.org", "@type": "Organization", "name": "Acme Test Co", "url": "https://acme.test"})
	wantMapValues(t, doc["contactPoint"].(map[string]any), map[string]any{"contactType": "customer support", "email": "hello@acme.test"})
	wantMapValues(t, doc["address"].(map[string]any), map[string]any{
		"@type": "PostalAddress", "streetAddress": "1 Test Way", "addressLocality": "Testville", "addressRegion": "TS", "addressCountry": "US",
	})
	if _, ok := doc["sameAs"].([]any); !ok {
		t.Errorf("sameAs missing: %v", doc["sameAs"])
	}
	if _, ok := doc["logo"]; ok {
		t.Errorf("logo emitted though unset: %v", doc["logo"])
	}
}

func TestOrganizationJSONLD_OmittedWhenUnset(t *testing.T) {
	ds := newISOHost()
	wantEqual(t, ds.organizationJSONLD(), "", "unset organizationJSONLD")
	wantAbsent(t, doGet(ds, "/", "").Body.String(), "application/ld+json")
}

func TestOrganizationJSONLD_InPageHead(t *testing.T) {
	ds := newISOHost(WithOrganization(OrganizationConfig{
		Name: "Acme Test Co", URL: "https://acme.test", Email: "hi@acme.test", Address: PostalAddress{Street: "1 Way", Country: "US"},
	}))
	wantContains(t, doGet(ds, "/", "").Body.String(), `<script type="application/ld+json">`, `"Organization"`, `"contactPoint"`, `"PostalAddress"`)
}

func TestOrganizationJSONLD_EscapingGuard(t *testing.T) {
	ds := newISOHost(WithOrganization(OrganizationConfig{
		Name: `Acme </script><script>alert(1)</script>`, URL: "https://acme.test", Email: "hi@acme.test",
	}))
	page := doGet(ds, "/", "").Body.String()
	wantAbsent(t, page, "</script><script>")
	wantContains(t, page, `Acme \u003c/script\u003e`, `"Organization"`)
}

// --- Head scrub, URL scheme gates, and JSON-LD security ---

var dangerousHeadTags = []struct{ name, payload, forbidden string }{
	{"meta-refresh", `<meta http-equiv="refresh" content="0;url=https://evil.example">`, `http-equiv="refresh"`},
	{"iframe", `<iframe src="https://evil.example/frame"></iframe>`, `<iframe`},
	{"object", `<object data="https://evil.example/p.swf"></object>`, `<object`},
	{"embed", `<embed src="https://evil.example/p.swf">`, `<embed`},
	{"base-js", `<base href="javascript:alert(1)">`, `<base`},
	{"link-modulepreload-js", `<link rel="modulepreload" href="javascript:alert(1)">`, `javascript:`},
	{"link-preload-script", `<link rel="preload" as="script" href="https://evil.example/x.js">`, `rel="preload"`},
	{"style", `<style>body{display:none}</style>`, `<style>`},
	{"svg", `<svg><circle></circle></svg>`, `<svg>`},
	{"audio", `<audio src="https://evil.example/a.mp3" autoplay></audio>`, `<audio`},
	{"form", `<form action="https://evil.example/submit"></form>`, `<form`},
	{"img", `<img src="https://evil.example/p.png">`, `<img`},
	{"marquee", `<marquee>x</marquee>`, `<marquee`},
	{"svg-unclosed", `<svg onload=alert(document.cookie)>`, `<svg`},
	{"iframe-unclosed", `<iframe src=x onload=alert(1)>`, `<iframe`},
	{"details-unclosed", `<details ontoggle=alert(1)>`, `<details`},
	{"video-unclosed", `<video onloadstart=alert(1) src=x>`, `<video`},
}

func TestWithHeadHTML_StripsDangerousTags(t *testing.T) {
	for _, tc := range dangerousHeadTags {
		t.Run(tc.name, func(t *testing.T) { wantAbsent(t, renderHeadPage(t, WithHeadHTML(tc.payload)), tc.forbidden) })
	}
}

func TestSEOScreen_StripsDangerousTags(t *testing.T) {
	for _, tc := range dangerousHeadTags {
		t.Run(tc.name, func(t *testing.T) { wantAbsent(t, renderScreenHeadPage(t, tc.payload), tc.forbidden) })
	}
}

func TestHeadHTML_NeutralisesAutofocusXSS(t *testing.T) {
	for _, tc := range []struct{ name, payload string }{
		{"input", `<input type=hidden onfocus=alert(1) autofocus>`},
		{"select", `<select autofocus onfocus=alert(document.cookie)></select>`},
		{"textarea", `<textarea autofocus oninput=alert(1)></textarea>`},
		{"keygen", `<keygen autofocus onfocus=alert(1)>`},
		{"slash-sep", `<input/onfocus=alert(1)/autofocus>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, page := range []string{renderHeadPage(t, WithHeadHTML(tc.payload)), renderScreenHeadPage(t, tc.payload)} {
				wantAbsent(t, strings.ToLower(page), "onfocus", "oninput", "autofocus")
			}
		})
	}
}

var dangerousURLs = []string{
	"javascript:alert(1)", "data:text/html,<svg/onload=1>", "file:///etc/passwd",
	"blob:https://evil.example/123", "//evil.example/payload", "https://example.com/%0d%0aX-Test:1",
}

func TestSEO_TypedURLsRejectUnsafeSchemes(t *testing.T) {
	checks := map[string]func(string) Option{
		"canonical": WithCanonicalURL, "og-image": func(u string) Option { return WithOpenGraph(OG{Image: u}) },
		"og-url": func(u string) Option { return WithOpenGraph(OG{URL: u}) }, "twitter-image": func(u string) Option { return WithTwitterCard(TwitterCard{Image: u}) },
	}
	for label, opt := range checks {
		for _, u := range dangerousURLs {
			t.Run(label+"/"+u, func(t *testing.T) { wantAbsentFold(t, renderHeadPage(t, opt(u)), u) })
		}
	}
}

func TestSEO_BundleURLsRejectUnsafeSchemes(t *testing.T) {
	checks := map[string]func(string) SEO{
		"canonical": func(u string) SEO { return SEO{Canonical: u} }, "og-image": func(u string) SEO { return SEO{OG: &OG{Image: u}} },
		"og-url": func(u string) SEO { return SEO{OG: &OG{URL: u}} }, "tw-image": func(u string) SEO { return SEO{Twitter: &TwitterCard{Image: u}} },
	}
	for label, mk := range checks {
		for _, u := range dangerousURLs {
			t.Run(label+"/"+u, func(t *testing.T) { wantAbsentFold(t, renderBundleSEOPage(t, mk(u)), u) })
		}
	}
}

func TestSEO_BundleURLsAcceptHTTPS(t *testing.T) {
	wantContains(t, renderBundleSEOPage(t, SEO{Canonical: "https://example.com/about"}), `href="https://example.com/about"`)
}

func TestSEO_TypedURLsAcceptHTTPS(t *testing.T) {
	wantContains(t, renderHeadPage(t, WithCanonicalURL("https://example.com/about")), `href="https://example.com/about"`)
}

func TestHeadLinkRelSpellingBypass(t *testing.T) {
	for _, tc := range []struct{ name, payload string }{
		{"eq-whitespace", `<link rel = "preload" as="script" href="https://evil.example/x.js">`},
		{"value-padding", `<link rel=" preload " as="script" href="https://evil.example/x.js">`},
		{"token-list", `<link rel="modulepreload preload" href="https://evil.example/x.js">`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantAbsent(t, renderHeadPage(t, WithHeadHTML(tc.payload)), `https://evil.example/x.js`)
			wantAbsent(t, renderScreenHeadPage(t, tc.payload), `https://evil.example/x.js`)
		})
	}
	wantAbsent(t, renderHeadPage(t, WithHeadHTML(`<link rel="preload" as="script" href="https://evil.example/x.js">`)), `https://evil.example/x.js`)
}

func TestHeadURLOnFaviconAndPreconnect(t *testing.T) {
	for _, u := range dangerousURLs {
		t.Run("favicon/"+u, func(t *testing.T) { wantAbsentFold(t, renderHeadPage(t, WithFavicon(u)), u) })
		t.Run("preconnect/"+u, func(t *testing.T) { wantAbsentFold(t, renderHeadPage(t, WithPreconnect(u)), u) })
	}
	wantContains(t, renderHeadPage(t, WithFavicon("/favicon.png")), `href="/favicon.png"`)
	wantContains(t, renderHeadPage(t, WithPreconnect("https://cdn.example")), `https://cdn.example`)
}

func TestSEOJSONLDSchemeDropped(t *testing.T) {
	hostile := func(u string) seo.Article {
		art := seo.NewArticle()
		art.Headline, art.URL, art.Image = "Hostile", u, u
		return art
	}
	for _, u := range []struct{ name, url, marker string }{
		{"javascript", "javascript:alert(1)", "javascript:alert(1)"},
		{"data", "data:text/html,<svg/onload=1>", "data:text/html,"},
		{"file", "file:///etc/passwd", "file:///etc/passwd"},
		{"blob", "blob:https://evil.example/123", "blob:https://evil.example/123"},
		{"protocol-relative", "//evil.example/payload", "//evil.example/payload"},
	} {
		t.Run("render/"+u.name, func(t *testing.T) { wantAbsent(t, string(seo.Render(hostile(u.url))), u.marker) })
		t.Run("page/"+u.name, func(t *testing.T) {
			wantAbsent(t, renderBundleSEOPage(t, SEO{Schema: []seo.Thing{hostile(u.url)}}), u.marker)
		})
	}
	wantAbsent(t, renderBundleSEOPage(t, SEO{OG: &OG{Image: "javascript:alert(1)"}}), "javascript:alert(1)")
	safe := seo.NewArticle()
	safe.Headline, safe.Image = "Safe", "https://example.com/hero.png"
	wantContains(t, renderBundleSEOPage(t, SEO{Schema: []seo.Thing{safe}}), "https://example.com/hero.png")
}
