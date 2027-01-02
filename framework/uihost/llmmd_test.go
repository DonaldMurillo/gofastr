//gofastr:test-reads /framework/docs/content/runtime-contract.md

package uihost

import (
	"context"
	"errors"
	"fmt"
	stdhtml "html"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/seo"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/uihost/internal/sessiontoken"
	"github.com/DonaldMurillo/gofastr/internal/redirecturl"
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

func TestDynamicMarkdownAutoCanonical(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/help/{slug}": &paramSEOComp{tkSEO{htmlComp: "help"}}},
		WithPublicLLMMD(), WithSitemap(SitemapConfig{BaseURL: "https://x.test", AutoCanonical: true}))
	r := router.New()
	ds.Mount(r)
	wantContains(t, getOK(t, r, "/help/alpha/llm.md"), "https://x.test/help/alpha")
	wantAbsent(t, getOK(t, r, "/help/:slug/llm.md"), "canonical:")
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

var cacheLoadingWord = i18n.Define("uihost_test.loading", "Waiting")

func esPrefixLang(path string) string {
	if strings.HasPrefix(path, "/es/") {
		return "es"
	}
	return ""
}

func serveNotFoundBody(ds *UIHost, req *http.Request, path string) string {
	rec := httptest.NewRecorder()
	ds.serveNotFound(rec, req, path)
	return rec.Body.String()
}

func noDefaultTranslator(t *testing.T) {
	prev := i18n.Default()
	i18n.SetDefault(nil)
	t.Cleanup(func() { i18n.SetDefault(prev) })
}

func loadingHost(show func(ctx context.Context) render.HTML, opts ...Option) *UIHost {
	a := app.NewApp("loading-cache")
	a.RegisterScreen(app.NewScreen("/r", htmlComp("<p>r</p>")).
		WithLoading(&app.Loading{Show: app.NewContextComponent(show)}), nil)
	return New(a, opts...)
}

func saysWaiting(ctx context.Context) render.HTML {
	return "<i>" + render.Text(cacheLoadingWord.Text(ctx)) + "</i>"
}

func spanishTranslator() *i18n.Translator {
	cat := i18n.NewMapCatalog()
	cat.Set("es", cacheLoadingWord.Key(), i18n.Message{Text: "Esperando"})
	return i18n.NewTranslator(cat, "en")
}

func readerCtx(tr *i18n.Translator, tag string) context.Context {
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: tag})
	if tr != nil {
		ctx = i18n.WithTranslator(ctx, tr)
	}
	return ctx
}

func frenchRequest(path string, tr map[i18n.Phrase]string) *http.Request {
	cat := i18n.NewMapCatalog()
	for p, text := range tr {
		cat.Set("fr", p.Key(), i18n.Message{Text: text})
	}
	ctx := readerCtx(i18n.NewTranslator(cat, "en"), "fr")
	return httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
}

func notFoundBody(ds *UIHost, path string) string {
	return serveNotFoundBody(ds, httptest.NewRequest(http.MethodGet, path, nil), path)
}

func TestEffectiveLangResolvesConfig(t *testing.T) {
	wantEqual(t, New(app.NewApp("x")).EffectiveLang(), "en", "default lang")
	wantEqual(t, New(app.NewApp("x").WithLang("de")).EffectiveLang(), "de", "app lang")
	wantEqual(t, New(app.NewApp("x").WithLang("de"), WithLang("ja")).EffectiveLang(), "ja", "host override")
}

func TestServeNotFoundUsesConfiguredLang(t *testing.T) {
	wantContains(t, notFoundBody(New(app.NewApp("x"), WithLang("es")), "/nope"), `<html dir="ltr" lang="es">`)
}

func TestLangForPrecedence(t *testing.T) {
	bg := context.Background()
	ds := New(app.NewApp("x").WithLang("en"), WithLangFunc(esPrefixLang))
	wantEqual(t, ds.LangFor(bg, "/es/docs"), "es", "host WithLangFunc")
	wantEqual(t, ds.LangFor(bg, "/docs"), "en", "empty fallback")

	always := New(app.NewApp("x").WithLang("en"), WithLangFunc(func(string) string { return "fr" }))
	wantEqual(t, always.LangFor(bg, ""), "en", "pathless skips LangFunc")
	wantEqual(t, always.LangFor(bg, "/x"), "fr", "real path uses LangFunc")

	fromApp := New(app.NewApp("x").WithLang("en").WithLangFunc(esPrefixLang))
	wantEqual(t, fromApp.LangFor(bg, "/es/docs"), "es", "app LangFunc")

	hostDeclines := New(app.NewApp("x").WithLang("en").WithLangFunc(func(string) string { return "pt" }),
		WithLangFunc(func(string) string { return "" }))
	wantEqual(t, hostDeclines.LangFor(bg, "/x"), "pt", "host decline falls through to app")

	hostWins := New(app.NewApp("x").WithLangFunc(func(string) string { return "de" }),
		WithLangFunc(func(string) string { return "ja" }))
	wantEqual(t, hostWins.LangFor(bg, "/x"), "ja", "host overrides app")

	unset := New(app.NewApp("x").WithLang("de"))
	wantEqual(t, unset.LangFor(bg, "/anything"), "de", "no LangFunc uses EffectiveLang")

	ar := i18n.WithContext(bg, i18n.Locale{Tag: "ar"})
	wantEqual(t, unset.LangFor(ar, "/anything"), "ar", "negotiated locale")
	wantEqual(t, hostWins.LangFor(ar, "/x"), "ja", "route rule beats negotiated")
	wantContains(t, unset.documentShell(ar, "/x", "t", ""), `<html dir="rtl" lang="ar">`)
}

func TestServeNotFoundUsesPerRouteLang(t *testing.T) {
	ds := New(app.NewApp("x"), WithLangFunc(esPrefixLang))
	wantContains(t, notFoundBody(ds, "/es/nope"), `<html dir="ltr" lang="es">`)
	wantContains(t, notFoundBody(ds, "/nope"), `<html dir="ltr" lang="en">`)
}

func TestShellLangIsAttributeEscaped(t *testing.T) {
	ds := New(app.NewApp("x"), WithLangFunc(func(string) string { return `en"><script>alert(1)</script>` }))
	wantAbsent(t, notFoundBody(ds, "/nope"), "<script>")
}

func TestPWAOfflineLangMatchesBody(t *testing.T) {
	ds := New(app.NewApp("x"), WithLang("pt"), WithPWA(PWAConfig{Name: "PWA"}))
	wantContains(t, ds.PWAOfflineHTML(), `<html dir="ltr" lang="en">`)

	ds = New(app.NewApp("x"), WithLang("pt"), WithPWA(PWAConfig{Name: "PWA", OfflineScreen: htmlComp("<div>custom-offline-marker</div>")}))
	wantContains(t, ds.PWAOfflineHTML(), `<html dir="ltr" lang="pt">`)
}

func TestLocaleCachesBoundedByCatalog(t *testing.T) {
	noDefaultTranslator(t)
	tr := spanishTranslator()
	ds := loadingHost(saysWaiting)
	_, esHash := ds.manifestJS(readerCtx(tr, "es"))
	for _, tag := range []string{"es-mx", "zz-a", "zz-b", "x-attacker-1", "", "en"} {
		_, h := ds.manifestJS(readerCtx(tr, tag))
		if tag == "es-mx" {
			wantEqual(t, h, esHash, "es-mx manifest hash")
		}
		ds.buildRouteScript(readerCtx(tr, tag))
	}
	wantEqual(t, strings.Join(slices.Sorted(maps.Keys(ds.manifests.m)), ","), "en,es", "manifests keys")
	wantEqual(t, strings.Join(slices.Sorted(maps.Keys(ds.routeScripts.m)), ","), "en,es", "routeScripts keys")
	wantContains(t, ds.buildRouteScript(readerCtx(tr, "es")), "Esperando")
}

func TestNoTranslatorOneManifest(t *testing.T) {
	noDefaultTranslator(t)
	ds := loadingHost(func(ctx context.Context) render.HTML {
		if i18n.TranslatorFrom(ctx) != nil || i18n.FromContext(ctx).Tag != "" {
			return "LEAKED"
		}
		return "PLAIN"
	})
	_, first := ds.manifestJS(readerCtx(nil, "es"))
	for _, tag := range []string{"fr", "zz", ""} {
		_, h := ds.manifestJS(readerCtx(nil, tag))
		wantEqual(t, h, first, "manifest hash for "+tag)
	}
	keys := slices.Collect(maps.Keys(ds.manifests.m))
	if len(keys) != 1 || keys[0] != "" {
		t.Errorf("manifest keys = %q, want [\"\"]", keys)
	}
	body, _ := ds.manifestJS(context.Background())
	wantContains(t, body, "PLAIN")
}

func TestManifestServesBodyByHash(t *testing.T) {
	noDefaultTranslator(t)
	tr := spanishTranslator()
	_, esHash := loadingHost(saysWaiting).manifestJS(readerCtx(tr, "es"))
	ds := loadingHost(saysWaiting)
	fetch := func(v string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/__gofastr/manifest.js?v="+v, nil).WithContext(readerCtx(tr, "en"))
		w := httptest.NewRecorder()
		ds.handleManifestJS(w, r)
		return w
	}
	w := fetch(esHash)
	wantContains(t, w.Body.String(), "Esperando")
	wantHeaderContains(t, w, "Cache-Control", "immutable")

	w = fetch("0123456789ab")
	wantContains(t, w.Body.String(), "Waiting")
	wantHeader(t, w, "Cache-Control", "no-cache")
	wantEqual(t, len(ds.manifests.m), 2, "manifest count")
}

func TestWorkerPrecachesRequestLocales(t *testing.T) {
	noDefaultTranslator(t)
	tr := spanishTranslator()
	ds := loadingHost(saysWaiting, WithPWA(PWAConfig{}))
	_, esHash := ds.manifestJS(readerCtx(tr, "es"))
	w := httptest.NewRecorder()
	ds.handlePWAServiceWorker(w, httptest.NewRequest(http.MethodGet, "/sw.js", nil).WithContext(readerCtx(tr, "en")))
	wantContains(t, w.Body.String(), "/__gofastr/manifest.js?v="+esHash)
}

