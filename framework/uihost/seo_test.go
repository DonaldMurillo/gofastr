package uihost

import (
	"context"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/seo"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type productPagesComp struct{ slug string }

func (p *productPagesComp) Render() render.HTML {
	return html.Div(html.DivConfig{}, render.Text("product "+p.slug))
}
func (p *productPagesComp) SetParams(params map[string]string) {
	p.slug = params["slug"]
}
func (p *productPagesComp) StaticPaths(ctx context.Context) []map[string]string {
	return []map[string]string{{"slug": "alpha"}, {"slug": "beta"}}
}

type plainComp struct{}

func (plainComp) Render() render.HTML         { return html.Div(html.DivConfig{}, render.Text("hi")) }
func (plainComp) SetParams(map[string]string) {}

func TestSitemap404WithoutOption(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &plainComp{}, nil)
	ds := New(a)
	req := httptest.NewRequest("GET", "/sitemap.xml", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	if w.Code == 200 {
		t.Errorf("sitemap.xml should not be served without WithSitemap, got 200")
	}
}

func TestSitemapXMLBasic(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &plainComp{}, nil)
	a.Register("/about", &plainComp{}, nil)
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}))
	req := httptest.NewRequest("GET", "/sitemap.xml", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := withoutPageMetadataMarkers(w.Body.String())
	if !strings.Contains(body, `<?xml version="1.0" encoding="UTF-8"?>`) {
		t.Errorf("expected XML preamble, got:\n%s", body)
	}
	if !strings.Contains(body, `xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"`) {
		t.Errorf("expected sitemap namespace, got:\n%s", body)
	}
	if !strings.Contains(body, `<loc>https://example.com/</loc>`) {
		t.Errorf("expected root loc, got:\n%s", body)
	}
	if !strings.Contains(body, `<loc>https://example.com/about</loc>`) {
		t.Errorf("expected /about loc, got:\n%s", body)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "xml") {
		t.Errorf("expected xml content type, got %q", ct)
	}
}

func TestSitemapExpandsDynamicRoutes(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &plainComp{}, nil)
	a.Register("/products/:slug", &productPagesComp{}, nil)
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}))
	req := httptest.NewRequest("GET", "/sitemap.xml", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)

	body := withoutPageMetadataMarkers(w.Body.String())
	if strings.Contains(body, ":slug") {
		t.Errorf("dynamic placeholder must be expanded, got: %s", body)
	}
	if !strings.Contains(body, "/products/alpha") || !strings.Contains(body, "/products/beta") {
		t.Errorf("expected expanded slugs, got: %s", body)
	}
}

// keyedPagesComp lists records whose keys hold a "/" and a space.
type keyedPagesComp struct{ plainComp }

func (keyedPagesComp) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"id": "a/b"}, {"id": "c d"}}
}

// A key value is one escaped segment of its <loc>: {"id":"a/b"} was
// listed as /orders/a/b, a page nobody serves, and a space went out raw.
func TestSitemapKeepsKeyOneSegment(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/orders/:id", &keyedPagesComp{}, nil)
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}))
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/sitemap.xml", nil))
	body := w.Body.String()
	for _, want := range []string{"<loc>https://example.com/orders/a%2Fb</loc>", "<loc>https://example.com/orders/c%20d</loc>"} {
		if !strings.Contains(body, want) {
			t.Errorf("sitemap lacks %s:\n%s", want, body)
		}
	}
	// The listed URL serves the record.
	page := httptest.NewRecorder()
	ds.ServeHTTP(page, httptest.NewRequest("GET", "/orders/a%2Fb", nil))
	if page.Code != 200 {
		t.Errorf("GET /orders/a%%2Fb: status %d", page.Code)
	}
}

func TestSitemapSkipsDynamicWithoutStaticPaths(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &plainComp{}, nil)
	a.Register("/u/:id", &plainComp{}, nil) // no StaticPathsProvider
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}))
	req := httptest.NewRequest("GET", "/sitemap.xml", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)

	body := withoutPageMetadataMarkers(w.Body.String())
	if strings.Contains(body, ":id") || strings.Contains(body, "/u/") {
		t.Errorf("expected /u/:id to be skipped, got: %s", body)
	}
}

func TestSitemapExcludePaths(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &plainComp{}, nil)
	a.Register("/admin", &plainComp{}, nil)
	a.Register("/admin/users", &plainComp{}, nil)
	a.Register("/about", &plainComp{}, nil)
	ds := New(a, WithSitemap(SitemapConfig{
		BaseURL:      "https://example.com",
		ExcludePaths: []string{"/admin"},
	}))
	req := httptest.NewRequest("GET", "/sitemap.xml", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)

	body := withoutPageMetadataMarkers(w.Body.String())
	if strings.Contains(body, "/admin") {
		t.Errorf("expected /admin to be excluded, got: %s", body)
	}
	if !strings.Contains(body, "/about") {
		t.Errorf("expected /about to remain, got: %s", body)
	}
}

