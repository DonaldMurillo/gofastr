package uihost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf16"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

type textComp struct{ tag string }

func (t *textComp) Render() render.HTML {
	return render.HTML(`<div data-text="` + t.tag + `">` + t.tag + `</div>`)
}

// --- Embed E2E helpers ---

func tallRows(prefix string) render.HTML {
	var b strings.Builder
	b.WriteString(prefix)
	for i := range 40 {
		fmt.Fprintf(&b, "<p>row %d</p>", i)
	}
	return render.HTML(b.String())
}

func newE2EEmbedHost(t *testing.T, name, route, surface, origin string, comp component.Component) (*fembed.Host, *UIHost) {
	t.Helper()
	a := app.NewApp(name)
	a.SetDefaultLayout(headerLayout("main", &testHeaderComp{}))
	scr := app.NewScreen(route, comp).WithTitle("Reports")
	a.RegisterScreen(scr, app.EmbedLayout())
	eh, err := fembed.New(fembed.Config{
		Surfaces:  []fembed.Surface{{Name: surface, Screen: scr, Origins: []string{origin}}},
		BurnStore: fembed.NewMemoryBurnStore(),
		Resolve:   func(_ context.Context, subject string) (any, error) { return subject, nil },
	})
	if err != nil {
		t.Fatalf("embed.New: %v", err)
	}
	eh.SetKeys([]byte("nonce-key-nonce-key-nonce-key-32"), []byte("grant-key-grant-key-grant-key-32"))
	return eh, New(a, WithEmbed(eh))
}

func mintE2ENonce(t *testing.T, eh *fembed.Host, surface, origin string) string {
	t.Helper()
	n, err := eh.MintNonce(context.Background(), surface, "user-7", origin, nil)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	return n
}

func embedCustomerPage(appURL, nonce *string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><title>customer</title></head><body>
<h1 id="host-page">Acme</h1><div id="reports"></div>
<script>window.__embedEvents=[];window.addEventListener('message',e=>{if(e.data&&e.data.proto==='gofastr-embed/1')window.__embedEvents.push(e.data.type);});</script>
<script src="%s/__gofastr/embed.js" data-surface="reports" data-token="%s" data-target="#reports"></script></body></html>`, *appURL, *nonce)
	})
	return mux
}

// --- Cross-origin embed, new-tab & dynamic-path E2E ---

type embedHits struct {
	exchange, content, grantedContent atomic.Int32
	poll, grantedPoll                 atomic.Int32
}

func (h *embedHits) count(ds http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		granted := r.Header.Get(embedGrantHeader) != ""
		switch {
		case r.URL.Path == "/__gofastr/embed-exchange":
			h.exchange.Add(1)
		case strings.HasSuffix(r.URL.Path, "/content"):
			h.content.Add(1)
			if granted {
				h.grantedContent.Add(1)
			}
		case r.URL.Path == "/polled":
			h.poll.Add(1)
			if granted {
				h.grantedPoll.Add(1)
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<span>polled</span>"))
			return
		}
		ds.ServeHTTP(w, r)
	})
}

func TestEmbedEndToEndInABrowser(t *testing.T) {
	skipShortBrowser(t)
	var hits embedHits
	var appURL, nonce string
	customer := e2eServer(t, embedCustomerPage(&appURL, &nonce))

	tallComp := fnComp(func(ctx context.Context) render.HTML {
		viewer := "anonymous"
		if u, ok := handler.GetUser(ctx); ok {
			if s, ok := u.(string); ok {
				viewer = s
			}
		}
		return tallRows(`<p id="viewer">viewer:` + viewer + `</p><div data-cui-poll="5s" data-cui-poll-src="/polled">waiting</div>`)
	})
	eh, ds := newE2EEmbedHost(t, "Embed E2E", "/reports", "reports", customer.URL, tallComp)
	appURL = e2eServer(t, hits.count(ds)).URL
	nonce = mintE2ENonce(t, eh, "reports", customer.URL)

	ctx := chromedptest.Context(t)
	var frameCount int
	var height float64
	var events []string
	chromedptest.MustDof(t, ctx, "embed load",
		chromedp.Navigate(customer.URL+"/"), chromedp.WaitVisible(chromedp.ID(`host-page`)),
		e2ePoll(`(() => { const f = document.querySelector('#reports iframe'); return !!f && f.getBoundingClientRect().height > 0 && f.getAttribute('style').indexOf('height: 150px') < 0; })()`, 15*time.Second),
		chromedptest.EvalInto(`document.querySelectorAll('#reports iframe').length`, &frameCount),
		chromedptest.EvalInto(`document.querySelector('#reports iframe').getBoundingClientRect().height`, &height),
		chromedptest.EvalInto(`window.__embedEvents`, &events))
	wantEqual(t, frameCount, 1, "frame count")
	if height <= 200 {
		t.Errorf("frame height = %.0f, want > 200", height)
	}
	if slices.Contains(events, "error") {
		t.Fatalf("frame reported error: %v", events)
	}
	wantEqual(t, hits.exchange.Load(), int32(1), "exchange hits")
	wantEqual(t, hits.content.Load(), int32(1), "content hits")
	wantEqual(t, hits.grantedContent.Load(), int32(1), "granted content hits")

	chromedptest.MustDof(t, ctx, "poll window", chromedp.Sleep(7*time.Second))
	polls := hits.poll.Load()
	if polls == 0 {
		t.Fatal("poll island never fired inside frame")
	}
	wantEqual(t, hits.grantedPoll.Load(), polls, "granted poll hits")
}

func TestEmbedRefusesToRenderUnframed(t *testing.T) {
	skipShortBrowser(t)
	srv := e2eServer(t, newEmbedFixture(t).host)
	var state string
	chromedptest.MustDo(t, chromedptest.Context(t),
		chromedp.Navigate(srv.URL+"/__gofastr/embed/reports"),
		e2ePoll(`document.getElementById('gofastr-embed-root').getAttribute('data-cui-embed-state') === 'error'`, 10*time.Second),
		chromedptest.EvalInto(`document.getElementById('gofastr-embed-root').getAttribute('data-cui-embed-state')`, &state))
	wantEqual(t, state, "error", "unframed embed state")
}

func TestEmbedNewTabLinkReportsNoError(t *testing.T) {
	skipShortBrowser(t)
	var openedHits atomic.Int32
	var appURL, nonce string
	customer := e2eServer(t, embedCustomerPage(&appURL, &nonce))

	var linkHref string
	eh, ds := newE2EEmbedHost(t, "Embed new tab", "/reports", "reports", customer.URL,
		fnComp(func(context.Context) render.HTML {
			return tallRows(`<a id="full" href="` + linkHref + `" target="_blank"><h1>View the full report</h1></a>`)
		}))
	appSrv := e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/opened" {
			openedHits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<!doctype html><title>opened</title><p>opened</p>"))
			return
		}
		ds.ServeHTTP(w, r)
	}))
	appURL, linkHref = appSrv.URL, appSrv.URL+"/opened"
	nonce = mintE2ENonce(t, eh, "reports", customer.URL)

	ctx := chromedptest.Context(t)
	var x, y float64
	chromedptest.MustDo(t, ctx, chromedp.Navigate(customer.URL+"/"),
		e2ePoll(`(() => { const f = document.querySelector('#reports iframe'); return !!f && f.getAttribute('style').indexOf('height: 150px') < 0; })()`, 15*time.Second),
		chromedptest.EvalInto(`document.querySelector('#reports iframe').getBoundingClientRect().left + 60`, &x),
		chromedptest.EvalInto(`document.querySelector('#reports iframe').getBoundingClientRect().top + 45`, &y))
	chromedptest.MustDo(t, ctx, chromedp.MouseClickXY(x, y))
	for deadline := time.Now().Add(10 * time.Second); openedHits.Load() == 0 && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
	}
	if openedHits.Load() == 0 {
		t.Fatalf("new-tab link never opened (click at %.0f,%.0f; events %v)", x, y, e2eEval[[]string](t, ctx, `window.__embedEvents`))
	}
	var events []string
	chromedptest.MustDo(t, ctx, chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`window.__embedEvents`, &events))
	if slices.Contains(events, "error") {
		t.Fatalf("allowed new-tab link reported error: %v", events)
	}
}

type tallParamComp struct{ value string }

func (c *tallParamComp) SetParams(p map[string]string) { c.value = p["p"] }
func (c *tallParamComp) Render() render.HTML {
	return tallRows("<p>p:" + stdhtml.EscapeString(c.value) + "</p>")
}

func TestEmbedDynamicPathInABrowser(t *testing.T) {
	skipShortBrowser(t)
	const file = "notes #1?.txt"
	var appURL, snippetNonce, mountNonce string
	customer := e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><title>customer</title></head><body>
<h1 id="host-page">Acme</h1><div id="snippet"></div><div style="height:3000px"></div><div id="mounted"></div>
<script src="%[1]s/__gofastr/embed.js" data-surface="files" data-path="/files/a/%[3]s" data-token="%[2]s" data-target="#snippet"></script>
<script>GoFastrEmbed.mount({surface: 'files', path: %[5]q, token: %[4]q, target: '#mounted'});</script></body></html>`,
			appURL, snippetNonce, file, mountNonce, "/files/b/"+file)
	}))
	eh, ds := newE2EEmbedHost(t, "Embed Params E2E", "/files/{p...}", "files", customer.URL, &tallParamComp{})

	var mu sync.Mutex
	var contentPaths []string
	appURL = e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/content") {
			mu.Lock()
			contentPaths = append(contentPaths, r.URL.Query().Get("path"))
			mu.Unlock()
		}
		ds.ServeHTTP(w, r)
	})).URL
	snippetNonce, mountNonce = mintE2ENonce(t, eh, "files", customer.URL), mintE2ENonce(t, eh, "files", customer.URL)

	var srcs []string
	chromedptest.MustDo(t, chromedptest.Context(t),
		chromedp.Navigate(customer.URL+"/"), chromedp.WaitVisible(chromedp.ID(`host-page`)),
		e2ePoll(`[...document.querySelectorAll('iframe')].filter(f => f.getBoundingClientRect().height > 200).length === 2`, 15*time.Second),
		chromedptest.EvalInto(`[...document.querySelectorAll('iframe')].map(f => new URL(f.src).pathname)`, &srcs))
	const enc = "notes%20%231%3F.txt"
	want := map[string]bool{"/__gofastr/embed/files/files/a/" + enc: true, "/__gofastr/embed/files/files/b/" + enc: true}
	for _, s := range srcs {
		if !want[s] {
			t.Errorf("unexpected frame src %q", s)
		}
		delete(want, s)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range []string{"/files/a/" + enc, "/files/b/" + enc} {
		if !slices.Contains(contentPaths, p) {
			t.Errorf("no content request for ?path=%s; got %q", p, contentPaths)
		}
	}
}

// --- Partial inline CSS framing, bundle strictness & browser adoption ---