//go:noinline
func buildThatPanics() string { panic("build refused") }

func TestPerLocalePanicIsNotMemoized(t *testing.T) {
	var p perLocale[string]
	stack := func() (s string) {
		defer func() {
			if r := recover(); r != nil {
				s = string(debug.Stack())
			}
		}()
		p.get("en", buildThatPanics)
		return ""
	}
	for i := range 2 {
		s := stack()
		if s == "" {
			t.Fatalf("get %d: panic did not reach caller", i)
		}
		wantContains(t, s, "buildThatPanics")
	}
	calls := 0
	ok := func() string { calls++; return "v" }
	wantEqual(t, p.get("en", ok), "v", "get after panic")
	wantEqual(t, p.get("en", ok), "v", "memoized get")
	wantEqual(t, calls, 1, "build count")
}

func TestLocaleLinksEscapePath(t *testing.T) {
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	var got []string
	for _, l := range localeLinks(set, "https://x.test", "/docs/a?b c") {
		got = append(got, l.Lang+" "+l.URL)
	}
	want := "en https://x.test/docs/a%3Fb%20c|es https://x.test/es/docs/a%3Fb%20c|x-default https://x.test/docs/a%3Fb%20c"
	wantEqual(t, strings.Join(got, "|"), want, "localeLinks")
}

func TestStrictLinkUnderLocalePrefix(t *testing.T) {
	ds := linkHost(t, strictSiteOptions, chromeFooter(
		footerLink{Label: "Español", Href: "/es/"},
		footerLink{Label: "Términos", Href: "/es/terms"},
	))
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	msg := bootCheckPanic(t, ds, nil)
	wantContains(t, msg, "/es/terms")
	wantAbsent(t, msg, `"/es/"`, "/es/ ")
}

func TestStaleMarkupReloadKeepsPrefix(t *testing.T) {
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	r := httptest.NewRequest(http.MethodGet, "/a?x=1", nil)
	r = r.WithContext(i18n.WithPathLocale(r.Context(), set, "es"))

	w := httptest.NewRecorder()
	writeStaleMarkupReload(w, r, "/a", "")
	wantContains(t, w.Body.String(), `url='/es/a?x=1'`)

	w = httptest.NewRecorder()
	writeStaleMarkupReload(w, r, app.RoutePath("/k/a%2Fb"), "")
	wantContains(t, w.Body.String(), `url='/es/k/a%2Fb?x=1'`)
}

func TestRobotsRulesCoverPrefixes(t *testing.T) {
	ds := New(app.NewApp("x"), WithRobots(RobotsConfig{
		Allow:    []string{"/pricing"},
		Disallow: []string{"/app", "/__gofastr/"},
	}))
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es", "fr"}})
	doc, _ := ds.RobotsTXT("")
	wantContains(t, doc,
		"Disallow: /app\n", "Disallow: /es/app\n", "Disallow: /fr/app\n",
		"Disallow: /es/__gofastr/\n", "Allow: /fr/pricing\n",
	)
	wantAbsent(t, doc, "/en/")
}

func TestBareErrorPagesInLocale(t *testing.T) {
	ds := New(app.NewApp("x"))
	tr := map[i18n.Phrase]string{
		pageNotFoundTitle:       "404 : page introuvable",
		pageNoRoute:             "Aucune route pour {{path}}.",
		pageBackHome:            "Retour à l'accueil",
		pageNotFoundDocTitle:    "Introuvable : {{app}}",
		pageErrorTitle:          "Une erreur est survenue",
		pageServerErrorTitle:    "500 : erreur serveur",
		pageServerErrorDocTitle: "Erreur serveur : {{app}}",
		problemRenderFailed:     "La page n'a pas pu s'afficher.",
	}

	nf := serveNotFoundBody(ds, frenchRequest("/nope", tr), "/nope")
	wantContains(t, nf, "<title>Introuvable : x</title>", "404 : page introuvable", "Aucune route pour <code>/nope</code>.", "Retour à l&#39;accueil")

	er := httptest.NewRecorder()
	ds.serveError(er, frenchRequest("/boom", tr), "/boom")
	wantContains(t, er.Body.String(), "Une erreur est survenue")

	se := httptest.NewRecorder()
	ds.serveServerError(se, frenchRequest("/boom", tr), "/boom")
	wantContains(t, se.Body.String(), "<title>Erreur serveur : x</title>", "500 : erreur serveur", "La page n&#39;a pas pu s&#39;afficher.")
}

func TestStaleMarkupNoticeInLocale(t *testing.T) {
	tr := map[i18n.Phrase]string{
		pageAppUpdated: "アプリが更新されました。",
		pageReloadPage: "ページを再読み込みしてください。",
	}
	w := httptest.NewRecorder()
	writeStaleMarkupReload(w, frenchRequest("/a", tr), "/a", "")
	wantContains(t, w.Body.String(), `<p role="alert">アプリが更新されました。 <a href="/a">ページを再読み込みしてください。</a></p>`)

	w = httptest.NewRecorder()
	writeStaleMarkupReload(w, frenchRequest("/a", tr), "//evil", "")
	wantEqual(t, w.Body.String(), `<p role="alert">アプリが更新されました。 ページを再読み込みしてください。</p>`, "bare body")
}

// Shared fixtures & helpers for partial navigation, subtree swaps, and parts.

type projectParamScreen struct{ slug string }

func (s *projectParamScreen) SetParams(m map[string]string) { s.slug = m["project"] }
func (s *projectParamScreen) Render() render.HTML           { return render.Text("P[" + s.slug + "]") }

type partsPage struct{ html string }

func (p *partsPage) Render() render.HTML { return render.Text(p.html) }

type partsFill struct{ label string }

func (f *partsFill) Render() render.HTML { return render.Text("[" + f.label + "]") }

func newPartsHost() *UIHost {
	application := app.NewApp("Parts App")
	aside := app.NewOutlet("aside", app.OutletOptions{
		Deferred: true,
		Loading:  &app.Loading{Show: app.LoadingComponent(render.Text("LOADING"))},
	})
	shell := app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		})
	application.SetDefaultLayout(shell)
	application.RegisterScreen(app.NewScreen("/", &partsPage{html: "HOME"}).Fill(aside, &partsFill{label: "ASIDE"}), nil)
	application.RegisterScreen(app.NewScreen("/other", &partsPage{html: "OTHER"}).Fill(aside, &partsFill{label: "ASIDE-OTHER"}), nil)
	return New(application)
}

func partsServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(newPartsHost())
	t.Cleanup(srv.Close)
	return srv
}

func partsClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar}
}

func doClientGet(t *testing.T, client *http.Client, target string, hdrs ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Set(hdrs[i], hdrs[i+1])
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(body)
}

func fromParamHost() *UIHost {
	a := app.NewApp("t")
	a.SetDefaultLayout(bareLayout("shell"))
	g := app.NewScreenGroup("/projects/{project}", bareLayout("project"))
	g.Screen(app.NewScreen("/projects/{project}", &projectParamScreen{}), nil)
	g.Screen(app.NewScreen("/projects/{project}/issues/{n}", &projectParamScreen{}), nil)
	a.Router.ScreenGroup(g)
	return New(a)
}

func chainTestApp() *app.App {
	a := app.NewApp("t")
	a.SetDefaultLayout(headerLayout("site", app.NewStaticComponent("SITE_HEADER")))
	a.Register("/about", htmlComp("<p>about</p>"), nil)
	g := app.NewScreenGroup("/docs", sidebarLayout("docs", app.NewStaticComponent("DOCS_NAV")))
	g.Screen(app.NewScreen("intro", htmlComp("<p>intro</p>")), nil)
	g.Screen(app.NewScreen("guide", htmlComp("<p>guide</p>")), nil)
	a.Router.ScreenGroup(g)
	return a
}

func partialGet(t *testing.T, ds *UIHost, path, from string) *httptest.ResponseRecorder {
	t.Helper()
	hdrs := []string{"X-Gofastr-Navigate", "1"}
	if from != "" {
		hdrs = append(hdrs, "X-Gofastr-From", from)
	}
	w := get(ds, path, hdrs...)
	wantStatus(t, w, http.StatusOK)
	return w
}

func redirectHost(path, target string) *UIHost {
	a := app.NewApp("t")
	pol := app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect(target) })
	a.RegisterScreen(app.NewScreen(path, htmlComp("<p>dash</p>")).WithPolicy(pol), nil)
	return New(a)
}

func withSessionCookies(req *http.Request, token string) *http.Request {
	req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: token})
	req.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: token})
	return req
}

func wantNavTitle(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	raw := rec.Header().Get("X-Gofastr-Title")
	got, err := url.PathUnescape(raw)
	if err != nil {
		t.Fatalf("X-Gofastr-Title %q does not decode: %v", raw, err)
	}
	wantEqual(t, got, want, "X-Gofastr-Title")
}

// Fill attribute escaping, script src escaping, and fill envelope contract docs.

var fillAttrRE = regexp.MustCompile(`<template data-cui-fill="([^"]*)">`)