// A screen whose policy refuses an anonymous visitor (the screens the
// static export skips) is not a page a crawler can read: the sitemap
// leaves it out, even when the sitemap request itself is signed in.
func TestSitemapOmitsPolicyGatedScreens(t *testing.T) {
	signedIn := app.PolicyFunc(func(ctx context.Context) app.Decision {
		if r := app.RequestFromContext(ctx); r != nil && r.Header.Get("X-Test-User") != "" {
			return decide.Allow()
		}
		return decide.Redirect("/login")
	})
	a := app.NewApp("x")
	a.Register("/", &plainComp{}, nil)
	a.RegisterScreen(app.NewScreen("/app/dash", &plainComp{}).WithPolicy(signedIn), nil)
	a.RegisterScreen(app.NewScreen("/app/blocked", &plainComp{}).
		WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return decide.Block(403) })), nil)
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}))

	for _, user := range []string{"", "u1"} {
		req := httptest.NewRequest("GET", "/sitemap.xml", nil)
		if user != "" {
			req.Header.Set("X-Test-User", user)
		}
		w := httptest.NewRecorder()
		ds.ServeHTTP(w, req)
		body := withoutPageMetadataMarkers(w.Body.String())
		if !strings.Contains(body, `<loc>https://example.com/</loc>`) {
			t.Errorf("user %q: public root missing:\n%s", user, body)
		}
		if strings.Contains(body, "/app/") {
			t.Errorf("user %q: sitemap lists a gated screen:\n%s", user, body)
		}
	}
}

func TestRobotsDefaultsToAllow(t *testing.T) {
	ds := New(app.NewApp("x"), WithRobots(RobotsConfig{}))
	req := httptest.NewRequest("GET", "/robots.txt", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())
	if !strings.Contains(body, "User-agent: *") {
		t.Errorf("expected default User-agent *, got:\n%s", body)
	}
	if !strings.Contains(body, "Allow: /") {
		t.Errorf("expected default Allow: /, got:\n%s", body)
	}
}

func TestRobotsCustomRules(t *testing.T) {
	ds := New(app.NewApp("x"), WithRobots(RobotsConfig{
		UserAgent:  "GPTBot",
		Disallow:   []string{"/private", "/admin"},
		CrawlDelay: 5,
		SitemapURL: "https://example.com/sitemap.xml",
	}))
	req := httptest.NewRequest("GET", "/robots.txt", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())
	for _, want := range []string{
		"User-agent: GPTBot",
		"Disallow: /private",
		"Disallow: /admin",
		"Crawl-delay: 5",
		"Sitemap: https://example.com/sitemap.xml",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("expected %q in robots.txt, got:\n%s", want, body)
		}
	}
}

func TestRobotsDerivesSitemapFromBaseURL(t *testing.T) {
	// When WithSitemap is configured and RobotsConfig.SitemapURL is
	// empty, robots.txt should reference the BaseURL-derived sitemap.
	ds := New(app.NewApp("x"),
		WithSitemap(SitemapConfig{BaseURL: "https://example.com"}),
		WithRobots(RobotsConfig{}),
	)
	req := httptest.NewRequest("GET", "/robots.txt", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())
	if !strings.Contains(body, "Sitemap: https://example.com/sitemap.xml") {
		t.Errorf("expected derived Sitemap line, got:\n%s", body)
	}
}

