package uihost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf16"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestPartialInlineCSS_FramingDeltaAndExclusions(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterStyle("kit-a", func(style.Theme) string { return `.kit-a { color: rgb(10, 20, 30); }` })
	// Multi-byte UTF-8 including a surrogate-pair rune (U+1F512) to verify UTF-16 code-unit framing.
	registry.RegisterStyle("kit-b", func(style.Theme) string {
		return `.kit-b::after { content: "→ 🔒"; } .kit-b { color: rgb(40, 50, 60); }`
	})
	registry.RegisterStyle("kit-rel", func(style.Theme) string { return `.kit-rel { background-image: url(./sprite.png); }` })
	owned := ownstyle.Must("owned-excl", ownstyle.KindScoped, `.owned-x { color: rgb(0, 128, 0); }`)

	a := app.NewApp("InlineCSS")
	a.RegisterScreen(app.NewScreen("/", &rawHTMLComp{html: `<div data-cui-comp="kit-a">a</div>`}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/dest", &rawHTMLComp{
		html: `<div data-cui-comp="kit-a">a</div>` +
			`<div data-cui-comp="kit-b">b</div>` +
			`<div data-cui-comp="kit-rel">rel</div>` +
			string(owned.Scope(`<div class="owned-x">own</div>`)),
	}).WithTitle("Dest"), nil)

	host := New(a)

	// 1. Without X-Gofastr-Styles opt-in, response has no X-Gofastr-CSS header and starts with HTML.
	req := httptest.NewRequest("GET", "/dest", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	req.Header.Set("X-Gofastr-Markup", "2")
	rec := httptest.NewRecorder()
	host.ServeHTTP(rec, req)
	if got := rec.Header().Get("X-Gofastr-CSS"); got != "" {
		t.Fatalf("without opt-in, X-Gofastr-CSS = %q, want empty", got)
	}
	if !strings.HasPrefix(rec.Body.String(), "<") {
		t.Fatalf("without opt-in, body should start with HTML/seed tag, got %q", rec.Body.String()[:min(40, rec.Body.Len())])
	}

	// 2. With X-Gofastr-Styles: kit-a, only kit-b is inlined (kit-a already loaded, owned-excl is unlayered, kit-rel has relative URL).
	req2 := httptest.NewRequest("GET", "/dest", nil)
	req2.Header.Set("X-Gofastr-Navigate", "1")
	req2.Header.Set("X-Gofastr-Markup", "2")
	req2.Header.Set("X-Gofastr-Styles", "kit-a")
	rec2 := httptest.NewRecorder()
	host.ServeHTTP(rec2, req2)

	hdr := rec2.Header().Get("X-Gofastr-CSS")
	if hdr == "" {
		t.Fatal("expected X-Gofastr-CSS header when opted in with missing layered CSS")
	}
	parts := strings.SplitN(hdr, "; names=", 2)
	if len(parts) != 2 || parts[1] != "kit-b" {
		t.Fatalf("X-Gofastr-CSS = %q, want names=kit-b only (excluding kit-a, owned-excl, kit-rel)", hdr)
	}
	nUTF16, err := strconv.Atoi(parts[0])
	if err != nil || nUTF16 <= 0 {
		t.Fatalf("invalid UTF-16 length in X-Gofastr-CSS = %q", hdr)
	}
	// Verify UTF-16 code-unit slicing (identical to JS String.prototype.slice) lands on exact HTML start.
	u16 := utf16.Encode([]rune(rec2.Body.String()))
	if nUTF16 >= len(u16) {
		t.Fatalf("UTF-16 prefix length %d >= total %d", nUTF16, len(u16))
	}
	cssPart := string(utf16.Decode(u16[:nUTF16]))
	htmlPart := string(utf16.Decode(u16[nUTF16:]))
	if !strings.Contains(cssPart, "@layer gofastr-kit") || !strings.Contains(cssPart, "🔒") {
		t.Fatalf("sliced CSS prefix missing layered kit-b / unicode content: %q", cssPart)
	}
	if !strings.HasPrefix(htmlPart, "<") || !strings.Contains(htmlPart, `<div data-cui-comp="kit-a">`) {
		t.Fatalf("HTML after UTF-16 slice corrupted: got %q", htmlPart[:min(60, len(htmlPart))])
	}

	// 3. Oversized X-Gofastr-Styles header (byte limit only: 200 tokens <= 512,
	//    10,200 bytes > 8,192) is safely ignored.
	req3 := httptest.NewRequest("GET", "/dest", nil)
	req3.Header.Set("X-Gofastr-Navigate", "1")
	req3.Header.Set("X-Gofastr-Markup", "2")
	req3.Header.Set("X-Gofastr-Styles", strings.Repeat(strings.Repeat("a", 50)+",", 200))
	rec3 := httptest.NewRecorder()
	host.ServeHTTP(rec3, req3)
	if got := rec3.Header().Get("X-Gofastr-CSS"); got != "" {
		t.Fatalf("oversized X-Gofastr-Styles (>8 KiB, <=512 names) must be ignored, got X-Gofastr-CSS=%q", got)
	}

	// 4. Independent name-count limit: 512 tokens below byte limit accepted, 513 rejected.
	req4 := httptest.NewRequest("GET", "/dest", nil)
	req4.Header.Set("X-Gofastr-Navigate", "1")
	req4.Header.Set("X-Gofastr-Markup", "2")
	req4.Header.Set("X-Gofastr-Styles", strings.Repeat("a,", 512))
	rec4 := httptest.NewRecorder()
	host.ServeHTTP(rec4, req4)
	if got := rec4.Header().Get("X-Gofastr-CSS"); got == "" {
		t.Fatalf("512 tokens under byte limit must be accepted, got empty X-Gofastr-CSS")
	}

	req5 := httptest.NewRequest("GET", "/dest", nil)
	req5.Header.Set("X-Gofastr-Navigate", "1")
	req5.Header.Set("X-Gofastr-Markup", "2")
	req5.Header.Set("X-Gofastr-Styles", strings.Repeat("a,", 513))
	rec5 := httptest.NewRecorder()
	host.ServeHTTP(rec5, req5)
	if got := rec5.Header().Get("X-Gofastr-CSS"); got != "" {
		t.Fatalf("513 tokens under byte limit must be rejected, got X-Gofastr-CSS=%q", got)
	}
}

