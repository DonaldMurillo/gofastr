package uihost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/seo"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
)

type loadedTitleComp struct {
	id, title string
}

func (c *loadedTitleComp) SetParams(m map[string]string)      { c.id = m["id"] }
func (c *loadedTitleComp) Load(context.Context) error         { c.title = "Thing " + c.id; return nil }
func (c *loadedTitleComp) ScreenTitle(context.Context) string { return c.title }
func (c *loadedTitleComp) ScreenDescription(context.Context) string {
	if c.id == "" {
		return ""
	}
	return "All about thing " + c.id
}
func (c *loadedTitleComp) Render() render.HTML {
	return render.HTML("<h1>Thing " + c.id + "</h1><p>Loaded detail body.</p>")
}

type secretRenderComp struct{}

func (*secretRenderComp) Render() render.HTML { return render.HTML("<p>internal instructions</p>") }

type secretThingComp struct{ secretRenderComp }

func (*secretThingComp) SetParams(map[string]string) {}

type ledgerComp struct{}

func (*ledgerComp) SetParams(map[string]string) {}
func (*ledgerComp) Render() render.HTML         { return "<p>LEDGER body</p>" }
func (*ledgerComp) ScreenSEO(context.Context) SEO {
	return SEO{Description: "LEDGER seo", Canonical: "/acct"}
}

var parityRow = app.NewKey[string]("parity-row")

type swallowsMissing struct{}

func (*swallowsMissing) Load(ctx context.Context) error { _, _ = parityRow.Get(ctx); return nil }
func (*swallowsMissing) Render() render.HTML            { return "<p>row body</p>" }
func (*swallowsMissing) SetParams(map[string]string)    {}

type parityText string

func (p parityText) Render() render.HTML { return render.HTML("<p>" + string(p) + "</p>") }

type parityParamText struct{ parityText }

func (*parityParamText) SetParams(map[string]string) {}

type paramSEOComp struct{ tkSEO }

func (*paramSEOComp) SetParams(map[string]string) {}

type paramFnComp struct{ fnComp }

func (*paramFnComp) SetParams(map[string]string) {}

func denyPolicy() app.Policy {
	return app.PolicyFunc(func(context.Context) app.Decision {
		return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
	})
}

func varyHas(h http.Header, name string) bool {
	for _, v := range h.Values("Vary") {
		for part := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), name) {
				return true
			}
		}
	}
	return false
}

func signedInPolicy() app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		if r := app.RequestFromContext(ctx); r == nil || r.Header.Get("Cookie") != "user=alice" {
			return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
		}
		return app.Decision{Kind: app.DecisionAllow}
	})
}

func newScreenHost(screens []*app.Screen, opts ...Option) *UIHost {
	a := newTestApp("llmmd", map[string]component.Component{"/": htmlComp("home")})
	for _, s := range screens {
		a.RegisterScreen(s, nil)
	}
	return New(a, opts...)
}

func newDynamicTitleHost(opts ...Option) *UIHost {
	return newTestHost(map[string]component.Component{"/": htmlComp("home"), "/things/{id}": &loadedTitleComp{}}, opts...)
}

func getWithLocale(h http.Handler, path string, set i18n.PathLocales, lang string, hdrs ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(i18n.WithPathLocale(req.Context(), set, lang))
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Add(hdrs[i], hdrs[i+1])
	}
	return serveReq(h, req)
}

// --- Dynamic routes, titles, and gated llm.md ---

func TestPartialTitleLoadedForDynamic(t *testing.T) {
	rec := get(newDynamicTitleHost(WithPublicLLMMD()), "/things/42", "X-Gofastr-Navigate", "1")
	wantStatus(t, rec, http.StatusOK)
	got, err := url.PathUnescape(rec.Header().Get("X-Gofastr-Title"))
	wantNoErr(t, err)
	wantContains(t, got, "Thing 42")
}

func TestDynamicRouteLLMMDServed(t *testing.T) {
	rec := get(newDynamicTitleHost(WithPublicLLMMD()), "/things/42/llm.md")
	wantStatus(t, rec, http.StatusOK)
	wantHeadContains(t, rec.Body.String(), "Thing 42", "Loaded detail body.")
	wantHeaderContains(t, rec, "Content-Type", "markdown")
}