func TestRobots404WithoutOption(t *testing.T) {
	ds := New(app.NewApp("x"))
	req := httptest.NewRequest("GET", "/robots.txt", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	if w.Code == 200 {
		t.Errorf("robots.txt should not be served without WithRobots, got 200")
	}
}

// ─── Hreflang / Canonical / Schema ─────────────────────────────────

type localizedComp struct{}

func (localizedComp) Render() render.HTML { return html.Div(html.DivConfig{}, render.Text("hi")) }
func (localizedComp) ScreenHreflangs() []HreflangLink {
	return []HreflangLink{
		{Lang: "en", URL: "https://example.com/en/about"},
		{Lang: "es", URL: "https://example.com/es/about"},
		{Lang: "x-default", URL: "https://example.com/about"},
	}
}

func TestHreflangEmitsAlternateLinks(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/about", &localizedComp{}, nil)
	ds := New(a)
	req := httptest.NewRequest("GET", "/about", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())
	for _, want := range []string{
		`<link rel="alternate" hreflang="en" href="https://example.com/en/about">`,
		`<link rel="alternate" hreflang="es" href="https://example.com/es/about">`,
		`<link rel="alternate" hreflang="x-default" href="https://example.com/about">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("expected %s in head, got:\n%s", want, body)
		}
	}
}

type canonicalComp struct{}

func (canonicalComp) Render() render.HTML     { return html.Div(html.DivConfig{}, render.Text("hi")) }
func (canonicalComp) ScreenCanonical() string { return "https://example.com/canonical-path" }

func TestCanonicalLink(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &canonicalComp{}, nil)
	ds := New(a)
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())
	want := `<link rel="canonical" href="https://example.com/canonical-path">`
	if !strings.Contains(body, want) {
		t.Errorf("expected canonical link, got:\n%s", body)
	}
}

type articleComp struct{}

func (articleComp) Render() render.HTML { return html.Div(html.DivConfig{}, render.Text("post")) }
func (articleComp) ScreenSchema(ctx context.Context) []seo.Thing {
	a := seo.NewArticle()
	a.Headline = "Hello World"
	a.URL = "https://example.com/posts/hello"
	return []seo.Thing{a}
}

func TestScreenSchemaEmitsJSONLD(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/post", &articleComp{}, nil)
	ds := New(a)
	req := httptest.NewRequest("GET", "/post", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())
	if !strings.Contains(body, `<script type="application/ld+json">`) {
		t.Errorf("expected JSON-LD script, got:\n%s", body)
	}
	if !strings.Contains(body, `"headline":"Hello World"`) {
		t.Errorf("expected headline in JSON-LD, got:\n%s", body)
	}
}

// ─── ScreenSEO bundle ──────────────────────────────────────────────

type bundleComp struct{}

func (bundleComp) Render() render.HTML { return html.Div(html.DivConfig{}, render.Text("hi")) }
func (bundleComp) ScreenSEO(ctx context.Context) SEO {
	return SEO{
		Description: "Bundle desc",
		Canonical:   "https://example.com/c",
		Hreflangs:   []HreflangLink{{Lang: "fr", URL: "https://example.com/fr"}},
		Robots:      "noindex",
		OG:          &OG{Title: "OGT", Image: "/og.png"},
		Twitter:     &TwitterCard{Card: "summary", Title: "TwT"},
		Schema:      []seo.Thing{seo.NewArticle()},
	}
}

func TestSEOBundleEmitsAllTags(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &bundleComp{}, nil)
	ds := New(a)
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())
	for _, want := range []string{
		`<meta name="description" content="Bundle desc">`,
		`<link rel="canonical" href="https://example.com/c">`,
		`<link rel="alternate" hreflang="fr" href="https://example.com/fr">`,
		`<meta name="robots" content="noindex">`,
		`<meta property="og:title" content="OGT">`,
		`<meta property="og:image" content="/og.png">`,
		`<meta name="twitter:card" content="summary">`,
		`<meta name="twitter:title" content="TwT">`,
		`<script type="application/ld+json">`,
		`"@type":"Article"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in <head>", want)
		}
	}
}

// Bundle's Description should win over the screen.Description set by
// ScreenDescriber when both are present.
type bundleAndDescriberComp struct{}

func (bundleAndDescriberComp) Render() render.HTML {
	return html.Div(html.DivConfig{}, render.Text("hi"))
}
func (bundleAndDescriberComp) ScreenDescription(ctx context.Context) string { return "From describer" }
func (bundleAndDescriberComp) ScreenSEO(ctx context.Context) SEO {
	return SEO{Description: "From bundle"}
}

func TestSEOBundleDescriptionOverrides(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &bundleAndDescriberComp{}, nil)
	ds := New(a)
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())
	if !strings.Contains(body, `content="From bundle"`) {
		t.Errorf("expected bundle description to win, got:\n%s", body)
	}
	if strings.Contains(body, `content="From describer"`) {
		t.Errorf("bundle description should override ScreenDescriber, got:\n%s", body)
	}
}

// ─── F13: per-page OG beats global OG for first-match crawlers ──────

// ogOverrideComp returns a per-page og:title via ScreenSEO.
type ogOverrideComp struct{}

func (ogOverrideComp) Render() render.HTML { return html.Div(html.DivConfig{}, render.Text("hi")) }
func (ogOverrideComp) ScreenSEO(ctx context.Context) SEO {
	return SEO{OG: &OG{Title: "Per-page OG title"}}
}

// TestPerPageOGBeatsGlobal asserts that when both global WithOpenGraph and
// per-page ScreenSEO set og:title, the page carries only the per-page
// og:title, and the site-wide tags it does not override come after the
// per-page head so first-match crawlers honour the per-page values.
func TestPerPageOGBeatsGlobal(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/product", &ogOverrideComp{}, nil)
	ds := New(a, WithOpenGraph(OG{Title: "Global site title", Description: "Global site desc"}))
	req := httptest.NewRequest("GET", "/product", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())

	if !strings.Contains(body, `content="Per-page OG title"`) {
		t.Fatalf("per-page og:title missing from page:\n%s", body)
	}
	if n := strings.Count(body, `property="og:title"`); n != 1 {
		t.Errorf("page carries %d og:title tags; want the per-page one only", n)
	}
	if strings.Contains(body, `content="Global site title"`) {
		t.Error("the site-wide og:title the page overrides is still emitted")
	}
	perPageIdx := strings.Index(body, `content="Per-page OG title"`)
	globalIdx := strings.Index(body, `content="Global site desc"`)
	if globalIdx < 0 {
		t.Fatal("the site-wide og:description the page does not set is missing")
	}
	if perPageIdx > globalIdx {
		t.Errorf("site-wide og:description (pos %d) appears before per-page og:title (pos %d)", globalIdx, perPageIdx)
	}
}

