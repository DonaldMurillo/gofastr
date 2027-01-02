package uihost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	fdb "github.com/DonaldMurillo/gofastr/framework/db"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	_ "github.com/DonaldMurillo/gofastr/framework/ui" // registers confirm dialog template
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
	xhtml "golang.org/x/net/html"
)

// Preserved cross-worker fixtures and shared page/head/seed helpers.

type seoTestComp struct{ headHTML string }

func (*seoTestComp) Render() render.HTML { return render.Text("SEO page") }
func (c *seoTestComp) HeadHTML() string  { return c.headHTML }

func serveHomeWithComp(t *testing.T, name string, comp component.Component, opts ...Option) string {
	t.Helper()
	a := app.NewApp(name)
	a.SetDefaultLayout(bareLayout("main"))
	a.RegisterScreen(app.NewScreen("/", comp).WithTitle("Home"), nil)
	return get(New(a, opts...), "/").Body.String()
}

func serveHomeWithOpts(t *testing.T, name string, opts ...Option) string {
	t.Helper()
	return serveHomeWithComp(t, name, htmlComp("<h1>Home Page</h1>"), opts...)
}

var testCompany = store.New("uihosttest").String("company", "DefaultCo").Global()

type drawsMissing struct{ component.ContextOnly }

func (drawsMissing) RenderCtx(ctx context.Context) render.HTML {
	app.SetStatus(ctx, http.StatusNotFound)
	return `<p>no such record</p>`
}

func newRecoverApp() *app.App {
	a := app.NewApp("recoverapp")
	a.SetDefaultLayout(bareLayout("main"))
	return a
}

func mintEmbedGrant(t *testing.T, ds *UIHost, eh *fembed.Host, surface, origin string) string {
	t.Helper()
	nonce, err := eh.MintNonce(context.Background(), surface, "user-7", origin, nil)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	payload, _ := json.Marshal(map[string]string{"token": nonce, "origin": origin})
	exRec := serveBody(ds, http.MethodPost, "/__gofastr/embed-exchange", string(payload))
	wantStatus(t, exRec, http.StatusOK)
	var out struct {
		Grant string `json:"grant"`
	}
	if err := json.Unmarshal(exRec.Body.Bytes(), &out); err != nil || out.Grant == "" {
		t.Fatalf("decode grant: %v, %+v", err, out)
	}
	return out.Grant
}

// Chrome markers, confirm dialog template, and first-load script/meta contract.

func TestReplaceChromeMarker_Present(t *testing.T) {
	wantContains(t, replaceChromeMarker("<body>hi</body>", "</body>", "<x></x></body>", "test"), "<x></x></body>")
}

func TestReplaceChromeMarker_MissingWarns(t *testing.T) {
	logs := captureLogs(t)
	const page = "<html>no body close</html>"
	wantEqual(t, replaceChromeMarker(page, "</body>", "INJECT</body>", "test chrome"), page, "unchanged page")
	wantContains(t, logs.String(), "missing a structural marker")
}

func TestPageCarriesConfirmDialog(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("<p>home</p>")})
	body := get(ds, "/").Body.String()
	const open = `<template data-cui-confirm-dialog=""><dialog`
	wantEqual(t, strings.Count(body, open), 1, "confirm dialog template count")
	at := strings.Index(body, open)
	if at < strings.Index(body, "<body") || at > strings.LastIndex(body, "</body>") {
		t.Fatalf("confirm template not inside body")
	}
	tpl, _, ok := strings.Cut(body[at:], "</template>")
	if !ok {
		t.Fatalf("confirm template never closes")
	}
	for _, part := range []string{"title", "message", "cancel", "accept", "accept-danger"} {
		wantContains(t, tpl, `data-cui-confirm-part="`+part+`"`)
	}
	head, _, _ := strings.Cut(body, "</head>")
	wantContains(t, head, "ui-confirm-dialog")
}

var firstLoadScriptRe = regexp.MustCompile(`<script\b[^>]*>`)

func checkFirstLoadScriptTag(t *testing.T, tag string, pos, headEnd int) (isSrc, blockedInHead bool) {
	t.Helper()
	if !strings.Contains(tag, " src=") {
		return false, false
	}
	if strings.Contains(tag, "/__gofastr/color-scheme.js") {
		if pos > headEnd {
			t.Errorf("color-scheme bootstrap left <head>: %s", tag)
		}
		return true, false
	}
	if !strings.Contains(tag, " defer") && !strings.Contains(tag, " async") {
		t.Errorf("script blocks parser: %s", tag)
		return true, pos < headEnd
	}
	return true, false
}

func TestOnlyColorSchemeScriptBlocks(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("<h1>Home</h1>")})
	if err := ds.RegisterExternalScript("/plug.js"); err != nil {
		t.Fatal(err)
	}
	page := get(ds, "/").Body.String()
	headEnd := strings.Index(page, "</head>")
	if headEnd < 0 {
		t.Fatal("no </head> in page")
	}
	srcTags, blockingInHead := 0, 0
	for _, loc := range firstLoadScriptRe.FindAllStringIndex(page, -1) {
		isSrc, blocked := checkFirstLoadScriptTag(t, page[loc[0]:loc[1]], loc[0], headEnd)
		if isSrc {
			srcTags++
		}
		if blocked {
			blockingInHead++
		}
	}
	if srcTags < 3 {
		t.Fatalf("found %d script tags, want >=3", srcTags)
	}
	wantEqual(t, blockingInHead, 0, "blocking head scripts")
}

func TestModulePreloadsAreLowPriority(t *testing.T) {
	links := runtimeModulePreloadLinks(`<div data-cui-reveal></div><div data-cui-poll="5s"></div>`)
	n := strings.Count(links, `rel="preload"`)
	if n == 0 {
		t.Fatal("no preload links for module markers")
	}
	wantEqual(t, strings.Count(links, `fetchpriority="low"`), n, "low-priority preload count")
}

func TestHostScriptsCloseHead(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("<h1>Home</h1>")})
	if err := ds.RegisterExternalScript("/plug.js"); err != nil {
		t.Fatal(err)
	}
	page := get(ds, "/").Body.String()
	headEnd, bodyStart := strings.Index(page, "</head>"), strings.Index(page, "<body")
	if headEnd < 0 || bodyStart < 0 {
		t.Fatal("missing </head> or <body>")
	}
	for _, src := range []string{"/__gofastr/runtime.js", "/plug.js"} {
		i := strings.Index(page, `src="`+src)
		if i < 0 || i > headEnd {
			t.Errorf("%s not emitted inside <head> (idx=%d headEnd=%d)", src, i, headEnd)
		}
	}
	for _, tag := range firstLoadScriptRe.FindAllString(page[bodyStart:], -1) {
		wantAbsent(t, tag, " src=")
	}
}

func TestManifestFetchClosesScriptRail(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("home")})
	wantStatus(t, get(ds, "/__gofastr/manifest.js"), http.StatusOK)
	if err := ds.RegisterExternalScript("/late.js"); err == nil {
		t.Fatal("script registered after manifest.js was accepted")
	}
}

func TestColorSchemeMetaIsStatic(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("home")})
	page := get(ds, "/").Body.String()
	wantContains(t, page, "<head>"+colorSchemeMeta+"<script")
	wantEqual(t, strings.Count(page, `<meta name="color-scheme"`), 1, "color-scheme meta count")
}

func TestPagesCarryTheTextScaleMeta(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("home")})
	pages := map[string]string{
		"page":           get(ds, "/").Body.String(),
		"document shell": ds.documentShell(context.Background(), "/", "t", "<main></main>"),
	}
	for name, page := range pages {
		wantEqual(t, strings.Count(page, `name="text-scale"`), 1, name+" text-scale count")
		wantContains(t, page, `content="scale"`)
	}
}

// Head injection, typed head helpers, SEOScreen, single description, and head scrubbing.

func TestWithHeadHTML(t *testing.T) {
	page := serveHomeWithOpts(t, "HeadTest",
		WithHeadHTML(`<link rel="icon" href="/static/favicon.ico"><meta name="theme-color" content="#f7f5ee">`))
	wantHeadContains(t, page, `<link rel="icon" href="/static/favicon.ico">`, `<meta name="theme-color" content="#f7f5ee">`)
	headClose, bodyOpen, iconAt := strings.Index(page, "</head>"), strings.Index(page, "<body"), strings.Index(page, `<link rel="icon"`)
	if iconAt >= headClose || iconAt >= bodyOpen {
		t.Errorf("head HTML after </head> or <body>; iconAt=%d headClose=%d bodyOpen=%d", iconAt, headClose, bodyOpen)
	}
}

func TestWithHeadHTMLNotInjectedByDefault(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("home")})
	wantHeadAbsent(t, get(ds, "/").Body.String(), `<link rel="icon"`, `theme-color`)
}

func TestWithFavicon(t *testing.T) {
	wantHeadContains(t, serveHomeWithOpts(t, "FaviconTest", WithFavicon("/static/favicon.ico")),
		`<link rel="icon" href="/static/favicon.ico">`)
}

func TestWithThemeColor(t *testing.T) {
	wantHeadContains(t, serveHomeWithOpts(t, "ThemeColorTest", WithThemeColor("#f7f5ee")),
		`<meta name="theme-color" content="#f7f5ee">`)
}

func TestWithDescription(t *testing.T) {
	wantHeadContains(t, serveHomeWithOpts(t, "DescTest", WithDescription("A test site for head injection")),
		`<meta name="description" content="A test site for head injection">`)
}

func TestWithOpenGraph(t *testing.T) {
	page := serveHomeWithOpts(t, "OGTest", WithOpenGraph(OG{
		Title: "My Site", Description: "Best site ever",
		Image: "https://example.com/og.png", URL: "https://example.com", Type: "website",
	}))
	wantHeadContains(t, page,
		`<meta property="og:title" content="Home — OGTest">`,
		`<meta property="og:description" content="Best site ever">`,
		`<meta property="og:image" content="https://example.com/og.png">`,
		`<meta property="og:url" content="https://example.com">`,
		`<meta property="og:type" content="website">`,
	)
}

func TestWithTwitterCard(t *testing.T) {
	card := TwitterCard{Card: "summary_large_image", Title: "My Site", Description: "Best site", Image: "https://example.com/card.png", Site: "@mysite"}
	wantHeadContains(t, serveHomeWithOpts(t, "TwitterTest", WithTwitterCard(card)),
		`<meta name="twitter:card" content="summary_large_image">`,
		`<meta name="twitter:title" content="Home — TwitterTest">`,
		`<meta name="twitter:description" content="Best site">`,
		`<meta name="twitter:image" content="https://example.com/card.png">`,
		`<meta name="twitter:site" content="@mysite">`,
	)
	host := &UIHost{}
	WithTwitterCard(card)(host)
	if !slices.Equal(host.socialTags, twitterTags(card)) {
		t.Errorf("the app's card is %q, a screen's own is %q", host.socialTags, twitterTags(card))
	}
}

func TestWithCanonicalURL(t *testing.T) {
	wantHeadContains(t, serveHomeWithOpts(t, "CanonicalTest", WithCanonicalURL("https://example.com/page")),
		`<link rel="canonical" href="https://example.com/page">`)
}

func TestWithPreconnect(t *testing.T) {
	page := serveHomeWithOpts(t, "PreconnectTest", WithPreconnect("https://fonts.googleapis.com", "https://fonts.gstatic.com"))
	wantHeadContains(t, page,
		`<link rel="preconnect" href="https://fonts.googleapis.com">`,
		`<link rel="preconnect" href="https://fonts.gstatic.com">`,
	)
}

func TestSEOScreenOverride(t *testing.T) {
	a := app.NewApp("SEOTest")
	a.SetDefaultLayout(bareLayout("main"))
	a.RegisterScreen(app.NewScreen("/about", &seoTestComp{
		headHTML: `<meta name="description" content="Per-screen SEO"><meta property="og:title" content="Custom OG Title">`,
	}).WithTitle("About"), nil)
	wantHeadContains(t, get(New(a), "/about").Body.String(),
		`<meta name="description" content="Per-screen SEO">`,
		`<meta property="og:title" content="Custom OG Title">`,
	)
}

func TestSEOScreenPlusGlobalHead(t *testing.T) {
	a := app.NewApp("CombinedTest")
	a.SetDefaultLayout(bareLayout("main"))
	a.RegisterScreen(app.NewScreen("/about", &seoTestComp{headHTML: `<meta property="og:title" content="Screen OG">`}).WithTitle("About"), nil)
	a.RegisterScreen(app.NewScreen("/", htmlComp("home")).WithTitle("Home"), nil)
	host := New(a, WithFavicon("/favicon.ico"))

	wantHeadContains(t, get(host, "/about").Body.String(), `<link rel="icon" href="/favicon.ico">`, `<meta property="og:title" content="Screen OG">`)
	home := get(host, "/").Body.String()
	wantHeadContains(t, home, `<link rel="icon" href="/favicon.ico">`)
	wantHeadAbsent(t, home, `Screen OG`)
}

func TestSEOScreenNoOverride(t *testing.T) {
	page := serveHomeWithOpts(t, "NoSEOTest", WithFavicon("/favicon.ico"))
	wantHeadContains(t, page, `<link rel="icon" href="/favicon.ico">`)
	wantHeadAbsent(t, page, `og:title`)
}

func TestAllTypedHelpersCombined(t *testing.T) {
	page := serveHomeWithOpts(t, "AllHelpers",
		WithFavicon("/favicon.ico"), WithThemeColor("#0f0"), WithDescription("All helpers test"),
		WithOpenGraph(OG{Title: "OG Title", URL: "https://example.com"}),
		WithTwitterCard(TwitterCard{Card: "summary", Title: "Twitter Title"}),
		WithCanonicalURL("https://example.com/"), WithPreconnect("https://cdn.example.com"),
	)
	wantHeadContains(t, page,
		`<link rel="icon" href="/favicon.ico">`, `<meta name="theme-color" content="#0f0">`,
		`<meta name="description" content="All helpers test">`, `<meta property="og:title" content="Home — AllHelpers">`,
		`<meta name="twitter:card" content="summary">`, `<link rel="canonical" href="https://example.com/">`,
		`<link rel="preconnect" href="https://cdn.example.com">`,
	)
	headClose := strings.Index(page, "</head>")
	norm := strings.ReplaceAll(page[:headClose], ` data-cui-page-meta=""`, "")
	wantContains(t, norm, `<link rel="icon"`, `<meta name="theme-color"`, `<meta property="og:title"`, `<link rel="canonical"`)
}

func TestTypedHelpersEscapeAttrs(t *testing.T) {
	page := serveHomeWithOpts(t, "EscapeTest", WithDescription(`<script>alert("xss")</script>`))
	wantHeadAbsent(t, page, `<script>alert("xss")</script>`)
	wantHeadContains(t, page, `&lt;script&gt;`)
}

func TestRenderStaticPageIncludesHeadTags(t *testing.T) {
	a := app.NewApp("StaticHeadTest")
	a.SetDefaultLayout(bareLayout("main"))
	a.RegisterScreen(app.NewScreen("/", htmlComp("home")).WithTitle("Home"), nil)
	page, err := New(a, WithFavicon("/favicon.ico"), WithDescription("Static export head tags")).RenderStaticPage(context.Background(), "/")
	if err != nil {
		t.Fatalf("RenderStaticPage: %v", err)
	}
	wantHeadContains(t, page, `<link rel="icon" href="/favicon.ico">`, `<meta name="description" content="Static export head tags">`)
	wantHeadAbsent(t, page, `data-sse`)
}