func TestPartialInlineCSS_FramingDeltaAndExclusions(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterStyle("kit-a", func(style.Theme) string { return `.kit-a { color: rgb(10, 20, 30); }` })
	registry.RegisterStyle("kit-b", func(style.Theme) string {
		return `.kit-b::after { content: "→ 🔒"; } .kit-b { color: rgb(40, 50, 60); }`
	})
	registry.RegisterStyle("kit-rel", func(style.Theme) string { return `.kit-rel { background-image: url(./sprite.png); }` })
	owned := ownstyle.Must("owned-excl", ownstyle.KindScoped, `.owned-x { color: rgb(0, 128, 0); }`)

	a := app.NewApp("InlineCSS")
	a.RegisterScreen(app.NewScreen("/", htmlComp(`<div data-cui-comp="kit-a">a</div>`)).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/dest", htmlComp(`<div data-cui-comp="kit-a">a</div><div data-cui-comp="kit-b">b</div><div data-cui-comp="kit-rel">rel</div>`+string(owned.Scope(`<div class="owned-x">own</div>`)))).WithTitle("Dest"), nil)
	host := New(a)

	rec := get(host, "/dest", "X-Gofastr-Navigate", "1", "X-Gofastr-Markup", "2")
	wantHeader(t, rec, "X-Gofastr-CSS", "")
	if !strings.HasPrefix(rec.Body.String(), "<") {
		t.Fatalf("without opt-in, body should start with HTML: %q", truncate(rec.Body.String(), 40))
	}

	rec2 := get(host, "/dest", "X-Gofastr-Navigate", "1", "X-Gofastr-Markup", "2", "X-Gofastr-Styles", "kit-a")
	parts := strings.SplitN(rec2.Header().Get("X-Gofastr-CSS"), "; names=", 2)
	if len(parts) != 2 || parts[1] != "kit-b" {
		t.Fatalf("X-Gofastr-CSS = %q, want names=kit-b", rec2.Header().Get("X-Gofastr-CSS"))
	}
	nUTF16, err := strconv.Atoi(parts[0])
	u16 := utf16.Encode([]rune(rec2.Body.String()))
	if err != nil || nUTF16 <= 0 || nUTF16 >= len(u16) {
		t.Fatalf("invalid UTF-16 prefix %d (len %d)", nUTF16, len(u16))
	}
	cssPart, htmlPart := string(utf16.Decode(u16[:nUTF16])), string(utf16.Decode(u16[nUTF16:]))
	wantContains(t, cssPart, "@layer gofastr-kit", "🔒")
	if !strings.HasPrefix(htmlPart, "<") {
		t.Fatalf("HTML after UTF-16 slice corrupted: %q", truncate(htmlPart, 60))
	}
	wantContains(t, htmlPart, `<div data-cui-comp="kit-a">`)

	wantHeader(t, get(host, "/dest", "X-Gofastr-Navigate", "1", "X-Gofastr-Markup", "2", "X-Gofastr-Styles", strings.Repeat(strings.Repeat("a", 50)+",", 200)), "X-Gofastr-CSS", "")
	if get(host, "/dest", "X-Gofastr-Navigate", "1", "X-Gofastr-Markup", "2", "X-Gofastr-Styles", strings.Repeat("a,", 512)).Header().Get("X-Gofastr-CSS") == "" {
		t.Fatal("512 tokens under byte limit must be accepted")
	}
	wantHeader(t, get(host, "/dest", "X-Gofastr-Navigate", "1", "X-Gofastr-Markup", "2", "X-Gofastr-Styles", strings.Repeat("a,", 513)), "X-Gofastr-CSS", "")
}

func TestStrictCompBundleRejectsUnknownOrRelativeURLSheets(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterStyle("strict-a", func(style.Theme) string { return `.sa { color: red; }` })
	registry.RegisterStyle("strict-b", func(style.Theme) string { return `.sb { color: blue; }` })
	registry.RegisterStyle("strict-rel", func(style.Theme) string { return `.sr { background: url(../icons/a.png); }` })
	host := newTestHost(map[string]component.Component{"/": htmlComp(`<p>ok</p>`)})

	wantContains(t, getOK(t, host, "/__gofastr/comp-bundle.css?names=strict-a,strict-b&strict=1"), ".sa", ".sb")
	wantStatus(t, get(host, "/__gofastr/comp-bundle.css?names=strict-a,missing-in-build&strict=1"), http.StatusNotFound)
	wantStatus(t, get(host, "/__gofastr/comp-bundle.css?names=strict-a,strict-rel&strict=1"), http.StatusNotFound)
}

func TestFavicon204IsCached(t *testing.T) {
	a := app.NewApp("FavCache")
	a.RegisterScreen(app.NewScreen("/", htmlComp(`<p>ok</p>`)).WithTitle("Home"), nil)
	rec := get(New(a), "/favicon.ico")
	wantStatus(t, rec, http.StatusNoContent)
	wantHeaderContains(t, rec, "Cache-Control", "private")
	wantHeaderContains(t, rec, "Cache-Control", "max-age=")

	withStatic := New(a)
	withStatic.SetStaticFS(fstest.MapFS{"favicon.ico": &fstest.MapFile{Data: []byte("ICO")}})
	wantEqual(t, getOK(t, withStatic, "/favicon.ico"), "ICO", "static favicon")
}

func trackCompCSSServer(t *testing.T, h http.Handler) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var reqs []string
	srv := e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__gofastr/comp") {
			mu.Lock()
			reqs = append(reqs, r.URL.RequestURI())
			mu.Unlock()
		}
		h.ServeHTTP(w, r)
	}))
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), reqs...)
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
	registry.RegisterStyle("dest-kit-3", func(style.Theme) string { return `.d3 { border-top: 3px solid rgb(70, 80, 90); }` })

	a := app.NewApp("InlineCSSE2E")
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Areas: []app.AreaSpec{{Name: "crumb"}}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(
				render.Raw(`<nav><a id="go-dest" href="/dest">Dest</a> <a id="go-inj" href="/inj">Inj</a></nav>`),
				l.RouteArea("crumb", func(_ context.Context, m app.Match) render.HTML {
					return render.Raw(`<span id="crumb">` + m.Path() + `</span>`)
				}),
				l.Primary(),
			)
		}))
	a.RegisterScreen(app.NewScreen("/", htmlComp(`<div id="home" data-cui-comp="home-kit" class="home-box">Home</div>`)).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/dest", htmlComp(`<div id="d1" data-cui-comp="dest-kit-1" class="d1">One</div><div id="ov" data-cui-comp="dest-kit-1" class="app-override">Override</div><div id="d2" data-cui-comp="dest-kit-2" class="d2">Two</div><div id="d3" data-cui-comp="dest-kit-3" class="d3">Three</div>`)).WithTitle("Dest"), nil)
	a.RegisterScreen(app.NewScreen("/inj", htmlComp(`<template data-cui-css="evil">body { background-color: rgb(255, 0, 0) !important; }</template><style>body { background-color: rgb(255, 0, 0) !important; }</style><div id="inj-done" data-cui-comp="dest-kit-1" class="d1">Injected</div>`)).WithTitle("Inj"), nil)

	host := New(a, WithCustomCSS(`@layer gofastr-app { .app-override { color: rgb(0, 128, 0); } }`))
	return trackCompCSSServer(t, middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(host))
}

func TestPartialInlineCSS_BrowserStrictCSPZeroRequestsAndCascade(t *testing.T) {
	srv, getCSSReqs := newInlineCSSTestServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	chromedptest.MustDof(t, ctx, "load home", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("home")),
		chromedp.Evaluate[chromedp.Void](`window.__cspViolations=[];document.addEventListener('securitypolicyviolation',e=>window.__cspViolations.push(e.violatedDirective+':'+e.blockedURI));`))
	before := len(getCSSReqs())
	chromedptest.MustDof(t, ctx, "nav to dest", chromedp.Click(chromedp.ID("go-dest")), chromedp.WaitVisible(chromedp.ID("d3")))

	wantEqual(t, len(getCSSReqs()[before:]), 0, "post-nav CSS requests")
	wantEqual(t, len(e2eEval[[]string](t, ctx, `window.__cspViolations`)), 0, "CSP violations")
	colors := e2eEval[map[string]string](t, ctx, `({d1: getComputedStyle(document.getElementById('d1')).color, d2bg: getComputedStyle(document.getElementById('d2')).backgroundColor, d3b: getComputedStyle(document.getElementById('d3')).borderTopColor, ov: getComputedStyle(document.getElementById('ov')).color})`)
	wantEqual(t, colors["d1"], "rgb(12, 34, 56)", "d1 color")
	wantEqual(t, colors["d2bg"], "rgb(20, 40, 60)", "d2 bg")
	wantEqual(t, colors["d3b"], "rgb(70, 80, 90)", "d3 border")
	wantEqual(t, colors["ov"], "rgb(0, 128, 0)", "app-override color")
}

func TestPartialInlineCSS_HTMLInjectionCannotForgeAdoptedCSS(t *testing.T) {
	srv, _ := newInlineCSSTestServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	var bg, d1 string
	chromedptest.MustDof(t, ctx, "nav to inj",
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("home")),
		chromedp.Click(chromedp.ID("go-inj")), chromedp.WaitVisible(chromedp.ID("inj-done")),
		chromedptest.EvalInto(`getComputedStyle(document.body).backgroundColor`, &bg),
		chromedptest.EvalInto(`getComputedStyle(document.getElementById('inj-done')).color`, &d1))
	if bg == "rgb(255, 0, 0)" {
		t.Fatal("SECURITY: injected CSS applied red background")
	}
	wantEqual(t, d1, "rgb(12, 34, 56)", "server-framed dest-kit-1")
}

func TestPartialInlineCSS_FallbackToSingleBundleLink(t *testing.T) {
	srv, getCSSReqs := newInlineCSSTestServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	chromedptest.MustDof(t, ctx, "disable replaceSync", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("home")),
		chromedp.Evaluate[chromedp.Void](`delete CSSStyleSheet.prototype.replaceSync;`))
	before := len(getCSSReqs())
	var d1, d2bg, ov string
	chromedptest.MustDof(t, ctx, "nav fallback", chromedp.Click(chromedp.ID("go-dest")), chromedp.WaitVisible(chromedp.ID("d3")),
		chromedptest.EvalInto(`getComputedStyle(document.getElementById('d1')).color`, &d1),
		chromedptest.EvalInto(`getComputedStyle(document.getElementById('d2')).backgroundColor`, &d2bg),
		chromedptest.EvalInto(`getComputedStyle(document.getElementById('ov')).color`, &ov))
	after := getCSSReqs()[before:]
	if len(after) != 1 || !strings.HasPrefix(after[0], "/__gofastr/comp-bundle.css?names=") {
		t.Fatalf("fallback expected 1 bundle request, got %v", after)
	}
	wantEqual(t, d1, "rgb(12, 34, 56)", "d1")
	wantEqual(t, d2bg, "rgb(20, 40, 60)", "d2bg")
	wantEqual(t, ov, "rgb(0, 128, 0)", "ov")
}

func TestPartialInlineCSS_PlainNavSlicesCSSPrefix(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterStyle("plain-home", func(style.Theme) string { return `.ph { color: rgb(11, 22, 33); }` })
	registry.RegisterStyle("plain-dest", func(style.Theme) string { return `.pd { color: rgb(12, 34, 56); }` })
	a := app.NewApp("PlainNavInlineCSS")
	a.RegisterScreen(app.NewScreen("/", htmlComp(`<div id="home" data-cui-comp="plain-home" class="ph"><a id="go-dest" href="/dest">Go</a></div>`)).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/dest", htmlComp(`<div id="dest" data-cui-comp="plain-dest" class="pd">Destination</div>`)).WithTitle("Dest"), nil)
	srv, getCSSReqs := trackCompCSSServer(t, New(a))

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	chromedptest.MustDof(t, ctx, "load home", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("home")))
	before := len(getCSSReqs())
	var res struct {
		Adopted     int
		Color, Text string
	}
	chromedptest.MustDof(t, ctx, "plain nav", chromedp.Click(chromedp.ID("go-dest")), chromedp.WaitVisible(chromedp.ID("dest")),
		chromedptest.EvalInto(`({Adopted: document.adoptedStyleSheets.length, Color: getComputedStyle(document.getElementById('dest')).color, Text: document.body.textContent})`, &res))
	wantEqual(t, len(getCSSReqs()[before:]), 0, "plain nav CSS requests")
	if res.Adopted == 0 {
		t.Fatal("expected adoptedStyleSheets > 0")
	}
	wantEqual(t, res.Color, "rgb(12, 34, 56)", "dest color")
	wantAbsent(t, res.Text, "@layer", ".pd")
}

func TestPartialThemeHashUnknownAndRegisteredVariant(t *testing.T) {
	host := newTestHost(map[string]component.Component{"/": htmlComp(`<p>ok</p>`)})
	activeTheme, activeHash := host.activeThemeHash()
	gotTheme, gotHash := host.partialThemeHash(httptest.NewRequest("GET", "/search?t=books", nil))
	wantEqual(t, gotHash, activeHash, "unknown ?t= hash")
	wantEqual(t, gotTheme.Colors.Primary.Value, activeTheme.Colors.Primary.Value, "unknown ?t= primary")

	variant := brandTheme("#0f766e")
	key := host.RegisterThemeVariant(variant)
	t.Cleanup(func() { host.ReleaseThemeVariant(key) })
	varTheme, varHash := host.partialThemeHash(httptest.NewRequest("GET", "/search?t="+key, nil))
	wantEqual(t, varHash, style.ThemeHash(variant), "variant hash")
	wantEqual(t, varTheme.Colors.Primary.Value, "#0f766e", "variant primary")
}