// Empty bundle fields fall through to per-concern interfaces.
type partialBundleComp struct{}

func (partialBundleComp) Render() render.HTML                          { return html.Div(html.DivConfig{}, render.Text("hi")) }
func (partialBundleComp) ScreenDescription(ctx context.Context) string { return "fallback desc" }
func (partialBundleComp) ScreenCanonical() string                      { return "https://example.com/c-fallback" }
func (partialBundleComp) ScreenSEO(ctx context.Context) SEO            { return SEO{Robots: "noindex"} } // only robots in bundle

func TestSEOBundleFallsThroughEmptyFields(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &partialBundleComp{}, nil)
	ds := New(a)
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())
	for _, want := range []string{
		`content="fallback desc"`,               // from ScreenDescriber
		`href="https://example.com/c-fallback"`, // from ScreenCanonical
		`content="noindex"`,                     // from bundle
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in <head>", want)
		}
	}
}

// The page head is read as HTML: quoting, case and spacing do not hide
// a social tag, a commented-out one sets nothing, and twitter: counts
// whether it is spelled with name or property.
func TestSiteSocialOverrideReadsTheHeadAsHTML(t *testing.T) {
	site := []string{
		`<meta property="og:title" content="Site">`,
		`<meta property="og:type" content="website">`,
		`<meta name="twitter:card" content="summary">`,
		`<meta name="twitter:title" content="Site">`,
		`<meta property="og:image" content="https://x.test/i.png">`,
	}
	head := `<META PROPERTY='og:title' content='Page'>` +
		`<!-- <meta property="og:type" content="article"> -->` +
		`<meta name = "TWITTER:CARD" content="large">` +
		`<meta property="twitter:title" content="Page">` +
		`<meta content="x" property=og:image>`
	got := strings.Join(siteTagsNotOverridden(site, head), "\n")
	want := `<meta property="og:type" content="website">`
	if got != want {
		t.Errorf("siteTagsNotOverridden kept:\n%s\nwant only:\n%s", got, want)
	}
}

type describedComp struct{ desc string }

func (describedComp) Render() render.HTML { return render.Raw("<p>page</p>") }
func (c describedComp) ScreenDescription(context.Context) string {
	return c.desc
}

type ownOGDescComp struct{ describedComp }

func (ownOGDescComp) ScreenSEO(context.Context) SEO {
	return SEO{OG: &OG{Description: "Own card text."}}
}

// Discord and Slack read og:description, not meta description, once a page
// carries any og: tag, so a host with Open Graph copies each page's
// description into og:description unless the page sets its own.
func TestOGDescriptionFollowsThePage(t *testing.T) {
	a := app.NewApp("og")
	page, bare, own := describedComp{desc: "Page text."}, describedComp{}, ownOGDescComp{describedComp{desc: "Page text."}}
	a.Register("/page", page, nil)
	a.Register("/bare", bare, nil)
	a.Register("/own", own, nil)
	ds := New(a, WithDescription("Site text."), WithOpenGraph(OG{Title: "Site", Type: "website"}))

	for _, tc := range []struct {
		path string
		comp component.Component
		want string
	}{
		{"/page", page, "Page text."},
		{"/bare", bare, "Site text."},
		{"/own", own, "Own card text."},
	} {
		head := withoutPageMetadataMarkers(ds.screenHeadHTML(context.Background(), tc.path, tc.comp))
		if n := strings.Count(head, `property="og:description"`); n != 1 {
			t.Errorf("%s: %d og:description tags, want 1:\n%s", tc.path, n, head)
		}
		if want := `<meta property="og:description" content="` + tc.want + `">`; !strings.Contains(head, want) {
			t.Errorf("%s: head lacks %s:\n%s", tc.path, want, head)
		}
	}

	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/page", nil))
	if !strings.Contains(w.Body.String(), `property="og:description" content="Page text."`) {
		t.Error("full page /page carries no og:description")
	}

	plain := app.NewApp("plain")
	plain.Register("/page", page, nil)
	if head := New(plain, WithDescription("Site text.")).screenHeadHTML(context.Background(), "/page", page); strings.Contains(head, "og:") {
		t.Errorf("a host without Open Graph gained og: tags:\n%s", head)
	}

	// og: tags written through WithHeadHTML count as the page's too.
	for _, tc := range []struct {
		name string
		opts []Option
		want int
	}{
		{"head og:title", []Option{WithDescription("Site text."), WithHeadHTML(`<meta property="og:title" content="Site">`)}, 1},
		{"head og:description", []Option{WithOpenGraph(OG{Title: "Site"}), WithHeadHTML(`<meta property="og:description" content="Host card.">`)}, 1},
	} {
		w := httptest.NewRecorder()
		New(plain, tc.opts...).ServeHTTP(w, httptest.NewRequest("GET", "/page", nil))
		if n := strings.Count(w.Body.String(), `property="og:description"`); n != tc.want {
			t.Errorf("%s: %d og:description tags, want %d", tc.name, n, tc.want)
		}
	}
}