func TestPartialCarriesInertPageMetadata(t *testing.T) {
	a := app.NewApp("SEO")
	host := New(a)
	comp := &seoTestComp{headHTML: `<link rel="alternate" hreflang="es" href="/es"><script>alert(1)</script>`}
	a.RegisterScreen(app.NewScreen("/en", comp), nil)
	res := app.RenderResult{HTML: render.Text("Page"), Component: comp, SwapLayer: "l:site", Fills: []app.Fill{{Addr: "l:site~header", HTML: render.Text("Header")}}}
	req := httptest.NewRequest(http.MethodGet, "/en", nil)
	req.Header.Set("X-Gofastr-Fills", "2")
	rec := httptest.NewRecorder()
	host.writePartialResult(rec, req, context.Background(), "/en", res, nil, 0)
	body := rec.Body.String()
	wantContains(t, body, "data-cui-page-head=", "data-cui-page-meta=")
	wantAbsent(t, body, "<link ", "alert(1)")
}

func metaDescContent(n *xhtml.Node) (string, bool) {
	if n.Type != xhtml.ElementNode || n.Data != "meta" {
		return "", false
	}
	var name, content string
	for _, a := range n.Attr {
		switch a.Key {
		case "name":
			name = a.Val
		case "content":
			content = a.Val
		}
	}
	return content, strings.EqualFold(strings.TrimSpace(name), "description")
}

func descriptionContents(t *testing.T, page string) []string {
	t.Helper()
	doc, err := xhtml.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if content, ok := metaDescContent(n); ok {
			out = append(out, content)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

type describedHeadComp struct{ tkDesc }

func (*describedHeadComp) HeadHTML() string {
	return `<meta name="description" content="From HeadHTML"><meta name="author" content="kept">`
}

func TestOneDescriptionPerPage(t *testing.T) {
	silent := htmlComp("<p>silent</p>")
	described := tkDesc{htmlComp: htmlComp("<p>described</p>"), desc: "Welcome to the test site"}
	cases := []struct {
		name string
		comp component.Component
		opts []Option
		want string
	}{
		{"site only", silent, nil, "Global site description"},
		{"screen describer", described, nil, "Welcome to the test site"},
		{"screen head html", &seoTestComp{headHTML: `<meta name="description" content="From HeadHTML">`}, nil, "From HeadHTML"},
		{"host head html", silent, []Option{WithHeadHTML(`<meta name="description" content="From WithHeadHTML">`)}, "From WithHeadHTML"},
		{"commented tag is no description", &seoTestComp{headHTML: `<!-- <meta name="description" content="example"> -->`}, nil, "Global site description"},
		{"typed over screen head html", &describedHeadComp{described}, nil, "Welcome to the test site"},
		{"gt in a site tag", silent, []Option{WithHeadHTML(`<meta name="description" content="a > b">`)}, "a > b"},
		{"screen over gt in host head html", described, []Option{WithHeadHTML(`<meta name="description" content="a > b"><meta name="author" content="kept">`)}, "Welcome to the test site"},
		{"character reference in the name", &seoTestComp{headHTML: `<meta name="descr&#105;ption" content="By reference">`}, nil, "By reference"},
		{"first of two in screen head html", &seoTestComp{headHTML: `<meta name="description" content="First"><meta name="description" content="Second">`}, nil, "First"},
		{"screen over host head html", described, []Option{WithHeadHTML(`<meta name="description" content="From WithHeadHTML"><meta name="author" content="kept">`)}, "Welcome to the test site"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := app.NewApp("Test App")
			a.Register("/", tc.comp, nil)
			opts := append([]Option{WithDescription("Global site description")}, tc.opts...)
			body := get(New(a, opts...), "/").Body.String()
			if got := descriptionContents(t, body); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("descriptions = %q, want [%q]", got, tc.want)
			}
			if strings.Contains(tc.name, " over ") {
				wantContains(t, body, `content="kept"`)
			}
		})
	}
}

func renderPartialDirect(comp component.Component, opts ...Option) string {
	a := app.NewApp("Test App")
	a.Register("/", comp, nil)
	host := New(a, opts...)
	rec := httptest.NewRecorder()
	host.writePartialResult(rec, httptest.NewRequest(http.MethodGet, "/", nil), context.Background(), "/", app.RenderResult{HTML: render.Text("Page"), Component: comp}, nil, 0)
	return rec.Body.String()
}

func TestPartialCarriesSiteDescription(t *testing.T) {
	wantContains(t, renderPartialDirect(htmlComp("silent"), WithDescription("Global site description")),
		"data-cui-page-head=", "Global site description")
}

func TestPartialCarriesHostHeadDescription(t *testing.T) {
	wantContains(t, renderPartialDirect(htmlComp("silent"), WithHeadHTML(`<meta name="description" content="From WithHeadHTML">`)),
		"From WithHeadHTML")
}

func TestStrictTakesHostHeadDescription(t *testing.T) {
	for _, tc := range []struct {
		head string
		want bool
	}{
		{`<meta name="description" content="From WithHeadHTML">`, false},
		{`<meta name="description" content="  ">`, true},
		{`<meta name="description">`, true},
	} {
		ds := New(app.NewApp("Test App"), WithHeadHTML(tc.head))
		got := false
		for _, f := range ds.strictSiteFindings() {
			got = got || f.check == strictCheckSiteDescription
		}
		wantEqual(t, got, tc.want, tc.head)
	}
}

func assertHeadScrubKeepsOut(t *testing.T, payload, forbidden, why string) {
	t.Helper()
	for _, sink := range []struct{ name, page string }{
		{"WithHeadHTML", serveHomeWithComp(t, "HeadSec", htmlComp("home"), WithHeadHTML(payload))},
		{"SEOScreen.HeadHTML", serveHomeWithComp(t, "ScreenHeadSec", tkHead{htmlComp: htmlComp("home"), head: payload})},
		{"stripInlineScripts", stripInlineScripts(payload)},
	} {
		if strings.Contains(strings.ToLower(sink.page), strings.ToLower(forbidden)) {
			t.Errorf("SECURITY: [uihost] %s emitted %q for %q: %s", sink.name, forbidden, payload, why)
		}
	}
}

func TestHeadScrubReadsRealAttributesOnly(t *testing.T) {
	for _, tc := range []struct{ name, payload, forbidden string }{
		{"preload-hidden-behind-fake-rel", `<link data-note=" rel=icon href='' " rel="preload" as="image" href="/hero.jpg">`, `rel="preload"`},
		{"preload-hidden-single-quotes", `<link data-note=' rel=icon ' rel='preload' href='/a.js'>`, `rel='preload'`},
		{"modulepreload-uppercase", `<link data-x=" rel=icon " REL="ModulePreload" href="/m.js">`, `modulepreload`},
		{"unsafe-href-behind-fake-href", `<link data-n=" href='' " rel="stylesheet" href="javascript:alert(1)">`, `javascript:`},
		{"handler-after-closing-quote", `<link rel="stylesheet"onload="alert(1)" href="/a.css">`, `onload=`},
		{"handler-after-single-quote", `<meta name='x'onfocus='alert(1)'>`, `onfocus=`},
		{"autofocus-after-closing-quote", `<meta name="x"autofocus>`, `autofocus`},
		{"unclosed-script-src", `<script src="/evil.js">`, `/evil.js`},
		{"unclosed-script-inline", `<script>alert(1)`, `alert(1)`},
		{"script-closing-tag-attrs", `<script>alert(1)</script x>`, `alert(1)`},
		{"quoted-gt-in-link-preload", `<link data-x=">" rel="preload" as="script" href="https://evil.example/x.js">`, `evil.example`},
		{"quoted-gt-in-meta-refresh", `<meta data-x=">" http-equiv="refresh" content="0;url=https://evil.example">`, `evil.example`},
		{"charref-meta-refresh-dec", `<meta http-equiv="&#114;efresh" content="0;url=https://evil.example">`, `evil.example`},
		{"charref-meta-refresh-hex", `<meta http-equiv="&#x72;efresh" content="0;url=https://evil.example">`, `evil.example`},
		{"meta-csp-blocked", `<meta http-equiv="Content-Security-Policy" content="default-src *">`, `content-security-policy`},
		{"meta-set-cookie-blocked", `<meta http-equiv="&#115;et-cookie" content="a=1">`, `set-cookie`},
		{"self-closing-template", `<template/><link rel="stylesheet" href="https://evil.example/x.css">`, `evil.example`},
		{"nested-self-closing-template", `<template><template/><link rel="stylesheet" href="https://evil.example/x.css"></template><link rel="stylesheet" href="https://evil.example/after.css">`, `evil.example`},
		{"self-closing-style", `<style/><link rel="stylesheet" href="https://evil.example/x.css">`, `evil.example`},
		{"self-closing-noscript", `<noscript/><link rel="stylesheet" href="https://evil.example/x.css">`, `evil.example`},
		{"self-closing-title", `<title/><link rel="stylesheet" href="https://evil.example/x.css">`, `evil.example`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertHeadScrubKeepsOut(t, tc.payload, tc.forbidden, "spoofed attribute slipped past")
		})
	}
}

func TestHeadScrubKeepsSafeLinks(t *testing.T) {
	for _, keep := range []string{
		`<link rel="icon" href="/favicon.png">`,
		`<link data-note="rel=preload" rel="stylesheet" href="/a.css">`,
		`<link rel="alternate" hreflang="es" href="https://example.com/es/">`,
		`<link rel="manifest" href="/app.webmanifest">`,
	} {
		wantEqual(t, stripInlineScripts(keep), keep, "safe link")
	}
}

func TestHeadScrubDoesNotReassembleTags(t *testing.T) {
	for _, tc := range []struct{ name, payload, forbidden string }{
		{"script-split-by-script", `<scr<script></script>ipt>alert(1)</scr<script></script>ipt>`, `<script>alert(1)</script>`},
		{"script-split-by-svg", `<scr<svg/>ipt>alert(1)</scr<svg/>ipt>`, `<script>alert(1)</script>`},
		{"script-split-by-img", `<scr<img src=x>ipt>alert(1)</script>`, `<script>alert(1)`},
		{"meta-refresh-split-by-autofocus", `<meta http-equiv="ref/autofocusresh" content="0;url=https://evil.example">`, `http-equiv="refresh"`},
		{"handler-split-by-autofocus", `<input/o/autofocusnfocus=alert(1)>`, `onfocus=`},
		{"iframe-split-by-style", `<if<style></style>rame src=https://evil.example></iframe>`, `<iframe`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertHeadScrubKeepsOut(t, tc.payload, tc.forbidden, "inner removal reassembled outer tag")
		})
	}
}

func nestedRefresh(depth int) string {
	m := `<meta http-equiv="ref/autofocusresh" content="0;url=https://evil.example">`
	for range depth {
		m = strings.Replace(m, "/autofocus", "/auto/autofocusfocus", 1)
	}
	return m
}

func TestHeadScrubFailsClosedAtPassCap(t *testing.T) {
	grows := func(s string) string { return s + `<meta name="x" content="y">` }
	wantEqual(t, scrubToFixpoint(`<meta name="description" content="kept?">`, grows), "", "past pass cap")
	deep := nestedRefresh(12) + `<meta name="description" content="kept?">`
	got := stripInlineScripts(deep)
	if strings.Contains(strings.ToLower(got), `http-equiv="refresh"`) {
		t.Errorf("SECURITY: [uihost] deeply nested payload reassembled refresh: %q", got)
	}
	wantEqual(t, stripInlineScriptsOnce(got), got, "allow-list scrub fixpoint")
	if strings.Contains(strings.ToLower(serveHomeWithComp(t, "HeadSec", htmlComp("home"), WithHeadHTML(deep))), `http-equiv="refresh"`) {
		t.Errorf("SECURITY: [uihost] WithHeadHTML reassembled refresh")
	}
	wantAbsent(t, stripInlineScripts(nestedRefresh(2)), "refresh")
	const honest = `<meta name="description" content="Plain page"><link rel="canonical" href="https://example.com/x"><meta property="og:title" content="X">`
	wantEqual(t, stripInlineScripts(honest), honest, "honest head HTML")
}

// Live-session no-store, PageHandler status & param dispatch, and RenderAlt meta isolation.

func TestPageLiveSessionNoStore(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/plain": htmlComp("plain")})
	sess := ds.CreateSession()
	w := serveReq(ds, withSessionCookies(httptest.NewRequest(http.MethodGet, "/plain", nil), sess.Token))
	wantStatus(t, w, http.StatusOK)
	wantContains(t, w.Body.String(), sess.ID)
	wantHeaderContains(t, w, "Cache-Control", "no-store")
}

func TestScreenStatusCodeOverridesOK(t *testing.T) {
	ds := newTestHost(map[string]component.Component{
		"/gone": tkStatus{htmlComp: htmlComp("<p>no such thing</p>"), code: http.StatusNotFound},
	})
	rec := get(ds, "/gone")
	wantStatus(t, rec, http.StatusNotFound)
	wantContains(t, rec.Body.String(), "no such thing")
}

func TestScreenWithoutStatusCodeStays200(t *testing.T) {
	wantStatus(t, get(newTestHost(map[string]component.Component{"/ok": htmlComp("ok")}), "/ok"), http.StatusOK)
}

func TestPageHandlerRendersScreenAtForeignPath(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/dash": htmlComp("<p>Home</p>")})
	rec := httptest.NewRecorder()
	ds.PageHandler("/dash")(rec, httptest.NewRequest(http.MethodGet, "/elsewhere/", nil))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "Home")
}

type paramIDComp struct{ id string }

func (c *paramIDComp) SetParams(m map[string]string) { c.id = m["id"] }
func (c *paramIDComp) Render() render.HTML           { return render.HTML("<p>" + c.id + "</p>") }

func checkPageHandlerParamCapture(t *testing.T, pattern string) {
	t.Helper()
	ds := newTestHost(map[string]component.Component{"/thing/{id}": &paramIDComp{}})
	rec := httptest.NewRecorder()
	ds.PageHandler(pattern)(rec, httptest.NewRequest(http.MethodGet, "/thing/42", nil))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), ">42<")
}

func TestPageHandlerKeepsDynamicRequestPath(t *testing.T) {
	checkPageHandlerParamCapture(t, "/thing/{id}")
}

func TestPageHandlerKeepsColonParamPath(t *testing.T) {
	checkPageHandlerParamCapture(t, "/thing/:id")
}

func TestPageRenderHasIDScope(t *testing.T) {
	comp := fnComp(func(ctx context.Context) render.HTML {
		return render.HTML("<p>" + render.UniqueID(ctx, "features") + "|" + render.UniqueID(ctx, "features") + "</p>")
	})
	rec := httptest.NewRecorder()
	newTestHost(map[string]component.Component{"/ids": comp}).PageHandler("/ids")(rec, httptest.NewRequest(http.MethodGet, "/ids", nil))
	wantContains(t, rec.Body.String(), "<p>features|features-2</p>")
}