func TestDynamicLLMMDUnknownBase404s(t *testing.T) {
	wantStatus(t, get(newDynamicTitleHost(WithPublicLLMMD()), "/nowhere/llm.md"), http.StatusNotFound)
}

func TestDynamicLLMMDGatedByDefault(t *testing.T) {
	wantStatus(t, get(newDynamicTitleHost(), "/things/42/llm.md"), http.StatusNotFound)
}

func TestDynamicMetaDescriptionLoaded(t *testing.T) {
	wantHeadContains(t, getOK(t, newDynamicTitleHost(WithPublicLLMMD()), "/things/42"), `<meta name="description" content="All about thing 42">`)
}

func TestNegotiatedMarkdownHonorsPolicy(t *testing.T) {
	ds := newScreenHost([]*app.Screen{app.NewScreen("/secret", &secretRenderComp{}).WithPolicy(denyPolicy())},
		WithPublicLLMMD(), WithMarkdownNegotiation())
	wantAbsent(t, get(ds, "/secret", "Accept", "text/markdown").Body.String(), "internal instructions")
}

func TestNegotiatedMarkdownLoadsInstance(t *testing.T) {
	ds := newDynamicTitleHost(WithPublicLLMMD(), WithMarkdownNegotiation())
	wantHeadContains(t, get(ds, "/things/42", "Accept", "text/markdown").Body.String(), "Loaded detail body.")
}

func TestDynamicLLMMDFrontMatterLoaded(t *testing.T) {
	wantContains(t, getOK(t, newDynamicTitleHost(WithPublicLLMMD()), "/things/42/llm.md"), "All about thing 42")
}

func TestGatedLLMMDHasNoFrontMatter(t *testing.T) {
	scr := app.NewScreen("/secret/{id}", &loadedTitleComp{}).WithPolicy(denyPolicy())
	scr.Title = "Project NIGHTFALL"
	body := get(newScreenHost([]*app.Screen{scr}, WithPublicLLMMD()), "/secret/42/llm.md").Body.String()
	wantHeadAbsent(t, body, "NIGHTFALL", "Thing 42")
	wantHeadContains(t, body, "withheld")
}

func TestGatedLLMMDHidesSEO(t *testing.T) {
	ds := newScreenHost([]*app.Screen{app.NewScreen("/ledger", &ledgerComp{}).WithPolicy(denyPolicy())}, WithPublicLLMMD())
	md := get(ds, "/ledger/llm.md").Body.String()
	wantAbsent(t, md, "LEDGER")
	if strings.HasPrefix(md, "---") {
		t.Errorf("gated llm.md leaked front matter:\n%s", md)
	}
}

// --- Caching, dual registration, and region guards ---

func TestPageMarkdownIsNotStorable(t *testing.T) {
	ds := newScreenHost([]*app.Screen{
		app.NewScreen("/account", &secretRenderComp{}).WithPolicy(signedInPolicy()),
		app.NewScreen("/things/{id}", &secretThingComp{}).WithPolicy(signedInPolicy()),
	}, WithPublicLLMMD(), WithMarkdownNegotiation(), WithLLMsTxt("md-cache", "A test app.", nil))

	for _, tc := range []struct{ name, url, accept, want string }{
		{"html", "/account", "", "internal instructions"},
		{"negotiated", "/account", "text/markdown", "internal instructions"},
		{"exact llm.md", "/account/llm.md", "", "internal instructions"},
		{"dynamic llm.md", "/things/42/llm.md", "", "internal instructions"},
		{"pattern llm.md", "/things/:id/llm.md", "", "#"},
		{"index", "/llm-pages.md", "", "/account"},
	} {
		hdrs := []string{"Cookie", "user=alice"}
		if tc.accept != "" {
			hdrs = append(hdrs, "Accept", tc.accept)
		}
		rec := get(ds, tc.url, hdrs...)
		wantStatus(t, rec, http.StatusOK)
		wantContains(t, rec.Body.String(), tc.want)
		wantHeaderContains(t, rec, "Cache-Control", "no-store")
		wantEqual(t, varyHas(rec.Header(), "Cookie"), true, tc.name+" Vary: Cookie")
		if tc.accept != "" {
			wantEqual(t, varyHas(rec.Header(), "Accept"), true, tc.name+" Vary: Accept")
		}
	}
	rec := get(ds, "/llms.txt")
	wantStatus(t, rec, http.StatusOK)
	wantHeader(t, rec, "Cache-Control", "no-cache")
}