type titledComp struct{ title string }

func (titledComp) Render() render.HTML                  { return render.Raw("<p>page</p>") }
func (c titledComp) ScreenTitle(context.Context) string { return c.title }
func (ownOGTitleComp) ScreenSEO(context.Context) SEO    { return SEO{OG: &OG{Title: "Own title"}} }

type ownOGTitleComp struct{ titledComp }

// resolvedComp titles and describes itself from a route resolver.
type resolvedComp struct {
	component.ContextOnly
	order *app.Key[string]
}

func (c *resolvedComp) RenderCtx(context.Context) render.HTML { return render.Raw("<p>page</p>") }
func (c *resolvedComp) ScreenTitle(ctx context.Context) string {
	name, _ := c.order.Get(ctx)
	return name
}
func (c *resolvedComp) ScreenDescription(ctx context.Context) string {
	name, err := c.order.Get(ctx)
	if err != nil {
		return "unresolved"
	}
	return "About " + name
}

func ogTitlesOf(t *testing.T, ds *UIHost, path string, partial bool) []string {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	if partial {
		r.Header.Set("X-Gofastr-Navigate", "1")
	}
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, r)
	return ogTitlesIn(w.Body.String())
}

// ogTitlesIn reads the og:title tags of a document, or of the head a
// partial carries escaped in an attribute.
func ogTitlesIn(body string) []string {
	if !strings.Contains(body, `property="og:title"`) {
		body = stdhtml.UnescapeString(body)
	}
	var got []string
	for _, m := range regexp.MustCompile(`property="og:title" content="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		got = append(got, stdhtml.UnescapeString(m[1]))
	}
	return got
}

// A shared link names the page it points at: the page's own og:title wins,
// then its title, then the site-wide value, whether that came from
// WithOpenGraph or WithHeadHTML. Every page carries one, on a full load
// and on a client navigation.
func TestOGTitleFollowsThePage(t *testing.T) {
	a := app.NewApp("Site")
	a.Register("/page", titledComp{title: "Security"}, nil)
	a.Register("/bare", titledComp{}, nil)
	a.Register("/own", ownOGTitleComp{titledComp{title: "Security"}}, nil)
	a.Register("/quoted", titledComp{title: `5" <b>pipe</b>`}, nil)
	a.RegisterScreen(resolvedScreen(new(int)), nil)
	typed := WithOpenGraph(OG{Title: "Typed", Type: "website"})
	raw := WithHeadHTML(`<meta property="og:title" content="Raw"><meta name="x" content="kept">`)
	for _, host := range []struct {
		name string
		opts []Option
		site string
	}{
		{"typed", []Option{typed}, "Typed"},
		{"raw", []Option{raw}, "Raw"},
		{"both", []Option{typed, raw}, "Raw"},
	} {
		ds := New(a, host.opts...)
		for path, want := range map[string]string{
			"/page": "Security — Site", "/bare": host.site, "/own": "Own title", "/quoted": `5" <b>pipe</b> — Site`, "/order": "Order 42 — Site",
		} {
			for _, partial := range []bool{false, true} {
				if got := ogTitlesOf(t, ds, path, partial); len(got) != 1 || got[0] != want {
					t.Errorf("%s host, %s, partial %v: og:title = %q, want only %q", host.name, path, partial, got, want)
				}
			}
		}
	}
	if got := ogTitlesOf(t, New(a), "/page", false); len(got) != 0 {
		t.Errorf("a host with no Open Graph got og:title %q", got)
	}
}

type brokenComp struct{ component.ContextOnly }

func (brokenComp) RenderCtx(context.Context) render.HTML { panic("broken") }

type doubleOGComp struct{ ownOGTitleComp }

func (doubleOGComp) HeadHTML() string {
	return `<meta property="og:title" content="Raw own"><meta property="og:type" content="article">`
}

// An error page shares under its own <title> too, on every way it is
// served, and a page that names its og:title twice sends the typed one.
func TestRecoveryPagesShareTheirOwnTitle(t *testing.T) {
	for _, name := range []string{"Site", ""} {
		a := app.NewApp(name)
		a.SetDefaultLayout(app.NewLayout("root", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }))
		a.Register("/", titledComp{title: "Home"}, nil)
		a.Register("/broken", brokenComp{}, nil)
		a.Register("/twice", doubleOGComp{ownOGTitleComp{titledComp{title: "Twice"}}}, nil)
		ds := New(a, WithOpenGraph(OG{Title: "Typed", Type: "website"}))
		gone := func(w http.ResponseWriter, r *http.Request) {
			ds.RenderScreen(w, r, titledComp{title: "Order gone & closed"}, ScreenResponse{Status: http.StatusGone})
		}
		ok := func(w http.ResponseWriter, r *http.Request) {
			ds.RenderScreen(w, r, titledComp{title: "Orders"}, ScreenResponse{})
		}
		for _, tc := range []struct {
			what, path string
			status     int
			serve      http.HandlerFunc
		}{
			{"missing", "/missing", http.StatusNotFound, ds.ServeHTTP},
			{"broken", "/broken", http.StatusInternalServerError, ds.ServeHTTP},
			{"RenderScreen gone", "/", http.StatusGone, gone},
			{"RenderScreen ok", "/", http.StatusOK, ok},
		} {
			for _, partial := range []bool{false, true} {
				if status, title, got := shareTitles(tc.serve, tc.path, partial); status != tc.status || title == "" || !slices.Equal(got, []string{title}) {
					t.Errorf("app %q, %s, partial %v: status %d, og:title = %q, want only %q", name, tc.what, partial, status, got, title)
				}
			}
		}
		page, _ := ds.RenderStaticNotFoundPage(context.Background(), "/404")
		if got := ogTitlesIn(page); !slices.Equal(got, []string{titleOf(page)}) {
			t.Errorf("app %q: exported 404 og:title = %q, want only %q", name, got, titleOf(page))
		}
		if got := ogTitlesOf(t, ds, "/twice", false); !slices.Equal(got, []string{"Own title"}) {
			t.Errorf("app %q: a page naming og:title twice sent %q", name, got)
		}
	}
}