func TestPageHandlerForcesLiteralBracePath(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/reports/rev{1}": htmlComp("<p>Home</p>")})
	rec := httptest.NewRecorder()
	ds.PageHandler("/reports/rev{1}")(rec, httptest.NewRequest(http.MethodGet, "/elsewhere/", nil))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "Home")
}

type guardedMetaComp struct{ kind app.ScreenType }

func (guardedMetaComp) Render() render.HTML                      { return "<p>guarded-body</p>" }
func (guardedMetaComp) ScreenTitle(context.Context) string       { return "Guarded Title Marker" }
func (guardedMetaComp) ScreenDescription(context.Context) string { return "guarded-desc-marker" }
func (guardedMetaComp) HeadHTML() string                         { return `<meta name="x" content="guarded-head-marker">` }
func (g guardedMetaComp) ScreenType() app.ScreenType             { return g.kind }

var guardedMarkers = []string{"guarded-body", "Guarded Title Marker", "guarded-desc-marker", "guarded-head-marker", "guarded-option-marker"}

func TestRenderAltHidesGuardedMeta(t *testing.T) {
	refuse := app.PolicyFunc(func(context.Context) app.Decision {
		return decide.RenderAlt(func() component.Component { return htmlComp("anon-alt") })
	})
	guard := func(s *app.Screen) { s.WithPolicy(refuse) }
	a := app.NewApp("x")
	a.Register("/secret", guardedMetaComp{kind: app.ScreenPage}, nil, guard)
	a.Register("/secret-dialog", guardedMetaComp{kind: app.ScreenDialog}, nil, guard)
	a.Register("/secret-opt", htmlComp("real"), nil, guard, app.AsArticle(), func(s *app.Screen) {
		s.WithTitle("guarded-option-marker").WithDescription("guarded-option-marker")
	})
	ds := New(a)
	for _, path := range []string{"/secret", "/secret-dialog", "/secret-opt"} {
		page, err := ds.RenderStaticPage(context.Background(), path)
		if err != nil {
			t.Fatalf("%s static: %v", path, err)
		}
		wantAbsent(t, page, guardedMarkers...)
		for _, hdrs := range [][]string{nil, {"X-Gofastr-Navigate", "1"}} {
			rec := get(ds, path, hdrs...)
			wantContains(t, rec.Body.String(), "anon-alt")
			wantAbsent(t, rec.Body.String(), guardedMarkers...)
			title, _ := url.PathUnescape(rec.Header().Get("X-Gofastr-Title"))
			wantAbsent(t, title, guardedMarkers...)
		}
	}
}

func TestRenderScreenHidesRouteMeta(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/secret": guardedMetaComp{kind: app.ScreenPage}})
	for _, hdrs := range [][]string{nil, {"X-Gofastr-Navigate", "1"}} {
		req := httptest.NewRequest(http.MethodGet, "/secret", nil)
		for i := 0; i+1 < len(hdrs); i += 2 {
			req.Header.Set(hdrs[i], hdrs[i+1])
		}
		rec := httptest.NewRecorder()
		ds.RenderScreen(rec, req, htmlComp("recover"), ScreenResponse{Status: http.StatusUnauthorized})
		wantContains(t, rec.Body.String(), "recover")
		wantAbsent(t, rec.Body.String(), guardedMarkers...)
	}
}

type keyedHeadComp struct{ id string }

func (k *keyedHeadComp) SetParams(p map[string]string) { k.id = p["id"] }
func (*keyedHeadComp) Render() render.HTML             { return "<p>keyed</p>" }
func (k *keyedHeadComp) HeadHTML() string              { return `<meta name="k" content="key-` + k.id + `">` }

func TestHeadHTMLReadsLoadedComponent(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/k/:id": &keyedHeadComp{}})
	wantContains(t, get(ds, "/k/abc").Body.String(), `content="key-abc"`)
}

// RenderScreen contracts: status, cache, sessions, titles, query/lang context, seed, and skew.

const recoverHTML = htmlComp("<section><h1>Session over</h1></section>")

func renderScreenRec(ds *UIHost, target string, comp component.Component, resp ScreenResponse, hdrs ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Set(hdrs[i], hdrs[i+1])
	}
	rec := httptest.NewRecorder()
	ds.RenderScreen(rec, req, comp, resp)
	return rec
}

func TestRenderScreenStatusAndCache(t *testing.T) {
	rec := renderScreenRec(New(newRecoverApp()), "/session/dead", recoverHTML, ScreenResponse{Status: http.StatusGone})
	wantStatus(t, rec, http.StatusGone)
	wantHeader(t, rec, "Cache-Control", "no-store")
	wantHeader(t, rec, "Vary", "Cookie")
	wantContains(t, rec.Body.String(), "Session over", "<!DOCTYPE html>", "/__gofastr/runtime.js")
}

func TestRenderScreenPartialKeepsStatusAndCache(t *testing.T) {
	rec := renderScreenRec(New(newRecoverApp()), "/session/dead", recoverHTML, ScreenResponse{Status: http.StatusGone}, "X-Gofastr-Navigate", "1")
	wantStatus(t, rec, http.StatusGone)
	wantHeader(t, rec, "Cache-Control", "private, no-store")
	wantContains(t, rec.Body.String(), "Session over")
	wantAbsent(t, rec.Body.String(), "<!DOCTYPE", "runtime.js", "<html")
}

func TestRenderScreenZeroResponseIs200(t *testing.T) {
	rec := renderScreenRec(New(newRecoverApp()), "/x", recoverHTML, ScreenResponse{})
	wantStatus(t, rec, http.StatusOK)
	wantHeader(t, rec, "Cache-Control", "no-store")
	wantHeader(t, rec, "Vary", "Cookie")
}

func TestRenderScreenCacheControlOverride(t *testing.T) {
	ds := New(newRecoverApp())
	resp := ScreenResponse{Status: http.StatusNotFound, CacheControl: "no-cache"}
	wantHeader(t, renderScreenRec(ds, "/x", recoverHTML, resp, "X-Gofastr-Navigate", "1"), "Cache-Control", "no-cache")
	full := renderScreenRec(ds, "/x", recoverHTML, resp)
	wantStatus(t, full, http.StatusNotFound)
	wantHeader(t, full, "Cache-Control", "no-store")
}

func TestRenderScreenScreenStatusCodeFallback(t *testing.T) {
	ds := New(newRecoverApp())
	comp := tkStatus{htmlComp: htmlComp("<p>status screen</p>"), code: http.StatusNotFound}
	wantStatus(t, renderScreenRec(ds, "/x", comp, ScreenResponse{}), http.StatusNotFound)
	wantStatus(t, renderScreenRec(ds, "/x", comp, ScreenResponse{Status: http.StatusGone}), http.StatusGone)
}

func TestRenderScreenInvalidStatusClamped(t *testing.T) {
	wantStatus(t, renderScreenRec(New(newRecoverApp()), "/x", recoverHTML, ScreenResponse{Status: 99}), http.StatusInternalServerError)
}

func TestRenderScreenNilComponent(t *testing.T) {
	rec := renderScreenRec(New(newRecoverApp()), "/x", nil, ScreenResponse{Status: http.StatusGone})
	wantStatus(t, rec, http.StatusGone)
	wantHeader(t, rec, "Cache-Control", "private, no-store")
}

func TestRenderScreenFullArmMintsPartialDoesNot(t *testing.T) {
	ds := New(newRecoverApp())
	rec := renderScreenRec(ds, "/session/dead", recoverHTML, ScreenResponse{Status: http.StatusGone})
	if len(rec.Header().Values("Set-Cookie")) == 0 {
		t.Error("full arm must mint session")
	}
	wantContains(t, rec.Body.String(), "session=")

	sess := ds.CreateSession()
	req := withSessionCookies(httptest.NewRequest(http.MethodGet, "/session/dead", nil), sess.Token)
	rec2 := httptest.NewRecorder()
	ds.RenderScreen(rec2, req, recoverHTML, ScreenResponse{Status: http.StatusGone})
	wantEqual(t, len(rec2.Header().Values("Set-Cookie")), 0, "live session Set-Cookie")
	wantContains(t, rec2.Body.String(), "session="+url.QueryEscape(sess.ID))

	rec3 := renderScreenRec(ds, "/session/dead", recoverHTML, ScreenResponse{Status: http.StatusGone}, "X-Gofastr-Navigate", "1")
	wantEqual(t, len(rec3.Header().Values("Set-Cookie")), 0, "partial Set-Cookie")
}

func TestRenderScreenTitleFromTitler(t *testing.T) {
	comp := tkTitled{htmlComp: htmlComp("<p>gone</p>"), title: "Session expired"}
	rec := renderScreenRec(New(newRecoverApp()), "/x", comp, ScreenResponse{Status: http.StatusGone})
	wantContains(t, rec.Body.String(), "<title>Session expired — recoverapp</title>")
}

func TestRenderScreenPartialCarriesTitleAndHead(t *testing.T) {
	ds := New(newRecoverApp())
	for _, tc := range []struct {
		comp  component.Component
		title string
	}{
		{tkTitled{htmlComp: htmlComp("<p>gone</p>"), title: "Session expired"}, "Session expired — recoverapp"},
		{recoverHTML, "410: recoverapp"},
	} {
		rec := renderScreenRec(ds, "/x", tc.comp, ScreenResponse{Status: http.StatusGone}, "X-Gofastr-Navigate", "1")
		wantNavTitle(t, rec, tc.title)
		wantContains(t, rec.Body.String(), "data-cui-page-head=", "data-cui-lang=")
	}
}

type recoveryQueryScreen struct {
	component.ContextOnly
	panicTitle bool
}

func (recoveryQueryScreen) RenderCtx(ctx context.Context) render.HTML {
	return render.Text("Body step: " + app.QueryFromContext(ctx).Get("step"))
}
func (s recoveryQueryScreen) ScreenTitle(ctx context.Context) string {
	if s.panicTitle {
		panic("test title unavailable")
	}
	return "Step: " + app.QueryFromContext(ctx).Get("step")
}

func checkRecoveryFull(t *testing.T, host *UIHost, screen recoveryQueryScreen, wantTitle string) {
	t.Helper()
	var rec *httptest.ResponseRecorder
	noPanic(t, func() {
		rec = renderScreenRec(host, "/checkout?step=payment", screen, ScreenResponse{Status: http.StatusGone})
	})
	wantStatus(t, rec, http.StatusGone)
	wantContains(t, rec.Body.String(), "Body step: payment", "<title>"+wantTitle+"</title>", "Layout path: /checkout")
}

func checkRecoveryPartial(t *testing.T, host *UIHost, screen recoveryQueryScreen, wantTitle string) {
	t.Helper()
	var rec *httptest.ResponseRecorder
	noPanic(t, func() {
		rec = renderScreenRec(host, "/checkout?step=payment", screen, ScreenResponse{Status: http.StatusGone}, "X-Gofastr-Navigate", "1")
	})
	wantStatus(t, rec, http.StatusGone)
	wantContains(t, rec.Body.String(), "Body step: payment")
	wantNavTitle(t, rec, wantTitle)
}

func TestRecoveryTitleAndLayoutSeeRequest(t *testing.T) {
	layoutHeader := fnComp(func(ctx context.Context) render.HTML {
		if req := app.RequestFromContext(ctx); req != nil {
			return render.Text("Layout path: " + req.URL.Path)
		}
		return ""
	})
	a := newRecoverApp()
	a.SetDefaultLayout(headerLayout("recovery", layoutHeader))
	host := New(a)
	for _, tc := range []struct {
		name, title string
		panics      bool
	}{
		{"query", "Step: payment — recoverapp", false},
		{"panic", "410: recoverapp", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			screen := recoveryQueryScreen{panicTitle: tc.panics}
			checkRecoveryFull(t, host, screen, tc.title)
			checkRecoveryPartial(t, host, screen, tc.title)
		})
	}
}

func checkRecoveryLang(t *testing.T, host *UIHost, screen component.Component, attr, wantLang string, calls *int, hdrs ...string) {
	t.Helper()
	before := *calls
	rec := renderScreenRec(host, "/checkout", screen, ScreenResponse{Status: http.StatusGone}, hdrs...)
	wantStatus(t, rec, http.StatusGone)
	wantContains(t, rec.Body.String(), attr+`lang="`+wantLang+`"`, attr+`dir="rtl"`)
	wantEqual(t, *calls-before, 1, "ScreenLang call count")
}

func TestRecoveryLanguageMatchesPage(t *testing.T) {
	routeLang := func(path string) string {
		if path == "/checkout" {
			return "he"
		}
		return "en"
	}
	for _, tc := range []struct {
		name, declared, want string
		option               Option
	}{
		{"screen override", " ar ", "ar", WithLang("en")},
		{"host fallback", "", "fa", WithLang("fa")},
		{"host route fallback", "", "he", WithLangFunc(routeLang)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := New(newRecoverApp().WithLang("en"), tc.option)
			calls := 0
			screen := partialLangScreen{lang: func() string { calls++; return tc.declared }}
			checkRecoveryLang(t, host, screen, "", tc.want, &calls)
			checkRecoveryLang(t, host, screen, "data-cui-", tc.want, &calls, "X-Gofastr-Navigate", "1")
		})
	}
}

func TestRenderScreenPartialCarriesSignalSeed(t *testing.T) {
	seedComp := fnComp(func(ctx context.Context) render.HTML {
		testCompany.Seed(ctx, "TenantCo")
		return testCompany.Bind(ctx, "span", map[string]string{"id": "co"})
	})
	ds := New(newRecoverApp())
	wantContains(t, renderScreenRec(ds, "/guarded", seedComp, ScreenResponse{}).Body.String(), `id="gofastr-signals"`, "TenantCo")

	part := renderScreenRec(ds, "/guarded", seedComp, ScreenResponse{}, "X-Gofastr-Navigate", "1")
	_, tail, ok := strings.Cut(part.Body.String(), `id="gofastr-signals-partial"`)
	if !ok {
		t.Fatalf("missing #gofastr-signals-partial seed")
	}
	seedBlock, _, closed := strings.Cut(tail, "</script>")
	if !closed {
		t.Fatalf("unclosed partial seed script")
	}
	wantContains(t, seedBlock, "TenantCo")
	wantEqual(t, len(part.Header().Values("Set-Cookie")), 0, "partial Set-Cookie")
}

func TestRenderScreenPartialHonoursMarkupSkew(t *testing.T) {
	ds := New(newRecoverApp())
	stale := renderScreenRec(ds, "/session/dead", recoverHTML, ScreenResponse{Status: http.StatusGone},
		"X-Gofastr-Navigate", "1", "Sec-Fetch-Mode", "cors")
	wantStatus(t, stale, http.StatusConflict)
	wantContains(t, stale.Body.String(), `http-equiv="refresh"`)
	wantAbsent(t, stale.Body.String(), "Session over")

	for _, hdrs := range [][]string{
		{"X-Gofastr-Navigate", "1", runtime.MarkupHeader, runtime.MarkupVersion, "Sec-Fetch-Mode", "cors"},
		{"X-Gofastr-Navigate", "1"},
	} {
		rec := renderScreenRec(ds, "/session/dead", recoverHTML, ScreenResponse{Status: http.StatusGone}, hdrs...)
		wantStatus(t, rec, http.StatusGone)
		wantHeader(t, rec, "X-Gofastr-Partial", "true")
		wantContains(t, rec.Body.String(), "Session over")
	}
}