func TestPageMarkdownIsNoStore(t *testing.T) {
	ds := newScreenHost([]*app.Screen{
		app.NewScreen("/about", htmlComp("<p>About</p>")).WithTitle("About"),
		app.NewScreen("/notes/{id}", &slugScreen{}).WithTitle("Note"),
	}, WithPublicLLMMD(), WithMarkdownNegotiation())

	for _, c := range []struct {
		name, url string
		hdrs      []string
	}{
		{"index", "/llm-pages.md", nil},
		{"exact doc", "/about/llm.md", nil},
		{"pattern doc", "/notes/:id/llm.md", nil},
		{"concrete doc", "/notes/42/llm.md", nil},
		{"negotiated", "/about", []string{"Accept", "text/markdown"}},
	} {
		rec := get(ds, c.url, c.hdrs...)
		wantStatus(t, rec, http.StatusOK)
		wantHeader(t, rec, "Cache-Control", "private, no-store")
		wantEqual(t, slices.Contains(rec.Header().Values("Vary"), "Cookie"), true, c.name+" Vary Cookie")
	}
}

func TestLLMMD_DualSlashRegistrationNoPanic(t *testing.T) {
	ds := newScreenHost([]*app.Screen{
		app.NewScreen("/studio", htmlComp("<p>Studio</p>")).WithTitle("Studio"),
		app.NewScreen("/studio/", htmlComp("<p>Studio index</p>")).WithTitle("Studio index"),
	}, WithPublicLLMMD())
	wantStatus(t, get(ds, "/studio/llm.md"), http.StatusOK)
}

func TestPatternDocRunsRegionGuards(t *testing.T) {
	aside := app.NewOutlet("aside", app.OutletOptions{Policy: app.PolicyFunc(func(context.Context) app.Decision {
		return app.Decision{Kind: app.DecisionRedirect, URL: "/login"}
	})})
	shell := app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(ctx context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		})
	a := app.NewApp("x")
	a.SetDefaultLayout(shell)
	scr := app.NewScreen("/acct/:id", &ledgerComp{})
	scr.Title = "Invoice LEDGER"
	a.RegisterScreen(scr, nil)
	md := get(New(a, WithPublicLLMMD(), WithSitemap(SitemapConfig{BaseURL: "https://x.test"})), "/acct/:id/llm.md").Body.String()
	wantAbsent(t, md, "LEDGER")
	if strings.HasPrefix(md, "---") {
		t.Errorf("pattern doc of guarded page leaked front matter:\n%s", md)
	}
}

// --- Locale & sitemap policy integration ---

func TestSitemapPolicyReadsResolver(t *testing.T) {
	plan, broken := app.NewKey[string]("plan"), app.NewKey[string]("broken")
	ds := newScreenHost([]*app.Screen{
		app.NewScreen("/plans", htmlComp("plans")).
			Resolve(plan.From(func(context.Context) (string, error) { return "free", nil })).
			WithPolicy(app.PolicyFunc(func(ctx context.Context) app.Decision {
				if v, err := plan.Get(ctx); err != nil || v != "free" {
					return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
				}
				return app.Decision{Kind: app.DecisionAllow}
			})),
		app.NewScreen("/private", htmlComp("private")).WithPolicy(denyPolicy()),
		app.NewScreen("/broken", htmlComp("broken")).
			Resolve(broken.From(func(context.Context) (string, error) { return "", errors.New("down") })).
			WithPolicy(app.PolicyFunc(func(ctx context.Context) app.Decision {
				_, _ = broken.Get(ctx)
				return app.Decision{Kind: app.DecisionAllow}
			})),
	}, WithSitemap(SitemapConfig{BaseURL: "https://x.test"}))
	doc, _ := ds.SitemapXML("")
	wantContains(t, doc, "https://x.test/plans</loc>")
	wantAbsent(t, doc, "/private</loc>", "/broken</loc>")
}