func TestFillAttrHTMLEscapesParamKey(t *testing.T) {
	a := app.NewApp("t")
	top := app.NewOutlet("top")
	shell := app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{top}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return render.Join(l.Place(top), l.Primary()) })
	side := app.NewOutlet("side", app.OutletOptions{
		Deferred: true,
		Loading:  &app.Loading{Show: app.LoadingComponent(render.Text("LOADING"))},
	})
	project := app.NewLayout("project", app.LayoutSpec{Outlets: []*app.Outlet{side}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return render.Join(l.Place(side), l.Primary()) })
	a.SetDefaultLayout(shell)
	g := app.NewScreenGroup("/projects/{project}", project)
	g.Screen(app.NewScreen("/projects/{project}", &projectParamScreen{}).
		Fill(side, app.NewStaticComponent("SIDE")).
		Fill(top, app.NewStaticComponent("TOP")), nil)
	g.Screen(app.NewScreen("/projects/{project}/issues/{n}", &projectParamScreen{}).
		Fill(side, app.NewStaticComponent("ISSUE-SIDE")).
		Fill(top, app.NewStaticComponent("ISSUE-TOP")), nil)
	a.Router.ScreenGroup(g)
	ds := New(a)

	w := get(ds, "/projects/a%22%20onmouseover%3D%22x",
		"X-Gofastr-Navigate", "1",
		"X-Gofastr-From", `/projects/a" onmouseover="x/issues/1`,
		"X-Gofastr-Fills", "2",
	)
	body := w.Body.String()
	wantAbsent(t, body, `\"`)
	attrs := fillAttrRE.FindAllStringSubmatch(body, -1)
	if len(attrs) == 0 {
		t.Fatalf("premise: no fill envelope in partial:\n%s", body)
	}
	found := false
	for _, m := range attrs {
		if strings.Contains(stdhtml.UnescapeString(m[1]), `a" onmouseover="x`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no data-cui-fill attribute decodes to resolved key; got %q", attrs)
	}

	preq := httptest.NewRequest(http.MethodGet, "/projects/a%22%20onmouseover%3D%22x", nil)
	preq.Header.Set("X-Gofastr-Navigate", "1")
	preq.Header.Set("X-Gofastr-Part", `g:/projects/a" onmouseover="x/:project#side`)
	for _, c := range w.Result().Cookies() {
		preq.AddCookie(c)
	}
	part := serveReq(ds, preq).Body.String()
	wantContains(t, part, "SIDE")
	wantAbsent(t, part, `\"`)
}

func TestScriptSrcHTMLEscapesQuote(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("<p>home</p>")})
	src := `/plug.js?a="b`
	if err := ds.RegisterExternalScript(src); err != nil {
		t.Fatalf("premise: RegisterExternalScript(%q) = %v", src, err)
	}
	page := get(ds, "/").Body.String()
	wantAbsent(t, page, `\"b`)
	wantContains(t, page, `<script defer src="/plug.js?a=&#34;b"></script>`)
}

func TestEnvelopeFillDocsHaveNoHash(t *testing.T) {
	path := "../docs/content/runtime-contract.md"
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, row, found := strings.Cut(string(source), "| `X-Gofastr-Envelope: 2` |")
	row, _, _ = strings.Cut(row, "\n")
	if !found || strings.Contains(row, "hashed template") || !strings.Contains(row, "one template per kept-layer fill") {
		t.Errorf("%s: fills envelope must describe unhashed templates: %s", path, row)
	}
}

// X-Gofastr-From routing form, ASCII swap header, and control-byte escaping.

func TestFromHeaderKeepsEncodedParamLayer(t *testing.T) {
	w := partialGet(t, fromParamHost(), "/projects/my%20proj/issues/1", "/projects/my%20proj")
	wantHeader(t, w, "X-Gofastr-Swap", "g:/projects/my proj/:project")
}

func TestSwapHeaderIsASCII(t *testing.T) {
	ds := fromParamHost()
	w := partialGet(t, ds, "/projects/caf%C3%A9/issues/1", "/projects/caf%C3%A9")
	wantHeader(t, w, "X-Gofastr-Swap", "g:/projects/caf%C3%A9/:project")

	wantContains(t, get(ds, "/projects/100%25").Body.String(), `data-cui-layout-key="g:/projects/100%/:project"`)
	got := partialGet(t, ds, "/projects/100%25/issues/1", "/projects/100%25").Header().Get("X-Gofastr-Swap")
	if dec, err := url.PathUnescape(got); err != nil || dec != "g:/projects/100%/:project" {
		t.Fatalf("X-Gofastr-Swap = %q decodes to %q (%v), want DOM key", got, dec, err)
	}
}

func assertLayerKeyEscaped(t *testing.T, key string) {
	t.Helper()
	encoded := escapeLayerKey(key)
	for _, value := range []byte(encoded) {
		if value < 0x20 || value >= 0x7f {
			t.Errorf("header for %q contains unsafe byte %#x: %q", key, value, encoded)
		}
	}
	if decoded, err := url.PathUnescape(encoded); err != nil || decoded != key {
		t.Errorf("header %q decodes to %q (%v), want %q", encoded, decoded, err, key)
	}
}

func TestSwapEscapesControlBytes(t *testing.T) {
	for b := byte(0); b < 0x20; b++ {
		assertLayerKeyEscaped(t, "g:/projects/a"+string(b)+"b%é/:project")
	}
	assertLayerKeyEscaped(t, "g:/projects/a\x7fb%é/:project")

	host := fromParamHost()
	for _, b := range []byte{0x01, 0x07, 0x09, 0x1f, 0x7f} {
		project := "a" + string(b) + "b"
		path := "/projects/" + url.PathEscape(project)
		res := partialGet(t, host, path+"/issues/1", path)
		wantHeader(t, res, "X-Gofastr-Swap", "g:/projects/"+url.PathEscape(project)+"/:project")
	}
}

// Intercept origin validation on Mount.

func TestMountRefusesUnknownIntercept(t *testing.T) {
	opts := []app.ScreenOption{
		app.InterceptFrom("/misspelled", app.ScreenDrawer),
		app.InterceptFrom("/known", app.ScreenDrawer, "/misspelled"),
	}
	for _, opt := range opts {
		a := app.NewApp("intercepts")
		a.Register("/known", htmlComp("known"), nil)
		a.Register("/panel", htmlComp("panel"), nil, opt)
		got := mustPanic(t, func() { New(a).Mount(router.New()) })
		wantContains(t, got, "/misspelled", "/panel")
	}
}

// Partial language parity with full page rendering.

type partialLangScreen struct{ lang func() string }

func (s partialLangScreen) Render() render.HTML { return "<p>Language test</p>" }
func (s partialLangScreen) ScreenLang() string  { return s.lang() }

type langMode struct {
	name, attr   string
	wantEnvelope bool
	hdrs         []string
}

func checkPartialLangMode(t *testing.T, host *UIHost, m langMode, wantLang, wantDir string, calls *int) {
	t.Helper()
	t.Run(m.name, func(t *testing.T) {
		before := *calls
		var rec *httptest.ResponseRecorder
		noPanic(t, func() { rec = get(host, "/language", m.hdrs...) })
		wantStatus(t, rec, http.StatusOK)
		if m.wantEnvelope {
			wantHeader(t, rec, "X-Gofastr-Envelope", "2")
		}
		wantContains(t, rec.Body.String(), m.attr+`lang="`+wantLang+`"`, m.attr+`dir="`+wantDir+`"`)
		wantEqual(t, *calls-before, 1, "ScreenLang call count")
	})
}

func TestPartialScreenLanguageMatchesPage(t *testing.T) {
	modes := []langMode{
		{name: "full"},
		{name: "bare", attr: "data-cui-", hdrs: []string{"X-Gofastr-Navigate", "1"}},
		{name: "envelope", attr: "data-cui-", wantEnvelope: true, hdrs: []string{
			"X-Gofastr-Navigate", "1", "X-Gofastr-From", "/", "X-Gofastr-Fills", "2",
		}},
	}
	for _, tc := range []struct {
		name, declared, lang, dir string
		panics                    bool
	}{
		{name: "trimmed", declared: " ar ", lang: "ar", dir: "rtl"},
		{name: "empty", declared: " ", lang: "en", dir: "ltr"},
		{name: "panic", lang: "en", dir: "ltr", panics: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			screen := partialLangScreen{lang: func() string {
				calls++
				if tc.panics {
					panic("test language is unavailable")
				}
				return tc.declared
			}}
			a := app.NewApp("language").WithLang("en")
			aside := app.NewOutlet("aside", app.OutletOptions{})
			a.SetDefaultLayout(app.NewLayout("lang", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
				func(_ context.Context, l *app.LayoutTree) render.HTML {
					return render.Join(l.Primary(), l.Place(aside))
				}))
			a.Register("/", htmlComp("<p>home</p>"), nil)
			a.RegisterScreen(app.NewScreen("/language", screen).Fill(aside, htmlComp("aside")), nil)
			host := New(a)
			for _, m := range modes {
				checkPartialLangMode(t, host, m, tc.lang, tc.dir, &calls)
			}
		})
	}
}

// Partial redirects, ASCII encoding, unsafe URL defense, ContextOnly screens, and cache headers.

type ctxOnlyScreen struct{ component.ContextOnly }

func (*ctxOnlyScreen) RenderCtx(context.Context) render.HTML {
	return render.HTML(`<div id="ctx-only-content">ctx-only-content</div>`)
}

func TestPartialLocationIsASCII(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/new/café", htmlComp("new")), nil)
	a.Redirect("/old", "/new/café")
	a.RegisterScreen(app.NewScreen("/dash", htmlComp("dash")).WithPolicy(
		app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect("/login?next=/docs/café") }),
	), nil)
	ds := New(a)

	for path, want := range map[string]string{
		"/old":  "/new/caf%C3%A9",
		"/dash": "/login?next=/docs/caf%C3%A9",
	} {
		wantHeader(t, get(ds, path, "X-Gofastr-Navigate", "1"), "X-Gofastr-Location", want)
	}
}

func TestPartialRedirect_Returns200WithLocationHeader(t *testing.T) {
	w := get(redirectHost("/dash", "/login"), "/dash", "X-Gofastr-Navigate", "1")
	wantStatus(t, w, http.StatusOK)
	wantHeader(t, w, "X-Gofastr-Location", "/login")
	wantEqual(t, w.Body.String(), "", "partial redirect body")
}

func TestPartialRedirect_RejectsUnsafeURLs(t *testing.T) {
	cases := []struct {
		name, url, wantDoc string
		wantLoc            bool
		wantStatus         int
	}{
		{"safe relative", "/login", "", true, 200},
		{"safe relative with query", "/login?next=/x", "", true, 200},
		{"dot segment", "/drafts/../login", "", false, 303},
		{"encoded dot segment", "/drafts/.%2E/login", "", false, 303},
		{"protocol-relative", "//evil.com/x", "", false, 303},
		{"absolute https", "https://idp.example/x", "https://idp.example/x", false, 200},
		{"absolute http", "http://idp.example/x", "http://idp.example/x", false, 200},
		{"absolute without host", "https:/x", "", false, 303},
		{"javascript scheme", "javascript:alert(1)", "", false, 303},
		{"data scheme", "data:text/html,<script>", "", false, 303},
		{"backslash bypass", `/\evil.com`, "", false, 303},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := get(redirectHost("/dash", tc.url), "/dash", "X-Gofastr-Navigate", "1")
			wantStatus(t, w, tc.wantStatus)
			wantHeader(t, w, "X-Gofastr-Document", tc.wantDoc)
			hasLoc := w.Header().Get("X-Gofastr-Location") != ""
			wantEqual(t, hasLoc, tc.wantLoc, "has X-Gofastr-Location")
		})
	}
}

