package uihost

import (
	"context"
	"net/http/httptest"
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

// A shared link names the page it points at: og:title follows the page's
// title, the site-wide OG title stays the default for an untitled page, and
// a page's own og:title wins.
func TestOGTitleFollowsThePage(t *testing.T) {
	a := app.NewApp("Site")
	page, bare, own := titledComp{title: "Security"}, titledComp{}, ownOGTitleComp{titledComp{title: "Security"}}
	a.Register("/page", page, nil)
	a.Register("/bare", bare, nil)
	a.Register("/own", own, nil)
	ds := New(a, WithOpenGraph(OG{Title: "Site", Type: "website"}))
	for _, tc := range []struct {
		path string
		comp component.Component
		want string
	}{
		{"/page", page, "Security — Site"},
		{"/bare", bare, "Site"},
		{"/own", own, "Own title"},
	} {
		head := withoutPageMetadataMarkers(ds.screenHeadHTML(context.Background(), tc.path, tc.comp))
		if n := strings.Count(head, `property="og:title"`); n != 1 {
			t.Errorf("%s: %d og:title tags, want 1:\n%s", tc.path, n, head)
		}
		if want := `<meta property="og:title" content="` + tc.want + `">`; !strings.Contains(head, want) {
			t.Errorf("%s: head lacks %s:\n%s", tc.path, want, head)
		}
	}

	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/page", nil))
	if body := w.Body.String(); strings.Count(body, `property="og:title"`) != 1 || !strings.Contains(body, `property="og:title" content="Security — Site"`) {
		t.Error("full page /page does not carry exactly one og:title naming the page")
	}

	for _, tc := range []struct {
		name string
		opts []Option
		want int
	}{
		{"no Open Graph", nil, 0},
		{"head og:title", []Option{WithHeadHTML(`<meta property="og:title" content="Host">`)}, 1},
	} {
		w := httptest.NewRecorder()
		New(a, tc.opts...).ServeHTTP(w, httptest.NewRequest("GET", "/page", nil))
		if n := strings.Count(w.Body.String(), `property="og:title"`); n != tc.want {
			t.Errorf("%s: %d og:title tags, want %d", tc.name, n, tc.want)
		}
	}
}