func TestStrictCompBundleRejectsUnknownOrRelativeURLSheets(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterStyle("strict-a", func(style.Theme) string { return `.sa { color: red; }` })
	registry.RegisterStyle("strict-b", func(style.Theme) string { return `.sb { color: blue; }` })
	registry.RegisterStyle("strict-rel", func(style.Theme) string { return `.sr { background: url(../icons/a.png); }` })

	a := app.NewApp("StrictBundle")
	a.RegisterScreen(app.NewScreen("/", &rawHTMLComp{html: `<p>ok</p>`}).WithTitle("Home"), nil)
	host := New(a)

	// All known, relative-URL-free -> 200.
	recOK := httptest.NewRecorder()
	host.ServeHTTP(recOK, httptest.NewRequest("GET", "/__gofastr/comp-bundle.css?names=strict-a,strict-b&strict=1", nil))
	if recOK.Code != http.StatusOK || !strings.Contains(recOK.Body.String(), ".sa") || !strings.Contains(recOK.Body.String(), ".sb") {
		t.Fatalf("strict=1 with known clean sheets = %d %q, want 200 with both sheets", recOK.Code, recOK.Body.String())
	}

	// Partial unknown name -> 404 under strict=1 so client falls back to per-sheet links.
	recUnknown := httptest.NewRecorder()
	host.ServeHTTP(recUnknown, httptest.NewRequest("GET", "/__gofastr/comp-bundle.css?names=strict-a,missing-in-build&strict=1", nil))
	if recUnknown.Code != http.StatusNotFound {
		t.Fatalf("strict=1 with unknown name = %d, want 404", recUnknown.Code)
	}

	// Relative URL sheet -> 404 under strict=1 so client loads individual /__gofastr/comp/<name>.css.
	recRel := httptest.NewRecorder()
	host.ServeHTTP(recRel, httptest.NewRequest("GET", "/__gofastr/comp-bundle.css?names=strict-a,strict-rel&strict=1", nil))
	if recRel.Code != http.StatusNotFound {
		t.Fatalf("strict=1 with relative-URL sheet = %d, want 404", recRel.Code)
	}
}