// --- Partial redirect E2E ---

func TestPartialRedirect_RuntimeFollowsXGofastrLocation(t *testing.T) {
	a := app.NewApp("e2e")
	a.RegisterScreen(app.NewScreen("/", &textComp{tag: "landing"}).WithTitle("Landing"), nil)
	a.RegisterScreen(app.NewScreen("/login", &textComp{tag: "login-page"}).WithTitle("Login"), nil)
	a.RegisterScreen(app.NewScreen("/dash", &textComp{tag: "dashboard"}).WithTitle("Dashboard").
		WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect("/login") })), nil)
	srv := e2eServer(t, New(a))

	var finalURL, body string
	var beforeShot, afterShot []byte
	chromedptest.MustDo(t, e2eExecCtx(t),
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.CSS(`[data-text="landing"]`)),
		chromedptest.Into(&beforeShot, chromedp.FullScreenshot(90)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate("/dash")`),
		chromedp.WaitVisible(chromedp.CSS(`[data-text="login-page"]`)),
		chromedptest.EvalInto(`window.location.pathname`, &finalURL),
		chromedptest.EvalInto(`document.body.innerText`, &body),
		chromedptest.Into(&afterShot, chromedp.FullScreenshot(90)))
	wantEqual(t, finalURL, "/login", "redirect pathname")
	wantContains(t, body, "login-page")
	wantAbsent(t, body, "dashboard")
	_ = os.WriteFile("/tmp/gofastr-vis-partial-redirect-before.png", beforeShot, 0o644)
	_ = os.WriteFile("/tmp/gofastr-vis-partial-redirect-after.png", afterShot, 0o644)
}

func TestPartialRedirect_ExternalLoadsPage(t *testing.T) {
	idp := e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><title>idp</title><p id="idp">idp login</p>`)
	}))
	a := app.NewApp("e2e")
	a.RegisterScreen(app.NewScreen("/", &textComp{tag: "landing"}).WithTitle("Landing"), nil)
	a.RegisterScreen(app.NewScreen("/away", &textComp{tag: "away"}).WithTitle("Away").
		WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect(idp.URL + "/login") })), nil)
	srv, ctx := e2eServer(t, New(a)), e2eExecCtx(t)

	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`[data-text="landing"]`)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate("/away")`))
	var href string
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var got struct{ Href, Text string }
		err := chromedp.Do(ctx, chromedptest.EvalInto(`({Href: location.href, Text: document.getElementById('idp')?.textContent ?? ''})`, &got))
		href = got.Href
		if err == nil && got.Text == "idp login" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("IdP never loaded: at %q (%v)", href, err)
		}
	}
	wantEqual(t, href, idp.URL+"/login", "external redirect href")
}

// --- Route manifest & template prefetch ---

func TestRouteManifestOmitsLayoutFieldsWhenEmpty(t *testing.T) {
	a := app.NewApp("M")
	a.RegisterScreen(app.NewScreen("/", &plainSiteComp{marker: "H"}).WithTitle("Home"), nil)
	s := New(a).buildRouteScriptUncached(context.Background())
	for _, field := range []string{"layouts", "deferred", "loading", "loadingAfter", "loadingMin", "docScripts", "preload", "noCache"} {
		wantAbsent(t, s, `"`+field+`"`)
	}
}

func TestRouteManifestEmitsNoCacheEndToEnd(t *testing.T) {
	var liveHits, cachedHits atomic.Int32
	counter := func(hits *atomic.Int32, prefix, linkID, href string) component.Component {
		return fnComp(func(context.Context) render.HTML {
			return render.Raw(fmt.Sprintf(`<h1 id="v">%s-%d</h1><a id="%s" href="%s">%s</a>`, prefix, hits.Add(1), linkID, href, href))
		})
	}
	a := app.NewApp("M")
	a.RegisterScreen(app.NewScreen("/live", counter(&liveHits, "live", "to-cached", "/cached")).WithTitle("Live").WithNoScreenCache(), nil)
	a.RegisterScreen(app.NewScreen("/cached", counter(&cachedHits, "cached", "to-live", "/live")).WithTitle("Cached"), nil)
	h := New(a)
	manifest := h.buildRouteScriptUncached(context.Background())
	wantContains(t, manifest, `{"path":"/live","noCache":true}`)
	wantAbsent(t, manifest, `{"path":"/cached","noCache":true}`)

	srv := e2eServer(t, h)
	waitText := func(want string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.querySelector('#v')?.textContent === %q`, want),
			chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond))
	}
	chromedptest.MustDof(t, chromedptest.Context(t, chromedptest.Timeout(45*time.Second)), "noCache nav",
		chromedp.Navigate(srv.URL+"/live"), waitText("live-1"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		chromedp.Click(chromedp.ID("to-cached")), waitText("cached-1"),
		chromedp.Click(chromedp.ID("to-live")), waitText("live-2"),
		chromedp.Click(chromedp.ID("to-cached")), waitText("cached-1"))
}

func newTemplateHeldHost(live, held *registry.Style) *UIHost {
	a := app.NewApp("Test App")
	a.SetDefaultLayout(chromeTestLayout("main", &testHeaderComp{}, nil, &testFooterComp{}))
	page := fnComp(func(context.Context) render.HTML {
		return live.Render(&innerSpan{body: "live"}) + `<template data-probe>` + held.Render(&innerSpan{body: "held"}) + `</template>`
	})
	a.RegisterScreen(app.NewScreen("/", page).WithTitle("Home"), nil)
	return New(a)
}

func TestTemplateSheetIsPrefetched(t *testing.T) {
	registry.IsolateForTest(t)
	live, held := registerTestStyle(t, "tpl-live"), registerTestStyle(t, "tpl-held")
	ds := newTemplateHeldHost(live, held)
	body := linkedPageBody(t, ds, "/")
	var cat map[string]struct {
		StylePath string `json:"stylePath"`
		Version   string `json:"version"`
	}
	if err := json.Unmarshal(catalogJSON(ds, ds.activeTheme(), ""), &cat); err != nil {
		t.Fatal(err)
	}
	e := cat[held.Name()]
	wantContains(t, body, `<link rel="prefetch" href="`+e.StylePath+"?v="+e.Version+`">`, `rel="stylesheet" href="/__gofastr/comp/`+live.Name())
	wantAbsent(t, body, `rel="stylesheet" href="/__gofastr/comp/`+held.Name(), `rel="prefetch" href="/__gofastr/comp/`+live.Name())
}

func TestTemplateSheetPrefetchIsReused(t *testing.T) {
	skipShortBrowser(t)
	registry.IsolateForTest(t)
	live, held := registerTestStyle(t, "tpl-live"), registerTestStyle(t, "tpl-held")
	ds := newTemplateHeldHost(live, held)
	var hits atomic.Int32
	heldPath := "/__gofastr/comp/" + held.Name() + ".css"
	srv := e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == heldPath {
			hits.Add(1)
		}
		ds.ServeHTTP(w, r)
	}))
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), e2ePoll(`!!window.__gofastr && !!window.__gofastr_catalog`, 5*time.Second))
	for deadline := time.Now().Add(5 * time.Second); hits.Load() == 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
	}
	wantEqual(t, hits.Load(), int32(1), "prefetch hits")
	chromedptest.MustDof(t, ctx, "clone template",
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.querySelector('template[data-probe]').content.firstElementChild.cloneNode(true); document.body.appendChild(el); window.__gofastr.scanAndLoadCSS(document.body); })()`),
		e2ePoll(`(() => { const l = document.querySelector('link[data-cui-style="`+held.Name()+`"]'); return !!(l && l.sheet); })()`, 5*time.Second))
	wantEqual(t, hits.Load(), int32(1), "total held sheet hits")
}

func TestEagerTemplateSheetNotPrefetched(t *testing.T) {
	registry.IsolateForTest(t)
	live := registerTestStyle(t, "tpl-live")
	held := registerTestStyle(t, "tpl-eager", registry.WithLoad(registry.LoadAlways))
	body := linkedPageBody(t, newTemplateHeldHost(live, held), "/")
	wantAbsent(t, body, `rel="prefetch" href="/__gofastr/comp/`+held.Name())
	if !regexp.MustCompile(`<link rel="stylesheet"[^>]*[=,]` + regexp.QuoteMeta(held.Name()) + `[&,".]`).MatchString(body) {
		t.Errorf("eager %s lost its stylesheet link", held.Name())
	}
}

// Registers at init so the frozen host catalog includes a theme-reading component style.
var r3ThemeProbeStyle = registry.RegisterStyle("r3themeprobe", func(th style.Theme) string {
	return ".r3themeprobe{color:" + th.Colors.Primary.Value + "}"
})

func wantExactAncestors(t *testing.T, csp string, want ...string) string {
	t.Helper()
	ancestors := frameAncestorsOf(t, csp)
	wantContains(t, ancestors, want...)
	wantAbsent(t, ancestors, "'none'", "*")
	return ancestors
}

func wantAncestorsNone(t *testing.T, f embedFixture, path string) {
	t.Helper()
	wantEqual(t, frameAncestorsOf(t, f.get(t, path).Header().Get("Content-Security-Policy")), "frame-ancestors 'none'", path)
}

func themedShell(t *testing.T, f embedFixture, surface, token, val string) string {
	t.Helper()
	return f.get(t, "/__gofastr/embed/"+surface+"?theme="+embedThemeParam(t, map[string]string{token: val})).Body.String()
}

// tamperSignature flips one decoded HMAC byte so verification always fails (avoids base64 slack bits).
func tamperSignature(t *testing.T, token string) string {
	t.Helper()
	dot := strings.LastIndex(token, ".")
	if dot < 0 {
		t.Fatalf("token has no signature separator: %q", token)
	}
	sig, err := base64.RawURLEncoding.DecodeString(token[dot+1:])
	if err != nil || len(sig) == 0 {
		t.Fatalf("decode signature: %v", err)
	}
	sig[0] ^= 0x01
	return token[:dot+1] + base64.RawURLEncoding.EncodeToString(sig)
}

// ---------------------------------------------------------------------------
// Framing, shell, cookies, exchange, content, refresh
// ---------------------------------------------------------------------------

func TestEmbedShellFramingHeaders(t *testing.T) {
	rec := newEmbedFixture(t).get(t, "/__gofastr/embed/reports")
	wantStatus(t, rec, http.StatusOK)
	wantExactAncestors(t, rec.Header().Get("Content-Security-Policy"), embedTestOrigin, embedTestOrigin2)
	wantHeader(t, rec, "X-Frame-Options", "")
	wantHeader(t, rec, "Cross-Origin-Resource-Policy", "cross-origin")
}

func TestEmbedShellFramingIsPerSurface(t *testing.T) {
	rec := newEmbedFixture(t).get(t, "/__gofastr/embed/other")
	wantAbsent(t, rec.Header().Get("Content-Security-Policy"), embedTestOrigin2)
}

func TestEmbedShellCarriesRuntimeAndConfig(t *testing.T) {
	body := newEmbedFixture(t).get(t, "/__gofastr/embed/reports").Body.String()
	wantContains(t, body, `<meta name="gofastr-embed"`, `id="gofastr-embed-root"`, embedRuntimePath, `content="noindex, nofollow"`)
	wantAbsent(t, body, `"/__gofastr/runtime.js"`, "viewer:")
}

func TestEmbedShellCarriesTheComponentCatalog(t *testing.T) {
	body := newEmbedFixture(t).get(t, "/__gofastr/embed/reports").Body.String()
	wantContains(t, body, `id="gofastr-catalog"`, `id="gofastr-runtime-modules"`)
}