func TestPatternLLMMDFollowsLocale(t *testing.T) {
	comp := &paramSEOComp{tkSEO{htmlComp: `<a href="/about">about</a>`, seo: SEO{Description: "Catalog", Canonical: "/catalog"}}}
	ds := newTestHost(map[string]component.Component{"/p/:id": comp}, WithPublicLLMMD(), WithSitemap(SitemapConfig{BaseURL: "https://x.test"}))
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	ds.SetPathLocales(set)
	wantContains(t, getWithLocale(ds, "/p/:id/llm.md", set, "es").Body.String(), `canonical: "/es/catalog"`, `- "es"`, "(/es/about)")
}

func TestPageLLMMDFollowsLocalePrefix(t *testing.T) {
	comp := tkSEO{
		htmlComp: `<p>See <a href="/about">about</a>, <a href="/__gofastr/x.css">css</a> and <a href="/es/faq">faq</a>.</p>`,
		seo:      SEO{Description: "Plans", Canonical: "/pricing"},
	}
	ds := newTestHost(map[string]component.Component{"/pricing": comp},
		WithPublicLLMMD(), WithMarkdownNegotiation(), WithSitemap(SitemapConfig{BaseURL: "https://x.test"}))
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	ds.SetPathLocales(set)
	for _, tc := range []struct {
		path string
		hdrs []string
	}{
		{"/pricing/llm.md", nil},
		{"/pricing", []string{"Accept", "text/markdown"}},
	} {
		wantContains(t, getWithLocale(ds, tc.path, set, "es", tc.hdrs...).Body.String(),
			`canonical: "/es/pricing"`, `- "es"`, `- "x-default"`, "(/es/about)", "(/__gofastr/x.css)", "(/es/faq)")
	}
}

// --- Parity with HTML routes (errors, resolvers, URLs, outlets) ---

func TestMarkdownScreenFailureStatus(t *testing.T) {
	const title = "Unrendered screen title"
	a := app.NewApp("parity")
	failing := parityRow.From(func(context.Context) (string, error) { return "", context.DeadlineExceeded })
	group := app.NewScreenGroup("/required", nil)
	group.Resolve(failing)
	group.Requires(parityRow)
	group.Screen(app.NewScreen("/required/row", parityText("row body")).WithTitle(title), nil)
	a.Router.ScreenGroup(group)
	for _, s := range []*app.Screen{
		app.NewScreen("/load-error", &errorLoadScreen{}).WithTitle(title),
		app.NewScreen("/load-panic", &panicLoadScreen{}).WithTitle(title),
		app.NewScreen("/render-panic", panicRenderScreen{"render panic detail"}).WithTitle(title),
		app.NewScreen("/rows/{id}", &swallowsMissing{}).WithTitle(title).Resolve(failing),
	} {
		a.RegisterScreen(s, nil)
	}
	ds := renderdiag.ProductionStatus(t, New(a, WithPublicLLMMD(), WithMarkdownNegotiation()))

	for _, tc := range []struct {
		path string
		code int
	}{
		{"/load-error", http.StatusNotFound},
		{"/load-panic", http.StatusInternalServerError},
		{"/render-panic", http.StatusInternalServerError},
		{"/required/row", http.StatusInternalServerError},
		{"/rows/42", http.StatusInternalServerError},
	} {
		t.Run(tc.path, func(t *testing.T) {
			for _, v := range []struct{ path, accept string }{
				{tc.path, "text/html"}, {tc.path, "text/markdown"}, {tc.path + "/llm.md", "text/markdown"},
			} {
				rec := get(ds, v.path, "Accept", v.accept)
				wantStatus(t, rec, tc.code)
				wantAbsent(t, rec.Body.String(), title)
			}
		})
	}
}

func assertDocsAnswer404(t *testing.T, ds *UIHost, path, body string) {
	t.Helper()
	wantStatus(t, get(ds, path), http.StatusNotFound)
	for _, rec := range []*httptest.ResponseRecorder{
		get(ds, strings.TrimSuffix(path, "/")+"/llm.md"),
		get(ds, path, "Accept", "text/markdown"),
	} {
		wantStatus(t, rec, http.StatusNotFound)
		wantAbsent(t, rec.Body.String(), body)
	}
}

func TestLLMMDSwallowedResolver404(t *testing.T) {
	missing := parityRow.From(func(context.Context) (string, error) { return "", app.ErrNotFound })
	ds := newScreenHost([]*app.Screen{
		app.NewScreen("/row", &swallowsMissing{}).Resolve(missing),
		app.NewScreen("/rows/{id}", &swallowsMissing{}).Resolve(missing),
	}, WithPublicLLMMD(), WithMarkdownNegotiation())
	assertDocsAnswer404(t, ds, "/row", "row body")
	assertDocsAnswer404(t, ds, "/rows/1", "row body")
}