func TestFavicon204IsCached(t *testing.T) {
	a := app.NewApp("FavCache")
	a.RegisterScreen(app.NewScreen("/", &rawHTMLComp{html: `<p>ok</p>`}).WithTitle("Home"), nil)
	host := New(a)

	rec := httptest.NewRecorder()
	host.ServeHTTP(rec, httptest.NewRequest("GET", "/favicon.ico", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "private") || !strings.Contains(cc, "max-age=") {
		t.Fatalf("/favicon.ico 204 Cache-Control = %q, want private with max-age=", cc)
	}

	// A static favicon.ico registered via SetStaticFS must still be served
	// instead of being shadowed by the cached 204 fallback.
	hostWithStatic := New(a)
	hostWithStatic.SetStaticFS(fstest.MapFS{"favicon.ico": &fstest.MapFile{Data: []byte("ICO")}})
	recStatic := httptest.NewRecorder()
	hostWithStatic.ServeHTTP(recStatic, httptest.NewRequest("GET", "/favicon.ico", nil))
	if recStatic.Code != http.StatusOK || recStatic.Body.String() != "ICO" {
		t.Fatalf("static /favicon.ico = %d %q, want 200 \"ICO\"", recStatic.Code, recStatic.Body.String())
	}
}

func newInlineCSSTestServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	registry.IsolateForTest(t)
	registry.RegisterStyle("home-kit", func(style.Theme) string { return `.home-box { color: rgb(11, 22, 33); }` })
	registry.RegisterStyle("dest-kit-1", func(style.Theme) string {
		return `.d1 { color: rgb(12, 34, 56); } .app-override { color: rgb(255, 0, 0); }`
	})
	registry.RegisterStyle("dest-kit-2", func(style.Theme) string {
		return `.d2::after { content: "→ 🔒"; } .d2 { background-color: rgb(20, 40, 60); }`
	})
	registry.RegisterStyle("dest-kit-3", func(style.Theme) string {
		return `.d3 { border-top: 3px solid rgb(70, 80, 90); }`
	})

	a := app.NewApp("InlineCSSE2E")
	layout := app.NewLayout("shell", app.LayoutSpec{
		Areas: []app.AreaSpec{{Name: "crumb"}},
	}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(
			render.Raw(`<nav><a id="go-dest" href="/dest">Dest</a> <a id="go-inj" href="/inj">Inj</a></nav>`),
			l.RouteArea("crumb", func(_ context.Context, m app.Match) render.HTML {
				return render.Raw(`<span id="crumb">` + m.Path() + `</span>`)
			}),
			l.Primary(),
		)
	})
	a.SetDefaultLayout(layout)
	a.RegisterScreen(app.NewScreen("/", &rawHTMLComp{
		html: `<div id="home" data-cui-comp="home-kit" class="home-box">Home</div>`,
	}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/dest", &rawHTMLComp{
		html: `<div id="d1" data-cui-comp="dest-kit-1" class="d1">One</div>` +
			`<div id="ov" data-cui-comp="dest-kit-1" class="app-override">Override</div>` +
			`<div id="d2" data-cui-comp="dest-kit-2" class="d2">Two</div>` +
			`<div id="d3" data-cui-comp="dest-kit-3" class="d3">Three</div>`,
	}).WithTitle("Dest"), nil)
	// Red-probe screen simulating an HTML-injection payload attempting to forge CSS.
	a.RegisterScreen(app.NewScreen("/inj", &rawHTMLComp{
		html: `<template data-cui-css="evil">body { background-color: rgb(255, 0, 0) !important; }</template>` +
			`<style>body { background-color: rgb(255, 0, 0) !important; }</style>` +
			`<div id="inj-done" data-cui-comp="dest-kit-1" class="d1">Injected</div>`,
	}).WithTitle("Inj"), nil)

	host := New(a, WithCustomCSS(`@layer gofastr-app { .app-override { color: rgb(0, 128, 0); } }`))

	var mu sync.Mutex
	var cssReqs []string
	handler := middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__gofastr/comp") {
			mu.Lock()
			cssReqs = append(cssReqs, r.URL.RequestURI())
			mu.Unlock()
		}
		host.ServeHTTP(w, r)
	}))
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := make([]string, len(cssReqs))
		copy(out, cssReqs)
		return out
	}
}