func TestEmbedUnknownSurfaceIs404(t *testing.T) {
	f := newEmbedFixture(t)
	for _, path := range []string{"/__gofastr/embed/nope", "/__gofastr/embed/nope/content"} {
		wantStatus(t, f.get(t, path), http.StatusNotFound)
	}
}

func TestEmbedRoutesAbsentWithoutConfig(t *testing.T) {
	a := app.NewApp("No Embed")
	a.RegisterScreen(app.NewScreen("/", &embedSubjectComp{}).WithTitle("Home"), nil)
	ds := New(a)
	for _, path := range []string{"/__gofastr/embed.js", "/__gofastr/embed-runtime.js", "/__gofastr/embed/reports"} {
		if rec := get(ds, path); rec.Code == http.StatusOK {
			t.Errorf("%s answered 200 without embed host", path)
		}
	}
}

func TestEmbedIgnoresSessionCookie(t *testing.T) {
	f := newEmbedFixture(t)
	withCookie := withEmbedSessionCookies(f.host.CreateSession().Token)
	wantStatus(t, f.get(t, "/__gofastr/embed/reports/content", withCookie), http.StatusUnauthorized)

	grant := f.grantFor(t, "reports")
	rec := f.getWithGrant(t, "/__gofastr/embed/reports/content", grant, withCookie)
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "viewer:user-7", "cookie:none")

	for _, path := range []string{"/__gofastr/embed/reports", "/__gofastr/embed/reports/content"} {
		wantHeader(t, f.getWithGrant(t, path, grant, withCookie), "Set-Cookie", "")
	}
}

func TestEmbedExchangeRejectsGET(t *testing.T) {
	f := newEmbedFixture(t)
	for _, path := range []string{"/__gofastr/embed-exchange", "/__gofastr/embed-refresh"} {
		wantStatus(t, f.get(t, path), http.StatusMethodNotAllowed)
	}
}

func TestEmbedExchangeIsIdempotent(t *testing.T) {
	f := newEmbedFixture(t)
	nonce := f.mintNonce(t, "reports", "user-7", embedTestOrigin)
	first, second := f.exchange(t, nonce, embedTestOrigin), f.exchange(t, nonce, embedTestOrigin)
	wantStatus(t, first, http.StatusOK)
	wantStatus(t, second, http.StatusOK)
	g1, _ := decodeEmbedGrant(t, first)
	g2, _ := decodeEmbedGrant(t, second)
	wantEqual(t, g1, g2, "idempotent grant")
	wantHeader(t, first, "Cache-Control", "no-store")
}

func TestEmbedExchangeFailuresAreIndistinguishable(t *testing.T) {
	f := newEmbedFixture(t)
	good := f.mintNonce(t, "reports", "user-7", embedTestOrigin)

	spentFixture := newEmbedFixture(t, func(c *fembed.Config) { c.GrantTTL = 20 * time.Millisecond })
	spent := spentFixture.mintNonce(t, "reports", "user-7", embedTestOrigin)
	if _, err := spentFixture.embed.Exchange(context.Background(), spent, embedTestOrigin); err != nil {
		t.Fatalf("pre-spend: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	var bodies []string
	for _, c := range []struct {
		name   string
		target embedFixture
		token  string
		origin string
	}{
		{"garbage", f, "not-a-token", embedTestOrigin},
		{"wrong prefix", f, "emg_" + strings.TrimPrefix(good, "emb_"), embedTestOrigin},
		{"tampered", f, tamperSignature(t, good), embedTestOrigin},
		{"wrong framed origin", f, good, "https://evil.example"},
		{"already used", spentFixture, spent, embedTestOrigin},
	} {
		rec := c.target.exchange(t, c.token, c.origin)
		wantEqual(t, rec.Code, http.StatusUnauthorized, c.name)
		bodies = append(bodies, rec.Body.String())
	}
	for i := 1; i < len(bodies); i++ {
		wantEqual(t, bodies[i], bodies[0], "indistinguishable rejection body")
	}
}

func TestEmbedContentRequiresAGrant(t *testing.T) {
	f := newEmbedFixture(t)
	wantStatus(t, f.get(t, "/__gofastr/embed/reports/content"), http.StatusUnauthorized)
	nonce := f.mintNonce(t, "reports", "user-7", embedTestOrigin)
	wantStatus(t, f.getWithGrant(t, "/__gofastr/embed/reports/content", nonce), http.StatusUnauthorized)
}

func TestEmbedContentRejectsCrossSurfaceGrant(t *testing.T) {
	f := newEmbedFixture(t)
	grant := f.grantFor(t, "reports")
	rec := f.getWithGrant(t, "/__gofastr/embed/other/content", grant)
	wantStatus(t, rec, http.StatusNotFound)
	unknown := f.getWithGrant(t, "/__gofastr/embed/no-such-thing/content", grant)
	wantEqual(t, unknown.Code, rec.Code, "status")
	wantEqual(t, unknown.Body.String(), rec.Body.String(), "body")
}

func TestEmbedContentIsChromeLessAndUncacheable(t *testing.T) {
	rec := newEmbedFixture(t).getReportsContent(t)
	wantStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	wantAbsent(t, body, "Test Header")
	wantEqual(t, strings.Count(body, "<main"), 1, "<main> landmark count")
	wantHeader(t, rec, "Cache-Control", "no-store")
}

func TestEmbedContentFailsClosedOnResolverError(t *testing.T) {
	f := newEmbedFixture(t, func(c *fembed.Config) {
		c.Resolve = func(context.Context, string) (any, error) { return nil, context.DeadlineExceeded }
	})
	rec := f.getReportsContent(t)
	wantStatus(t, rec, http.StatusForbidden)
	wantAbsent(t, rec.Body.String(), "viewer:")
}

func TestEmbedRefreshRollsTheGrantForward(t *testing.T) {
	f := newEmbedFixture(t)
	rec := f.do(t, http.MethodPost, "/__gofastr/embed-refresh", "", withEmbedGrant(f.grantFor(t, "reports")))
	wantStatus(t, rec, http.StatusOK)
	refreshed, exp := decodeEmbedGrant(t, rec)
	if refreshed == "" || exp <= 0 {
		t.Fatalf("unusable refreshed grant: grant=%q expires_in_ms=%d", refreshed, exp)
	}
	wantStatus(t, f.getWithGrant(t, "/__gofastr/embed/reports/content", refreshed), http.StatusOK)
	nonce := f.mintNonce(t, "reports", "user-7", embedTestOrigin)
	wantStatus(t, f.do(t, http.MethodPost, "/__gofastr/embed-refresh", "", withEmbedGrant(nonce)), http.StatusUnauthorized)
}

// ---------------------------------------------------------------------------
// Theme, assets, CSP, SSE, observer
// ---------------------------------------------------------------------------

func TestEmbedThemeAppliesOnlyAllowedTokens(t *testing.T) {
	f := newEmbedFixture(t)
	wantAbsent(t, f.get(t, "/__gofastr/embed/reports").Body.String(), "app.css?t=")
	wantContains(t, themedShell(t, f, "reports", "color-primary", "#123456"), "app.css?t=")
	wantAbsent(t, themedShell(t, f, "reports", "color-danger", "#ff0000"), "app.css?t=")
	wantAbsent(t, themedShell(t, f, "other", "color-primary", "#123456"), "app.css?t=")
}

func TestEmbedThemeVariantsAreCapped(t *testing.T) {
	f := newEmbedFixture(t)
	for _, hex := range []string{"#111111", "#222222", "#333333", "#444444"} {
		wantContains(t, themedShell(t, f, "reports", "color-primary", hex), "app.css?t=")
	}
	if got := f.host.ThemeVariantCount(); got > 2 {
		t.Fatalf("registry holds %d variants against cap of 2", got)
	}
}

func TestEmbedThemeCapDoesNotLockOutTheCustomer(t *testing.T) {
	f := newEmbedFixture(t)
	for i := range 32 {
		themedShell(t, f, "reports", "color-primary", fmt.Sprintf("#%06x", i+1))
	}
	wantContains(t, themedShell(t, f, "reports", "color-primary", "#ff6600"), "app.css?t=")
	if got := f.host.ThemeVariantCount(); got > 2 {
		t.Fatalf("registry grew to %d despite cap of 2", got)
	}
}

func TestEmbedThemeIgnoresMalformedInput(t *testing.T) {
	f := newEmbedFixture(t)
	for _, param := range []string{
		"not-base64!!",
		base64.RawURLEncoding.EncodeToString([]byte("{not json")),
		embedThemeParam(t, map[string]string{"color-primary": "red; --x:}"}),
		embedThemeParam(t, map[string]string{}),
	} {
		rec := f.get(t, "/__gofastr/embed/reports?theme="+param)
		wantEqual(t, rec.Code, http.StatusOK, "theme="+param)
		wantAbsent(t, rec.Body.String(), "app.css?t=")
	}
}

func TestEmbedThemeVariantCSSIsWellFormed(t *testing.T) {
	f := newEmbedFixture(t)
	body := themedShell(t, f, "reports", "color-primary", "#abcdef")
	_, after, ok := strings.Cut(body, "app.css?t=")
	if !ok {
		t.Fatalf("no variant link:\n%s", body)
	}
	css := get(f.host, "/__gofastr/app.css?t="+after[:strings.IndexByte(after, '"')]).Body.String()
	wantContains(t, css, "#abcdef")
	wantEqual(t, strings.Count(css, "{"), strings.Count(css, "}"), "balanced braces")
}

func TestEmbedLoaderIsCrossOriginReadable(t *testing.T) {
	rec := newEmbedFixture(t).get(t, "/__gofastr/embed.js")
	wantStatus(t, rec, http.StatusOK)
	wantHeader(t, rec, "Cross-Origin-Resource-Policy", "cross-origin")
	wantHeader(t, rec, "X-Content-Type-Options", "nosniff")
	wantContains(t, rec.Body.String(), "gofastr-embed/1")
}

func TestEmbedRuntimeIsServed(t *testing.T) {
	rec := newEmbedFixture(t).get(t, "/__gofastr/embed-runtime.js")
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "gofastr-embed/1")
}

func TestEmbedWithoutKeysRefuses(t *testing.T) {
	a := app.NewApp("Keyless")
	scr := app.NewScreen("/reports", &embedSubjectComp{}).WithTitle("Reports")
	a.RegisterScreen(scr, nil)
	eh, err := fembed.New(fembed.Config{
		Surfaces:  []fembed.Surface{{Name: "reports", Screen: scr, Origins: []string{embedTestOrigin}}},
		BurnStore: fembed.NewMemoryBurnStore(),
	})
	if err != nil {
		t.Fatalf("embed.New: %v", err)
	}
	ds := New(a, WithEmbed(eh))
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/__gofastr/embed-exchange"},
		{http.MethodPost, "/__gofastr/embed-refresh"},
		{http.MethodGet, "/__gofastr/embed/reports/content"},
		{http.MethodGet, "/__gofastr/embed/reports"},
	} {
		rec := serveBody(ds, tc.method, tc.path, "{}", "Content-Type", "application/json")
		wantEqual(t, rec.Code, http.StatusServiceUnavailable, tc.method+" "+tc.path)
	}
}

func TestEmbedContentIgnoresAMiddlewareInstalledUser(t *testing.T) {
	f := newEmbedFixture(t, func(c *fembed.Config) { c.Resolve = nil })
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/embed/reports/content", nil)
	req.Header.Set(embedGrantHeader, f.grantFor(t, "reports"))
	rec := serveReq(f.host, req.WithContext(handler.SetUser(req.Context(), "attacker-from-cookie")))
	wantStatus(t, rec, http.StatusOK)
	wantAbsent(t, rec.Body.String(), "attacker-from-cookie")
	wantContains(t, rec.Body.String(), "viewer:anonymous")
}

func TestEmbedThemeCapBoundsTheVariantRegistry(t *testing.T) {
	f := newEmbedFixture(t)
	for _, hex := range []string{"#111111", "#222222", "#333333", "#444444", "#555555", "#666666"} {
		themedShell(t, f, "reports", "color-primary", hex)
	}
	if registered := f.host.ThemeVariantCount(); registered > 2 {
		t.Fatalf("theme registry holds %d variants against cap of 2", registered)
	}
}