func TestPartialDeclarativeRedirectRejectsDotSegments(t *testing.T) {
	a := app.NewApp("redirects")
	a.RedirectPattern("/out/{rest...}", "/drafts/{rest...}")
	ds := New(a)

	wantHeader(t, get(ds, "/out/q3", "X-Gofastr-Navigate", "1"), "X-Gofastr-Location", "/drafts/q3")
	page := get(ds, "/out/q3")
	wantStatus(t, page, http.StatusPermanentRedirect)
	wantHeader(t, page, "Location", "/drafts/q3")

	for _, path := range []string{"/out/../reports", "/out/%2E%2E/reports", "/out/%2e/reports", "/out/a/.."} {
		pw := get(ds, path, "X-Gofastr-Navigate", "1")
		wantStatus(t, pw, http.StatusNotFound)
		wantHeader(t, pw, "X-Gofastr-Location", "")
		fw := get(ds, path)
		wantStatus(t, fw, http.StatusNotFound)
		wantHeader(t, fw, "Location", "")
	}
}

func TestContextOnly_ScreenRendersViaUIHost(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/", &ctxOnlyScreen{}).WithTitle("Home"), nil)
	wantContains(t, get(New(a), "/").Body.String(), "ctx-only-content")
}

func TestFullPageRedirect_StaysAs303(t *testing.T) {
	w := get(redirectHost("/dash", "/login"), "/dash")
	wantStatus(t, w, http.StatusSeeOther)
	wantHeader(t, w, "Location", "/login")
}

func TestFullPageFetchExternalRedirect(t *testing.T) {
	for _, c := range []struct {
		name, url, fetch, wantDoc string
		wantStatus                int
	}{
		{"fetch, external", "https://idp.example/x", "same-origin", "https://idp.example/x", 200},
		{"cors fetch, external", "https://idp.example/x", "cors", "https://idp.example/x", 200},
		{"fetch, non-ASCII", "https://idp.example/café?q=ñ", "same-origin", "https://idp.example/caf%C3%A9?q=%C3%B1", 200},
		{"document load, external", "https://idp.example/x", "navigate", "", 303},
		{"no fetch metadata, external", "https://idp.example/x", "", "", 303},
		{"fetch, relative", "/login", "same-origin", "", 303},
		{"fetch, javascript", "javascript:alert(1)", "same-origin", "", 303},
	} {
		t.Run(c.name, func(t *testing.T) {
			var hdrs []string
			if c.fetch != "" {
				hdrs = []string{"Sec-Fetch-Mode", c.fetch}
			}
			w := get(redirectHost("/dash", c.url), "/dash", hdrs...)
			wantStatus(t, w, c.wantStatus)
			wantHeader(t, w, "X-Gofastr-Document", c.wantDoc)
			if c.wantDoc != "" {
				wantHeader(t, w, "Cache-Control", "no-store")
			}
		})
	}
}

func TestPartialEarlyExitsCarryNoStore(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/act": htmlComp("act")})
	w := get(ds, "/act", "X-Gofastr-Navigate", "1", "X-Gofastr-Prefetch", "1")
	wantStatus(t, w, http.StatusNoContent)
	wantHeaderContains(t, w, "Cache-Control", "no-store")

	for _, tc := range []struct {
		target string
		status int
	}{
		{"//evil.example/login", http.StatusSeeOther},
		{"https://evil.example/login", http.StatusOK},
	} {
		rds := redirectHost("/dash", tc.target)
		req := httptest.NewRequest(http.MethodGet, "/dash", nil)
		req.Header.Set("X-Gofastr-Navigate", "1")
		withSessionCookies(req, rds.CreateSession().Token)
		rw := serveReq(rds, req)
		wantStatus(t, rw, tc.status)
		wantHeaderContains(t, rw, "Cache-Control", "no-store")
	}
}

// Untitled screens & RenderAlt title parity on partial navigation.

func TestPartialNavUntitledScreenTitledByAppName(t *testing.T) {
	refuse := app.PolicyFunc(func(context.Context) app.Decision {
		return decide.RenderAlt(func() component.Component { return htmlComp("sign-in") })
	})
	a := app.NewApp("Acme")
	a.Register("/", htmlComp("home"), nil)
	a.RegisterScreen(app.NewScreen("/settings", htmlComp("settings")).WithTitle("Settings"), nil)
	a.Register("/plain", htmlComp("plain"), nil)
	a.Register("/guarded", htmlComp("guarded"), nil, func(s *app.Screen) { s.WithTitle("Guarded").WithPolicy(refuse) })
	ds := New(a)

	for _, tc := range []struct{ path, want string }{
		{"/plain", "Acme"},
		{"/guarded", "Acme"},
		{"/settings", "Settings — Acme"},
	} {
		wantContains(t, get(ds, tc.path).Body.String(), "<title>"+tc.want+"</title>")
		nav := get(ds, tc.path, "X-Gofastr-Navigate", "1", "X-Gofastr-From", "/settings")
		wantNavTitle(t, nav, tc.want)
	}
}

func TestPartialUntitledScreenSendsAppName(t *testing.T) {
	a := app.NewApp("Luna Help")
	a.Register("/plain", htmlComp("untitled body"), nil)
	host := New(a)

	wantContains(t, get(host, "/plain").Body.String(), "<title>Luna Help</title>")
	rec := get(host, "/plain", "X-Gofastr-Navigate", "1")
	wantHeader(t, rec, "X-Gofastr-Partial", "true")
	wantNavTitle(t, rec, "Luna Help")
}

// Parallel layout parts: markup skew, session minting, and 409 resets.

func TestPartsRefuseStaleMarkup(t *testing.T) {
	for _, tc := range []struct {
		markup, mode string
		stale        bool
	}{
		{"1", "cors", true},
		{"future", "same-origin", true},
		{"", "no-cors", true},
		{runtime.MarkupVersion, "cors", false},
		{"", "", false},
	} {
		t.Run(tc.markup+"/"+tc.mode, func(t *testing.T) {
			host := newPartsHost()
			req := httptest.NewRequest(http.MethodGet, "/other", nil)
			withSessionCookies(req, host.CreateSession().Token)
			req.Header.Set("X-Gofastr-Navigate", "1")
			req.Header.Set("X-Gofastr-Part", "l:shell#aside")
			req.Header.Set("X-Gofastr-Markup", tc.markup)
			req.Header.Set("Sec-Fetch-Mode", tc.mode)
			res := serveReq(host, req)
			if tc.stale {
				wantStatus(t, res, http.StatusConflict)
				wantHeader(t, res, "X-Gofastr-Part-Reset", partResetAny)
				wantEqual(t, res.Body.Len(), 0, "stale part body length")
				return
			}
			wantStatus(t, res, http.StatusOK)
			wantContains(t, res.Body.String(), "ASIDE-OTHER")
		})
	}
}

func TestParallelPartsMintOneSession(t *testing.T) {
	srv := partsServer(t)
	client := partsClient(t)

	page, _ := doClientGet(t, client, srv.URL+"/other",
		"X-Gofastr-Navigate", "1", "X-Gofastr-Fills", "2", "X-Gofastr-From", "/", "X-Gofastr-Defer", "1")
	if page.Header.Get("Set-Cookie") == "" {
		t.Fatal("page request must mint the session")
	}

	part, body := doClientGet(t, client, srv.URL+"/other",
		"X-Gofastr-Navigate", "1", "X-Gofastr-Part", "l:shell#aside")
	wantEqual(t, part.Header.Get("Set-Cookie"), "", "part Set-Cookie")
	wantEqual(t, part.Header.Get("X-Gofastr-Session"), "", "part X-Gofastr-Session")
	wantContains(t, body, "[ASIDE-OTHER]")

	dead, _ := doClientGet(t, &http.Client{}, srv.URL+"/other",
		"X-Gofastr-Navigate", "1", "X-Gofastr-Part", "l:shell#aside")
	wantEqual(t, dead.Header.Get("Set-Cookie"), "", "dead-session part Set-Cookie")
	wantEqual(t, dead.Header.Get("X-Gofastr-Part-Reset"), "session", "dead-session X-Gofastr-Part-Reset")
}

func TestPartResetReloadsOnceHTTP(t *testing.T) {
	srv := partsServer(t)
	client := partsClient(t)
	doClientGet(t, client, srv.URL+"/")

	for name, tc := range map[string]struct {
		path, addr, wantReason string
		client                 *http.Client
	}{
		"unknown route":        {"/nope", "l:shell#aside", "1", client},
		"forged address":       {"/", "l:shell#nope", "1", client},
		"non-deferred address": {"/", "l:shell#toolbar", "1", client},
		"dead session":         {"/", "l:shell#aside", "session", &http.Client{}},
	} {
		t.Run(name, func(t *testing.T) {
			res, body := doClientGet(t, tc.client, srv.URL+tc.path,
				"X-Gofastr-Navigate", "1", "X-Gofastr-Part", tc.addr)
			wantEqual(t, res.StatusCode, http.StatusConflict, "status")
			wantEqual(t, res.Header.Get("X-Gofastr-Part-Reset"), tc.wantReason, "X-Gofastr-Part-Reset")
			wantEqual(t, res.Header.Get("Cache-Control"), "no-store", "Cache-Control")
			wantAbsent(t, body, "data-cui-fill")
		})
	}
}

// Prefetch session expiry header.

type slowLoadComp struct{ htmlComp }

func (*slowLoadComp) Load(context.Context) error {
	time.Sleep(1500 * time.Millisecond)
	return nil
}