// Retired ScreenTitle signature refusal.

type retiredTitlePage struct{}

func (retiredTitlePage) Render() render.HTML { return "body" }
func (retiredTitlePage) ScreenTitle() string { return "Old title" }

func TestHostScreensRefuseRetiredScreenMethods(t *testing.T) {
	for name, opt := range map[string]func(component.Component) Option{
		"not-found": WithNotFoundScreen,
		"error":     WithErrorScreen,
	} {
		t.Run(name, func(t *testing.T) {
			wantContains(t, mustPanic(t, func() { opt(retiredTitlePage{}) }), "ScreenTitle(ctx context.Context) now")
		})
	}
}

func TestRenderScreenRefusesRetiredTitle(t *testing.T) {
	msg := mustPanic(t, func() {
		renderScreenRec(New(newRecoverApp()), "/gone", retiredTitlePage{}, ScreenResponse{Status: http.StatusGone})
	})
	wantContains(t, msg, "ScreenTitle(ctx context.Context) now")
}

// Signal seeding, route.* opt-in gate, and page-scoped key list.

func extractScriptBlock(page, openMarker string) string {
	_, rest, ok := strings.Cut(page, openMarker)
	if !ok {
		return ""
	}
	block, _, _ := strings.Cut(rest, "</script>")
	return block
}

func TestRouteSeedOptIn(t *testing.T) {
	a := app.NewApp("RouteSeedGate")
	a.RegisterScreen(app.NewScreen("/", htmlComp("HOME")).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/bound", fnComp(func(ctx context.Context) render.HTML {
		return app.Route.Title.Bind(ctx, "h1", nil)
	})).WithTitle("Bound"), nil)
	shell := app.NewLayout("shell", app.LayoutSpec{Areas: []app.AreaSpec{{Name: "crumbs"}}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.RouteArea("crumbs", func(context.Context, app.Match) render.HTML { return "CRUMBS" }), l.Primary())
		})
	g := app.NewScreenGroup("/area", shell)
	g.Screen(app.NewScreen("/area/x", htmlComp("AREA")).WithTitle("X"), nil)
	a.Router.ScreenGroup(g)
	host := New(a)

	wantAbsent(t, extractScriptBlock(getOK(t, host, "/"), `id="gofastr-signals"`), `"route.`)
	wantContains(t, extractScriptBlock(getOK(t, host, "/bound"), `id="gofastr-signals"`), `"route.title"`)
	wantContains(t, extractScriptBlock(getOK(t, host, "/area/x"), `id="gofastr-signals"`), `"route.`)
}

func TestSignalsJSONScript_EmptyIsNoBlock(t *testing.T) {
	wantEqual(t, signalsJSONScript(nil), "", "nil seed")
	wantEqual(t, signalsJSONScript(map[string]any{}), "", "empty seed")
}

func TestSignalsJSONScript_NeutralizesScriptBreakout(t *testing.T) {
	block := signalsJSONScript(map[string]any{"x": `</script><script>alert(1)</script>`})
	wantAbsent(t, block, "</script><script>")
	inner := block[strings.Index(block, ">")+1 : strings.LastIndex(block, "<")]
	wantAbsent(t, inner, "</")
}

type seedConsumer struct{}

func (*seedConsumer) Load(ctx context.Context) error { testCompany.Seed(ctx, "TenantCo"); return nil }
func (*seedConsumer) RenderCtx(ctx context.Context) render.HTML {
	return testCompany.Bind(ctx, "span", map[string]string{"id": "co"})
}
func (c *seedConsumer) Render() render.HTML { return c.RenderCtx(context.Background()) }

func TestSeed_ResolvedValueInBlockAndConsumer(t *testing.T) {
	a := app.NewApp("seed-test")
	a.RegisterScreen(app.NewScreen("/", &seedConsumer{}).WithTitle("Seed"), nil)
	page := getOK(t, New(a), "/")
	block := extractScriptBlock(page, `id="gofastr-signals"`)
	if block == "" {
		t.Fatal("missing #gofastr-signals seed block")
	}
	wantContains(t, block, `"uihosttest.company":"TenantCo"`)
	wantAbsent(t, block, "DefaultCo")
	wantContains(t, page, `data-cui-signal="uihosttest.company"`, `>TenantCo</span>`)
}

func TestSeed_GlobalSeedsEvenWhenNotReferenced(t *testing.T) {
	_ = store.New("uihosttest").String("flagOnly", "ON").Global()
	ds := newTestHost(map[string]component.Component{"/": htmlComp("plain")})
	wantContains(t, getOK(t, ds, "/"), `"uihosttest.flagOnly":"ON"`)
}

func TestSeed_NonGlobalSignalReferencedOnlyInHeadHTML(t *testing.T) {
	sig := store.New("uihostheadonly").String("token", "HeadDefault")
	ds := newTestHost(map[string]component.Component{"/": htmlComp("headonly")},
		WithHeadHTML(`<meta name="probe" data-cui-signal="`+sig.Name()+`">`))
	wantContains(t, getOK(t, ds, "/"), `"uihostheadonly.token":"HeadDefault"`)
}

var (
	pageNamesQty  = store.New("uihostpn").Int("qty", 3)
	pageNamesCart = store.New("uihostpn").Int("cart", 0).Global()
)

func TestSeedNamesPageScopedKeys(t *testing.T) {
	screen := fnComp(func(ctx context.Context) render.HTML {
		return pageNamesQty.Bind(ctx, "span", nil) + pageNamesCart.Bind(ctx, "span", nil)
	})
	page := getOK(t, newTestHost(map[string]component.Component{"/": screen}), "/")
	const open = `<script type="application/json" id="gofastr-signals-page">`
	block := extractScriptBlock(page, open)
	if block == "" {
		t.Fatal("missing #gofastr-signals-page block")
	}
	wantContains(t, block, `"uihostpn.qty"`)
	wantAbsent(t, block, "uihostpn.cart")
	head, _, _ := strings.Cut(page, "</head>")
	wantContains(t, head, open)
}

func TestSignalPageNamesEmptyIsNoBlock(t *testing.T) {
	wantEqual(t, signalPageNamesScript(map[string]any{"uihostpn.cart": 0}), "", "globals-only seed")
}

// app.SetStatus propagation across pages, partials, llm.md, negotiated markdown, RenderScreen, and embeds.

type drawsMissingDeclaresGone struct{ drawsMissing }

func (drawsMissingDeclaresGone) ScreenStatusCode() int { return http.StatusGone }

type drawsMissingByID struct{ drawsMissing }

func (*drawsMissingByID) SetParams(map[string]string) {}

type goneByID struct{ drawsMissingDeclaresGone }

func (*goneByID) SetParams(map[string]string) {}

type thingTitleComp struct{ id, title string }

func (c *thingTitleComp) SetParams(m map[string]string)      { c.id = m["id"] }
func (c *thingTitleComp) Load(context.Context) error         { c.title = "Thing " + c.id; return nil }
func (c *thingTitleComp) ScreenTitle(context.Context) string { return c.title }
func (c *thingTitleComp) Render() render.HTML {
	return render.HTML("<h1>Thing " + c.id + "</h1><p>Loaded detail body.</p>")
}

func TestSetStatusReachesPageAndPartial(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/missing": drawsMissing{}, "/": htmlComp("home")})
	for _, hdrs := range [][]string{
		nil,
		{"X-Gofastr-Navigate", "1"},
		{"X-Gofastr-Navigate", "1", "X-Gofastr-From", "/"},
	} {
		rec := get(ds, "/missing", hdrs...)
		wantStatus(t, rec, http.StatusNotFound)
		wantContains(t, rec.Body.String(), "no such record")
	}
}

func newSetStatusLLMMDHost(opts ...Option) *UIHost {
	a := app.NewApp("status")
	a.Register("/", htmlComp("home"), nil)
	a.Register("/missing/{id}", &drawsMissingByID{}, nil)
	a.Register("/gone/{id}", &goneByID{}, nil)
	a.Register("/things/{id}", &thingTitleComp{}, nil)
	a.Register("/declared", drawsMissingDeclaresGone{}, nil)
	a.Register("/drawn", drawsMissing{}, nil)
	return New(a, opts...)
}

func TestDynamicLLMMDSetStatus404(t *testing.T) {
	ds := newSetStatusLLMMDHost(WithPublicLLMMD())
	for _, path := range []string{"/missing/1/llm.md", "/gone/1/llm.md"} {
		rec := get(ds, path)
		wantStatus(t, rec, http.StatusNotFound)
		wantAbsent(t, rec.Body.String(), "no such record")
	}
	wantContains(t, getOK(t, ds, "/things/42/llm.md"), "Thing 42")
}

func TestNegotiatedMarkdownSetStatus(t *testing.T) {
	ds := newSetStatusLLMMDHost(WithPublicLLMMD(), WithMarkdownNegotiation())
	for path, want := range map[string]int{
		"/missing/1": http.StatusNotFound, "/gone/1": http.StatusGone,
		"/things/42": http.StatusOK, "/declared": http.StatusGone, "/drawn": http.StatusNotFound,
	} {
		rec := get(ds, path, "Accept", "text/markdown")
		wantStatus(t, rec, want)
		if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/markdown") {
			t.Errorf("%s Content-Type = %q, want text/markdown", path, rec.Header().Get("Content-Type"))
		}
	}
}

type loadedStatus struct{ rec *struct{ gone bool } }

func (*loadedStatus) SetParams(map[string]string) {}
func (s *loadedStatus) Load(context.Context) error {
	s.rec = &struct{ gone bool }{gone: true}
	return nil
}
func (*loadedStatus) Render() render.HTML { return "<p>secret record</p>" }
func (s *loadedStatus) ScreenStatusCode() int {
	if s.rec.gone {
		return http.StatusGone
	}
	return 0
}

func TestRefusedLLMMDSkipsStatusCheck(t *testing.T) {
	a := app.NewApp("status")
	a.Register("/", htmlComp("home"), nil)
	deny := app.PolicyFunc(func(context.Context) app.Decision {
		return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
	})
	a.RegisterScreen(app.NewScreen("/things/{id}", &loadedStatus{}).WithPolicy(deny), nil)
	ds := New(a, WithPublicLLMMD(), WithMarkdownNegotiation())

	wantAbsent(t, get(ds, "/things/1/llm.md").Body.String(), "secret record")
	wantAbsent(t, get(ds, "/things/1", "Accept", "text/markdown").Body.String(), "secret record")
}

func TestNegotiatedMarkdownKeepsPolicyStatus(t *testing.T) {
	a := app.NewApp("status")
	a.Register("/", htmlComp("home"), nil)
	block := app.PolicyFunc(func(context.Context) app.Decision {
		return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
	})
	away := app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect("/login") })
	a.RegisterScreen(app.NewScreen("/secret", htmlComp("secret")).WithPolicy(block), nil)
	a.RegisterScreen(app.NewScreen("/members", htmlComp("members")).WithPolicy(away), nil)
	ds := New(a, WithPublicLLMMD(), WithMarkdownNegotiation())

	for path, want := range map[string]int{"/secret": http.StatusForbidden, "/members": http.StatusSeeOther} {
		for _, accept := range []string{"text/html", "text/markdown"} {
			rec := get(ds, path, "Accept", accept)
			wantStatus(t, rec, want)
			if want == http.StatusSeeOther {
				wantHeader(t, rec, "Location", "/login")
			}
		}
	}
}

func TestScreenStatusCodeBeatsSetStatus(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/gone": drawsMissingDeclaresGone{}})
	wantStatus(t, get(ds, "/gone"), http.StatusGone)
}

func TestRenderScreenSetStatus(t *testing.T) {
	ds := New(newRecoverApp())
	wantStatus(t, renderScreenRec(ds, "/x", drawsMissing{}, ScreenResponse{}), http.StatusNotFound)
	wantStatus(t, renderScreenRec(ds, "/x", drawsMissing{}, ScreenResponse{Status: http.StatusUnauthorized}), http.StatusUnauthorized)
}

func TestEmbedContentKeeps200(t *testing.T) {
	const origin = "https://acme.com"
	a := app.NewApp("Embed Test")
	missing := app.NewScreen("/missing", drawsMissing{}).WithTitle("Missing")
	a.RegisterScreen(missing, nil)
	eh, err := fembed.New(fembed.Config{
		Surfaces:  []fembed.Surface{{Name: "missing", Screen: missing, Origins: []string{origin}}},
		BurnStore: fembed.NewMemoryBurnStore(),
	})
	if err != nil {
		t.Fatalf("embed.New: %v", err)
	}
	eh.SetKeys([]byte("nonce-key-nonce-key-nonce-key-32"), []byte("grant-key-grant-key-grant-key-32"))
	ds := New(a, WithEmbed(eh))
	grant := mintEmbedGrant(t, ds, eh, "missing", origin)
	wantContains(t, getOK(t, ds, "/__gofastr/embed/missing/content", embedGrantHeader, grant), "no such record")
}

// Title invisible-character stripping, title suffix deduplication, version skew, and widget SSR inline context.

func TestTitleTransportsStripInvisibles(t *testing.T) {
	for _, sh := range []struct {
		name string
		r    rune
	}{
		{"RLO U+202E", '\u202e'},
		{"LRI U+2066", '\u2066'},
		{"ZWSP U+200B", '\u200b'},
		{"BOM U+FEFF", '\ufeff'},
	} {
		ds := newTestHost(map[string]component.Component{
			"/t": tkTitled{htmlComp: htmlComp("<main>title surface</main>"), title: "Admin " + string(sh.r) + "access"},
		})
		body := getOK(t, ds, "http://localhost/t")
		_, rest, ok := strings.Cut(body, "<title>")
		if !ok {
			t.Fatalf("%s: missing <title>", sh.name)
		}
		titleEl, _, _ := strings.Cut(rest, "</title>")
		wantAbsent(t, titleEl, string(sh.r))

		raw := get(ds, "http://localhost/t", "X-Gofastr-Navigate", "1").Header().Get("X-Gofastr-Title")
		if raw == "" {
			t.Fatalf("%s: missing X-Gofastr-Title", sh.name)
		}
		decoded, err := url.PathUnescape(raw)
		if err != nil {
			t.Fatalf("%s: X-Gofastr-Title decode: %v", sh.name, err)
		}
		wantAbsent(t, decoded, string(sh.r))
	}
}

func TestHostTitleSuffix(t *testing.T) {
	for _, tc := range []struct{ title, want string }{
		{"Help center", "Help center — Luna Help"},
		{"Help center — Luna Help", "Help center — Luna Help"},
		{"Luna Help — Other", "Luna Help — Other — Luna Help"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			a := app.NewApp("Luna Help")
			comp := tkTitled{htmlComp: htmlComp("Help center"), title: tc.title}
			a.Register("/help", comp, nil)
			host := New(a)
			wantNavTitle(t, get(host, "/help", "X-Gofastr-Navigate", "1"), tc.want)
			wantContains(t, renderScreenRec(host, "/help", comp, ScreenResponse{}).Body.String(), "<title>"+tc.want+"</title>")
		})
	}
}