func TestEmbedThemeCapHoldsUnderConcurrency(t *testing.T) {
	const racers, maxSlots = 40, 2
	var state embedThemeState
	var admitted atomic.Int32
	var wg, reserved sync.WaitGroup
	start := make(chan struct{})
	reserved.Add(racers)

	for i := range racers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			param := fmt.Sprintf("theme-%d", i)
			<-start
			ok, _, _ := state.reserve("reports", param, maxSlots)
			reserved.Done()
			if !ok {
				return
			}
			admitted.Add(1)
			reserved.Wait()
			state.record("reports", param, "key-"+param)
		}(i)
	}
	close(start)
	wg.Wait()

	wantEqual(t, admitted.Load(), int32(maxSlots), "concurrent admitted themes")
	state.mu.Lock()
	held := len(state.resolved["reports"])
	state.mu.Unlock()
	wantEqual(t, held, maxSlots, "resolved cache entries")
}

func TestEmbedThemeRejectionsConsumeNothing(t *testing.T) {
	f := newEmbedFixture(t)
	for i := range 50 {
		bad := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("{not json %d", i)))
		f.get(t, "/__gofastr/embed/reports?theme="+bad)
	}
	cached, stamped := embedThemeCounts(f.host, "reports")
	wantEqual(t, cached, 0, "resolved entries")
	wantEqual(t, stamped, 0, "used entries")

	good := 0
	for _, hex := range []string{"#111111", "#222222"} {
		if strings.Contains(themedShell(t, f, "reports", "color-primary", hex), "app.css?t=") {
			good++
		}
	}
	wantEqual(t, good, 2, "valid themes after rejections")
}

func TestEmbedFramingKeepsTheRestOfTheCSP(t *testing.T) {
	csp := newEmbedFixture(t).get(t, "/__gofastr/embed/reports").Header().Get("Content-Security-Policy")
	wantContains(t, csp, "default-src", "img-src", "object-src", "form-action", "base-uri")
	wantEqual(t, strings.Count(csp, "frame-ancestors"), 1, "frame-ancestors count")
	wantAbsent(t, csp, "frame-ancestors 'none'")
}

func TestWithFrameAncestors(t *testing.T) {
	origins := []string{"https://a.example", "https://b.example"}
	for _, c := range []struct{ in, want string }{
		{"", "frame-ancestors https://a.example https://b.example"},
		{"default-src 'self'; frame-ancestors 'none'; img-src 'self' data:",
			"default-src 'self'; frame-ancestors https://a.example https://b.example; img-src 'self' data:"},
		{"default-src 'self'",
			"default-src 'self'; frame-ancestors https://a.example https://b.example"},
		{"default-src 'self'; Frame-Ancestors 'none'",
			"default-src 'self'; frame-ancestors https://a.example https://b.example"},
	} {
		wantEqual(t, withFrameAncestors(c.in, origins), c.want, c.in)
	}
}

func TestEmbedFramingKeepsEveryCSPField(t *testing.T) {
	rec := httptest.NewRecorder()
	h := rec.Header()
	h.Add("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	h.Add("Content-Security-Policy", "frame-ancestors 'none', script-src 'none'")
	h.Add("Content-Security-Policy", "img-src 'self'")
	applyEmbedFraming(rec, []string{"https://a.example"})
	want := []string{
		"default-src 'self'; frame-ancestors https://a.example",
		"frame-ancestors https://a.example, script-src 'none'",
		"img-src 'self'",
	}
	if got := h.Values("Content-Security-Policy"); !slices.Equal(got, want) {
		t.Fatalf("CSP fields = %q, want %q", got, want)
	}
}

func TestEmbedFramingAddsDirectiveOnce(t *testing.T) {
	rec := httptest.NewRecorder()
	h := rec.Header()
	h.Add("Content-Security-Policy", "default-src 'self', img-src 'self'")
	h.Add("Content-Security-Policy", "script-src 'none'")
	applyEmbedFraming(rec, nil)
	want := []string{"default-src 'self'; frame-ancestors 'none', img-src 'self'", "script-src 'none'"}
	if got := h.Values("Content-Security-Policy"); !slices.Equal(got, want) {
		t.Fatalf("CSP fields = %q, want %q", got, want)
	}
	empty := httptest.NewRecorder()
	applyEmbedFraming(empty, []string{"https://a.example"})
	if v := empty.Header().Values("Content-Security-Policy"); !slices.Equal(v, []string{"frame-ancestors https://a.example"}) {
		t.Fatalf("no CSP: got %q", v)
	}
}

func TestEmbedAssetsAreNotLongCached(t *testing.T) {
	f := newEmbedFixture(t)
	for _, path := range []string{"/__gofastr/embed.js", "/__gofastr/embed-runtime.js", "/__gofastr/embed/reports"} {
		wantHeader(t, f.get(t, path), "Cache-Control", "no-cache")
	}
	wantHeader(t, f.getReportsContent(t), "Cache-Control", "no-store")
}

func TestEmbedGrantOpensTheWidgetCatalog(t *testing.T) {
	f := newEmbedFixture(t)
	if rec := f.get(t, "/__gofastr/widgets?page=/reports"); rec.Code == http.StatusOK {
		t.Fatal("widget catalog answered anonymous request")
	}
	wantStatus(t, f.getWithGrant(t, "/__gofastr/widgets?page=/reports", f.grantFor(t, "reports")), http.StatusOK)
	if bad := f.getWithGrant(t, "/__gofastr/widgets?page=/reports", "emg_forged.forged"); bad.Code == http.StatusOK {
		t.Fatal("widget catalog accepted forged grant")
	}
}

func TestEmbedGrantIsRefusedOnSSE(t *testing.T) {
	f := newEmbedFixture(t)
	grant := f.grantFor(t, "reports")
	sess := f.host.CreateSession()
	if sess.Token == "" || sess.ID == "" {
		t.Fatal("could not mint session")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session="+sess.ID, nil).WithContext(ctx)
	req.Header.Set(embedGrantHeader, grant)
	req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: sess.Token})
	rec := serveReq(f.host, req)
	wantStatus(t, rec, http.StatusUnauthorized)
	wantContains(t, rec.Body.String(), "EventSource", "data-cui-poll")
}

func TestEmbedShellAnnouncesTheSurfacePath(t *testing.T) {
	wantContains(t, newEmbedFixture(t).get(t, "/__gofastr/embed/reports").Body.String(), "&#34;path&#34;:&#34;/reports&#34;")
}

func TestEmbedStripsAuthHeaders(t *testing.T) {
	rec := newEmbedFixture(t).getReportsContent(t, func(req *http.Request) {
		req.Header.Set("Cookie", "session=ambient-session")
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("u:p")))
		req.Header.Set("X-API-Key", "ambient-key")
	})
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "cookie:none", "authorization:none", "x-api-key:none")
}

func TestContentFramingIsGrantOrigin(t *testing.T) {
	rec := newEmbedFixture(t).getReportsContent(t)
	wantStatus(t, rec, http.StatusOK)
	wantAbsent(t, wantExactAncestors(t, rec.Header().Get("Content-Security-Policy"), embedTestOrigin), embedTestOrigin2)
}

func TestObserverSeesAnEmbeddedScreen(t *testing.T) {
	f := newEmbedFixture(t)
	grant := f.grantFor(t, "reports")
	var seen []string
	SetObserver(func(pattern string) { seen = append(seen, pattern) })
	t.Cleanup(func() { SetObserver(nil) })
	f.getWithGrant(t, "/__gofastr/embed/reports/content", "forged")
	f.getWithGrant(t, "/__gofastr/embed/reports/content", grant)
	if want := []string{"/reports"}; !slices.Equal(seen, want) {
		t.Errorf("observed %q, want %q", seen, want)
	}
}

// ---------------------------------------------------------------------------
// Grant gating, widget scoping, theme reservation & waiting
// ---------------------------------------------------------------------------

func TestContentRenderExposesTheGrant(t *testing.T) {
	wantContains(t, newEmbedFixture(t).getReportsContent(t).Body.String(), "grant:present/reports/read")
}

func TestFirstPartyRenderHasNoGrant(t *testing.T) {
	wantContains(t, newEmbedFixture(t).get(t, "/reports").Body.String(), "grant:absent")
}

func TestEmbedRuntimeCarriesActions(t *testing.T) {
	f := newEmbedFixture(t)
	js := f.get(t, "/__gofastr/embed-runtime.js").Body.String()
	if f.host.GetActionJS() == "" {
		t.Fatal("fixture compiled no action JS")
	}
	wantContains(t, js, "G.register(", "embed-probe")
}

func TestActionsEndpointsAcceptAGrant(t *testing.T) {
	f := newEmbedFixture(t)
	rec := f.getWithGrant(t, "/__gofastr/actions.js", f.grantFor(t, "reports"))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "G.register(")
	wantStatus(t, f.get(t, "/__gofastr/actions.js"), http.StatusUnauthorized)
}

func TestGrantSatisfiesTheWidgetSessionCheck(t *testing.T) {
	ran := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	scratch := router.New()
	widget.Mount(scratch, &widget.Definition{Name: "r3gate-mine", Routes: widgetOnlyRoute("/reports"), RequireSession: true,
		RPCs: []widget.RPCEndpoint{{Method: http.MethodPost, Path: "/api/r3gate/mine", Handler: ran}}})
	widget.Mount(scratch, &widget.Definition{Name: "r3gate-theirs", Routes: widgetOnlyRoute("/admin"), RequireSession: true,
		RPCs: []widget.RPCEndpoint{{Method: http.MethodPost, Path: "/api/r3gate/theirs", Handler: ran}}})

	grant := newEmbedFixture(t).grantFor(t, "reports")
	wantEqual(t, serve(scratch, http.MethodGet, "/core-ui/widget/r3gate-mine/chrome", embedGrantHeader, grant).Code, http.StatusOK, "own chrome")
	wantEqual(t, serve(scratch, http.MethodPost, "/api/r3gate/mine", embedGrantHeader, grant).Code, http.StatusOK, "own rpc")
	wantEqual(t, serve(scratch, http.MethodGet, "/core-ui/widget/r3gate-theirs/chrome", embedGrantHeader, grant).Code, http.StatusForbidden, "other chrome")
	wantEqual(t, serve(scratch, http.MethodPost, "/api/r3gate/theirs", embedGrantHeader, grant).Code, http.StatusForbidden, "other rpc")
	wantEqual(t, serve(scratch, http.MethodPost, "/api/r3gate/mine").Code, http.StatusForbidden, "no credential")

	check := widget.SessionCheck()
	if check == nil {
		t.Fatal("no session predicate installed")
	}
	req := httptest.NewRequest(http.MethodGet, "/core-ui/widget/r3gate-mine/chrome", nil)
	req.Header.Set(embedGrantHeader, grant)
	if check(req) {
		t.Error("predicate took widget from URL of un-gated request")
	}
}

func TestWidgetCatalogIsScopedToTheGrantsSurface(t *testing.T) {
	scratch := router.New()
	widget.Mount(scratch, &widget.Definition{Name: "r2gate-reports", Routes: widgetOnlyRoute("/reports")})
	widget.Mount(scratch, &widget.Definition{Name: "r2gate-admin", Routes: widgetOnlyRoute("/admin")})

	f := newEmbedFixture(t)
	grant := f.grantFor(t, "reports")
	body := f.getWithGrant(t, "/__gofastr/widgets?page=/admin", grant).Body.String()
	wantAbsent(t, body, "r2gate-admin")
	wantContains(t, body, "r2gate-reports")
	wantAbsent(t, f.getWithGrant(t, "/__gofastr/widgets", grant).Body.String(), "r2gate-admin")
}

func TestRejectedThemesLeaveNoBookkeeping(t *testing.T) {
	f := newEmbedFixture(t)
	for _, bad := range []string{"!!!not-base64!!!", "bm90LWpzb24", "e30", strings.Repeat("A", 32<<10)} {
		f.get(t, "/__gofastr/embed/reports?theme="+bad)
	}
	for i := range 200 {
		f.get(t, "/__gofastr/embed/reports?theme=zzz"+strings.Repeat("q", i))
	}
	if resolved, used := embedThemeCounts(f.host, "reports"); resolved != 0 || used != 0 {
		t.Fatalf("rejected theme params retained: resolved=%d used=%d, want 0/0", resolved, used)
	}
}