type rawOGArticle struct{ titledComp }

func (rawOGArticle) HeadHTML() string {
	return `<meta property="og:title" content="What shipped"><meta property="og:image" content="/a.png"><meta property="og:image" content="/b.png">`
}

// The one og:title holds at the edges: an untitled page whose site names
// none, a head that repeats the tag, and an article whose own HeadHTML
// beats the title derived from its headline. Repeated images stay.
func TestOneOGTitleAtTheEdges(t *testing.T) {
	a := app.NewApp("Site")
	a.Register("/bare", titledComp{}, nil)
	a.Register("/article", rawOGArticle{titledComp{title: "Release notes"}}, nil, app.AsArticle())
	for _, tc := range []struct {
		what, path, want string
		opt              Option
	}{
		{"no site title", "/bare", "Site", WithOpenGraph(OG{Type: "website"})},
		{"repeated site title", "/bare", "Old", WithHeadHTML(`<meta property="og:title" content="Old"><meta property="og:title" content="New">`)},
		{"option given twice", "/bare", "New", func(ds *UIHost) {
			WithOpenGraph(OG{Title: "Old"})(ds)
			WithOpenGraph(OG{Title: "New"})(ds)
		}},
		{"article", "/article", "What shipped", WithOpenGraph(OG{Title: "Typed"})},
	} {
		for _, partial := range []bool{false, true} {
			if got := ogTitlesOf(t, New(a, tc.opt), tc.path, partial); len(got) != 1 || got[0] != tc.want {
				t.Errorf("%s, partial %v: og:title = %q, want only %q", tc.what, partial, got, tc.want)
			}
		}
	}
	w := httptest.NewRecorder()
	New(a).ServeHTTP(w, httptest.NewRequest("GET", "/article", nil))
	if n := strings.Count(w.Body.String(), `property="og:image"`); n != 2 {
		t.Errorf("the article's two og:image tags became %d", n)
	}
}

// shareTitles serves path and reads the answer's title, from <title> or
// from the navigation's header, and its og:title tags.
func shareTitles(serve http.HandlerFunc, path string, partial bool) (status int, title string, og []string) {
	r := httptest.NewRequest("GET", path, nil)
	if partial {
		r.Header.Set("X-Gofastr-Navigate", "1")
		r.Header.Set("X-Gofastr-From", "/")
	}
	w := httptest.NewRecorder()
	serve(w, r)
	title, _ = url.PathUnescape(w.Header().Get("X-Gofastr-Title"))
	if !partial {
		title = titleOf(w.Body.String())
	}
	return w.Code, title, ogTitlesIn(w.Body.String())
}

type overlayDescComp struct {
	titledComp
	origin *app.Key[string]
}

func (c *overlayDescComp) ScreenDescription(ctx context.Context) string {
	s, _ := c.origin.Get(ctx)
	return "From " + s
}