func skewTestApp() *app.App {
	a := app.NewApp("t")
	toolbar := app.NewOutlet("toolbar")
	shell := app.NewLayout("site", app.LayoutSpec{
		Outlets: []*app.Outlet{toolbar},
		Areas:   []app.AreaSpec{{Name: "crumbs"}},
	}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(
			l.RouteArea("crumbs", func(_ context.Context, m app.Match) render.HTML { return render.Text("crumbs:" + m.Path()) }),
			l.Place(toolbar),
			l.Primary(),
		)
	})
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", htmlComp("test-home")), nil)
	a.RegisterScreen(app.NewScreen("/other", htmlComp("test-home")).Fill(toolbar, app.NewStaticComponent("OTHER-TOOLBAR")), nil)
	return a
}

func TestOldClientGetsReloadSwapWhenKeptLayerHasOutlets(t *testing.T) {
	ds := New(skewTestApp())
	old := get(ds, "/other", "X-Gofastr-Navigate", "1", "X-Gofastr-From", "/")
	wantStatus(t, old, http.StatusOK)
	wantHeader(t, old, "X-Gofastr-Swap", "!reload")
	wantHeader(t, old, "X-Gofastr-Partial", "true")
	wantHeader(t, old, "X-Gofastr-Envelope", "")
	if old.Body.Len() == 0 {
		t.Fatal("old-client partial body empty")
	}

	modern := get(ds, "/other", "X-Gofastr-Navigate", "1", "X-Gofastr-From", "/", "X-Gofastr-Fills", "2")
	wantStatus(t, modern, http.StatusOK)
	wantHeader(t, modern, "X-Gofastr-Swap", "l:site")
	wantHeader(t, modern, "X-Gofastr-Envelope", "2")
	wantContains(t, modern.Body.String(), `data-cui-fill="l:site#toolbar"`, "OTHER-TOOLBAR")
}

func TestFillslessClientWithoutKeptFillsKeepsSwap(t *testing.T) {
	wantHeader(t, partialGet(t, New(chainTestApp()), "/docs/intro", "/about"), "X-Gofastr-Swap", "l:site")
}

func TestStaleMarkupClientGetsReloadBody(t *testing.T) {
	ds := New(chainTestApp())
	stale := get(ds, "/docs/intro?q=it's", "X-Gofastr-Navigate", "1", "X-Gofastr-From", "/about", "Sec-Fetch-Mode", "cors")
	wantStatus(t, stale, http.StatusConflict)
	wantHeader(t, stale, "X-Gofastr-Swap", "l:site")
	wantHeader(t, stale, "Cache-Control", "no-store")
	wantContains(t, stale.Body.String(), `<meta http-equiv="refresh" content="0; url='/docs/intro?q=it%27s'">`)
	wantAbsent(t, stale.Body.String(), "data-cui-")

	for _, hdrs := range [][]string{
		{"X-Gofastr-Navigate", "1", "X-Gofastr-From", "/about", runtime.MarkupHeader, runtime.MarkupVersion, "Sec-Fetch-Mode", "cors"},
		{"X-Gofastr-Navigate", "1", "X-Gofastr-From", "/about"},
	} {
		w := get(ds, "/docs/intro", hdrs...)
		wantStatus(t, w, http.StatusOK)
		wantAbsent(t, w.Body.String(), "http-equiv")
	}
	wantStatus(t, get(ds, "/docs/intro", "X-Gofastr-Navigate", "1", "X-Gofastr-From", "/about",
		runtime.MarkupHeader, "1", "Sec-Fetch-Mode", "same-origin"), http.StatusConflict)
}

func registerSSRCtxWidgets(t *testing.T) {
	t.Helper()
	slot := fnComp(func(ctx context.Context) render.HTML {
		return render.HTML(`<span id="ctxmark">ctx=` + widget.ChromeContext(ctx) + `</span>`)
	})
	rtr := router.New()
	widget.MountBuilder(rtr, widget.New("ssrctx-dialog").Mount(widget.Center).Hidden().
		DeepLink("modal", "ssrctx-edit").DeepLinkParam("user_id").Slot("body", slot))
	widget.MountBuilder(rtr, widget.New("ssrctx-plain-hidden").Hidden().Slot("body", slot))
	widget.MountBuilder(rtr, widget.New("ssrctx-auto").Slot("body", slot))
}

func injectFor(t *testing.T, target string) string {
	t.Helper()
	widgets, _ := widgetSSRHTML(httptest.NewRequest(http.MethodGet, target, nil))
	return injectWidgetSSR(`<!doctype html><html><body><main>x</main></body></html>`, widgets)
}

func TestInjectWidgetSSR_HiddenDeepLinkInlinedOnMatch(t *testing.T) {
	registerSSRCtxWidgets(t)
	page := injectFor(t, "/users?modal=ssrctx-edit&user_id=42")
	wantContains(t, page, `data-cui-widget="ssrctx-dialog"`, `<span id="ctxmark">ctx=</span>`)
	if _, after, ok := strings.Cut(page, `data-cui-widget="ssrctx-dialog"`); !ok || strings.HasPrefix(after, ` hidden`) {
		t.Fatalf("deep-link inline must render open")
	}
	beforeBody, _, _ := strings.Cut(page, "</body>")
	wantContains(t, beforeBody, `data-cui-widget="ssrctx-dialog"`)

	plain := injectFor(t, "/users")
	wantAbsent(t, plain, `data-cui-widget="ssrctx-dialog"`, `data-cui-widget="ssrctx-plain-hidden"`)
	wantContains(t, plain, `data-cui-widget="ssrctx-auto"`)
}

func TestInjectWidgetSSR_WrongDeepLinkValueSkips(t *testing.T) {
	registerSSRCtxWidgets(t)
	wantAbsent(t, injectFor(t, "/users?modal=other-dialog"), `data-cui-widget="ssrctx-dialog"`)
}

type sharedProbe struct {
	load   func(ctx context.Context) error
	render func() render.HTML
	seen   string
	host   string
	ctx    context.Context
	child  component.Component // rendered in a boundary that contains its panic
	head   func(ctx context.Context)
}

func (p *sharedProbe) ScreenSEO(ctx context.Context) SEO {
	if p.head != nil {
		p.head(ctx)
	}
	return SEO{}
}

type panics struct{}

func (panics) Render() render.HTML { panic("boom") }

func (p *sharedProbe) Load(ctx context.Context) error {
	r := app.RequestFromContext(ctx)
	user, ok := handler.GetUser(ctx)
	if !ok {
		user = "nobody"
	}
	p.seen = fmt.Sprintf("user=%v cookies=%d q=%s locale=%s", user, len(r.Cookies()), r.URL.RawQuery, i18n.FromContext(ctx).Tag)
	p.host, p.ctx = r.Host, ctx
	if p.load != nil {
		return p.load(ctx)
	}
	return nil
}

func (p *sharedProbe) Render() render.HTML {
	if p.child != nil {
		html, _ := component.SafeRenderCtx(p.ctx, p.child)
		return html
	}
	if p.render != nil {
		return p.render()
	}
	return render.HTML("<main>" + p.seen + " host=" + p.host + "</main>")
}

func sharedHost(t *testing.T, probe *sharedProbe, page app.SharedPage, opts ...Option) (*UIHost, http.Handler) {
	t.Helper()
	a := app.NewApp("shared")
	a.Register("/p", probe, nil, app.Shared(page))
	ds := New(a, opts...)
	r := router.New()
	ds.Mount(r)
	return ds, r
}

func visit(h http.Handler, target string, edit ...func(*http.Request) *http.Request) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	for _, e := range edit {
		r = e(r)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func asUser(name string) func(*http.Request) *http.Request {
	return func(r *http.Request) *http.Request {
		r.AddCookie(&http.Cookie{Name: "auth", Value: name})
		return r.WithContext(handler.SetUser(r.Context(), name))
	}
}

func inLocale(tag string) func(*http.Request) *http.Request {
	return func(r *http.Request) *http.Request {
		return r.WithContext(i18n.WithContext(r.Context(), i18n.Locale{Tag: tag}))
	}
}

func isShared(rec *httptest.ResponseRecorder) bool {
	return rec.Code == 200 && rec.Header().Get("ETag") != "" && strings.Contains(rec.Body.String(), "data-cui-visitor=")
}

func TestSharedRenderSeesNoVisitor(t *testing.T) {
	_, h := sharedHost(t, &sharedProbe{}, app.SharedPage{Query: []string{"page"}}, WithPublicLLMMD(), WithMarkdownNegotiation())
	const want = "user=nobody cookies=0 q=page=2 locale=en"
	for name, to := range map[string][3]string{
		"document":   {"/p?utm=x&page=2", "X-None", "1"},
		"navigation": {"/p?utm=x&page=2", "X-Gofastr-Navigate", "1"},
		"markdown":   {"/p?utm=x&page=2", "Accept", "text/markdown"},
		"llm.md":     {"/p/llm.md?utm=x&page=2", "X-None", "1"},
	} {
		rec := visit(h, to[0], asUser("ana"), inLocale("en"), func(r *http.Request) *http.Request {
			r.Header.Set(to[1], to[2])
			return r
		})
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, want) {
			t.Errorf("%s: %d, want %q in\n%s", name, rec.Code, want, body)
		}
		if to[2] == "text/markdown" && !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/markdown") {
			t.Errorf("markdown came as %s", rec.Header().Get("Content-Type"))
		}
		if name != "document" && !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
			t.Errorf("%s has Cache-Control %q", name, rec.Header().Get("Cache-Control"))
		}
	}
}

func TestSharedCopiesAreKeptApart(t *testing.T) {
	_, h := sharedHost(t, &sharedProbe{}, app.SharedPage{Query: []string{"page"}})
	visit(h, "/p?page=1", inLocale("en"))
	for want, rec := range map[string]*httptest.ResponseRecorder{
		"q=page=2 locale=en": visit(h, "/p?page=2", inLocale("en")),
		"q=page=1 locale=de": visit(h, "/p?page=1", inLocale("de")),
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("no %q in the page", want)
		}
	}
	evil := func(r *http.Request) *http.Request { r.Host = "evil.example"; return r }
	if other := visit(h, "/p?page=3", evil, inLocale("en")); !isShared(other) || !strings.Contains(other.Body.String(), "host=evil.example") {
		t.Error("the page for another Host was not shared")
	}
	if own := visit(h, "/p?page=3", inLocale("en")); !strings.Contains(own.Body.String(), "host=example.com") {
		t.Error("the copy made for another Host was answered")
	}
}

// notShared visits probe's shared screen twice and wants a page per visitor, with one warning that
// holds warns.
func notShared(t *testing.T, probe *sharedProbe, edit func(*http.Request) *http.Request, warns string) {
	t.Helper()
	log := captureLog(t)
	_, h := sharedHost(t, probe, app.SharedPage{Entities: []string{"posts"}})
	if edit == nil {
		edit = func(r *http.Request) *http.Request { return r }
	}
	for range 2 {
		if rec := visit(h, "/p", edit); isShared(rec) || rec.Header().Get("ETag") != "" {
			t.Error("the page was shared")
		}
	}
	if warns != "" && strings.Count(log.String(), warns) != 1 {
		t.Errorf("want one warning with %q in:\n%s", warns, log)
	}
}

// Whoever comes first writes the request line, so nothing on it may reach the copy that the key
// does not hold.
func TestSharedCopyIsNotPoisonedByTheFirstRequest(t *testing.T) {
	url := func(ctx context.Context) string { return app.RequestFromContext(ctx).URL.String() }
	for _, first := range []string{"ftp://example.com/p", "http://ana:pw@example.com/p", "/p?", "/p?x=1", "//example.com/p"} {
		var seen []string
		probe := &sharedProbe{load: func(ctx context.Context) error { seen = append(seen, url(ctx)); return nil }}
		_, h := sharedHost(t, probe, app.SharedPage{})
		rec := visit(h, first)
		if rec.Code == 200 && (len(seen) != 1 || seen[0] != "/p") {
			t.Errorf("%s: the shared render sees the address %q", first, seen)
		}
	}
}

func TestMountRefusesASharedScreenWithAPolicy(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/p", &sharedProbe{}, nil, app.Shared(app.SharedPage{}))
	scr, _ := a.Router.ScreenByPattern("/p")
	scr.WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return app.Decision{Kind: app.DecisionAllow} }))
	defer func() {
		if recover() == nil {
			t.Error("Mount took a shared screen that has a policy")
		}
	}()
	New(a).Mount(router.New())
}

func TestSharedScreenFallsBackToAPagePerVisitor(t *testing.T) {
	html := func(s string) *sharedProbe {
		return &sharedProbe{render: func() render.HTML { return render.HTML(s) }}
	}
	cases := []struct {
		name  string
		probe *sharedProbe
		edit  func(*http.Request) *http.Request
		warns string
	}{
		{"live data", html(`<p data-cui-live="x">1</p>`), nil, "live data"},
		{"a fresh form value", html(`<input data-hui-carry="new">`), nil, "form value"},
		{"an unlisted tag", &sharedProbe{load: func(ctx context.Context) error { app.TagPage(ctx, "authors:1"); return nil }}, nil, "authors:1"},
		{"a panic", &sharedProbe{render: func() render.HTML { panic("boom") }}, nil, ""},
		{"a contained panic", &sharedProbe{child: panics{}}, nil, ""},
		{"a value only a request has", &sharedProbe{load: func(ctx context.Context) error {
			if _, ok := handler.GetUser(ctx); !ok {
				return errors.New("nobody is signed in")
			}
			return nil
		}}, asUser("ana"), "nobody is signed in"},
		{"a status", &sharedProbe{load: func(ctx context.Context) error { app.SetStatus(ctx, 404); return nil }}, nil, ""},
		{"a tenant", &sharedProbe{}, func(r *http.Request) *http.Request {
			return r.WithContext(tenant.SetTenantID(r.Context(), "acme"))
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { notShared(t, tc.probe, tc.edit, tc.warns) })
	}
}

// A page that is not shared is made for its visitor however the visitor asks for it.
func TestUnsharedPageKnowsItsVisitorOnEveryRoute(t *testing.T) {
	for name, load := range map[string]func(context.Context) error{
		"not kept": func(ctx context.Context) error { app.TagPage(ctx, "authors:1"); return nil },
		"needs its user": func(ctx context.Context) error {
			if _, ok := handler.GetUser(ctx); !ok {
				return errors.New("nobody is signed in")
			}
			return nil
		},
	} {
		for route, to := range map[string][3]string{
			"document":   {"/p", "X-None", "1"},
			"navigation": {"/p", "X-Gofastr-Navigate", "1"},
			"markdown":   {"/p", "Accept", "text/markdown"},
			"llm.md":     {"/p/llm.md", "X-None", "1"},
		} {
			_, h := sharedHost(t, &sharedProbe{load: load}, app.SharedPage{}, WithPublicLLMMD(), WithMarkdownNegotiation())
			for _, user := range []string{"ana", "bo"} {
				rec := visit(h, to[0], asUser(user), func(r *http.Request) *http.Request {
					r.Header.Set(to[1], to[2])
					return r
				})
				if rec.Code != 200 || !strings.Contains(rec.Body.String(), "user="+user) || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
					t.Errorf("%s, %s, %s: %d, %q\n%s", name, route, user, rec.Code, rec.Header().Get("Cache-Control"), rec.Body)
				}
			}
		}
	}
}