func TestOversizeThemeCannotEvictARealTheme(t *testing.T) {
	f := newEmbedFixture(t)
	first := embedThemeParam(t, map[string]string{"color-primary": "#111111"})
	second := embedThemeParam(t, map[string]string{"color-primary": "#222222"})
	for _, param := range []string{first, second} {
		wantContains(t, f.get(t, "/__gofastr/embed/reports?theme="+param).Body.String(), "app.css?t=")
	}
	f.get(t, "/__gofastr/embed/reports?theme="+strings.Repeat("A", 64<<10))

	f.host.embedThemes.mu.Lock()
	var held []string
	for param := range f.host.embedThemes.resolved["reports"] {
		held = append(held, param)
	}
	f.host.embedThemes.mu.Unlock()

	wantEqual(t, len(held), 2, "held variant count")
	for _, want := range []string{first, second} {
		if !slices.Contains(held, want) {
			t.Errorf("real theme evicted by oversize param")
		}
	}
}

func TestExchangeIsIdempotentOnTheGrant(t *testing.T) {
	f := newEmbedFixture(t)
	nonce := f.mintNonce(t, "reports", "user-7", embedTestOrigin)
	first := f.exchange(t, nonce, embedTestOrigin)
	time.Sleep(1100 * time.Millisecond) // cross 1s boundary so re-mint would differ
	second := f.exchange(t, nonce, embedTestOrigin)
	wantStatus(t, first, http.StatusOK)
	wantStatus(t, second, http.StatusOK)
	g1, _ := decodeEmbedGrant(t, first)
	g2, _ := decodeEmbedGrant(t, second)
	wantEqual(t, g1, g2, "replayed grant")
}

func TestReserveDistinguishesDuplicateFromFull(t *testing.T) {
	var state embedThemeState
	if ok, _, dup := state.reserve("reports", "brand-a", 2); !ok || dup {
		t.Fatalf("first reserve: ok=%v dup=%v, want true/false", ok, dup)
	}
	if ok, _, dup := state.reserve("reports", "brand-a", 2); ok || !dup {
		t.Errorf("duplicate reserve: ok=%v dup=%v, want false/true", ok, dup)
	}
	state.reserve("reports", "brand-b", 2)
	if ok, _, dup := state.reserve("reports", "brand-c", 2); ok || dup {
		t.Errorf("full cap reserve: ok=%v dup=%v, want false/false", ok, dup)
	}
}

func TestEmbedComponentCSSFollowsTheCustomerTheme(t *testing.T) {
	f := newEmbedFixture(t)
	const customer = "#0d9488"
	shell := themedShell(t, f, "reports", "color-primary", customer)
	_, rest, ok := strings.Cut(shell, `id="gofastr-catalog"`)
	if !ok {
		t.Fatal("shell emitted no component catalog")
	}
	catalogJSON, _, _ := strings.Cut(rest, "</script>")
	_, catalogJSON, _ = strings.Cut(catalogJSON, ">")

	var catalog map[string]struct {
		StylePath string `json:"stylePath"`
		Version   string `json:"version"`
	}
	if err := json.Unmarshal([]byte(stdhtml.UnescapeString(catalogJSON)), &catalog); err != nil {
		t.Fatalf("catalog JSON: %v", err)
	}
	entry, ok := catalog["r3themeprobe"]
	if !ok {
		t.Fatal("probe component missing from catalog")
	}
	href := entry.StylePath
	if entry.Version != "" {
		sep := "?"
		if strings.Contains(href, "?") {
			sep = "&"
		}
		href += sep + "v=" + entry.Version
	}
	wantContains(t, f.get(t, href).Body.String(), customer)
}

func TestInFlightThemeIsNotAHit(t *testing.T) {
	var state embedThemeState
	if ok, _, _ := state.reserve("reports", "brand-a", 2); !ok {
		t.Fatal("first reserve refused")
	}
	if key, found := state.lookup("reports", "brand-a"); found {
		t.Fatalf("in-flight reservation reported hit (key=%q)", key)
	}
	state.record("reports", "brand-a", "variant-key")
	if key, found := state.lookup("reports", "brand-a"); !found || key != "variant-key" {
		t.Fatalf("lookup after record = %q, %v; want variant-key, true", key, found)
	}
}

func TestInvalidGrantDoesNotFallBackToASession(t *testing.T) {
	f := newEmbedFixture(t)
	rec := f.getWithGrant(t, "/__gofastr/actions.js", "emg_not-a-real-grant", withEmbedSessionCookies(f.host.CreateSession().Token))
	wantStatus(t, rec, http.StatusUnauthorized)
}

func TestServerActionRefusesAnEmbedGrant(t *testing.T) {
	f := newEmbedFixture(t)
	body := `{"componentId":"other","action":"embed-probe","params":{}}`
	if rec := f.do(t, http.MethodPost, "/__gofastr/action", body, withEmbedGrant(f.grantFor(t, "reports"))); rec.Code == http.StatusOK {
		t.Fatalf("embed grant invoked server action: %s", rec.Body.String())
	}
}

func TestRefusedGrantNeverFallsBackOnWidgetRoutes(t *testing.T) {
	scratch := router.New()
	widget.Mount(scratch, &widget.Definition{Name: "r4fall-admin", Routes: widgetOnlyRoute("/admin"), RequireSession: true})
	f := newEmbedFixture(t)
	withCookie := withEmbedSessionCookies(f.host.CreateSession().Token)
	withDeadGrant := withEmbedGrant("emg_expired-or-forged")

	wantStatus(t, f.get(t, "/__gofastr/widgets?page=/admin", withDeadGrant, withCookie), http.StatusUnauthorized)

	chrome := func(muts ...func(*http.Request)) int {
		req := httptest.NewRequest(http.MethodGet, "/core-ui/widget/r4fall-admin/chrome", nil)
		for _, m := range muts {
			m(req)
		}
		return serveReq(scratch, req).Code
	}
	wantEqual(t, chrome(withCookie), http.StatusOK, "cookie alone")
	wantEqual(t, chrome(withDeadGrant, withCookie), http.StatusForbidden, "dead grant + cookie")
}

func TestDuplicateThemeWaitsForTheOwner(t *testing.T) {
	var state embedThemeState
	if ok, _, _ := state.reserve("reports", "brand-a", 2); !ok {
		t.Fatal("first reserve refused")
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		state.record("reports", "brand-a", "variant-key")
	}()
	start := time.Now()
	if key, ok := state.waitFor("reports", "brand-a", 2*time.Second); !ok || key != "variant-key" {
		t.Fatalf("duplicate saw key=%q ok=%v; want variant-key, true", key, ok)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("duplicate waited %v (timed out instead of waking)", elapsed)
	}
}

func TestDuplicateGivesUpWhenTheOwnerFails(t *testing.T) {
	var state embedThemeState
	state.reserve("reports", "brand-b", 2)
	go func() {
		time.Sleep(20 * time.Millisecond)
		state.release("reports", "brand-b")
	}()
	start := time.Now()
	key, _ := state.waitFor("reports", "brand-b", 2*time.Second)
	wantEqual(t, key, "", "released key")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("duplicate waited %v after owner released", elapsed)
	}
}

// ---------------------------------------------------------------------------
// OriginSource
// ---------------------------------------------------------------------------

type perCustomerSource struct {
	byCustomer map[string][]string
	fails      string
	err        error
	calls      atomic.Int32
}

func (s *perCustomerSource) Origins(_ context.Context, _, customer string) ([]string, error) {
	s.calls.Add(1)
	if s.err != nil && customer == s.fails {
		return nil, s.err
	}
	if os, ok := s.byCustomer[customer]; ok {
		return append([]string(nil), os...), nil
	}
	return nil, nil
}

func (s *perCustomerSource) Allows(_ context.Context, _, origin string) (bool, error) {
	if s.err != nil && s.fails == "*" {
		return false, s.err
	}
	for _, list := range s.byCustomer {
		if slices.Contains(list, origin) {
			return true, nil
		}
	}
	return false, nil
}

func originSourceFixture(t *testing.T, src fembed.OriginSource) embedFixture {
	t.Helper()
	return newEmbedFixture(t, func(cfg *fembed.Config) {
		cfg.Surfaces[0].Origins = []string{"https://acme.com", "https://shop.acme.com", "https://globex.com"}
		cfg.OriginSource = src
	})
}

func TestEmbedShellServesPerCustomerOrigins(t *testing.T) {
	f := originSourceFixture(t, &perCustomerSource{byCustomer: map[string][]string{
		"acme":   {"https://acme.com", "https://shop.acme.com"},
		"globex": {"https://globex.com"},
	}})
	for _, tc := range []struct {
		customer    string
		want        []string
		mustNotHave string
	}{
		{"acme", []string{"https://acme.com", "https://shop.acme.com"}, "https://globex.com"},
		{"globex", []string{"https://globex.com"}, "https://acme.com"},
	} {
		rec := f.get(t, "/__gofastr/embed/reports?customer="+tc.customer)
		wantStatus(t, rec, http.StatusOK)
		wantAbsent(t, wantExactAncestors(t, rec.Header().Get("Content-Security-Policy"), tc.want...), tc.mustNotHave)
	}
}

func TestEmbedShellPerCustomerLeakGrantsNoFraming(t *testing.T) {
	f := originSourceFixture(t, &perCustomerSource{byCustomer: map[string][]string{
		"acme": {"https://acme.com"}, "globex": {"https://globex.com"},
	}})
	ancestors := frameAncestorsOf(t, f.get(t, "/__gofastr/embed/reports?customer=globex").Header().Get("Content-Security-Policy"))
	wantContains(t, ancestors, "https://globex.com")
	wantAbsent(t, ancestors, "https://acme.com")
	if _, err := f.embed.MintNonce(context.Background(), "reports", "attacker", "https://evil.com", nil); err == nil {
		t.Fatal("minting for disallowed origin succeeded")
	}
}

func TestEmbedShellFailsClosedOnUnknownCustomer(t *testing.T) {
	f := originSourceFixture(t, &perCustomerSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}}})
	wantAncestorsNone(t, f, "/__gofastr/embed/reports?customer=ghost")
}

func TestEmbedShellFailsClosedOnEmptyOrAbsentCustomerID(t *testing.T) {
	f := originSourceFixture(t, &perCustomerSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}}})
	wantAncestorsNone(t, f, "/__gofastr/embed/reports?customer=")
	wantAncestorsNone(t, f, "/__gofastr/embed/reports")
}

func TestEmbedShellFailsClosedOnSourceError(t *testing.T) {
	f := originSourceFixture(t, &perCustomerSource{
		byCustomer: map[string][]string{"acme": {"https://acme.com"}},
		fails:      "acme",
		err:        errors.New("db down"),
	})
	wantAncestorsNone(t, f, "/__gofastr/embed/reports?customer=acme")
}

func TestEmbedShellStaticOriginsWhenNoSource(t *testing.T) {
	ancestors := frameAncestorsOf(t, newEmbedFixture(t).get(t, "/__gofastr/embed/reports?customer=acme").Header().Get("Content-Security-Policy"))
	wantContains(t, ancestors, embedTestOrigin, embedTestOrigin2)
}

// ---------------------------------------------------------------------------
// Dynamic path params
// ---------------------------------------------------------------------------

type embedParamComp struct{ name, value string }

func (c *embedParamComp) SetParams(p map[string]string) { c.value = p[c.name] }
func (c *embedParamComp) Render() render.HTML {
	return render.HTML("<p>" + c.name + ":" + stdhtml.EscapeString(c.value) + "</p>")
}