func TestPrefetchCarriesSessionExpiry(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/plain": htmlComp("plain")})
	token, _, err := sessiontoken.Mint(ds.sessionKey, time.Now().Add(-sessionMaxAge+time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	send := func(hdrs ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/plain", nil)
		for i := 0; i+1 < len(hdrs); i += 2 {
			req.Header.Set(hdrs[i], hdrs[i+1])
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: token})
		return serveReq(ds, req)
	}
	rec := send("X-Gofastr-Navigate", "1", "X-Gofastr-Prefetch", "1")
	wantStatus(t, rec, http.StatusOK)
	left, err := strconv.Atoi(rec.Header().Get("X-Gofastr-Session-Expires-In"))
	if err != nil || left < 50 || left > 60 {
		t.Fatalf("X-Gofastr-Session-Expires-In = %q, want 50..60", rec.Header().Get("X-Gofastr-Session-Expires-In"))
	}
	wantHeader(t, send("X-Gofastr-Navigate", "1"), "X-Gofastr-Session-Expires-In", "")
}

func TestPrefetchExpiryCountsAfterRender(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/slow": &slowLoadComp{htmlComp("slow")}})
	token, _, err := sessiontoken.Mint(ds.sessionKey, time.Now().Add(-sessionMaxAge+61*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/slow", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	req.Header.Set("X-Gofastr-Prefetch", "1")
	req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: token})
	rec := serveReq(ds, req)
	left, err := strconv.Atoi(rec.Header().Get("X-Gofastr-Session-Expires-In"))
	if rec.Code != http.StatusOK || err != nil || left > 59 {
		t.Fatalf("status %d, X-Gofastr-Session-Expires-In = %q; want 200 and <=59",
			rec.Code, rec.Header().Get("X-Gofastr-Session-Expires-In"))
	}
}

// Subtree partial delta rendering & runtime module preload hints.

func TestSubtreePartialRendersOnlyDelta(t *testing.T) {
	w := partialGet(t, New(chainTestApp()), "/docs/intro", "/about")
	wantHeader(t, w, "X-Gofastr-Swap", "l:site")
	body := w.Body.String()
	wantAbsent(t, body, "SITE_HEADER", "<main")
	wantContains(t, body, "DOCS_NAV", `data-cui-layout-slot="g:/docs/:docs"`)
}

func TestSubtreePartialSiblingIsBare(t *testing.T) {
	w := partialGet(t, New(chainTestApp()), "/docs/guide", "/docs/intro")
	wantHeader(t, w, "X-Gofastr-Swap", "g:/docs/:docs")
	wantAbsent(t, w.Body.String(), "DOCS_NAV", "data-cui-layout-key")
}

func TestSubtreePartialWithoutFromIsLegacy(t *testing.T) {
	w := partialGet(t, New(chainTestApp()), "/docs/intro", "")
	wantHeader(t, w, "X-Gofastr-Swap", "")
	wantAbsent(t, w.Body.String(), "DOCS_NAV")
}

func TestSubtreePartialForgedFromDegrades(t *testing.T) {
	ds := New(chainTestApp())
	for _, from := range []string{"/nope", "://bad", "/about/../../etc"} {
		wantHeader(t, partialGet(t, ds, "/docs/intro", from), "X-Gofastr-Swap", "")
	}
}

func TestModuleHintIsClassicPreload(t *testing.T) {
	links := runtimeModulePreloadLinks(`<div data-cui-widget="w1"></div>`)
	if links == "" {
		t.Fatal("expected a preload hint for the widgets module")
	}
	wantAbsent(t, links, "modulepreload")
	wantContains(t, links, `rel="preload" as="script"`)
}

func newPWAHost(name string, opts ...Option) *UIHost {
	a := app.NewApp(name)
	a.Register("/", htmlComp("<p>plain</p>"), nil)
	return New(a, opts...)
}

func newPWACfgHost(cfg PWAConfig, opts ...Option) *UIHost {
	return newPWAHost("x", append(opts, WithPWA(cfg))...)
}

func pwaGet(t *testing.T, ds *UIHost, path string) *httptest.ResponseRecorder {
	t.Helper()
	return get(ds, path)
}

func parsePWAManifest(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	mustUnmarshalJSON(t, raw, &m)
	return m
}

func pwaManifest(t *testing.T, ds *UIHost) map[string]any {
	t.Helper()
	w := pwaGet(t, ds, "/manifest.webmanifest")
	wantStatus(t, w, http.StatusOK)
	return parsePWAManifest(t, w.Body.Bytes())
}

func pwaSW(t *testing.T, ds *UIHost) string {
	t.Helper()
	sw, err := ds.PWAServiceWorkerJS("")
	wantNoErr(t, err)
	return sw
}

func pwaStaticSW(t *testing.T, ds *UIHost, base string, exp PWAStaticExport) string {
	t.Helper()
	sw, err := ds.PWAStaticServiceWorkerJS(base, exp)
	wantNoErr(t, err)
	return sw
}

func pwaSWPrecache(t *testing.T, sw string) []string {
	t.Helper()
	_, after, ok := strings.Cut(sw, "var PRECACHE = ")
	if !ok {
		t.Fatalf("no PRECACHE array in sw:\n%s", sw)
	}
	var precache []string
	mustUnmarshalJSON(t, []byte(after[:strings.Index(after, ";\n")]), &precache)
	return precache
}

func pwaPrecacheSet(t *testing.T, sw string) map[string]bool {
	t.Helper()
	got := map[string]bool{}
	for _, p := range pwaSWPrecache(t, sw) {
		got[p] = true
	}
	return got
}

func wantPrecacheHas(t *testing.T, set map[string]bool, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if !set[p] {
			t.Errorf("precache missing %s", p)
		}
	}
}

func wantPrecacheLacks(t *testing.T, set map[string]bool, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if set[p] {
			t.Errorf("precache must not include %s", p)
		}
	}
}

func pwaSWVar(t *testing.T, sw, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(sw, "var "+name+" = \"")
	if !ok {
		t.Fatalf("var %s not found in worker:\n%s", name, sw)
	}
	return rest[:strings.Index(rest, `"`)]
}

func pwaLiveWorker(t *testing.T, name string) string {
	t.Helper()
	return pwaSW(t, newPWAHost(name, WithPWA(PWAConfig{})))
}

var pwaStyleSeq atomic.Int64

func newPWAStyles(t *testing.T, n int) []*registry.Style {
	t.Helper()
	styles := make([]*registry.Style, n)
	for i := range styles {
		name := fmt.Sprintf("pwa-comp-%d", pwaStyleSeq.Add(1))
		styles[i] = registry.RegisterStyle(name, func(theme style.Theme) string {
			return style.NewComponentSheet(name, theme).Rule(".x").Set("color", "red").End().MustBuild()
		})
	}
	return styles
}

type offlineMarkerComp struct{}

func (offlineMarkerComp) Render() render.HTML {
	return html.Div(html.DivConfig{}, render.Text("custom-offline-marker"))
}

var pwaHexRe = regexp.MustCompile(`^[0-9a-f]+$`)

// --- Manifest, routes, and head tags ---

func TestPWARoutes404WithoutOption(t *testing.T) {
	ds := newPWAHost("x")
	for _, p := range []string{"/manifest.webmanifest", "/service-worker.js", "/__gofastr/pwa/register.js", "/__gofastr/pwa/offline"} {
		wantNot200(t, pwaGet(t, ds, p), p)
	}
}

func TestPWAManifestDefaults(t *testing.T) {
	wantMapValues(t, pwaManifest(t, newPWAHost("Meridian", WithPWA(PWAConfig{}))), map[string]any{
		"name": "Meridian", "start_url": "/", "scope": "/", "display": "standalone", "id": "/",
	})
}

func TestPWAManifestFull(t *testing.T) {
	ds := newPWACfgHost(PWAConfig{
		ID: "/app", Name: "Acme Tracker", ShortName: "Acme", Description: "Track the things",
		StartURL: "/app", Scope: "/app", Display: PWADisplayMinimalUI,
		ThemeColor: "#112233", BackgroundColor: "#ffffff",
		Icons: []PWAIcon{
			{Src: "/static/icon-192.png", Sizes: "192x192", Type: "image/png"},
			{Src: "/static/icon-maskable.png", Sizes: "512x512", Type: "image/png", Purpose: PWAIconPurposeMaskable},
		},
	})
	m := pwaManifest(t, ds)
	wantMapValues(t, m, map[string]any{
		"short_name": "Acme", "description": "Track the things", "display": "minimal-ui",
		"theme_color": "#112233", "background_color": "#ffffff",
	})
	icons, ok := m["icons"].([]any)
	if !ok || len(icons) != 2 {
		t.Fatalf("expected 2 icons, got %v", m["icons"])
	}
	wantEqual(t, icons[1].(map[string]any)["purpose"], any("maskable"), "second icon purpose")
	if _, has := icons[0].(map[string]any)["purpose"]; has {
		t.Errorf("empty purpose should be omitted: %v", icons[0])
	}
}

func TestPWAManifestEscapesJSON(t *testing.T) {
	name := `Acme "Co" </script>`
	ds := newPWACfgHost(PWAConfig{Name: name})
	wantEqual(t, pwaManifest(t, ds)["name"], any(name), "escaped name")
	wantAbsent(t, pwaGet(t, ds, "/manifest.webmanifest").Body.String(), "</script>")
}

func TestPWAManifestHeaders(t *testing.T) {
	w := pwaGet(t, newPWACfgHost(PWAConfig{}), "/manifest.webmanifest")
	wantHeaderContains(t, w, "Content-Type", "application/manifest+json")
	wantHeader(t, w, "Cache-Control", "no-cache")
}

func TestPWAHeadTags(t *testing.T) {
	wantContains(t, pwaGet(t, newPWACfgHost(PWAConfig{ThemeColor: "#123456"}), "/").Body.String(),
		`<link rel="manifest" href="/manifest.webmanifest">`,
		`src="/__gofastr/pwa/register.js"`,
		`<meta name="theme-color" content="#123456">`,
	)
}