func TestSharedStoreRefusesAnOvertakenRender(t *testing.T) {
	var s sharedStore
	entry := func(body string) *sharedEntry {
		return &sharedEntry{key: "k", body: body, tags: []string{"posts"}, expires: time.Now().Add(time.Hour)}
	}
	started, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, overtaken := s.build("k", func() *sharedEntry { close(started); <-release; return entry("old") }); !overtaken {
			t.Error("the render a bust overtook was kept")
		}
	})
	<-started
	s.bust([]string{"posts"}, false)
	// Someone who arrives after the bust waits on no older render.
	late := make(chan *sharedEntry, 1)
	wg.Go(func() {
		e, _ := s.build("k", func() *sharedEntry { return entry("new") })
		late <- e
	})
	select {
	case e := <-late:
		if e.body != "new" {
			t.Errorf("after the bust got %q", e.body)
		}
	case <-time.After(5 * time.Second):
		t.Error("a visitor who came after the bust waits on the render it overtook")
	}
	close(release)
	wg.Wait()
	if got := s.get("k", time.Now()); got == nil || got.body != "new" {
		t.Errorf("the store holds %+v", got)
	}
	if len(s.renders) != 0 {
		t.Errorf("%d renders are still marked as running", len(s.renders))
	}
}

// A visitor who asks once a bust has returned gets a render that began after it, also when an older
// render has just been kept and its flight is not over yet.
func TestSharedStoreAnswersNothingOlderThanABust(t *testing.T) {
	var s sharedStore
	var row, saved atomic.Uint32 // what a render reads, and the last save that was answered
	render := func() *sharedEntry {
		return &sharedEntry{key: "k", crc: row.Load(), tags: []string{"posts"}, expires: time.Now().Add(time.Hour)}
	}
	ask := func() uint32 {
		e, overtaken := s.get("k", time.Now()), false
		for e == nil || overtaken {
			e, overtaken = s.build("k", render)
		}
		return e.crc
	}
	var stale, asked atomic.Int64
	var wg sync.WaitGroup
	var done atomic.Bool
	crowd := func(do func()) {
		for range 8 {
			wg.Go(func() {
				for !done.Load() {
					do()
				}
			})
		}
	}
	crowd(func() {
		asked.Add(1)
		if want := saved.Load(); ask() < want {
			stale.Add(1)
		}
	})
	crowd(func() { s.flights.Forget("other") }) // keeps a finished call in the flight group for longer
	for deadline := time.Now().Add(700 * time.Millisecond); time.Now().Before(deadline); {
		n := row.Add(1)
		s.bust([]string{"posts"}, false)
		saved.Store(n)
	}
	done.Store(true)
	wg.Wait()
	if stale.Load() > 0 || asked.Load() < 1000 {
		t.Errorf("%d of %d answers were older than a bust that had returned", stale.Load(), asked.Load())
	}
}

func TestSharedStoreCountsTagsTowardsItsBound(t *testing.T) {
	plain, tagged := &sharedEntry{key: "k"}, &sharedEntry{key: "k"}
	for i := range 500 {
		tagged.tags = append(tagged.tags, fmt.Sprint("posts:", i))
	}
	if more := tagged.size() - plain.size(); more < 500*100 {
		t.Errorf("500 tags count as %d bytes, less than the maps that hold them", more)
	}
	var many []string
	for i := range maxPageTags + 1 {
		many = append(many, fmt.Sprint("posts:", i))
	}
	page := &app.SharedPage{Entities: []string{"posts"}, Tags: []string{"nav"}}
	if tags, unlisted := sharedTags(page, many); unlisted != "" || !slices.Equal(tags, []string{"posts", "nav"}) {
		t.Errorf("a page of %d records is kept under %d tags (%q unlisted), want its names", len(many), len(tags), unlisted)
	}
}

func TestSharedStoreSurvivesAPanickingRender(t *testing.T) {
	var s sharedStore
	func() {
		defer func() { _ = recover() }()
		s.build("k", func() *sharedEntry { panic("boom") })
	}()
	if len(s.renders) != 0 {
		t.Error("a render that panicked is still marked as running")
	}
}

func TestSharedStoreIsBounded(t *testing.T) {
	var s sharedStore
	body := strings.Repeat("x", 8<<20)
	for i := range 12 {
		key := fmt.Sprint(i)
		s.build(key, func() *sharedEntry {
			return &sharedEntry{key: key, body: body, tags: []string{"t" + key}, expires: time.Now().Add(time.Hour)}
		})
	}
	if s.bytes > 64<<20 || s.bytes < 48<<20 || len(s.entries) != s.lru.Len() || len(s.byTag) != s.lru.Len() || s.get("11", time.Now()) == nil || s.get("0", time.Now()) != nil {
		t.Errorf("%d bytes, %d entries, %d in order, %d tags", s.bytes, len(s.entries), s.lru.Len(), len(s.byTag))
	}
	if s.get("11", time.Now().Add(2*time.Hour)) != nil {
		t.Error("an entry past its MaxAge was answered")
	}
}

func TestBustReachesEveryPageItShould(t *testing.T) {
	page := &app.SharedPage{Entities: []string{"posts"}, Tags: []string{"nav"}}
	record, _ := sharedTags(page, []string{"posts:1", "posts:2"})
	all, _ := sharedTags(page, []string{"posts:1", "posts"})
	missing, _ := sharedTags(page, []string{"posts:"})
	for _, tc := range []struct {
		bust  string
		page  []string
		drops bool
	}{
		{"posts:1", record, true}, {"posts:3", record, false}, {"posts", record, true}, {"nav", record, true},
		{"posts:3", all, true}, {"posts:3", missing, true}, {"posts", all, true},
	} {
		hit := slices.ContainsFunc(dropTags(tc.bust), func(t string) bool { return slices.Contains(tc.page, t) })
		if hit != tc.drops {
			t.Errorf("busting %q drops the page tagged %q: %v, want %v", tc.bust, tc.page, hit, tc.drops)
		}
	}
}

func TestBustBatchWidensPastItsBound(t *testing.T) {
	var b bustBatch
	for i := range maxBustTags + 50 {
		b.add([]string{"posts", fmt.Sprint("posts:", i)}, false)
	}
	b.add([]string{"nav", "nav:1"}, false)
	tags, all := b.take()
	if all || !slices.Equal(tags, []string{"nav", "nav:", "posts", "posts:"}) {
		t.Errorf("take = %d tags, all %v", len(tags), all)
	}
}

func TestBustNeedsACommitQueueInATransaction(t *testing.T) {
	ds, _ := sharedHost(t, &sharedProbe{}, app.SharedPage{Tags: []string{"nav"}})
	ctx := fdb.WithTx(context.Background(), &sql.Tx{})
	if err := ds.BustPages(ctx, "nav"); !errors.Is(err, ErrBustNeedsCommitQueue) {
		t.Errorf("err = %v", err)
	}
}

func countedSharedHost(t *testing.T, loads *atomic.Int32) (*UIHost, http.Handler) {
	t.Helper()
	probe := &sharedProbe{load: func(context.Context) error { loads.Add(1); return nil }}
	return sharedHost(t, probe, app.SharedPage{Tags: []string{"nav"}})
}

func TestBustInATransactionWaitsForItsCommit(t *testing.T) {
	var loads atomic.Int32
	ds, h := countedSharedHost(t, &loads)
	visit(h, "/p")
	ctx, q := fdb.WithTxQueue(context.Background(), &sql.Tx{})
	for range 2 {
		if err := ds.BustPages(ctx, "nav"); err != nil {
			t.Fatal(err)
		}
	}
	if visit(h, "/p"); loads.Load() != 1 {
		t.Fatalf("%d renders before the commit, want the kept copy served", loads.Load())
	}
	q.RunAfterCommit()
	if visit(h, "/p"); loads.Load() != 2 {
		t.Errorf("%d renders after the commit, want one new render", loads.Load())
	}
	if err := ds.BustPages(context.Background(), "ghost:1"); err == nil || !strings.Contains(err.Error(), `no shared screen lists "ghost"`) {
		t.Errorf("a tag no screen lists: %v", err)
	}
	if err := ds.BustPages(context.Background()); err != nil {
		t.Errorf("no tags: %v", err)
	}
	if visit(h, "/p"); loads.Load() != 2 {
		t.Errorf("a refused bust and an empty one dropped the page: %d renders", loads.Load())
	}
}

func TestBustReachesAnotherServerThroughTheFanout(t *testing.T) {
	f := fanout.NewInProcess()
	var loads, own atomic.Int32
	writer, _ := countedSharedHost(t, &own)
	reader, h := countedSharedHost(t, &loads)
	stopWriter, err := writer.SetFanout(f)
	if err != nil {
		t.Fatal(err)
	}
	stopReader, err := reader.SetFanoutContext(f)
	if err != nil {
		t.Fatal(err)
	}
	if got := reader.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 0 {
		t.Errorf("two replicas on a fanout: %+v", got)
	}
	visit(h, "/p")
	rendersAfterVisit := func(n int32) func() bool {
		return func() bool { visit(h, "/p"); return loads.Load() == n }
	}
	if err := writer.BustPages(context.Background(), "nav"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the other server drops the page for a tag", rendersAfterVisit(2))
	if err := writer.BustAllPages(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the other server drops every page", rendersAfterVisit(3))
	stopWriter()
	if err := stopReader(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := writer.BustAllPages(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := reader.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 1 {
		t.Errorf("two replicas after leaving the fanout: %+v", got)
	}
}

func TestBustMessageStaysUnderTheNotifyLimit(t *testing.T) {
	var sent []bustMessage
	b := bustBus{nodeID: "a", send: func(raw []byte, done func(error)) {
		_, body, ok := fanout.UnwrapForeign("b", raw)
		var m bustMessage
		if !ok || len(body) > maxBustBytes || json.Unmarshal(body, &m) != nil {
			t.Errorf("sent %d bytes that another server cannot take", len(body))
		}
		sent = append(sent, m)
		done(nil)
	}}
	var records, names []string
	for i := range 900 {
		records = append(records, fmt.Sprint("posts:", i))
		names = append(names, fmt.Sprint("collection-", i))
	}
	b.publish([]string{"posts:1"}, false)
	b.publish(records, false)
	b.publish(names, false)
	want := []bustMessage{{Tags: []string{"posts:1"}}, {Tags: []string{"posts", "posts:"}}, {All: true}}
	if !slices.EqualFunc(sent, want, func(a, b bustMessage) bool { return a.All == b.All && slices.Equal(a.Tags, b.Tags) }) {
		t.Errorf("sent %+v, want one record, then all records of the name, then every page", sent)
	}
}

type noBustTopic struct{ fanout.Fanout }

func (f noBustTopic) Subscribe(topic string, fn func([]byte)) (func(), error) {
	if topic == bustTopic {
		return nil, errors.New("topic refused")
	}
	return f.Fanout.Subscribe(topic, fn)
}

func TestSharedHostRefusesAFanoutThatCannotCarryBusts(t *testing.T) {
	ds, _ := sharedHost(t, &sharedProbe{}, app.SharedPage{Tags: []string{"nav"}})
	stop, err := ds.SetFanout(noBustTopic{fanout.NewInProcess()})
	if stop != nil || err == nil || !strings.Contains(err.Error(), "subscribe to page busts: topic refused") {
		t.Errorf("SetFanout = %v, want the subscribe error", err)
	}
	if got := ds.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 1 {
		t.Errorf("a host that joined nothing reports %+v", got)
	}
}

func TestSharedPageAnswersItsETagAndReadsTheSharedContext(t *testing.T) {
	type siteKey struct{}
	probe := &sharedProbe{}
	probe.load = func(ctx context.Context) error {
		if ctx.Value(siteKey{}) != "docs" {
			return errors.New("the shared context is missing")
		}
		return nil
	}
	ds, h := sharedHost(t, probe, app.SharedPage{Entities: []string{"posts", "authors", "posts"}})
	ds.AddSharedContext(func(ctx context.Context) context.Context { return context.WithValue(ctx, siteKey{}, "docs") })
	if got := ds.SharedEntities(); !slices.Equal(got, []string{"authors", "posts"}) {
		t.Errorf("SharedEntities = %q", got)
	}
	first := visit(h, "/p")
	if !isShared(first) {
		t.Fatalf("the page was not shared: %d\n%s", first.Code, first.Body)
	}
	again := visit(h, "/p", func(r *http.Request) *http.Request {
		r.Header.Set("If-None-Match", first.Header().Get("ETag"))
		return r
	})
	if again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("ETag") != first.Header().Get("ETag") {
		t.Errorf("a visit with the page's ETag got %d and %d bytes", again.Code, again.Body.Len())
	}
}

func TestSharedAnswerDropsOnlyTheCSRFCookie(t *testing.T) {
	h := http.Header{}
	h.Add("Set-Cookie", "csrf=tok123; Path=/; SameSite=Lax")
	h.Add("Set-Cookie", "theme=dark; Path=/")
	dropCSRFCookie(h, "")
	if got := h.Values("Set-Cookie"); len(got) != 2 {
		t.Fatalf("no token: cookies = %q", got)
	}
	dropCSRFCookie(h, "tok123")
	if got := h.Values("Set-Cookie"); !slices.Equal(got, []string{"theme=dark; Path=/"}) {
		t.Errorf("cookies = %q, want only the theme cookie", got)
	}
}

func TestSharedPageCountsWhatItsHeadReads(t *testing.T) {
	for tag, want := range map[string]struct{ kept, dropped bool }{"posts:7": {true, true}, "authors:1": {false, false}} {
		t.Run(tag, func(t *testing.T) {
			captureLog(t)
			renders := 0
			probe := &sharedProbe{
				load: func(ctx context.Context) error { renders++; app.TagPage(ctx, "posts:1"); return nil },
				head: func(ctx context.Context) { app.TagPage(ctx, tag) },
			}
			ds, h := sharedHost(t, probe, app.SharedPage{Entities: []string{"posts"}})
			if got := isShared(visit(h, "/p")); got != want.kept {
				t.Fatalf("shared = %v, want %v", got, want.kept)
			}
			if !want.kept {
				return
			}
			before := renders
			if err := ds.BustPages(context.Background(), "posts:7"); err != nil {
				t.Fatal(err)
			}
			if visit(h, "/p"); (renders > before) != want.dropped {
				t.Errorf("a write to the record in the head: rendered again %v, want %v", renders > before, want.dropped)
			}
		})
	}
}

// A screen may be shared after Mount, and SetFanout may come before it or after.
// lateHost shares its screen after the Mount, and joins fo on the side of it that joinFirst names.
func lateHost(t *testing.T, fo fanout.Fanout, joinFirst bool, load func(context.Context) error) (*UIHost, http.Handler) {
	t.Helper()
	a, r := app.NewApp("late"), router.New()
	ds := New(a)
	if !joinFirst {
		ds.Mount(r)
	}
	stop, err := ds.SetFanoutContext(fo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.Background()) })
	if joinFirst {
		ds.Mount(r)
	}
	a.Register("/p", &sharedProbe{load: load}, nil,
		app.Shared(app.SharedPage{Entities: []string{"posts"}, Tags: []string{"nav"}}))
	ds.ValidateBoot()
	ds.ValidateBoot()
	return ds, r
}

func TestAScreenSharedAfterMountHearsTheOtherServers(t *testing.T) {
	for _, order := range []string{"fanout, mount", "mount, fanout"} {
		t.Run(order, func(t *testing.T) {
			fo, renders := fanout.NewInProcess(), atomic.Int64{}
			load := func(context.Context) error { renders.Add(1); return nil }
			writer, _ := lateHost(t, fo, order == "fanout, mount", load)
			reader, h := lateHost(t, fo, order == "fanout, mount", load)
			if got := reader.SharedEntities(); !slices.Equal(got, []string{"posts"}) {
				t.Errorf("SharedEntities = %q", got)
			}
			if !isShared(visit(h, "/p")) || !isShared(visit(h, "/p")) || renders.Load() != 1 {
				t.Fatalf("two visits rendered the page %d times", renders.Load())
			}
			if err := writer.BustPages(context.Background(), "nav"); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the other server drops its copy", func() bool { visit(h, "/p"); return renders.Load() == 2 })
		})
	}
}

type heldPageFanout struct {
	fanout.Fanout
	release   chan struct{}
	published int
}

func (f *heldPageFanout) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == bustTopic {
		<-f.release
		f.published++
	}
	return f.Fanout.Publish(ctx, topic, payload)
}

func TestStopSharedPagesLastPublishesQueuedBusts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fo := &heldPageFanout{Fanout: fanout.NewInProcess(), release: make(chan struct{})}
		writer, _ := sharedHost(t, &sharedProbe{}, app.SharedPage{Tags: []string{"nav"}})
		stopIslands, err := writer.SetFanoutContext(fo)
		if err != nil {
			t.Fatal(err)
		}
		stopPages := writer.StopSharedPagesLast()
		if err := stopIslands(t.Context()); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := writer.BustPages(t.Context(), "nav"); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		stopped := make(chan error, 1)
		go func() { stopped <- stopPages(t.Context()) }()
		synctest.Wait()
		close(fo.release)
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
		if fo.published != 2 {
			t.Errorf("published %d page invalidations before shutdown, want 2", fo.published)
		}
	})
}