// A resolver the head is the first to read sees the overlay it renders in.
func TestHeadResolverSeesTheOverlay(t *testing.T) {
	origin := app.NewKey[string]("origin")
	a := app.NewApp("Site")
	screen := app.NewScreen("/orders/42", &overlayDescComp{titledComp{title: "Order"}, origin}).
		Resolve(origin.From(func(ctx context.Context) (string, error) { return app.OverlayOriginFromContext(ctx), nil }))
	a.RegisterScreen(screen, nil)
	res, err := a.RenderOverlayResult(context.Background(), "/orders/42", "/orders", app.ScreenDrawer)
	if err != nil {
		t.Fatal(err)
	}
	ds := New(a)
	if head := ds.screenHeadHTML(ds.withOutcome(context.Background(), res), "/orders/42", res.Component); !strings.Contains(head, "From /orders") {
		t.Errorf("the description's resolver lost the overlay's origin: %s", head)
	}
}

func titleOf(page string) string {
	m := regexp.MustCompile(`<title>([^<]*)</title>`).FindStringSubmatch(page)
	if m == nil {
		return ""
	}
	return stdhtml.UnescapeString(m[1])
}

func resolvedScreen(runs *int) *app.Screen {
	order := app.NewKey[string]("order")
	return app.NewScreen("/order", &resolvedComp{order: order}).Resolve(order.From(func(context.Context) (string, error) {
		*runs++
		return "Order 42", nil
	}))
}

// The head reads the resolvers the page already ran: a description may
// come from one, and it runs once per request.
func TestHeadReadsTheRoutesResolvers(t *testing.T) {
	a, runs := app.NewApp("Site"), 0
	a.RegisterScreen(resolvedScreen(&runs), nil)
	ds := New(a)
	for _, partial := range []bool{false, true} {
		runs = 0
		r := httptest.NewRequest("GET", "/order", nil)
		if partial {
			r.Header.Set("X-Gofastr-Navigate", "1")
		}
		w := httptest.NewRecorder()
		ds.ServeHTTP(w, r)
		if !strings.Contains(stdhtml.UnescapeString(w.Body.String()), `name="description" content="About Order 42"`) {
			t.Errorf("partial %v: the description did not read the resolver", partial)
		}
		if runs != 1 {
			t.Errorf("partial %v: the resolver ran %d times, want 1", partial, runs)
		}
	}
}

// The front matter of a page's llm.md reads them too.
func TestLLMMDReadsTheRoutesResolvers(t *testing.T) {
	a, runs := app.NewApp("Site"), 0
	a.RegisterScreen(resolvedScreen(&runs), nil)
	w := httptest.NewRecorder()
	New(a, WithPublicLLMMD()).ServeHTTP(w, httptest.NewRequest("GET", "/order/llm.md", nil))
	if body := w.Body.String(); !strings.Contains(body, `"About Order 42"`) || strings.Contains(body, "unresolved") {
		t.Errorf("the front matter did not read the resolver:\n%s", body)
	}
	if runs != 1 {
		t.Errorf("the resolver ran %d times, want 1", runs)
	}
}

// A resolver only the description reads runs after the document, and
// still sees the route's parameters.
func TestLLMMDDescriptionSeesTheRouteMatch(t *testing.T) {
	order := app.NewKey[string]("order")
	a := app.NewApp("Site")
	a.RegisterScreen(app.NewScreen("/orders/:id", &lateResolvedComp{order: order}).Resolve(order.From(func(ctx context.Context) (string, error) {
		m, _ := app.MatchFromContext(ctx)
		return "Order " + m.Param("id"), nil
	})), nil)
	w := httptest.NewRecorder()
	New(a, WithPublicLLMMD()).ServeHTTP(w, httptest.NewRequest("GET", "/orders/42/llm.md", nil))
	if body := w.Body.String(); !strings.Contains(body, `description: "About Order 42"`) {
		t.Errorf("the description's resolver did not see the route:\n%s", body)
	}
}

type lateResolvedComp struct {
	component.ContextOnly
	order *app.Key[string]
}

func (c *lateResolvedComp) SetParams(map[string]string) {}

func (c *lateResolvedComp) RenderCtx(context.Context) render.HTML { return "page" }

func (c *lateResolvedComp) ScreenDescription(ctx context.Context) string {
	v, err := c.order.Get(ctx)
	if err != nil {
		return "unresolved"
	}
	return "About " + v
}

// A page's og:image replaces the site's WithHeadHTML image with its size
// tags, and the rest of the host's head stays.
func TestPageImageReplacesTheHostHeadsImage(t *testing.T) {
	a := app.NewApp("Site")
	a.Register("/page", ownImageComp{}, nil)
	w := httptest.NewRecorder()
	New(a, WithHeadHTML(`<meta property="og:image" content="https://x.test/site.png"><meta property="og:image:width" content="10"><meta name="x" content="kept">`)).
		ServeHTTP(w, httptest.NewRequest("GET", "/page", nil))
	body := w.Body.String()
	for want, n := range map[string]int{"https://x.test/page.png": 1, "https://x.test/site.png": 0, "og:image:width": 0, `name="x" content="kept"`: 1} {
		if got := strings.Count(body, want); got != n {
			t.Errorf("%s appears %d times, want %d", want, got, n)
		}
	}
}