func TestPWAGeneratorsNilSafeWithoutOption(t *testing.T) {
	ds := newPWAHost("x")
	wantEqual(t, ds.PWARegisterJS(""), "", "PWARegisterJS")
	wantEqual(t, ds.PWAOfflineHTML(), "", "PWAOfflineHTML")
	if _, err := ds.PWAManifestJSON(context.Background(), ""); err == nil {
		t.Errorf("PWAManifestJSON without WithPWA should error")
	}
	if _, err := ds.PWAServiceWorkerJS(""); err == nil {
		t.Errorf("PWAServiceWorkerJS without WithPWA should error")
	}
}

func TestPWANoHeadTagsWithoutOption(t *testing.T) {
	wantAbsent(t, pwaGet(t, newPWAHost("x"), "/").Body.String(), "manifest.webmanifest", "/__gofastr/pwa/")
}

// --- Service worker, precache filtering, offline screen, and cache versioning ---

func TestPWAServiceWorkerServed(t *testing.T) {
	w := pwaGet(t, newPWACfgHost(PWAConfig{}), "/service-worker.js")
	wantStatus(t, w, http.StatusOK)
	wantHeaderContains(t, w, "Content-Type", "javascript")
	wantHeader(t, w, "Cache-Control", "no-cache")
	wantContains(t, w.Body.String(), "gofastr-pwa-", "/__gofastr/pwa/offline")
	wantAbsent(t, w.Body.String(), "skipWaiting")
}

func TestPWAServiceWorkerPrecache(t *testing.T) {
	ds := newPWACfgHost(PWAConfig{
		Precache: []string{"/static/hero.png"},
		Icons:    []PWAIcon{{Src: "/static/icon-192.png", Sizes: "192x192", Type: "image/png"}},
	})
	wantContains(t, pwaGet(t, ds, "/service-worker.js").Body.String(),
		`"/__gofastr/runtime.js"`, `"/__gofastr/color-scheme.js"`, `"/__gofastr/app.css"`,
		`"/static/hero.png"`, `"/static/icon-192.png"`,
	)
}

func TestPWAServiceWorkerDeterministic(t *testing.T) {
	build := func(p ...string) string {
		return pwaGet(t, newPWACfgHost(PWAConfig{Precache: p}), "/service-worker.js").Body.String()
	}
	one, two := build("/static/a.png"), build("/static/a.png")
	wantEqual(t, one, two, "identical config worker")
	if pwaSWVar(t, one, "CACHE_NAME") == pwaSWVar(t, build("/static/b.png"), "CACHE_NAME") {
		t.Errorf("changed precache set must rotate cache version")
	}
}

func TestPWAFingerprintsServedFile(t *testing.T) {
	embedded := fstest.MapFS{"logo.svg": {Data: []byte("embedded")}}
	build := func(onDisk string) string {
		dir := t.TempDir()
		staticWriteFile(t, filepath.Join(dir, "logo.svg"), onDisk)
		ds := newPWACfgHost(PWAConfig{Precache: []string{"/logo.svg"}}, WithStaticDir(dir))
		ds.SetStaticFS(embedded)
		wantEqual(t, pwaGet(t, ds, "/logo.svg").Body.String(), onDisk, "served logo.svg")
		return pwaGet(t, ds, "/service-worker.js").Body.String()
	}
	if build("disk one") == build("disk two") {
		t.Error("changed served bytes kept the same service worker")
	}
}

func TestPWAPrecacheDropsSensitive(t *testing.T) {
	banned := []string{
		"/__gofastr/sse", "/__gofastr/session", "/__gofastr/action",
		"/api/users", "/auth/login", "https://evil.example/x.js", "//evil.example/x.js", "relative/no-slash",
	}
	ds := newPWACfgHost(PWAConfig{Precache: append(slices.Clone(banned), "/static/ok.png")})
	got := pwaPrecacheSet(t, pwaGet(t, ds, "/service-worker.js").Body.String())
	wantPrecacheHas(t, got, "/static/ok.png")
	wantPrecacheLacks(t, got, banned...)
}

func TestPWAPrecacheDecodesBeforeDeny(t *testing.T) {
	entries := []string{"/a%70i/me?v=1", "/%61uth/login", "/static/../api/users", "/api%2Fusers", "/static/%zz.png"}
	ds := newPWACfgHost(PWAConfig{Precache: append(slices.Clone(entries), "/static/ok%20file.png")})
	got := pwaPrecacheSet(t, pwaGet(t, ds, "/service-worker.js").Body.String())
	wantPrecacheLacks(t, got, entries...)
	wantPrecacheHas(t, got, "/static/ok%20file.png")
}

func TestPWAServiceWorkerDenyList(t *testing.T) {
	wantContains(t, pwaGet(t, newPWACfgHost(PWAConfig{}), "/service-worker.js").Body.String(),
		"/__gofastr/sse", "/__gofastr/session", "/__gofastr/action", "/api/", "/auth/",
	)
}

func TestPWARegisterScript(t *testing.T) {
	w := pwaGet(t, newPWACfgHost(PWAConfig{}), "/__gofastr/pwa/register.js")
	wantStatus(t, w, http.StatusOK)
	wantHeaderContains(t, w, "Content-Type", "javascript")
	wantContains(t, w.Body.String(), `var url = "/service-worker.js"`, "gofastr:pwa-update", "__gofastr_tp", `createPolicy("gofastr"`)
	wantAbsent(t, w.Body.String(), "skipWaiting")
}

func TestPWAOfflineDefault(t *testing.T) {
	w := pwaGet(t, newPWAHost("Meridian", WithPWA(PWAConfig{})), "/__gofastr/pwa/offline")
	wantStatus(t, w, http.StatusOK)
	wantHeaderContains(t, w, "Content-Type", "text/html")
	wantContains(t, strings.ToLower(w.Body.String()), "offline")
	wantContains(t, w.Body.String(), "/__gofastr/app.css")
}

func TestPWAOfflineCustomScreen(t *testing.T) {
	wantContains(t, pwaGet(t, newPWACfgHost(PWAConfig{OfflineScreen: offlineMarkerComp{}}), "/__gofastr/pwa/offline").Body.String(), "custom-offline-marker")
}

func TestPWAOfflineNoBundleCSS(t *testing.T) {
	registry.IsolateForTest(t)
	styles := newPWAStyles(t, 2)
	ds := newPWACfgHost(PWAConfig{OfflineScreen: fnComp(func(context.Context) render.HTML {
		out := render.HTML("<p>offline</p>")
		for _, st := range styles {
			out += st.WrapHTML(`<div class="x">x</div>`)
		}
		return out
	})})
	offline := ds.PWAOfflineHTML()
	wantAbsent(t, offline, "comp-bundle.css")
	wantContains(t, offline, "/__gofastr/comp/")
	for _, p := range pwaSWPrecache(t, pwaSW(t, ds)) {
		wantAbsent(t, p, "comp-bundle.css")
	}
}

func TestPWAPrecachesAssetsNotLinks(t *testing.T) {
	links := htmlComp(`<a href="/dashboard">Dashboard</a><area href="/account"><link rel="stylesheet" href="/x.css"><script src="/boot.js?a=1&amp;b=2"></script>`)
	got := pwaPrecacheSet(t, pwaSW(t, newPWACfgHost(PWAConfig{OfflineScreen: links})))
	wantPrecacheLacks(t, got, "/dashboard", "/account", "/boot.js?a=1&amp;b=2")
	wantPrecacheHas(t, got, "/x.css", "/boot.js?a=1&b=2")
}

func TestPWADenyCoversLocalePrefix(t *testing.T) {
	ds := newPWACfgHost(PWAConfig{Precache: []string{"/es/api/me?v=1", "/en/auth/session", "/es/__gofastr/sse", "/es/static/a.css"}})
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	sw := pwaSW(t, ds)
	got := pwaPrecacheSet(t, sw)
	wantPrecacheLacks(t, got, "/es/api/me?v=1", "/en/auth/session", "/es/__gofastr/sse")
	wantPrecacheHas(t, got, "/es/static/a.css")
	wantContains(t, sw, `"/es/api/"`)
}

func TestPWAServiceWorkerExactMatching(t *testing.T) {
	sw := pwaSW(t, newPWACfgHost(PWAConfig{}))
	wantAbsent(t, sw, "ignoreSearch")
	sawModule := false
	for _, p := range pwaSWPrecache(t, sw) {
		if strings.HasPrefix(p, "/__gofastr/runtime/") {
			sawModule = true
			wantContains(t, p, "?v=")
		}
	}
	wantEqual(t, sawModule, true, "split runtime modules precached")
}

func TestPWAServiceWorkerRewrapsPrecache(t *testing.T) {
	sw := pwaSW(t, newPWACfgHost(PWAConfig{}))
	wantAbsent(t, sw, "addAll")
	wantContains(t, sw, "cache.put", "new Response")
}

func TestPWAVersionTracksAssetBytes(t *testing.T) {
	build := func(iconBytes string) string {
		dir := t.TempDir()
		staticWriteFile(t, filepath.Join(dir, "icons", "icon-192.png"), iconBytes)
		return pwaSW(t, newPWACfgHost(PWAConfig{Icons: []PWAIcon{{Src: "/icons/icon-192.png", Sizes: "192x192", Type: "image/png"}}}, WithStaticDir(dir)))
	}
	if pwaSWVar(t, build("placeholder-png"), "CACHE_NAME") == pwaSWVar(t, build("real-branding-png"), "CACHE_NAME") {
		t.Errorf("changed asset bytes at same path must rotate cache version")
	}
}

func TestPWADenyPathsExtendDenyList(t *testing.T) {
	sw := pwaSW(t, newPWACfgHost(PWAConfig{DenyPaths: []string{"/v1"}, Precache: []string{"/v1/products", "/static/ok.png"}}))
	wantPrecacheLacks(t, pwaPrecacheSet(t, sw), "/v1/products")
	wantContains(t, sw, `"/v1"`, `"/v1/"`)
}