func TestStopSharedPagesLastKeepsBustsUntilThen(t *testing.T) {
	fo := fanout.NewInProcess()
	writer, _ := sharedHost(t, &sharedProbe{}, app.SharedPage{Tags: []string{"nav"}})
	renders := 0
	reader, h := sharedHost(t, &sharedProbe{load: func(context.Context) error { renders++; return nil }}, app.SharedPage{Tags: []string{"nav"}})
	stopIslands, err := writer.SetFanoutContext(fo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.SetFanoutContext(fo); err != nil {
		t.Fatal(err)
	}
	stopPages := writer.StopSharedPagesLast()
	if err := stopIslands(context.Background()); err != nil {
		t.Fatal(err)
	}
	visit(h, "/p")
	if err := writer.BustPages(context.Background(), "nav"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a write after the islands stopped reaches the other server", func() bool { visit(h, "/p"); return renders == 2 })
	if err := stopPages(context.Background()); err != nil || writer.shared.bus.send != nil {
		t.Errorf("stop = %v, still publishing: %v", err, writer.shared.bus.send != nil)
	}
}

func TestAPageForReadingNeedsNoVisitor(t *testing.T) {
	widget.IsolateForTest(t)
	ds, h := sharedHost(t, &sharedProbe{}, app.SharedPage{})
	ds.ValidateBoot() // registers the toast stack, a widget on every page
	body := visit(h, "/p").Body.String()
	_, rest, _ := strings.Cut(body, `data-cui-visitor="`)
	needs, _, _ := strings.Cut(rest, `"`)
	_, rest, _ = strings.Cut(body, `data-cui-visitor-widgets="`)
	catalog, _, _ := strings.Cut(rest, `"`)
	var defs []struct{ Name string }
	if err := json.Unmarshal([]byte(stdhtml.UnescapeString(catalog)), &defs); err != nil || needs != "no-widgets" {
		t.Fatalf("the page needs %q with the catalog %q (%v)", needs, catalog, err)
	}
	session := visit(h, visitorPath).Result().Cookies()[0]
	served := visit(h, "/__gofastr/widgets", func(r *http.Request) *http.Request { r.AddCookie(session); return r }).Body.String()
	if stdhtml.UnescapeString(catalog) != strings.TrimSpace(served) || len(defs) == 0 {
		t.Errorf("the page holds the catalog\n%s\nand the server answers\n%s", stdhtml.UnescapeString(catalog), served)
	}
}

func TestSharedPagesSayTheyNeedAFanout(t *testing.T) {
	ds, _ := sharedHost(t, &sharedProbe{}, app.SharedPage{})
	if got := ds.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 1 || got[0].Refuse {
		t.Errorf("two replicas: %+v", got)
	}
	if got := ds.CheckDeployShape(deploy.Shape{Replicas: 1}); len(got) != 0 {
		t.Errorf("one replica: %+v", got)
	}
	plain := New(app.NewApp("x"))
	plain.Mount(router.New())
	if got := plain.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 0 {
		t.Errorf("no shared screen: %+v", got)
	}
}

func TestVisitorEndpointAnswersItsOwnOriginOnly(t *testing.T) {
	_, h := sharedHost(t, &sharedProbe{}, app.SharedPage{})
	own := visit(h, visitorPath)
	if own.Code != 200 || own.Header().Get("Cache-Control") != "no-store" || len(own.Header().Values("Set-Cookie")) != 1 || !strings.Contains(own.Body.String(), "/__gofastr/sse?session=") {
		t.Errorf("own origin: %d %v %s", own.Code, own.Header(), own.Body)
	}
	foreign := visit(h, visitorPath, func(r *http.Request) *http.Request {
		r.Header.Set("Origin", "https://evil.example")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		return r
	})
	embed := visit(h, visitorPath, func(r *http.Request) *http.Request {
		r.Header.Set("X-Gofastr-Embed", "grant")
		return r
	})
	for name, rec := range map[string]*httptest.ResponseRecorder{"another origin": foreign, "an embed": embed} {
		if rec.Code != 403 || len(rec.Header().Values("Set-Cookie")) != 0 {
			t.Errorf("%s: %d %v", name, rec.Code, rec.Header())
		}
	}
}

type fakeCDN struct {
	mu     sync.Mutex
	fail   error
	calls  int
	purged []string
}

func (c *fakeCDN) TagHeader(tags []string) (string, string) {
	return "Cache-Tag", strings.Join(tags, ",")
}

func (c *fakeCDN) Purge(_ context.Context, tags []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.fail != nil {
		return c.fail
	}
	c.purged = append(c.purged, tags...)
	return nil
}

func (c *fakeCDN) set(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail = err
}

func (c *fakeCDN) count(tag string) (n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.purged {
		if t == tag {
			n++
		}
	}
	return n
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened: " + what)
		}
	}
}

func cdnHost(t *testing.T, probe *sharedProbe) (*UIHost, http.Handler, *fakeCDN) {
	t.Helper()
	cdn := &fakeCDN{}
	ds, h := sharedHost(t, probe, app.SharedPage{Tags: []string{"nav"}}, WithPageCDN(PageCDNConfig{CDN: cdn, MaxAge: 10 * time.Minute}))
	ds.shared.cdn.again, ds.shared.cdn.retry = 30*time.Millisecond, time.Millisecond
	t.Cleanup(func() { cdn.set(nil); _ = ds.StopPageCDN(context.Background()) })
	return ds, h, cdn
}

func TestPageCDNPurgesTwiceAndRetries(t *testing.T) {
	ds, h, cdn := cdnHost(t, &sharedProbe{})
	age := func() string { return visit(h, "/p").Header().Get("Cache-Control") }
	if got := age(); got != "public, max-age=0, s-maxage=600" {
		t.Fatalf("Cache-Control = %q", got)
	}
	cdn.set(errors.New("down"))
	if err := ds.BustPages(context.Background(), "nav"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a page leaves with a short s-maxage while purges fail", func() bool { return age() == "public, max-age=0, s-maxage=60" })
	cdn.set(nil)
	eventually(t, "the tag is purged, and once more for a page that was on its way", func() bool { return cdn.count("nav") == 2 })
	eventually(t, "the full s-maxage is back", func() bool { return age() == "public, max-age=0, s-maxage=600" })
	time.Sleep(80 * time.Millisecond)
	if n := cdn.count("nav"); n != 2 {
		t.Errorf("the tag was purged %d times", n)
	}
}

type panicsOnce struct {
	*fakeCDN
	done atomic.Bool
}

func (c *panicsOnce) Purge(ctx context.Context, tags []string) error {
	if c.done.CompareAndSwap(false, true) {
		panic("boom")
	}
	return c.fakeCDN.Purge(ctx, tags)
}

func TestPageCDNPurgeThatPanicsIsTriedAgain(t *testing.T) {
	ds, _, cdn := cdnHost(t, &sharedProbe{})
	ds.shared.cdn.cdn = &panicsOnce{fakeCDN: cdn}
	if err := ds.BustPages(context.Background(), "nav"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the purge after the panic", func() bool { return cdn.count("nav") > 0 })
}

func TestPageCDNPurgesEverythingAtStartAndStop(t *testing.T) {
	ds, _, cdn := cdnHost(t, &sharedProbe{})
	ds.StartPageCDN()
	eventually(t, "the start purge", func() bool { return cdn.count(tagEveryPage) == 2 })
	if err := ds.StopPageCDN(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := cdn.count(tagEveryPage); n != 3 {
		t.Errorf("%d purges of every page by the end, want 3", n)
	}
	if err := ds.StopPageCDN(context.Background()); err != nil || cdn.count(tagEveryPage) != 3 {
		t.Error("a second stop purged again")
	}
}

func TestPurgerCollapsesAFlood(t *testing.T) {
	p := newCDNPurger(&fakeCDN{})
	p.running = true // hold the worker back
	for i := range maxPurgeHeld + 10 {
		p.purge([]string{fmt.Sprint("posts:", i)}, false)
	}
	if _, all := p.held[tagEveryPage]; !all || len(p.held) > 20 {
		t.Errorf("%d tags held, every page among them: %v", len(p.held), all)
	}
}

// A page written to more often than purges are gathered would otherwise never be purged.
func TestPurgerDoesNotWaitForQuiet(t *testing.T) {
	p := newCDNPurger(&fakeCDN{})
	p.running = true // drive it by hand
	for _, write := range []struct {
		tag   string
		purge func()
	}{
		{"posts:1", func() { p.purge([]string{"posts:1"}, false) }},
		{tagEveryPage, func() { p.purge(nil, true) }},
	} {
		write.purge()
		first := p.held[write.tag].at
		time.Sleep(2 * time.Millisecond)
		write.purge()
		if got := p.held[write.tag].at; !got.Equal(first) {
			t.Errorf("%s: a second write moved the purge by %v", write.tag, got.Sub(first))
		}
		batch, _ := p.due(first)
		time.Sleep(2 * time.Millisecond)
		write.purge() // while the first purge is on its way
		if err := p.send(context.Background(), batch); err != nil {
			t.Fatal(err)
		}
		if h := p.held[write.tag]; !h.first || !h.at.After(first) {
			t.Errorf("%s: a write during a purge is held as %+v, want a purge of its own", write.tag, h)
		}
	}
}

func TestEdgeTagsFitEveryCDN(t *testing.T) {
	cdn := &fakeCDN{}
	got := edgeTags(cdn, []string{"posts:1", "posts:ü, x", "posts:" + strings.Repeat("9", 200)})
	if len(got) != 4 || got[1] != "posts:1" || strings.ContainsAny(strings.Join(got, ""), " ,ü") || len(got[3]) > maxTagLen {
		t.Errorf("tags = %q", got)
	}
	var many []string
	for i := range 1000 {
		many = append(many, fmt.Sprint("posts:", i))
	}
	if got := edgeTags(cdn, many); !slices.Equal(got, []string{tagEveryPage, tagManyTags}) {
		t.Errorf("1000 tags became %d", len(got))
	}
	p := newCDNPurger(cdn)
	p.running = true
	p.purge([]string{"posts:3"}, false)
	if _, ok := p.held[tagManyTags]; !ok {
		t.Error("a purge does not name the pages with too many tags")
	}
}

func TestOnlyAPageForEveryoneReachesTheCDN(t *testing.T) {
	cases := []struct {
		name string
		add  http.Header
		want string
	}{
		{"nothing", nil, "public, max-age=0, s-maxage=600"},
		{"a cookie", http.Header{"Set-Cookie": {"seen=1"}}, "private, no-store"},
		{"Vary by language", http.Header{"Vary": {"Accept-Encoding, Accept-Language"}}, "private, no-cache"},
		{"one origin's CORS", http.Header{"Access-Control-Allow-Origin": {"https://a.example"}}, "private, no-cache"},
		{"Vary by encoding", http.Header{"Vary": {"Accept-Encoding"}}, "public, max-age=0, s-maxage=600"},
		{"Vary by cookie", http.Header{"Vary": {"Cookie"}}, "private, no-cache"},
		{"no-store", http.Header{"Cache-Control": {"max-age=0, No-Store"}}, "private, no-store"},
		{"private", http.Header{"Cache-Control": {"private, max-age=60"}}, "private, no-cache"},
		{"a max-age", http.Header{"Cache-Control": {"max-age=60"}}, "public, max-age=0, s-maxage=600"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			captureLog(t)
			_, h, _ := cdnHost(t, &sharedProbe{})
			rec := visit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for name, vals := range tc.add {
					w.Header()[name] = vals
				}
				h.ServeHTTP(w, r)
			}), "/p")
			if got := rec.Header().Get("Cache-Control"); got != tc.want {
				t.Errorf("Cache-Control = %q, want %q", got, tc.want)
			}
			if public := strings.HasPrefix(tc.want, "public"); (rec.Header().Get("Cache-Tag") != "") != public {
				t.Errorf("Cache-Tag = %q", rec.Header().Get("Cache-Tag"))
			}
		})
	}
}

func TestWithPageCDNRefusesABadConfig(t *testing.T) {
	for name, cfg := range map[string]PageCDNConfig{"no CDN": {}, "a short MaxAge": {CDN: &fakeCDN{}, MaxAge: time.Millisecond}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			WithPageCDN(cfg)
		}()
	}
}

// This test and the next run the numbers framework/docs/content/shared-pages.md quotes.
func TestSharedPageDefaults(t *testing.T) {
	cdn := &fakeCDN{}
	ds, h := sharedHost(t, &sharedProbe{}, app.SharedPage{}, WithPageCDN(PageCDNConfig{CDN: cdn}))
	before := time.Now()
	if got := visit(h, "/p").Header().Get("Cache-Control"); got != "public, max-age=0, s-maxage=3600" {
		t.Errorf("Cache-Control = %q, want an hour at the CDN", got)
	}
	for _, e := range ds.shared.store.entries {
		if kept := e.Value.(*sharedEntry).expires.Sub(before); kept < 5*time.Minute || kept > 5*time.Minute+10*time.Second {
			t.Errorf("a copy is kept for %v, want 5 minutes", kept)
		}
	}
	if len(ds.shared.store.entries) != 1 {
		t.Errorf("%d copies kept, want 1", len(ds.shared.store.entries))
	}
}