var parityDoc = app.NewKey[string]("parity-doc")

type docBySlug struct{}

func (*docBySlug) SetParams(map[string]string)    {}
func (*docBySlug) Load(ctx context.Context) error { _, err := parityDoc.Get(ctx); return err }
func (*docBySlug) Render() render.HTML            { return "<p>article foo</p>" }

func TestLLMMDRendersUnderPageURL(t *testing.T) {
	a := newTestApp("parity", map[string]component.Component{
		"/": htmlComp("home"),
		"/customers": fnComp(func(ctx context.Context) render.HTML {
			if r := app.RequestFromContext(ctx); r != nil {
				return render.HTML(`<a href="` + r.URL.Path + `/7?` + r.URL.RawQuery + `">row 7</a>`)
			}
			return ""
		}),
	})
	slug := parityDoc.From(func(ctx context.Context) (string, error) {
		if m, _ := app.MatchFromContext(ctx); m.Param("path") != "foo" {
			return "", app.ErrNotFound
		}
		return "foo", nil
	})
	a.RegisterScreen(app.NewScreen("/docs/{path...}", &docBySlug{}).Resolve(slug), nil)
	ds := New(a, WithPublicLLMMD())
	h := ds.RouteMatchMiddleware()(ds)
	wantContains(t, getOK(t, h, "/customers/llm.md?sort=name"), "/customers/7?sort=name")
	wantContains(t, getOK(t, h, "/docs/foo/llm.md"), "article foo")
}

func TestLLMMDKeepsTrailingSlash(t *testing.T) {
	ds := newTestHost(map[string]component.Component{
		"/": htmlComp("home"),
		"/docs/": fnComp(func(ctx context.Context) render.HTML {
			if r := app.RequestFromContext(ctx); r != nil {
				return render.HTML("<p>path=" + r.URL.Path + "</p>")
			}
			return ""
		}),
	}, WithPublicLLMMD())
	wantContains(t, getOK(t, ds, "/docs/"), "path=/docs/<")
	doc := getOK(t, ds, "/docs/llm.md")
	wantContains(t, doc, "path=/docs/")
	wantAbsent(t, doc, "path=/docs\n")
}

func TestLLMMDKeepsEncodedKey(t *testing.T) {
	ds := newTestHost(map[string]component.Component{
		"/": htmlComp("home"),
		"/things/{id}": &paramFnComp{fnComp(func(ctx context.Context) render.HTML {
			if r := app.RequestFromContext(ctx); r != nil {
				return render.HTML("<p>esc=" + r.URL.EscapedPath() + "</p>")
			}
			return ""
		})},
	}, WithPublicLLMMD())
	for _, doc := range []string{"/things/a%2Fb/llm.md", "/things/a%2Fb/llm%2emd"} {
		wantContains(t, get(ds, doc).Body.String(), "esc=/things/a%2Fb\n")
	}
}

func TestLLMMDRequiredOutlet404(t *testing.T) {
	a := newTestApp("parity", map[string]component.Component{"/": htmlComp("home")})
	toc := app.NewOutlet("toc", app.OutletOptions{Fallback: app.FallbackNotFound})
	help := app.NewLayout("help", app.LayoutSpec{Outlets: []*app.Outlet{toc}},
		func(ctx context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Place(toc), l.Primary())
		})
	toLogin := app.FillPolicy(app.PolicyFunc(func(context.Context) app.Decision {
		return app.Decision{Kind: app.DecisionRedirect, URL: "/login"}
	}))
	for _, s := range []*app.Screen{
		app.NewScreen("/help/present", parityText("PRESENT")).Fill(toc, parityText("TOC")),
		app.NewScreen("/help/gone", parityText("GONE BODY")),
		app.NewScreen("/guide/{slug}", &parityParamText{"GUIDE BODY"}),
		app.NewScreen("/help/guarded", parityText("GUARDED BODY")).Fill(toc, parityText("TOC"), toLogin),
	} {
		a.RegisterScreen(s, help)
	}
	ds := New(a, WithPublicLLMMD(), WithMarkdownNegotiation())
	for _, path := range []string{"/help/guarded/llm.md", "/help/guarded"} {
		wantAbsent(t, get(ds, path, "Accept", "text/markdown").Body.String(), "GUARDED BODY")
	}
	assertDocsAnswer404(t, ds, "/help/gone", "GONE BODY")
	assertDocsAnswer404(t, ds, "/guide/intro", "GUIDE BODY")
	wantContains(t, getOK(t, ds, "/help/present/llm.md"), "PRESENT")
}