func TestPrecacheRefusesWidgetState(t *testing.T) {
	host := newPWAHost("widgets", WithPWA(PWAConfig{Precache: []string{
		"/core-ui/widget/counter/state", "/core-ui/widget/profile/chrome", "/core-ui/widget",
		"/core-ui/%77idget/cart/state", "/static/../core-ui/widget/alerts/chrome", "/core-ui/widget-icons.svg",
	}}))
	for _, entry := range pwaSWPrecache(t, pwaGet(t, host, "/service-worker.js").Body.String()) {
		if entry != "/core-ui/widget-icons.svg" && strings.Contains(entry, "/core-ui/") {
			t.Errorf("credentialed widget endpoint entered precache: %s", entry)
		}
	}
	wantEqual(t, pwaAllowedPrecache("/core-ui/widget-icons.svg", host.pwaDenyPaths(PWAConfig{})), true, "widget sibling asset allowed")
}

// --- Static export service workers, prefix isolation, and migration ---

func TestStaticServiceWorkerPrecachesWholeSite(t *testing.T) {
	ds := newPWACfgHost(PWAConfig{})
	exp := PWAStaticExport{
		Pages: []string{"/", "/docs", "/api/tokens"}, Assets: []string{"/static/hero.png"},
		OptionalAssets: []string{"/media/big-video.mp4"}, ContentHash: "content-hash-1",
	}
	sw := pwaStaticSW(t, ds, "", exp)
	wantContains(t, sw, `"/"`, `"/docs"`, `"/static/hero.png"`, `"/__gofastr/runtime.js"`, "/__gofastr/pwa/offline")
	wantAbsent(t, sw, "/api/tokens", "skipWaiting", "ignoreSearch")
	exp.ContentHash = "content-hash-2"
	if pwaSWVar(t, sw, "CACHE_NAME") == pwaSWVar(t, pwaStaticSW(t, ds, "", exp), "CACHE_NAME") {
		t.Error("content change must rotate cache version")
	}
}

func TestStaticServiceWorkerHonorsBasePath(t *testing.T) {
	wantContains(t, pwaStaticSW(t, newPWACfgHost(PWAConfig{}), "/sub", PWAStaticExport{Pages: []string{"/docs"}, ContentHash: "h"}), `"/sub/docs"`)
}

func TestStaticServiceWorkerRequiresPWA(t *testing.T) {
	if _, err := newPWAHost("x").PWAStaticServiceWorkerJS("", PWAStaticExport{ContentHash: "h"}); err == nil {
		t.Fatal("expected error without WithPWA")
	}
}

func TestStaticServiceWorkerReviewContracts(t *testing.T) {
	ds := newPWACfgHost(PWAConfig{})
	sw := pwaStaticSW(t, ds, "", PWAStaticExport{Pages: []string{"/"}, OptionalAssets: []string{"/media/huge.mp4"}, ContentHash: "h"})
	wantContains(t, sw, `/__gofastr/comp/`, `.css?v=`, `"/media/huge.mp4"`, "PRECACHE_OPT", `.catch(function () {})`, "matchPage", `pathname + "/"`)

	livePrefix, staticPrefix := pwaSWVar(t, pwaSW(t, ds), "CACHE_PREFIX"), pwaSWVar(t, sw, "CACHE_PREFIX")
	if strings.HasPrefix(staticPrefix, livePrefix) || strings.HasPrefix(livePrefix, staticPrefix) {
		t.Errorf("live (%q) and static (%q) cache prefixes overlap", livePrefix, staticPrefix)
	}
	if pwaSWVar(t, pwaStaticSW(t, ds, "/docs", PWAStaticExport{Pages: []string{"/"}, ContentHash: "h"}), "CACHE_PREFIX") == staticPrefix {
		t.Errorf("static exports at different basePaths must not share a cache prefix")
	}
}

func TestPWAPrefixNotPrefixOfSibling(t *testing.T) {
	acme, acmeDocs := pwaLiveWorker(t, "Acme"), pwaLiveWorker(t, "Acme Docs")
	for _, p := range [][2]string{{acme, acmeDocs}, {acmeDocs, acme}} {
		if del, other := pwaSWVar(t, p[0], "CACHE_PREFIX"), pwaSWVar(t, p[1], "CACHE_NAME"); strings.HasPrefix(other, del) {
			t.Errorf("delete-prefix %q prefixes sibling cache %q", del, other)
		}
	}
}

func TestPWAStaticPrefixNotPrefixOfSibling(t *testing.T) {
	ds := newPWAHost("Acme", WithPWA(PWAConfig{}))
	sws := map[string]string{}
	for _, base := range []string{"/gofastr", "/gofastr-docs", "/a/b", "/ab"} {
		sws[base] = pwaStaticSW(t, ds, base, PWAStaticExport{Pages: []string{"/"}, ContentHash: "h"})
	}
	for aPath, aSW := range sws {
		del := pwaSWVar(t, aSW, "CACHE_PREFIX")
		for bPath, bSW := range sws {
			if aPath != bPath && strings.HasPrefix(pwaSWVar(t, bSW, "CACHE_NAME"), del) {
				t.Errorf("static %q delete-prefix %q prefixes %q cache", aPath, del, bPath)
			}
		}
	}
}

func TestPWAMigrationReapsOnlyOwnOldCache(t *testing.T) {
	sw := pwaLiveWorker(t, "Acme")
	oldPrefix, wantOld := pwaSWVar(t, sw, "OLD_PREFIX"), "gofastr-pwa-acme-"
	wantEqual(t, oldPrefix, wantOld, "OLD_PREFIX")
	wantContains(t, sw, "/^[0-9a-f]+$/", "OLD_PREFIX.length")

	migrate := func(name string) bool {
		return strings.HasPrefix(name, oldPrefix) && pwaHexRe.MatchString(name[len(oldPrefix):])
	}
	wantEqual(t, migrate(pwaSWVar(t, sw, "CACHE_NAME")), false, "migrate newCache")
	wantEqual(t, migrate(wantOld+strings.Repeat("a", 12)), true, "migrate ownOld")
	wantEqual(t, migrate("gofastr-pwa-acme-docs-"+strings.Repeat("f", 12)), false, "migrate siblingOld")
	wantContains(t, pwaStaticSW(t, newPWAHost("Acme", WithPWA(PWAConfig{})), "/gofastr", PWAStaticExport{Pages: []string{"/"}, ContentHash: "h"}), "/^[0-9a-f]+$/", "OLD_PREFIX.length")
}

// --- Locale manifests ---

func localePWAHost(cfg PWAConfig) *UIHost {
	ds := newPWACfgHost(cfg)
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	return ds
}

func TestPWAManifestPerLocale(t *testing.T) {
	ds := localePWAHost(PWAConfig{StartURL: "/app"})
	set, _ := ds.PathLocales()
	manifest := func(tag string) map[string]any {
		w := getWithLocale(ds, "/manifest.webmanifest", set, tag)
		wantStatus(t, w, http.StatusOK)
		return parsePWAManifest(t, w.Body.Bytes())
	}
	wantMapValues(t, manifest("es"), map[string]any{"start_url": "/es/app", "id": "/app", "scope": "/"})
	wantEqual(t, manifest("en")["start_url"], any("/app"), "en start_url")
	wantContains(t, getWithLocale(ds, "/", set, "es").Body.String(), `<link rel="manifest" href="/es/manifest.webmanifest">`)
	wantContains(t, getWithLocale(ds, "/", set, "en").Body.String(), `<link rel="manifest" href="/manifest.webmanifest">`)
	wantPrecacheHas(t, pwaPrecacheSet(t, pwaSW(t, ds)), "/manifest.webmanifest", "/es/manifest.webmanifest")
}

func TestPWAStartURLLocaleEdges(t *testing.T) {
	for start, want := range map[string]string{"/": "/es", "https://x.example/home": "https://x.example/home", "/es/app": "/es/app"} {
		ds := localePWAHost(PWAConfig{StartURL: start})
		set, _ := ds.PathLocales()
		body, err := ds.PWAManifestJSON(i18n.WithPathLocale(context.Background(), set, "es"), "")
		wantNoErr(t, err)
		wantEqual(t, parsePWAManifest(t, body)["start_url"], any(want), "StartURL "+start)
	}
}

type paramJSONComp struct{ id string }

func (p *paramJSONComp) SetParams(m map[string]string) { p.id = m["id"] }
func (p *paramJSONComp) Render() render.HTML           { return render.HTML("<p>" + p.id + "</p>") }

func requireHardRedirect(t *testing.T, ds *UIHost, path, wantLocation string) {
	t.Helper()
	rec := get(ds, path)
	wantStatus(t, rec, http.StatusPermanentRedirect)
	wantHeader(t, rec, "Location", wantLocation)
}

func wireGet(t *testing.T, srv *httptest.Server, path string, hdrs ...string) (int, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Set(hdrs[i], hdrs[i+1])
	}
	resp, err := srv.Client().Transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header
}

func wireExpect(t *testing.T, srv *httptest.Server, path, header, want string, status int, hdrs ...string) {
	t.Helper()
	code, hdr := wireGet(t, srv, path, hdrs...)
	if got := hdr.Get(header); code != status || got != want {
		t.Errorf("GET %s: got %d %s: %q; want %d %s: %q", path, code, header, got, status, header, want)
	}
}

func assertNoControlBytes(t *testing.T, label, loc string) {
	t.Helper()
	for i := range len(loc) {
		if c := loc[i]; c < 0x20 || c == 0x7f {
			t.Errorf("SECURITY: [uihost] %s Location %q carries raw control byte 0x%02x at %d", label, loc, c, i)
			return
		}
	}
}

func assertNotOffOrigin(t *testing.T, where, loc string) {
	t.Helper()
	got := strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(loc)
	if strings.HasPrefix(got, "//") || strings.HasPrefix(got, "/\\") || strings.Contains(got, "://") {
		t.Errorf("SECURITY: [uihost] %s: Location %q reads as %q once tab/CR/LF stripped: off-origin redirect", where, loc, got)
	}
	if strings.ContainsAny(loc, "\t\r\n") {
		t.Errorf("SECURITY: [uihost] %s: Location %q carries raw tab/CR/LF", where, loc)
	}
}

func tabRedirectHost() *UIHost {
	a := app.NewApp("redirect-tab")
	a.Register("/", &testHomeComp{}, nil)
	a.RedirectPattern("/old/{rest...}", "/{rest...}")
	return New(a)
}