func TestPartialInlineCSS_BrowserStrictCSPZeroRequestsAndCascade(t *testing.T) {
	srv, getCSSReqs := newInlineCSSTestServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))

	chromedptest.MustDof(t, ctx, "load home",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID("home")),
	)
	// Arm CSP violation recorder before navigating.
	chromedptest.MustDof(t, ctx, "arm csp listener", chromedp.Evaluate[chromedp.Void](`(() => {
		window.__cspViolations = [];
		document.addEventListener('securitypolicyviolation', (e) => {
			window.__cspViolations.push(e.violatedDirective + ':' + e.blockedURI);
		});
	})()`))
	beforeCSS := len(getCSSReqs())

	chromedptest.MustDof(t, ctx, "nav to dest",
		chromedp.Click(chromedp.ID("go-dest")),
		chromedp.WaitVisible(chromedp.ID("d3")),
	)

	// 1. Zero post-navigation CSS requests.
	afterCSS := getCSSReqs()[beforeCSS:]
	if len(afterCSS) != 0 {
		t.Fatalf("expected 0 post-nav CSS requests with C2 adoption, got %v", afterCSS)
	}

	// 2. Zero strict-CSP violations.
	var violations []string
	chromedptest.MustDof(t, ctx, "read csp", chromedptest.EvalInto(`window.__cspViolations`, &violations))
	if len(violations) != 0 {
		t.Fatalf("strict CSP violations during partial CSS adoption: %v", violations)
	}

	// 3. Adopted kit CSS applied AND #cui-app-css (@layer gofastr-app) still won cascade tie.
	var colors map[string]string
	chromedptest.MustDof(t, ctx, "read computed styles", chromedptest.EvalInto(`({
		d1: getComputedStyle(document.getElementById('d1')).color,
		d2bg: getComputedStyle(document.getElementById('d2')).backgroundColor,
		d3b: getComputedStyle(document.getElementById('d3')).borderTopColor,
		ov: getComputedStyle(document.getElementById('ov')).color,
	})`, &colors))
	if colors["d1"] != "rgb(12, 34, 56)" {
		t.Errorf("d1 color = %q, want rgb(12, 34, 56)", colors["d1"])
	}
	if colors["d2bg"] != "rgb(20, 40, 60)" {
		t.Errorf("d2 background = %q, want rgb(20, 40, 60)", colors["d2bg"])
	}
	if colors["d3b"] != "rgb(70, 80, 90)" {
		t.Errorf("d3 border = %q, want rgb(70, 80, 90)", colors["d3b"])
	}
	if colors["ov"] != "rgb(0, 128, 0)" {
		t.Errorf("app-override color = %q, want rgb(0, 128, 0) (#cui-app-css must beat adopted @layer gofastr-kit)", colors["ov"])
	}
}

func TestPartialInlineCSS_HTMLInjectionCannotForgeAdoptedCSS(t *testing.T) {
	srv, _ := newInlineCSSTestServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))

	chromedptest.MustDof(t, ctx, "load home",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID("home")),
	)
	chromedptest.MustDof(t, ctx, "nav to inj",
		chromedp.Click(chromedp.ID("go-inj")),
		chromedp.WaitVisible(chromedp.ID("inj-done")),
	)

	var bg, d1 string
	chromedptest.MustDof(t, ctx, "read styles",
		chromedptest.EvalInto(`getComputedStyle(document.body).backgroundColor`, &bg),
		chromedptest.EvalInto(`getComputedStyle(document.getElementById('inj-done')).color`, &d1),
	)
	if bg == "rgb(255, 0, 0)" {
		t.Fatal("SECURITY: HTML-injected CSS carrier/style applied red background to document.body")
	}
	if d1 != "rgb(12, 34, 56)" {
		t.Errorf("legitimate server-framed dest-kit-1 failed to apply: got %q", d1)
	}
}

func TestPartialInlineCSS_FallbackToSingleBundleLink(t *testing.T) {
	srv, getCSSReqs := newInlineCSSTestServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))

	chromedptest.MustDof(t, ctx, "load home",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID("home")),
	)
	// Simulate an older browser without CSSStyleSheet.prototype.replaceSync.
	chromedptest.MustDof(t, ctx, "disable replaceSync", chromedp.Evaluate[chromedp.Void](`(() => {
		delete CSSStyleSheet.prototype.replaceSync;
	})()`))
	beforeCSS := len(getCSSReqs())

	chromedptest.MustDof(t, ctx, "nav to dest",
		chromedp.Click(chromedp.ID("go-dest")),
		chromedp.WaitVisible(chromedp.ID("d3")),
	)

	afterCSS := getCSSReqs()[beforeCSS:]
	if len(afterCSS) != 1 || !strings.HasPrefix(afterCSS[0], "/__gofastr/comp-bundle.css?names=") {
		t.Fatalf("Option A fallback expected exactly 1 /__gofastr/comp-bundle.css request for 3 missing sheets, got %v", afterCSS)
	}

	var d1, d2bg, ov string
	chromedptest.MustDof(t, ctx, "read fallback computed styles",
		chromedptest.EvalInto(`getComputedStyle(document.getElementById('d1')).color`, &d1),
		chromedptest.EvalInto(`getComputedStyle(document.getElementById('d2')).backgroundColor`, &d2bg),
		chromedptest.EvalInto(`getComputedStyle(document.getElementById('ov')).color`, &ov),
	)
	if d1 != "rgb(12, 34, 56)" || d2bg != "rgb(20, 40, 60)" || ov != "rgb(0, 128, 0)" {
		t.Fatalf("Option A fallback styles mismatch: d1=%q d2bg=%q ov=%q", d1, d2bg, ov)
	}
}

