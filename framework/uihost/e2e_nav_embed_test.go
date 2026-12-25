package uihost

import (
	"context"
	"encoding/json"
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

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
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