// --- SEO front matter parity ---

func TestScreenLLMMD_InheritsSEOFrontMatter(t *testing.T) {
	comp := tkSEO{
		htmlComp: "<div>hi</div>",
		seo: SEO{
			Description: "Browse the catalog", Canonical: "https://example.com/products",
			Hreflangs: []HreflangLink{{Lang: "en", URL: "https://example.com/products"}, {Lang: "fr", URL: "https://example.com/fr/produits"}},
			OG:        &OG{Title: "Products", Image: "https://example.com/og.png"},
			Twitter:   &TwitterCard{Card: "summary", Title: "Products"},
			Schema:    []seo.Thing{seo.NewArticle()},
		},
	}
	ds := newScreenHost([]*app.Screen{app.NewScreen("/products", comp).WithTitle("Products")}, WithPublicLLMMD())
	wantContains(t, getOK(t, ds, "/products/llm.md"),
		`title: "Products"`, `description: "Browse the catalog"`, `canonical: "https://example.com/products"`,
		`og_title: "Products"`, `og_image: "https://example.com/og.png"`, `twitter_card: "summary"`,
		`twitter_title: "Products"`, `hreflang:`, `- "en"`, `- "fr"`, `schema_types:`, `- "Article"`,
	)
	wantHeadContains(t, getOK(t, ds, "/products"),
		`<meta name="description" content="Browse the catalog">`, `<link rel="canonical" href="https://example.com/products">`,
		`<link rel="alternate" hreflang="en" href="https://example.com/products">`, `<link rel="alternate" hreflang="fr" href="https://example.com/fr/produits">`,
		`<meta property="og:title" content="Products">`, `<meta property="og:image" content="https://example.com/og.png">`,
		`<meta name="twitter:card" content="summary">`, `<meta name="twitter:title" content="Products">`, `"@type":"Article"`,
	)
}

type patternLLMMDRenderKey struct{}

type patternLLMMDSEOComp struct{ component.ContextOnly }

func (*patternLLMMDSEOComp) SetParams(map[string]string) {}
func (patternLLMMDSEOComp) RenderCtx(ctx context.Context) render.HTML {
	*ctx.Value(patternLLMMDRenderKey{}).(*bool) = true
	return "<p>Pattern content</p>"
}
func (patternLLMMDSEOComp) ScreenSEO(ctx context.Context) SEO {
	return SEO{Description: fmt.Sprintf("rendered=%t", *ctx.Value(patternLLMMDRenderKey{}).(*bool))}
}

func TestPatternLLMMDResolvesSEOBeforeRender(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/p/:id": &patternLLMMDSEOComp{}}, WithPublicLLMMD())
	rendered := false
	req := httptest.NewRequest(http.MethodGet, "/p/:id/llm.md", nil)
	rec := serveReq(ds, req.WithContext(context.WithValue(req.Context(), patternLLMMDRenderKey{}, &rendered)))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "Pattern content", "\ndescription: \"rendered=false\"\n")
}

func TestScreenLLMMD_NoSEOOmitsFrontMatter(t *testing.T) {
	ds := newScreenHost([]*app.Screen{app.NewScreen("/plain", htmlComp("<p>Plain</p>")).WithTitle("Plain")}, WithPublicLLMMD())
	body := getOK(t, ds, "/plain/llm.md")
	if strings.HasPrefix(body, "---\n") {
		t.Errorf("screen with no SEO got front-matter:\n%s", body)
	}
	wantPrefix(t, body, "# Plain\n", "plain llm.md")
}

func TestScreenSEOFrontMatter_NoValuesReturnsEmpty(t *testing.T) {
	wantEqual(t, screenSEOFrontMatter("", SEO{}), "", "empty SEO")
	wantEqual(t, screenSEOFrontMatter("Only Title", SEO{}), "", "lone title")
}