// TestPartialInlineCSS_PlainNavSlicesCSSPrefix exercises the plain nav.js swap
// path (no RouteArea/outlet, so envelope.js is not used) and proves that
// _adoptPartialCSS slices off the framed CSS prefix before HTML swap rather
// than leaking raw "@layer …" text into the rendered DOM.
func TestPartialInlineCSS_PlainNavSlicesCSSPrefix(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterStyle("plain-home", func(style.Theme) string { return `.ph { color: rgb(11, 22, 33); }` })
	registry.RegisterStyle("plain-dest", func(style.Theme) string { return `.pd { color: rgb(12, 34, 56); }` })

	a := app.NewApp("PlainNavInlineCSS")
	a.RegisterScreen(app.NewScreen("/", &rawHTMLComp{
		html: `<div id="home" data-cui-comp="plain-home" class="ph"><a id="go-dest" href="/dest">Go</a></div>`,
	}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/dest", &rawHTMLComp{
		html: `<div id="dest" data-cui-comp="plain-dest" class="pd">Destination</div>`,
	}).WithTitle("Dest"), nil)
	host := New(a)

	var mu sync.Mutex
	var cssReqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__gofastr/comp") {
			mu.Lock()
			cssReqs = append(cssReqs, r.URL.RequestURI())
			mu.Unlock()
		}
		host.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	chromedptest.MustDof(t, ctx, "load home",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID("home")),
	)
	mu.Lock()
	beforeCSS := len(cssReqs)
	mu.Unlock()

	chromedptest.MustDof(t, ctx, "click nav to dest",
		chromedp.Click(chromedp.ID("go-dest")),
		chromedp.WaitVisible(chromedp.ID("dest")),
	)

	mu.Lock()
	afterCSS := append([]string(nil), cssReqs[beforeCSS:]...)
	mu.Unlock()
	if len(afterCSS) != 0 {
		t.Fatalf("plain nav expected 0 CSS requests, got %v", afterCSS)
	}

	var result struct {
		Adopted int    `json:"adopted"`
		Color   string `json:"color"`
		Text    string `json:"text"`
	}
	chromedptest.MustDof(t, ctx, "inspect plain nav result", chromedptest.EvalInto(`({
		adopted: document.adoptedStyleSheets.length,
		color: getComputedStyle(document.getElementById('dest')).color,
		text: document.body.textContent,
	})`, &result))
	if result.Adopted == 0 {
		t.Fatalf("expected document.adoptedStyleSheets.length > 0, got 0")
	}
	if result.Color != "rgb(12, 34, 56)" {
		t.Fatalf("dest color = %q, want rgb(12, 34, 56)", result.Color)
	}
	if strings.Contains(result.Text, "@layer") || strings.Contains(result.Text, ".pd") {
		t.Fatalf("framed CSS prefix leaked into document.body.textContent: %q", result.Text)
	}
}

func TestPartialThemeHashUnknownAndRegisteredVariant(t *testing.T) {
	a := app.NewApp("ThemeVariantHash")
	a.RegisterScreen(app.NewScreen("/", &rawHTMLComp{html: `<p>ok</p>`}).WithTitle("Home"), nil)
	host := New(a)

	activeTheme, activeHash := host.activeThemeHash()

	// Unknown ?t= (e.g. a normal page query param) must fall back to the active
	// theme and hash rather than hashing the zero style.Theme{}.
	gotTheme, gotHash := host.partialThemeHash(httptest.NewRequest("GET", "/search?t=books", nil))
	if gotHash != activeHash || gotTheme.Colors.Primary.Value != activeTheme.Colors.Primary.Value {
		t.Fatalf("unknown ?t=books returned hash=%q primary=%q, want active hash=%q primary=%q",
			gotHash, gotTheme.Colors.Primary.Value, activeHash, activeTheme.Colors.Primary.Value)
	}

	// Registered theme variant ?t=<key> must resolve to that variant's theme and hash.
	variant := style.DefaultTheme()
	variant.Colors.Primary.Value = "#0f766e"
	key := host.RegisterThemeVariant(variant)
	t.Cleanup(func() { host.ReleaseThemeVariant(key) })

	varTheme, varHash := host.partialThemeHash(httptest.NewRequest("GET", "/search?t="+key, nil))
	if varHash != style.ThemeHash(variant) || varTheme.Colors.Primary.Value != "#0f766e" {
		t.Fatalf("registered ?t=%s returned hash=%q primary=%q, want variant hash=%q primary=#0f766e",
			key, varHash, varTheme.Colors.Primary.Value, style.ThemeHash(variant))
	}
}