func TestAPagesOwnMaxAgeBoundsTheCDN(t *testing.T) {
	for page, want := range map[time.Duration]string{0: "600", 2 * time.Minute: "120", app.DefaultSharedMaxAge: "300", time.Hour: "600"} {
		_, h := sharedHost(t, &sharedProbe{}, app.SharedPage{MaxAge: page}, WithPageCDN(PageCDNConfig{CDN: &fakeCDN{}, MaxAge: 10 * time.Minute}))
		if got := visit(h, "/p").Header().Get("Cache-Control"); got != "public, max-age=0, s-maxage="+want {
			t.Errorf("MaxAge %v: Cache-Control = %q, want s-maxage=%s", page, got, want)
		}
	}
}

func TestPurgerDefaults(t *testing.T) {
	cdn := &fakeCDN{}
	p := newCDNPurger(cdn)
	p.running = true // drive it by hand
	var tags []string
	for i := range 150 {
		tags = append(tags, fmt.Sprint("posts:", i))
	}
	now := time.Now()
	p.purge(tags, false)
	if batch, wait := p.due(now); len(batch) != 0 || wait < 40*time.Millisecond || wait > 60*time.Millisecond+time.Since(now) {
		t.Errorf("%d tags due at once, the rest in %v; want none for 50 ms", len(batch), wait)
	}
	batch, _ := p.due(now.Add(time.Second))
	if len(batch) != 100 {
		t.Errorf("a call purges %d tags, want 100", len(batch))
	}
	if err := p.send(context.Background(), batch); err != nil {
		t.Fatal(err)
	}
	for tag := range batch {
		if again := p.held[tag].at.Sub(now); again < 5*time.Second || again > 6*time.Second {
			t.Fatalf("%s is purged again after %v, want 5 seconds", tag, again)
		}
	}
	cdn.set(errors.New("down"))
	_ = p.send(context.Background(), batch)
	if got := p.maxAge(time.Hour); got != 60*time.Second {
		t.Errorf("while purges fail a page is kept for %v, want 60 seconds", got)
	}
}

func TestLazyJSScreenChrome(t *testing.T) {
	a := app.NewApp("lazy-test")
	tabBody := htmlComp(`<main><div data-hui-tabs><button type="button" role="tab">A</button></div><button data-cui-signal-inc="n">+</button></main>`)
	a.Register("/never", tabBody, nil, app.LazyJS(app.LazyNever))
	a.Register("/shared-never", tabBody, nil, app.Shared(app.SharedPage{}), app.LazyJS(app.LazyNever))
	a.Register("/shared-never-post", htmlComp(`<main><form method="post" action="/login"><button type="submit">Go</button></form></main>`), nil, app.Shared(app.SharedPage{}), app.LazyJS(app.LazyNever))
	a.Register("/never-confirm", htmlComp(`<main><form method="post" action="/del" data-cui-confirm="Delete?"><button type="submit">Del</button></form></main>`), nil, app.LazyJS(app.LazyNever))
	a.Register("/shared-never-confirm", htmlComp(`<main><form method="post" action="/del" data-cui-confirm="Delete?"><button type="submit">Del</button></form></main>`), nil, app.Shared(app.SharedPage{}), app.LazyJS(app.LazyNever))
	a.Register("/lazy", tabBody, nil, app.LazyJS(app.LazyInteraction))
	a.Register("/lazy-form", htmlComp(`<main><form data-cui-spa method="post" action="/save"><button type="submit">Save</button></form></main>`), nil, app.LazyJS(app.LazyInteraction))
	a.Register("/shared-lazy", tabBody, nil, app.Shared(app.SharedPage{}), app.LazyJS(app.LazyHover))
	pane := htmlComp(string(headless.Resizable(headless.ResizableProps{ID: "rz", Axis: "vertical", Label: "Pane", Min: 200, Max: 600, Initial: 300}, nil, render.Raw("<p>Body</p>"))))
	a.Register("/resizable", pane, nil, app.LazyJS(app.LazyInteraction))
	a.Register("/never-resizable", pane, nil, app.LazyJS(app.LazyNever))
	a.Register("/sortable", htmlComp(string(headless.SortableList(headless.SortableListProps{Label: "Order", RPCPath: "/order", Items: []headless.SortableItem{{Key: "a", Label: "A"}}}, nil))), nil, app.LazyJS(app.LazyHover))
	a.Register("/persist", htmlComp(`<textarea data-cui-persist-storage="draft"></textarea>`), nil, app.LazyJS(app.LazyInteraction))
	a.Register("/autogrow", htmlComp(`<textarea data-cui-autogrow></textarea>`), nil, app.LazyJS(app.LazyVisible))
	a.Register("/gallery", htmlComp(`<a data-fui-lightbox="a"><img alt="A"></a>`), nil, app.LazyJS(app.LazyInteraction))
	a.Register("/carousel", htmlComp(string(headless.Carousel(headless.CarouselProps{ID: "slides", Label: "Slides", Slides: []headless.CarouselSlide{{Content: render.Text("One")}, {Content: render.Text("Two")}}}, nil))), nil, app.LazyJS(app.LazyInteraction))
	picker := string(headless.Combobox(headless.ComboboxProps{ID: "owner", Name: "owner", Label: "Owner", Island: &headless.Island{Endpoint: "/owners", Signal: "owners"}, Pick: &headless.ComboboxPick{Name: "owner_id", Value: "42", Label: "Ada"}}, nil))
	a.Register("/picker", htmlComp(picker), nil, app.LazyJS(app.LazyInteraction))
	a.Register("/idle-picker", htmlComp(picker+`<textarea data-cui-autogrow></textarea>`), nil, app.LazyJS(app.LazyIdle))
	a.Register("/never-picker", htmlComp(picker), nil, app.LazyJS(app.LazyNever))
	a.Register("/never-confirm-picker", htmlComp(`<form data-cui-confirm="Save?">`+picker+`</form>`), nil, app.LazyJS(app.LazyNever))
	ds := New(a)
	r := router.New()
	ds.Mount(r)

	for _, path := range []string{"/never", "/shared-never"} {
		body := getOK(t, r, path)
		wantAbsent(t, body, `/__gofastr/runtime.js`, `/__gofastr/manifest.js`, `/__gofastr/lazy.js`, `/__gofastr/visitor.js`, `rel="preload"`)
		wantContains(t, body, `<meta name="color-scheme"`)
	}
	sharedNeverPost := getOK(t, r, "/shared-never-post")
	wantContains(t, sharedNeverPost, `/__gofastr/visitor.js?v=`, `data-cui-visitor=""`)
	wantAbsent(t, sharedNeverPost, `/__gofastr/runtime.js`, `/__gofastr/manifest.js`, `/__gofastr/lazy.js`, `rel="preload"`, `gofastr-sse`)
	for _, path := range []string{"/never-confirm", "/shared-never-confirm"} {
		wantContains(t, getOK(t, r, path), `data-cui-lazy="idle"`, `rel="preload"`)
	}

	lazyBody := getOK(t, r, "/lazy")
	wantContains(t, lazyBody,
		`id="gofastr-behaviors"`,
		`<script defer src="/__gofastr/lazy.js?v=`+widget.LazyHash()+`"`,
		`data-cui-lazy="interaction"`,
		`data-cui-lazy-scripts="/__gofastr/manifest.js?v=`,
		`/__gofastr/runtime.js?v=`+widget.RuntimeHash(),
	)
	wantAbsent(t, lazyBody, `<script defer src="/__gofastr/runtime.js`, `<script defer src="/__gofastr/manifest.js`, `rel="preload"`)

	lazyForm := getOK(t, r, "/lazy-form")
	wantContains(t, lazyForm, `data-cui-lazy="idle"`, `rel="preload"`)

	// lazy.js cannot replay a drag or see plain typing, so those screens load at idle. A carousel scrolls natively.
	for path, want := range map[string]string{"/persist": app.LazyIdle, "/autogrow": app.LazyIdle, "/gallery": app.LazyInteraction, "/resizable": app.LazyIdle, "/sortable": app.LazyIdle, "/carousel": app.LazyInteraction} {
		page := getOK(t, r, path)
		wantContains(t, page, `data-cui-lazy="`+want+`"`)
		wantAbsent(t, page, `rel="preload"`)
	}
	wantAbsent(t, getOK(t, r, "/never-resizable"), `data-cui-lazy=`, `/__gofastr/runtime.js`)
	if mode, off := ds.effectiveLazyJS("<main></main>", "/lazy", &inlineHead{markup: `<i data-hui-sortable-grip></i>`}); mode != app.LazyIdle || off {
		t.Fatalf("SSR-open widget with a drag control: effectiveLazyJS = (%q, %v), want (%q, false)", mode, off, app.LazyIdle)
	}

	// A record picker empties its hidden id on blur, so its screen takes the eager runtime.
	for _, path := range []string{"/picker", "/idle-picker", "/never-confirm-picker"} {
		page := getOK(t, r, path)
		wantContains(t, page, `<script defer src="/__gofastr/runtime.js`)
		wantAbsent(t, page, `/__gofastr/lazy.js`)
	}
	wantAbsent(t, getOK(t, r, "/never-picker"), `/__gofastr/runtime.js`, `/__gofastr/lazy.js`)

	a.Register("/open-widget", tabBody, nil, app.LazyJS(app.LazyInteraction))
	widget.MountBuilder(r, widget.New("lazy-corner").Pages("/open-widget").Slot("body", htmlComp(`<p>Always here</p>`)))
	widget.MountBuilder(r, widget.New("lazy-dialog").Mount(widget.Center).Hidden().DeepLink("modal", "lazy").Pages("/open-widget").Slot("body", htmlComp(`<p>Dialog</p>`)))
	plain := getOK(t, r, "/open-widget")
	wantContains(t, plain, `data-cui-widget="lazy-corner"`, `data-cui-lazy="interaction"`)
	wantContains(t, getOK(t, r, "/open-widget?modal=lazy"), `data-cui-widget="lazy-dialog"`, `data-cui-lazy="idle"`)

	t.Run("an app's own keydown behaviour", func(t *testing.T) {
		registry.IsolateForTest(t)
		registry.RegisterBehavior("grid-keys", "x", registry.Markers("[data-grid]"),
			registry.Interactions(registry.Interaction{Event: "keydown", Keys: []string{"ArrowDown"}, Scope: "[data-grid]"}))
		if mode, _ := ds.effectiveLazyJS("<main><table data-grid></table></main>", "/lazy", nil); mode != app.LazyIdle {
			t.Errorf("effectiveLazyJS = %q, want %q", mode, app.LazyIdle)
		}
	})

	sharedLazy := getOK(t, r, "/shared-lazy")
	wantContains(t, sharedLazy, `/__gofastr/visitor.js?v=`, `data-cui-lazy="hover"`, `/__gofastr/lazy.js?v=`+widget.LazyHash())
	wantAbsent(t, sharedLazy, `<script defer src="/__gofastr/runtime.js`, `rel="preload"`)

	if mode, off := ds.effectiveLazyJS("<main><p>ok</p></main>", "/lazy", &inlineHead{
		markup:     `<div data-cui-widget="w"><form data-cui-confirm="Sure?"></form></div>`,
		confirmTpl: `<template data-cui-confirm-dialog></template>`,
	}); mode != app.LazyIdle || !off {
		t.Fatalf("SSR-open confirm widget: effectiveLazyJS = (%q, %v), want (%q, true)", mode, off, app.LazyIdle)
	}
	if mode, off := ds.effectiveLazyJS("<main><p>ok</p></main>", "/lazy", &inlineHead{
		confirmTpl: `<template data-cui-confirm-dialog></template>`,
	}); mode != app.LazyInteraction || off {
		t.Fatalf("inert confirm template only: effectiveLazyJS = (%q, %v), want (%q, false)", mode, off, app.LazyInteraction)
	}

	rec := get(r, "/__gofastr/lazy.js?v="+widget.LazyHash())
	wantStatus(t, rec, http.StatusOK)
	wantHeaderContains(t, rec, "Cache-Control", "immutable")

	// Active external/document scripts require runtime.js before them, while out-of-scope routes stay lazy.
	aDoc := app.NewApp("lazy-doc")
	aDoc.Register("/lazy", tabBody, nil, app.LazyJS(app.LazyInteraction))
	aDoc.Register("/admin", tabBody, nil, app.LazyJS(app.LazyInteraction))
	aDoc.Register("/never", tabBody, nil, app.LazyJS(app.LazyNever))
	dsDoc := New(aDoc)
	if err := dsDoc.RegisterDocumentScript("/admin-only.js", func(p string) bool { return p == "/admin" }); err != nil {
		t.Fatal(err)
	}
	rDoc := router.New()
	dsDoc.Mount(rDoc)
	wantContains(t, getOK(t, rDoc, "/lazy"), `data-cui-lazy="interaction"`)
	adminBody := getOK(t, rDoc, "/admin")
	wantContains(t, adminBody, `<script defer src="/__gofastr/runtime.js`, `<script defer src="/admin-only.js" data-cui-doc>`)
	wantAbsent(t, adminBody, `data-cui-lazy=`)
	if strings.Index(adminBody, `/__gofastr/runtime.js`) > strings.Index(adminBody, `/admin-only.js`) {
		t.Fatal("document script appeared before runtime.js")
	}

	aExt := app.NewApp("lazy-ext")
	aExt.Register("/never", tabBody, nil, app.LazyJS(app.LazyNever))
	dsExt := New(aExt)
	if err := dsExt.RegisterExternalScript("/desktop-bridge.js"); err != nil {
		t.Fatal(err)
	}
	rExt := router.New()
	dsExt.Mount(rExt)
	extBody := getOK(t, rExt, "/never")
	wantContains(t, extBody, `<script defer src="/__gofastr/runtime.js`, `<script defer src="/desktop-bridge.js">`)
	wantAbsent(t, extBody, `data-cui-lazy=`)
}

func BenchmarkSharedPageHitThroughMiddleware(b *testing.B) {
	a := app.NewApp("Meridian")
	body := strings.Repeat("<section><h2>Article</h2><p>Fast shared page content rendered once and served from memory.</p></section>", 350)
	a.Register("/shared", htmlComp(body), nil, app.Shared(app.SharedPage{Entities: []string{"posts"}}))
	host := New(a)
	r := router.New()
	r.Use(
		middleware.Compress(),
		middleware.MetricsMiddleware(middleware.NewMetrics()),
		middleware.Timeout(5*time.Second),
	)
	host.Mount(r)
	req := httptest.NewRequest(http.MethodGet, "/shared", nil).WithContext(renderdiag.ProductionContext(b, context.Background()))
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	// Warm the shared page cache once before measuring hits.
	warm := httptest.NewRecorder()
	r.ServeHTTP(warm, req)
	if warm.Code != http.StatusOK || warm.Header().Get("Content-Encoding") != "gzip" || warm.Header().Get("ETag") == "" {
		b.Fatalf("warm shared page failed: status=%d ce=%q etag=%q", warm.Code, warm.Header().Get("Content-Encoding"), warm.Header().Get("ETag"))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
	}
}