func TestRedirectHardGET308(t *testing.T) {
	a := app.NewApp("redirects")
	a.Register("/", &testHomeComp{}, nil)
	a.Redirect("/old", "/new")
	a.Register("/new", &testHomeComp{}, nil)
	requireHardRedirect(t, New(a), "/old", "/new")
}

func TestRedirectPatternHardGET308(t *testing.T) {
	a := app.NewApp("redirects")
	a.Register("/", &testHomeComp{}, nil)
	a.RedirectPattern("/old/{id}", "/new/{id}")
	a.Register("/new/{id}", &paramJSONComp{}, nil)
	requireHardRedirect(t, New(a), "/old/42", "/new/42")
}

func TestRedirectInRouteManifest(t *testing.T) {
	a := app.NewApp("redirects")
	a.Register("/", &testHomeComp{}, nil)
	a.Redirect("/old", "/new")
	for _, e := range manifestEntries(t, New(a)) {
		if e["path"] == "/old" {
			wantEqual(t, e["redirect"], any("/new"), "manifest redirect field")
			return
		}
	}
	t.Fatal("redirect /old missing from manifest")
}

func TestPolicyRedirectEscapesLocationOnTheWire(t *testing.T) {
	const (
		target         = "/search?q=a b"
		escaped        = "/search?q=a%20b"
		offsite        = "https://idp.example/x?q=a bé"
		offsiteEscaped = "https://idp.example/x?q=a%20b%C3%A9"
	)
	for _, tc := range []struct {
		name, target, header, want string
		status                     int
		hdrs                       []string
	}{
		{"document", target, "Location", escaped, http.StatusSeeOther, nil},
		{"partial", target, "X-Gofastr-Location", escaped, http.StatusOK, []string{"X-Gofastr-Navigate", "1"}},
		{"partial-fallback", "/search?q=a b\tc&from=x%2Fy", "Location", "/search?q=a%20b%09c&from=x%2Fy", http.StatusSeeOther, []string{"X-Gofastr-Navigate", "1"}},
		{"markdown", target, "Location", escaped, http.StatusSeeOther, []string{"Accept", "text/markdown"}},
		{"document-redirect-partial", offsite, "X-Gofastr-Document", offsiteEscaped, http.StatusOK, []string{"X-Gofastr-Navigate", "1"}},
		{"document-redirect-page", offsite, "X-Gofastr-Document", offsiteEscaped, http.StatusOK, []string{"Sec-Fetch-Mode", "cors"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app.NewApp("redirects")
			policy := app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect(tc.target) })
			a.RegisterScreen(app.NewScreen("/dash", &testHomeComp{}).WithPolicy(policy), nil)
			srv := httptest.NewServer(New(a, WithPublicLLMMD(), WithMarkdownNegotiation()))
			t.Cleanup(srv.Close)
			wireExpect(t, srv, "/dash", tc.header, tc.want, tc.status, tc.hdrs...)
		})
	}
}

func TestDeclarativeRedirectEscapesLocationOnTheWire(t *testing.T) {
	a := app.NewApp("redirects")
	a.RedirectPattern("/legacy/{slug}", "/posts/{slug}")
	a.Redirect("/old", "/posts/a%2Fb?view=long form#part one")
	srv := httptest.NewServer(New(a))
	t.Cleanup(srv.Close)

	paths := []struct{ path, want string }{
		{"/legacy/a%20b", "/posts/a%20b"},
		{"/legacy/a%20b%2Fx%25y", "/posts/a%20b%2Fx%25y"},
		{"/old?ref=a%20b", "/posts/a%2Fb?view=long%20form&ref=a%20b#part%20one"},
		{"/legacy/plain", "/posts/plain"},
	}
	for _, nav := range []struct {
		name, header string
		status       int
		hdrs         []string
	}{
		{"document", "Location", http.StatusPermanentRedirect, nil},
		{"partial", "X-Gofastr-Location", http.StatusOK, []string{"X-Gofastr-Navigate", "1"}},
	} {
		t.Run(nav.name, func(t *testing.T) {
			for _, tc := range paths {
				wireExpect(t, srv, tc.path, nav.header, tc.want, nav.status, nav.hdrs...)
			}
		})
	}
}

func TestRedirectChainWithQueryOrFragment(t *testing.T) {
	for _, c := range []struct{ name, middle, next, want string }{
		{"query", "/middle?view=all", "/new", "/new?view=all&lang=en"},
		{"fragment", "/middle#section", "/new", "/new?lang=en#section"},
		{"override", "/middle?la%6eg=first&view=all#section", "/new?lang=last#end", "/new?lang=last&view=all#end"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := app.NewApp("redirects")
			a.Redirect("/old", c.middle)
			a.Redirect("/middle", c.next)
			srv := httptest.NewServer(New(a))
			t.Cleanup(srv.Close)
			wireExpect(t, srv, "/old?lang=en", "Location", c.want, http.StatusPermanentRedirect)
		})
	}
}

func TestRedirectKeepsQuery(t *testing.T) {
	a := app.NewApp("redirects")
	a.Register("/", &testHomeComp{}, nil)
	a.Register("/pricing", &testHomeComp{}, nil)
	a.Redirect("/old-pricing", "/pricing")
	a.Redirect("/promo", "/pricing?plan=team")
	ds := New(a)
	for _, c := range []struct{ url, want string }{
		{"/old-pricing?plan=pro&utm_source=x", "/pricing?plan=pro&utm_source=x"},
		{"/old-pricing", "/pricing"},
		{"/promo?plan=pro&utm_source=x", "/pricing?plan=team&utm_source=x"},
	} {
		requireHardRedirect(t, ds, c.url, c.want)
		wantHeader(t, get(ds, c.url, "X-Gofastr-Navigate", "1"), "X-Gofastr-Location", c.want)
	}
}

func TestRedirectChainMatchesEscapedPathLikeDirectGET(t *testing.T) {
	for _, slug := range []string{"a%2Fb", "a%2fb", "a%20b", "a%25b"} {
		t.Run(slug, func(t *testing.T) {
			a := app.NewApp("redirects")
			middle := "/legacy/" + slug
			a.Redirect("/old", middle+"?x=1")
			a.Redirect("/plain", middle)
			a.RedirectPattern("/legacy/{slug}", "/posts/{slug}")
			ds := New(a)
			rec := get(ds, middle)
			wantStatus(t, rec, http.StatusPermanentRedirect)
			direct := rec.Header().Get("Location")
			requireHardRedirect(t, ds, "/plain", direct)
			requireHardRedirect(t, ds, "/old", direct+"?x=1")
		})
	}
}

func TestRedirectChainMatchesEscapedExactSource(t *testing.T) {
	a := app.NewApp("redirects")
	a.Redirect("/plain", "/caf%C3%A9")
	a.Redirect("/old", "/caf%C3%A9?x=1")
	a.Redirect("/caf%C3%A9", "/new")
	ds := New(a)
	for _, c := range []struct{ path, target string }{
		{"/plain", "/new"}, {"/old", "/new?x=1"}, {"/caf%C3%A9", "/new"},
	} {
		requireHardRedirect(t, ds, c.path, c.target)
	}
}

func TestCarryQueryKeepsFragmentLast(t *testing.T) {
	wantEqual(t, redirecturl.CarryQuery("/pricing#plans", "a=1"), "/pricing?a=1#plans", "carryQuery")
}

func TestRedirect308LocationScrubbed(t *testing.T) {
	a := app.NewApp("redirect-ctl")
	a.Register("/", &testHomeComp{}, nil)
	a.RedirectPattern("/old/{rest...}", "/new/{rest...}")
	a.Register("/new/{rest...}", &paramJSONComp{}, nil)
	rec := get(New(a), "/old/a%01b%7fc")
	if rec.Code == http.StatusPermanentRedirect {
		t.Errorf("SECURITY: [uihost] control-byte pattern redirect still 308s (Location %q)", rec.Header().Get("Location"))
	}
	assertNoControlBytes(t, "pattern redirect", rec.Header().Get("Location"))
}

func TestTrailingSlashLocationScrubbed(t *testing.T) {
	a := app.NewApp("slash-ctl")
	a.Register("/", &testHomeComp{}, nil)
	a.RegisterScreen(app.NewScreen("/fo\x01o/", &testHomeComp{}).WithTitle("Foo"), nil)
	rec := get(New(a), "/fo%01o")
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusMovedPermanently || loc == "" {
		t.Fatalf("expected 301 + Location, got %d %q", rec.Code, loc)
	}
	assertNoControlBytes(t, "trailing-slash", loc)
}

func TestRedirectPatternTabIsNotOpenRedirect(t *testing.T) {
	ds := tabRedirectHost()
	for _, p := range []string{"/old/%09/evil.example", "/old/%0a/evil.example", "/old/%0d/evil.example", "/old/%09%09/evil.example"} {
		rec := get(ds, p)
		assertNotOffOrigin(t, "GET "+p, rec.Header().Get("Location"))
		if rec.Code == http.StatusPermanentRedirect {
			t.Errorf("SECURITY: [uihost] GET %s: 308 to %q", p, rec.Header().Get("Location"))
		}
		if loc := get(ds, p, "X-Gofastr-Navigate", "1").Header().Get("X-Gofastr-Location"); loc != "" {
			t.Errorf("SECURITY: [uihost] navigate %s: X-Gofastr-Location %q", p, loc)
		}
	}
	requireHardRedirect(t, ds, "/old/docs/intro", "/docs/intro")
}

func TestRedirectPatternTabOnTheWire(t *testing.T) {
	srv := httptest.NewServer(tabRedirectHost())
	defer srv.Close()
	code, hdr := wireGet(t, srv, "/old/%09/evil.example")
	assertNotOffOrigin(t, "wire", hdr.Get("Location"))
	if code == http.StatusPermanentRedirect {
		t.Errorf("SECURITY: [uihost] wire: 308 to %q", hdr.Get("Location"))
	}
}

func TestScrubCtlEncodesTab(t *testing.T) {
	for in, want := range map[string]string{
		"/\t/evil.example": "/%09/evil.example", "/a\nb\rc": "/a%0ab%0dc", "/a\x7fb": "/a%7fb", "/plain": "/plain",
	} {
		wantEqual(t, scrubCtl(in), want, "scrubCtl("+in+")")
	}
}