func newParamEmbedFixture(t *testing.T) embedFixture {
	t.Helper()
	a := app.NewApp("Embed Params")
	report := app.NewScreen("/reports/:id:int", &embedParamComp{name: "id"})
	edit := app.NewScreen("/reports/:id/edit", &embedParamComp{name: "id"})
	files := app.NewScreen("/files/{p...}", &embedParamComp{name: "p"})
	static := app.NewScreen("/static", &embedSubjectComp{})
	for _, s := range []*app.Screen{report, edit, files, static} {
		a.RegisterScreen(s, nil)
	}
	eh := newKeyedEmbedHost(t, fembed.Config{
		Surfaces: []fembed.Surface{
			{Name: "report", Screen: report, Origins: []string{embedTestOrigin}},
			{Name: "files", Screen: files, Origins: []string{embedTestOrigin}},
			{Name: "static", Screen: static, Origins: []string{embedTestOrigin}},
		},
		Resolve: func(_ context.Context, subject string) (any, error) { return subject, nil },
	})
	return embedFixture{host: New(a, WithEmbed(eh)), embed: eh, surface: "report"}
}

var embedCfgRe = regexp.MustCompile(`<meta name="gofastr-embed" content="([^"]*)">`)

func shellConfig(t *testing.T, body string) map[string]string {
	t.Helper()
	m := embedCfgRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("shell carries no gofastr-embed config:\n%s", body)
	}
	var cfg map[string]string
	if err := json.Unmarshal([]byte(stdhtml.UnescapeString(m[1])), &cfg); err != nil {
		t.Fatalf("decode shell config: %v", err)
	}
	return cfg
}

func assertEmbedShellConfig(t *testing.T, f embedFixture, shell, wantPath, wantContent string) {
	t.Helper()
	rec := f.get(t, shell)
	wantStatus(t, rec, http.StatusOK)
	cfg := shellConfig(t, rec.Body.String())
	wantEqual(t, cfg["path"], wantPath, shell+" path")
	wantEqual(t, cfg["content"], wantContent, shell+" content")
}

func assertEmbedContentOK(t *testing.T, f embedFixture, surface, query, want string) {
	t.Helper()
	rec := f.getWithGrant(t, "/__gofastr/embed/"+surface+"/content"+query, f.grantFor(t, surface))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), want)
}

func assertEmbedContent404(t *testing.T, f embedFixture, surface string, queries ...string) {
	t.Helper()
	for _, q := range queries {
		rec := f.getWithGrant(t, "/__gofastr/embed/"+surface+"/content"+q, f.grantFor(t, surface))
		wantEqual(t, rec.Code, http.StatusNotFound, surface+" content"+q)
	}
}

func TestEmbedSurfaceBindsPathParams(t *testing.T) {
	f := newParamEmbedFixture(t)
	assertEmbedShellConfig(t, f, "/__gofastr/embed/report/reports/42", "/reports/42", "/__gofastr/embed/report/content?path=%2Freports%2F42")
	assertEmbedShellConfig(t, f, "/__gofastr/embed/files/files/a/b", "/files/a/b", "/__gofastr/embed/files/content?path=%2Ffiles%2Fa%2Fb")
	assertEmbedShellConfig(t, f, "/__gofastr/embed/static", "/static", "/__gofastr/embed/static/content")

	for _, shell := range []string{
		"/__gofastr/embed/report", "/__gofastr/embed/report/reports/abc",
		"/__gofastr/embed/report/reports/42/edit", "/__gofastr/embed/report/other",
		"/__gofastr/embed/report/reports/4%2F2", "/__gofastr/embed/files/files/a%2Fb",
		"/__gofastr/embed/files/files/a%5Cb", "/__gofastr/embed/files/files/%2E%2E/x",
		"/__gofastr/embed/static/static",
	} {
		wantEqual(t, f.get(t, shell).Code, http.StatusNotFound, "GET "+shell)
	}

	assertEmbedContentOK(t, f, "report", "?path=%2Freports%2F42", "<p>id:42</p>")
	assertEmbedContentOK(t, f, "report", "?path=%2Freports%2F7", "<p>id:7</p>")
	assertEmbedContentOK(t, f, "files", "?path=%2Ffiles%2Fa%2Fb", "<p>p:a/b</p>")
	assertEmbedContent404(t, f, "report", "", "?path=%2Freports%2Fabc", "?path=%2Freports%2F42%2Fedit", "?path=reports%2F42", "?path=%2Freports%2F..%2F42")
	assertEmbedContent404(t, f, "files", "?path=files%2Fa", "?path=%2Ffiles%2F%25zz", "?path=%2Ffiles%2Fa%252Fb", "?path=%2Ffiles%2F%252E%252E%2Fx")
	assertEmbedContent404(t, f, "static", "?path=%2Fstatic")
}

func TestEmbedDynamicCatalogUsesThePattern(t *testing.T) {
	widget.Mount(router.New(), widget.New("dynrep-section").PagesPrefix("/reports/").Definition())
	widget.Mount(router.New(), widget.New("dynrep-admin").Pages("/admin").Definition())
	f := newParamEmbedFixture(t)
	rec := f.getWithGrant(t, "/__gofastr/widgets?page=%2Fadmin", f.grantFor(t, "report"))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), `"dynrep-section"`)
	wantAbsent(t, rec.Body.String(), `"dynrep-admin"`)
}

// ---------------------------------------------------------------------------
// Policy, tenant isolation, theme size bound & wait, render-built child
// ---------------------------------------------------------------------------

func TestEmbedContentHonorsScreenPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		decision app.Decision
	}{
		{"block", app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}},
		{"redirect", app.Decision{Kind: app.DecisionRedirect, URL: "/onboarding"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := policyEmbedFixture(t, app.PolicyFunc(func(context.Context) app.Decision { return tc.decision })).getReportsContent(t)
			wantStatus(t, rec, http.StatusForbidden)
			wantAbsent(t, rec.Body.String(), "viewer:user-7")
		})
	}
}

func tenantFixture(t *testing.T, mutate ...func(*fembed.Config)) embedFixture {
	t.Helper()
	echo := fnComp(func(ctx context.Context) render.HTML {
		tid := tenant.GetTenantID(ctx)
		if tid == "" {
			tid = "NONE"
		}
		amb := "none"
		if v, ok := handler.GetTenant(ctx); ok && v != nil {
			amb = "present"
		}
		user := "anonymous"
		if u, ok := handler.GetUser(ctx); ok && u != nil {
			if s, ok := u.(string); ok {
				user = s
			} else {
				user = "non-string-user"
			}
		}
		return render.HTML("<p>tenant:" + tid + "</p><p>ambient:" + amb + "</p><p>user:" + user + "</p>")
	})
	return singleSurfaceEmbedFixture(t, "Embed Tenant Test", app.NewScreen("/reports", echo).WithTitle("Reports"), mutate...)
}

func TestEmbedContentInstallsTheResolvedTenant(t *testing.T) {
	f := tenantFixture(t, func(c *fembed.Config) {
		c.ResolveTenant = func(_ context.Context, subject string) (string, error) {
			wantEqual(t, subject, "user-7", "tenant resolver subject")
			return "tenant-of-user-7", nil
		}
	})
	rec := f.getReportsContent(t)
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "tenant:tenant-of-user-7")
}

func TestEmbedContentDoesNotInheritTheAmbientTenant(t *testing.T) {
	f := tenantFixture(t)
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/embed/reports/content", nil)
	req.Header.Set(embedGrantHeader, f.grantFor(t, "reports"))
	ctx := tenant.SetTenantID(handler.SetTenant(req.Context(), "cookie-visitors-tenant"), "cookie-visitors-tenant")
	body := serveReq(f.host, req.WithContext(ctx)).Body.String()
	wantAbsent(t, body, "cookie-visitors-tenant")
	wantContains(t, body, "tenant:NONE", "ambient:none")
}

func TestEmbedContentFailsClosedWhenTheTenantDoesNotResolve(t *testing.T) {
	f := tenantFixture(t, func(c *fembed.Config) {
		c.ResolveTenant = func(context.Context, string) (string, error) { return "", context.DeadlineExceeded }
	})
	wantStatus(t, f.getReportsContent(t), http.StatusForbidden)
}

func TestEmbedContentDoesNotInstallATypedNilUser(t *testing.T) {
	type user struct{ ID string }
	f := tenantFixture(t, func(c *fembed.Config) {
		c.Resolve = func(context.Context, string) (any, error) { var u *user; return u, nil }
	})
	body := f.getReportsContent(t).Body.String()
	wantAbsent(t, body, "non-string-user")
	wantContains(t, body, "user:anonymous")
}

func TestResolveEmbedThemeRejectsADecodedPayloadPastTheByteBound(t *testing.T) {
	ds, surface := embedThemeSurface(t, 0, "color-primary")
	obj := map[string]string{"color-primary": "#ff0000"}
	seed, _ := json.Marshal(obj)
	if pad := 4200 - len(seed); pad > 0 {
		obj["padding"] = strings.Repeat("a", pad)
	}
	raw, _ := json.Marshal(obj)
	if len(raw) <= 4<<10 {
		t.Fatalf("setup: decoded %d <= 4096", len(raw))
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	if len(encoded) > maxEmbedThemeParam {
		t.Fatalf("setup: encoded %d > %d", len(encoded), maxEmbedThemeParam)
	}
	if key, ok := ds.resolveEmbedTheme(surface, encoded); ok {
		t.Fatalf("resolveEmbedTheme accepted >4 KiB decoded payload: key=%q", key)
	}
}

func TestEmbedThemeKeyWaitsForAnInFlightOwner(t *testing.T) {
	ds, surface := embedThemeSurface(t, 4, "color-primary")
	const param, ownerKey = "brand-A", "variant-owner"
	if ok, _, _ := ds.embedThemes.reserve("reports", param, 4); !ok {
		t.Fatal("owner reserve refused")
	}
	go func() {
		time.Sleep(40 * time.Millisecond)
		ds.embedThemes.record("reports", param, ownerKey)
	}()
	start := time.Now()
	wantEqual(t, ds.embedThemeKey(surface, param), ownerKey, "embedThemeKey")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("embedThemeKey waited %v instead of waking", elapsed)
	}
}

type renderBuiltChildParent struct{}

func (renderBuiltChildParent) Render() render.HTML { return (&childActionComp{}).Render() }

func TestBootWalkCannotSeeRenderBuiltChild(t *testing.T) {
	host := buildEmbedGateHost(t, "embed render-built child",
		app.NewScreen("/reports", renderBuiltChildParent{}),
		app.NewScreen("/child-action", &childActionComp{}))
	got := panicFromMount(t, host)
	wantContains(t, host.GetActionJS(), `G._serverActionFor("child-action"`)
	if got != "" {
		t.Fatalf("boot walk unexpectedly caught render-built child: %s", got)
	}
}

const (
	embedTestOrigin  = "https://acme.com"
	embedTestOrigin2 = "https://shop.acme.com"
	embedNonceKey    = "nonce-key-nonce-key-nonce-key-32"
	embedGrantKey    = "grant-key-grant-key-grant-key-32"
)

func newKeyedEmbedHost(t *testing.T, cfg fembed.Config) *fembed.Host {
	t.Helper()
	if cfg.BurnStore == nil {
		cfg.BurnStore = fembed.NewMemoryBurnStore()
	}
	eh, err := fembed.New(cfg)
	if err != nil {
		t.Fatalf("embed.New: %v", err)
	}
	eh.SetKeys([]byte(embedNonceKey), []byte(embedGrantKey))
	return eh
}

func presentHeader(r *http.Request, key string) string {
	if r != nil && r.Header.Get(key) != "" {
		return "present"
	}
	return "none"
}

// embedSubjectComp echoes authenticated user, ambient credentials, and grant into test HTML.
type embedSubjectComp struct{}

func (c *embedSubjectComp) Render() render.HTML { return c.RenderCtx(context.Background()) }