// X reads og: tags when a page has no twitter: ones, so a page's title,
// description and image also replace the site's twitter: values. An
// untitled page keeps them.
func TestPageReplacesTheSitesTwitterTags(t *testing.T) {
	a := app.NewApp("Site")
	page := describedComp{desc: "Page text."}
	a.Register("/page", struct {
		describedComp
		ownImageComp
	}{page, ownImageComp{}}, nil)
	a.Register("/titled", titledComp{title: "Security"}, nil)
	a.Register("/bare", titledComp{}, nil)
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
			w := httptest.NewRecorder()
			ds.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			for s, n := range want {
				if got := strings.Count(w.Body.String(), s); got != n {
					t.Errorf("%s host, %s: %q appears %d times, want %d", name, path, s, got, n)
				}
			}
		}
	}
}

// A site with only twitter: tags shares each page's own title and text too.
func TestTwitterOnlySiteSharesThePage(t *testing.T) {
	a := app.NewApp("Site")
	a.Register("/page", describedTitledComp{describedComp{desc: "Page text."}, titledComp{title: "Security"}}, nil)
	a.Register("/bare", titledComp{}, nil)
	card := TwitterCard{Card: "summary", Title: "Site title", Description: "Site text"}
	for name, opts := range map[string][]Option{
		"typed": {WithTwitterCard(card)},
		"raw":   {WithHeadHTML(strings.Join(twitterTags(card), ""))},
	} {
		ds := New(a, opts...)
		for path, want := range map[string][2]string{"/page": {"Security — Site", "Page text."}, "/bare": {"Site title", "Site text"}} {
			w := httptest.NewRecorder()
			ds.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			body := w.Body.String()
			for i, field := range []string{"title", "description"} {
				tag := `name="twitter:` + field + `" content="` + want[i] + `">`
				if strings.Count(body, "twitter:"+field) != 1 || !strings.Contains(body, tag) {
					t.Errorf("%s host, %s: want only %s", name, path, tag)
				}
			}
			if strings.Contains(body, `"og:`) {
				t.Errorf("%s host, %s: gained an og: tag", name, path)
			}
		}
	}
}

type describedTitledComp struct {
	describedComp
	titledComp
}

func (describedTitledComp) Render() render.HTML { return render.Raw("<p>page</p>") }

type imageAltComp struct{ ownImageComp }

func (imageAltComp) HeadHTML() string {
	return `<meta property="og:image:alt" content="A chart">`
}

type twoImagesComp struct{ ownImageComp }

func (twoImagesComp) HeadHTML() string {
	return `<meta property="og:image" content="/other.png"><meta property="og:image:alt" content="Other">`
}

// An og:image:alt belongs to the og:image it stands beside: it follows the
// typed image of the same page or site, and leaves with its own image.
func TestImageAltStaysWithItsImage(t *testing.T) {
	a := app.NewApp("Site")
	a.Register("/alt", imageAltComp{}, nil)
	a.Register("/two", twoImagesComp{}, nil)
	a.Register("/bare", titledComp{}, nil)
	ds := New(a, WithOpenGraph(OG{Image: "https://x.test/site.png"}), WithHeadHTML(`<meta property="og:image:alt" content="The site">`))
	for path, want := range map[string]string{
		"/alt":  "og:image https://x.test/page.png, og:image:alt A chart",
		"/two":  "og:image https://x.test/page.png",
		"/bare": "og:image https://x.test/site.png, og:image:alt The site",
	} {
		w := httptest.NewRecorder()
		ds.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		var got []string
		for _, m := range regexp.MustCompile(`property="(og:image[^"]*)" content="([^"]*)"`).FindAllStringSubmatch(w.Body.String(), -1) {
			got = append(got, m[1]+" "+m[2])
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}

// Taking a tag out of a head never joins what stood around it into a tag.
func TestRemovedTagLeavesNoScript(t *testing.T) {
	for _, tag := range []string{`<meta property="og:title" content="x">`, `<meta name="description" content="x">`} {
		head := "<" + tag + "script>alert(1)"
		rest, _ := splitSocialTags(head)
		rest, _ = scanDescriptions(rest, 0)
		if strings.Contains(rest, "<script") || strings.Contains(rest, tag) {
			t.Errorf("%s left %q", head, rest)
		}
	}
}

// Requests share the OG a screen returns, so filling it must not write to it.
func TestArticleLeavesTheScreensOGAlone(t *testing.T) {
	own := &OG{Description: "Own"}
	if got := mergeArticleOG(own, app.ArticleMeta{Headline: "News"}, nil); got.Title != "News" {
		t.Errorf("merged og = %+v", got)
	}
	if *own != (OG{Description: "Own"}) {
		t.Errorf("the screen's own OG became %+v", *own)
	}
}

type ownImageComp struct{ titledComp }

func (ownImageComp) ScreenSEO(context.Context) SEO {
	return SEO{OG: &OG{Image: "https://x.test/page.png"}}
}