func (c *embedSubjectComp) RenderCtx(ctx context.Context) render.HTML {
	viewer := "anonymous"
	if u, ok := handler.GetUser(ctx); ok {
		if s, ok := u.(string); ok {
			viewer = s
		}
	}
	r := app.RequestFromContext(ctx)
	grant := "absent"
	if g, ok := fembed.GrantFromContext(ctx); ok {
		grant = "present/" + g.Surface + "/" + strings.Join(g.Scopes, ",")
	}
	return render.HTML("<p>viewer:" + viewer + "</p><p>cookie:" + presentHeader(r, "Cookie") +
		"</p><p>authorization:" + presentHeader(r, "Authorization") +
		"</p><p>x-api-key:" + presentHeader(r, "X-API-Key") + // not-a-secret: test fixture
		"</p><p>grant:" + grant + "</p>") // not-a-secret: echoes request headers into test HTML so assertions see what survived the strip
}

func (c *embedSubjectComp) Actions() {
	component.On("embed-probe", func(_ *component.ComponentContext) {})
}

// embedTestScreen is a minimal fembed.Screen for direct fembed.Host tests.
type embedTestScreen struct{ path string }

func (s embedTestScreen) RoutePath() string { return s.path }

type routeOnlyEmbedScreen string

func (s routeOnlyEmbedScreen) RoutePath() string { return string(s) }

type embedFixture struct {
	host    *UIHost
	embed   *fembed.Host
	surface string
}

func newEmbedFixture(t *testing.T, mutate ...func(*fembed.Config)) embedFixture {
	t.Helper()
	application := app.NewApp("Embed Test")
	application.SetDefaultLayout(headerLayout("main", htmlComp("Test Site")))
	reportsScreen := app.NewScreen("/reports", &embedSubjectComp{}).WithTitle("Reports")
	otherScreen := app.NewScreen("/other", &embedSubjectComp{}).WithTitle("Other")
	application.RegisterScreen(reportsScreen, nil)
	application.RegisterScreen(otherScreen, nil)

	cfg := fembed.Config{
		Surfaces: []fembed.Surface{
			{
				Name:    "reports",
				Screen:  reportsScreen,
				Origins: []string{embedTestOrigin, embedTestOrigin2},
				Scopes:  []string{"read"},
				Theme:   fembed.ThemeConfig{AllowTokens: []string{"color-primary"}, MaxVariants: 2},
			},
			{Name: "other", Screen: otherScreen, Origins: []string{embedTestOrigin}},
		},
		Resolve: func(_ context.Context, subject string) (any, error) { return subject, nil },
	}
	for _, m := range mutate {
		m(&cfg)
	}
	eh := newKeyedEmbedHost(t, cfg)
	return embedFixture{host: New(application, WithEmbed(eh)), embed: eh, surface: "reports"}
}

func singleSurfaceEmbedFixture(t *testing.T, name string, scr *app.Screen, mutate ...func(*fembed.Config)) embedFixture {
	t.Helper()
	a := app.NewApp(name)
	a.SetDefaultLayout(bareLayout("main"))
	a.RegisterScreen(scr, nil)
	cfg := fembed.Config{
		Surfaces: []fembed.Surface{{Name: "reports", Screen: scr, Origins: []string{embedTestOrigin}, Scopes: []string{"read"}}},
		Resolve:  func(_ context.Context, subject string) (any, error) { return subject, nil },
	}
	for _, m := range mutate {
		m(&cfg)
	}
	eh := newKeyedEmbedHost(t, cfg)
	return embedFixture{host: New(a, WithEmbed(eh)), embed: eh, surface: "reports"}
}

func policyEmbedFixture(t *testing.T, policy app.Policy) embedFixture {
	t.Helper()
	scr := app.NewScreen("/reports", &embedSubjectComp{}).WithTitle("Reports")
	if policy != nil {
		scr = scr.WithPolicy(policy)
	}
	return singleSurfaceEmbedFixture(t, "Embed Policy Test", scr)
}

func (f embedFixture) do(t *testing.T, method, path string, body string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	for _, m := range mutate {
		m(req)
	}
	return serveReq(f.host, req)
}

func (f embedFixture) get(t *testing.T, path string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodGet, path, "", mutate...)
}

func (f embedFixture) getWithGrant(t *testing.T, path, grant string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodGet, path, "", append([]func(*http.Request){withEmbedGrant(grant)}, mutate...)...)
}

func (f embedFixture) getReportsContent(t *testing.T, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	return f.getWithGrant(t, "/__gofastr/embed/reports/content", f.grantFor(t, "reports"), mutate...)
}

func (f embedFixture) mintNonce(t *testing.T, surface, subject, origin string) string {
	t.Helper()
	nonce, err := f.embed.MintNonce(context.Background(), surface, subject, origin, nil)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	return nonce
}

func (f embedFixture) exchange(t *testing.T, token, origin string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"token": token, "origin": origin})
	return f.do(t, http.MethodPost, "/__gofastr/embed-exchange", string(body))
}

func (f embedFixture) grantFor(t *testing.T, surface string) string {
	t.Helper()
	rec := f.exchange(t, f.mintNonce(t, surface, "user-7", embedTestOrigin), embedTestOrigin)
	wantStatus(t, rec, http.StatusOK)
	grant, exp := decodeEmbedGrant(t, rec)
	if grant == "" || exp <= 0 {
		t.Fatalf("exchange returned unusable grant: grant=%q expires_in_ms=%d", grant, exp)
	}
	return grant
}

func decodeEmbedGrant(t *testing.T, rec *httptest.ResponseRecorder) (string, int64) {
	t.Helper()
	var out struct {
		Grant       string `json:"grant"`
		ExpiresInMS int64  `json:"expires_in_ms"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode grant: %v", err)
	}
	return out.Grant, out.ExpiresInMS
}

func withEmbedGrant(grant string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(embedGrantHeader, grant) }
}

func withEmbedSessionCookies(tok string) func(*http.Request) {
	return func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: tok})
		r.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: tok})
	}
}

func embedThemeParam(t *testing.T, tokens map[string]string) string {
	t.Helper()
	raw, err := json.Marshal(tokens)
	if err != nil {
		t.Fatalf("marshal theme: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func embedThemeSurface(t *testing.T, maxVariants int, allowTokens ...string) (*UIHost, *fembed.ResolvedSurface) {
	t.Helper()
	eh := newKeyedEmbedHost(t, fembed.Config{
		Surfaces: []fembed.Surface{{
			Name:    "reports",
			Screen:  embedTestScreen{"/reports"},
			Origins: []string{embedTestOrigin},
			Theme:   fembed.ThemeConfig{AllowTokens: allowTokens, MaxVariants: maxVariants},
		}},
	})
	ds := New(app.NewApp("variant-test").WithTheme(style.DefaultTheme()), WithEmbed(eh))
	surface, ok := eh.Lookup("reports")
	if !ok {
		t.Fatal("Lookup reports: not found")
	}
	return ds, surface
}

func embedThemeCounts(h *UIHost, surface string) (resolved, used int) {
	h.embedThemes.mu.Lock()
	defer h.embedThemes.mu.Unlock()
	return len(h.embedThemes.resolved[surface]), len(h.embedThemes.used[surface])
}

func frameAncestorsOf(t *testing.T, policy string) string {
	t.Helper()
	for d := range strings.SplitSeq(policy, ";") {
		if d = strings.TrimSpace(d); strings.HasPrefix(d, "frame-ancestors") {
			return d
		}
	}
	t.Fatalf("no frame-ancestors directive in %q", policy)
	return ""
}

func widgetOnlyRoute(path string) []widget.RouteMatcher {
	return []widget.RouteMatcher{func(p string) bool { return p == path }}
}

// serverActionScreenComp registers an action whose ClientJS calls G.serverAction.
type serverActionScreenComp struct{}

func (serverActionScreenComp) Render() render.HTML { return render.HTML("<p>save</p>") }
func (*serverActionScreenComp) Actions() {
	component.On("save", func(*component.ComponentContext) {}, component.WithClientJS(`G.serverAction("save")`))
}

// plainActionScreenComp registers a client-only action (no G.serverAction).
type plainActionScreenComp struct{}

func (plainActionScreenComp) Render() render.HTML { return render.HTML("<p>ok</p>") }
func (*plainActionScreenComp) Actions() {
	component.On("click", func(*component.ComponentContext) {}, component.WithClientJS(`G.setState("n", 1)`))
}

// childActionComp is a screen/child component carrying a server action.
type childActionComp struct{}

func (*childActionComp) Render() render.HTML {
	return render.HTML(`<button data-component="child-action" data-action="save">Save</button>`)
}
func (*childActionComp) Actions() {
	component.On("save", func(*component.ComponentContext) {}, component.WithClientJS(`G.serverAction("save")`))
}

func buildEmbedHostWithScreen(t *testing.T, comp component.Component, route string) (*app.App, *fembed.Host) {
	t.Helper()
	application := app.NewApp("server-action embed")
	scr := app.NewScreen(route, comp)
	application.RegisterScreen(scr, nil)
	eh := newKeyedEmbedHost(t, fembed.Config{
		Surfaces: []fembed.Surface{{Name: "reports", Screen: scr, Origins: []string{embedTestOrigin}}},
	})
	return application, eh
}

func buildEmbedGateHost(t *testing.T, name string, screen *app.Screen, extra ...*app.Screen) *UIHost {
	t.Helper()
	application := app.NewApp(name)
	for _, s := range append([]*app.Screen{screen}, extra...) {
		application.RegisterScreen(s, nil)
	}
	eh := newKeyedEmbedHost(t, fembed.Config{
		Surfaces: []fembed.Surface{{Name: "reports", Screen: screen, Origins: []string{embedTestOrigin}}},
	})
	return New(application, WithEmbed(eh))
}

func panicFromMount(t *testing.T, ds *UIHost) string {
	t.Helper()
	var got any
	func() {
		defer func() { got = recover() }()
		ds.Mount(router.New())
	}()
	switch v := got.(type) {
	case string:
		return strings.TrimSpace(v)
	case error:
		return strings.TrimSpace(v.Error())
	default:
		return ""
	}
}

type adminOnlyActionComp struct{}

func (c *adminOnlyActionComp) Render() render.HTML { return render.Text("admin") }
func (c *adminOnlyActionComp) Actions() {
	component.On("admin-secret-purge", func(_ *component.ComponentContext) {},
		component.WithClientJS("/* admin-only-secret-action */"))
}

func TestEmbedRuntimeDoesNotLeakNonEmbedActions(t *testing.T) {
	application := app.NewApp("Embed Scoped Actions")
	reportsScreen := app.NewScreen("/reports", &embedSubjectComp{}).WithTitle("Reports")
	adminScreen := app.NewScreen("/admin", &adminOnlyActionComp{}).WithTitle("Admin")
	adminSharedScreen := app.NewScreen("/admin-shared", &embedSubjectComp{}).WithTitle("Admin Shared")
	application.RegisterScreen(reportsScreen, nil)
	application.RegisterScreen(adminScreen, nil)
	application.RegisterScreen(adminSharedScreen, nil)

	eh, err := fembed.New(fembed.Config{
		Surfaces: []fembed.Surface{
			{Name: "reports", Screen: reportsScreen, Origins: []string{embedTestOrigin}},
		},
		BurnStore: fembed.NewMemoryBurnStore(),
		Resolve:   func(_ context.Context, subject string) (any, error) { return subject, nil },
	})
	if err != nil {
		t.Fatalf("embed.New: %v", err)
	}
	eh.SetKeys([]byte("nonce-key-nonce-key-nonce-key-32"), []byte("grant-key-grant-key-grant-key-32"))

	host := New(application, WithEmbed(eh))
	rec := httptest.NewRecorder()
	host.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/embed-runtime.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	fullJS := host.GetActionJS()
	if !strings.Contains(fullJS, "admin-secret-purge") {
		t.Fatalf("test setup: full action bundle missing admin action:\n%s", fullJS)
	}
	embedJS := rec.Body.String()
	if !strings.Contains(embedJS, "embed-probe") {
		t.Errorf("embed runtime missing declared surface action:\n%s", embedJS[max(0, len(embedJS)-400):])
	}
	for _, forbidden := range []string{"admin-secret-purge", "admin-only-secret-action", `const id = "admin"`, `const id = "admin-shared"`} {
		if strings.Contains(embedJS, forbidden) {
			t.Errorf("SECURITY: [uihost] unauthenticated /__gofastr/embed-runtime.js leaked non-embed action %q", forbidden)
		}
	}
}
