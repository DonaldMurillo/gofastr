package dev_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
)

func TestHotSwapFollowsARedirect(t *testing.T) {
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<!doctype html><title>Away</title><p id="away">away</p>`)
	}))
	t.Cleanup(away.Close)
	b := firstBuild()
	s := newSwapSite(t, b)
	b.redirect = "/other"
	s.reloadTo(b, "the new build redirects this page or answers it with an error")
	s.want(`location.pathname`, "/other")

	b.redirect = ""
	s = newSwapSite(t, b)
	b.redirect = away.URL
	s.serve(b.handler(t))
	s.wait(`document.querySelector('#away')`)
}

// The console says why the page was loaded again, once.
func TestHotSwapSaysWhyItReloaded(t *testing.T) {
	b := firstBuild()
	s := newSwapSite(t, b)
	var mu sync.Mutex
	var said []string
	if err := chromedp.Listen(s.ctx, func(ev any) {
		if e, ok := ev.(*runtime.EventConsoleAPICalled); ok && len(e.Args) > 0 && strings.Contains(string(e.Args[0].Value), "reloaded the page") {
			mu.Lock()
			said = append(said, string(e.Args[0].Value))
			mu.Unlock()
		}
	}); err != nil {
		t.Fatal(err)
	}
	next := b.handler(t)
	var asked atomic.Bool
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == manifest && !asked.Swap(true):
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/":
			serveEdited(w, r, next, manifest+"?", manifest+"?edited&amp;")
		default:
			next.ServeHTTP(w, r)
		}
	}))
	s.wait(`document.readyState === 'complete' && !window.__kept`)
	s.do("reload by hand", chromedp.Reload(), chromedp.WaitReady(chromedp.CSS("#greeting")))
	s.wait(`window.__gofastrLiveReload?.ready`)
	s.want(`window.__gofastrLiveReload.reason`, "")
	mu.Lock()
	defer mu.Unlock()
	if want := []string{`"[gofastr] reloaded the page: /__gofastr/manifest.js answered 500"`}; !slices.Equal(said, want) {
		t.Errorf("the console says %q, want %q", said, want)
	}
}

func TestHotSwapReloadsAPageWithoutTheRuntime(t *testing.T) {
	b := firstBuild()
	b.mount = func(rt *router.Router) {
		rt.Get("/plain", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<!doctype html><html><head><title>Plain</title></head><body><p id="plain">plain</p></body></html>`)
		}))
	}
	s := newSwapSite(t, b)
	s.do("open the plain page", chromedp.Navigate(s.srv.URL+"/plain"), chromedp.WaitReady(chromedp.CSS("#plain")))
	s.wait(`window.__gofastrLiveReload?.build`)
	s.do("mark it", chromedp.Evaluate[chromedp.Void](`window.__kept = true`))
	s.reloadTo(b, "this page does not run the GoFastr runtime")
}

// The page's address can change without a navigation.
func TestHotSwapAfterAnAddressChange(t *testing.T) {
	const search = `history.replaceState(history.state, '', '?q=1')`
	b := firstBuild()
	s := newSwapSite(t, b)
	s.do("put a search in the address", chromedp.Evaluate[chromedp.Void](search))
	s.wait(`window.__gofastrLiveReload.ready`)
	b.greeting = "edited"
	s.swapTo(b)
	s.want(`document.querySelector('#greeting').textContent + location.search`, "edited?q=1")

	// Some browsers have no Navigation API to say so.
	b.head = `<script>Object.defineProperty(window, 'navigation', { value: undefined })</script>`
	s = newSwapSite(t, b)
	s.want(`window.navigation`, "undefined")
	s.do("follow the link", chromedp.Click(chromedp.CSS("#to-other")), chromedp.WaitVisible(chromedp.CSS("#panel")))
	s.wait(`window.__gofastrLiveReload.ready`)
	b.greeting = "edited again"
	s.swapTo(b)
	s.want(`document.querySelector('#greeting').textContent + location.pathname`, "edited again/other")
	s.do("put a search in the address", chromedp.Evaluate[chromedp.Void](search))
	s.reloadTo(b, "the address changed")
}

// A navigation brings part of the page. What the page did to the rest is
// still the page's.
func TestHotSwapRemembersThePageAcrossANavigation(t *testing.T) {
	b := firstBuild()
	b.panel = "one"
	s := newSwapSite(t, b)
	s.do("change the panel", chromedp.Evaluate[chromedp.Void](`document.querySelector('#side-note').firstChild.data = 'mine'`),
		chromedp.Click(chromedp.CSS("#to-other")), chromedp.WaitVisible(chromedp.CSS("#panel")))
	s.mark()
	b.panel = "two"
	s.reloadTo(b, "the page has changed the text the edit touches")
	s.want(texts("#side-note"), "two")
}

// Two servers behind one address, each naming the other's build stale.
func TestReloadsEndWhenTwoServersTakeTurns(t *testing.T) {
	path := chromedptest.BrowserPath(t)
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_SWAP", "0")
	b := firstBuild()
	servers := []http.Handler{b.handler(t), b.handler(t)}
	var loads, streams atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case dev.LiveReloadStreamURL:
			servers[streams.Add(1)%2].ServeHTTP(w, r)
		case "/":
			servers[loads.Add(1)%2].ServeHTTP(w, r)
		default:
			servers[0].ServeHTTP(w, r)
		}
	}))
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")))
	for range 12 {
		srv.CloseClientConnections()
		time.Sleep(250 * time.Millisecond)
	}
	if n := loads.Load(); n > 3 {
		t.Errorf("the page loaded %d times, want the visit and one reload per server at most", n)
	}
}

// An address that offers no stream, such as 0.0.0.0, has nothing to swap.
func TestHotSwapReadsNothingWithoutAStream(t *testing.T) {
	path := chromedptest.BrowserPath(t)
	t.Setenv("GOFASTR_DEV", "1")
	b := firstBuild()
	b.files = map[string]string{"/extra.js": ""}
	app := b.handler(t)
	var pages, scripts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case dev.LiveReloadStreamURL:
			http.NotFound(w, r)
			return
		case "/", "/other":
			pages.Add(1)
		case "/extra.js":
			scripts.Add(1)
			w.Header().Set("Cache-Control", "no-store")
		}
		app.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")),
		chromedp.Click(chromedp.CSS("#to-other")), chromedp.WaitVisible(chromedp.CSS("#panel")), chromedp.Sleep(600*time.Millisecond))
	if pages.Load() != 2 || scripts.Load() != 1 {
		t.Errorf("two pages were asked for %d times and their script %d times, want 2 and 1", pages.Load(), scripts.Load())
	}
}

func TestHotSwapNamesAReplacedServerTimingHeader(t *testing.T) {
	b := firstBuild()
	b.header = http.Header{"Server-Timing": {"db;dur=5"}}
	path := chromedptest.BrowserPath(t)
	t.Setenv("GOFASTR_DEV", "1")
	s := &swapSite{t: t}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*s.cur.Load()).ServeHTTP(w, r) }))
	t.Cleanup(func() { s.srv.CloseClientConnections(); s.srv.Close() })
	s.serve(b.handler(t))
	s.ctx = chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
	s.do("open the page", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")))
	s.wait(`window.__gofastrLiveReload?.build`)
	s.do("let the page be read", chromedp.Sleep(400*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__kept = true`))
	b.greeting = "edited"
	s.reloadTo(b, "something replaces the Server-Timing header")
	s.want(`document.querySelector('#greeting').textContent`, "edited")
}

// The worker answers for an app that is gone, so its answer is no sign of one.
func TestHotSwapWithAServiceWorker(t *testing.T) {
	b := firstBuild()
	b.pwa = true
	s := newSwapSite(t, b)
	s.wait(`navigator.serviceWorker.controller`)
	s.do("load through the worker", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")))
	s.mark()
	gone := make(chan struct{})
	b.primary, b.greeting = "#b00020", "never shown"
	b.css = func(http.ResponseWriter) bool {
		h := heldBuild("building", "")
		s.cur.Store(&h)
		close(gone)
		panic(http.ErrAbortHandler)
	}
	s.serve(b.handler(t))
	select {
	case <-gone:
	case <-time.After(15 * time.Second):
		t.Fatal("the page never asked for the new app.css")
	}
	s.do("let the failed load settle", chromedp.Sleep(500*time.Millisecond))
	s.want(`window.__kept + document.querySelector('#greeting').textContent`, "truehello")
	b.css, b.primary, b.greeting = nil, "#b00021", "shown"
	s.swapTo(b)
	s.want(`document.querySelector('#greeting').textContent`, "shown")
}

func TestHotSwapReloadsUnderAnOverlay(t *testing.T) {
	b := firstBuild()
	b.over = true
	s := newSwapSite(t, b)
	s.do("open the other page over this one", chromedp.Click(chromedp.CSS("#to-other")), chromedp.WaitVisible(chromedp.CSS("#cui-intercept #panel")))
	s.wait(`window.__gofastrLiveReload.ready`)
	b.greeting = "edited"
	s.reloadTo(b, "a page is open over another one")
	s.want(`document.querySelector('#greeting').textContent + location.pathname`, "edited/other")
}

// The page moves on while the swap waits for a stylesheet.
func TestHotSwapStopsWhenThePageMovesOn(t *testing.T) {
	b := firstBuild()
	s := newSwapSite(t, b)
	asked, release := make(chan struct{}), make(chan struct{})
	b.primary, b.greeting = "#b00020", "edited"
	b.css = func(http.ResponseWriter) bool {
		select {
		case <-asked:
		default:
			close(asked)
			<-release
		}
		return false
	}
	s.serve(b.handler(t))
	select {
	case <-asked:
	case <-time.After(15 * time.Second):
		t.Fatal("the page never asked for the new app.css")
	}
	s.do("leave the page", chromedp.Click(chromedp.CSS("#to-other")), chromedp.WaitVisible(chromedp.CSS("#panel")))
	close(release)
	s.wait(`document.readyState === 'complete' && !window.__kept`)
	s.want(`window.__gofastrLiveReload.reason + location.pathname`, "the page moved on while the swap was loading/other")
}

// follow asks a stream that drops ever less often, and gives up on one that a
// server keeps refusing unless it is told to insist.
func TestFollowSlowsDownAndGivesUp(t *testing.T) {
	path := chromedptest.BrowserPath(t)
	if strings.Count(devmode.FollowJS, "? 2000 :") != 1 {
		t.Fatal("follow.js no longer waits 2000 ms after a refusal")
	}
	js := strings.Replace(devmode.FollowJS, "? 2000 :", "? 10 :", 1)
	var asks [3]atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ready := func() {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: ready\ndata: 1\n\n")
		}
		switch r.URL.Path {
		case "/":
			_, _ = fmt.Fprint(w, `<!doctype html><script src="/follow.js"></script>`)
		case "/follow.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = fmt.Fprint(w, js+`
				window.refusals = window.drops = window.ends = window.nevers = 0;
				follow('/later', () => {}, { refused: () => window.refusals++ });
				follow('/insist', () => {}, { insist: true });
				follow('/dead', () => {}, { down: () => window.drops++ });
				follow('/ends', () => {}, { down: () => window.ends++ });
				follow('/never', () => {}, { refused: () => window.nevers++ });
				follow('/back', () => {});`)
		case "/later":
			if asks[0].Add(1) == 1 {
				ready()
				return
			}
			http.NotFound(w, r)
		case "/insist":
			asks[1].Add(1)
			http.NotFound(w, r)
		case "/dead":
			panic(http.ErrAbortHandler)
		case "/ends":
			ready()
		case "/never":
			http.NotFound(w, r)
		case "/back":
			// Refused 15 times, open once, refused again: the count starts over.
			if n := asks[2].Add(1); n == 1 || n == 17 {
				ready()
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.Sleep(6*time.Second))
	var refusals, drops, ends, nevers int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.refusals`, &refusals), chromedptest.EvalInto(`window.drops`, &drops),
		chromedptest.EvalInto(`window.ends`, &ends), chromedptest.EvalInto(`window.nevers`, &nevers))
	if n := asks[0].Load(); n != 21 || refusals != 20 {
		t.Errorf("a stream refused after it was open was asked %d times and reported %d, want 21 and 20", n, refusals)
	}
	if n := asks[1].Load(); n < 30 {
		t.Errorf("with insist, a refused stream was asked %d times, want no end", n)
	}
	if drops < 15 || drops > 30 {
		t.Errorf("a dead address was asked %d times in six seconds, want about 25", drops)
	}
	if ends < drops+5 {
		t.Errorf("a stream that opens and ends was asked %d times and a dead address %d, want no slowing down", ends, drops)
	}
	if nevers != 0 {
		t.Errorf("a stream that never opened reported %d refusals, want none", nevers)
	}
	if n := asks[2].Load(); n != 37 {
		t.Errorf("a stream that opened between refusals was asked %d times, want 37", n)
	}
}

func TestFailurePanelByKeyboard(t *testing.T) {
	const at = `(document.activeElement.shadowRoot?.activeElement || document.activeElement).localName + '/' + document.activeElement.id`
	key := func(s *swapSite, combo string) {
		s.t.Helper()
		s.do("press "+combo, chromedp.KeyEvent(combo))
	}
	b := firstBuild()
	s := newSwapSite(t, b)
	s.do("open the modal", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#quick-in")))
	s.wait(`document.activeElement.id === 'quick-in'`)
	fail := func() {
		t.Helper()
		s.serve(heldBuild("build-failed", strings.Repeat("boom.go:3:1: undefined: x\n", 80)))
		s.wait(`document.querySelector('fui-dev-failure')?.matches(':popover-open')`)
	}
	const tab, esc = "\t", "\x1b"
	fail()
	key(s, tab)
	s.want(at, "button/")
	key(s, tab)
	s.want(at, "pre/")
	key(s, tab)
	s.want(`document.querySelector('#quick-in').closest('dialog').contains(document.activeElement) && document.activeElement.localName !== 'fui-dev-failure'`, "true")
	s.do("back to the field", chromedp.Focus(chromedp.CSS("#quick-in")))
	key(s, tab)
	key(s, esc)
	s.want(`document.querySelector('fui-dev-failure')`, "null")
	s.want(at, "input/quick-in")
	s.want(`document.querySelector('#quick-in').closest('dialog').matches(':modal')`, "true")
	key(s, esc)
	s.wait(`!document.querySelector('#quick-in')`)
}

func TestFailurePanelOverAPopover(t *testing.T) {
	b := firstBuild()
	b.raw = fixed(`<button id="pop" popovertarget="box">Pop</button><div id="box" popover><input id="in-box"></div><dialog id="native"><p>native</p></dialog><details id="more"><summary>More</summary>x</details>`)
	s := newSwapSite(t, b)
	s.do("open it and type", chromedp.Click(chromedp.CSS("#pop")), chromedp.WaitVisible(chromedp.CSS("#in-box")), chromedp.SendKeys(chromedp.CSS("#in-box"), "kept"))
	s.serve(heldBuild("build-failed", "boom.go:3:1"))
	s.wait(`document.querySelector('fui-dev-failure')?.matches(':popover-open')`)
	const hide = `(() => { const r = document.querySelector('fui-dev-failure').shadowRoot.querySelector('button').getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2].join(' '); })()`
	press := func(part string) {
		t.Helper()
		var x, y float64
		_, _ = fmt.Sscan(s.eval(strings.Replace(hide, "'button'", "'"+part+"'", 1)), &x, &y)
		s.do("press "+part, chromedp.MouseClickXY(x, y))
	}
	const open = `document.querySelector('#box').matches(':popover-open') + '/' + document.querySelector('#in-box').value + '/' + document.activeElement.id`
	press("p")
	s.want(open, "true/kept/in-box")
	s.do("listen as a menu does", chromedp.Evaluate[chromedp.Void](`document.addEventListener('click', () => { window.__outside = true; })`))
	press("button")
	s.want(`document.querySelector('fui-dev-failure')`, "null")
	s.want(`window.__outside`, "undefined")
	s.want(open, "true/kept/in-box")
}

// Whatever opens or closes while the report shows, the report stays on top.
// Older browsers send no toggle event for a dialog.
func TestFailurePanelStaysOnTop(t *testing.T) {
	const onTop = `(() => {
		const el = document.querySelector('fui-dev-failure'), r = el?.getBoundingClientRect();
		return el?.matches(':popover-open') && document.elementFromPoint(r.left + r.width / 2, r.top + 8) === el;
	})()`
	for _, old := range []bool{false, true} {
		t.Run(fmt.Sprintf("without dialog toggle events %v", old), func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(`<div id="box" popover="manual"><p>box</p></div><dialog id="native"><p>native</p></dialog>`)
			s := newSwapSite(t, b)
			run := func(js string) {
				t.Helper()
				s.do(js, chromedp.Evaluate[chromedp.Void](js+`; undefined`))
				s.do("let the report move", chromedp.Sleep(150*time.Millisecond))
				s.wait(onTop)
			}
			if old {
				s.do("send no toggle events", chromedp.Evaluate[chromedp.Void](`window.addEventListener('toggle', (e) => { if (e.target.localName === 'dialog') e.stopImmediatePropagation(); }, true)`))
			}
			s.do("open the modal once, while the app can answer", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#quick-in")), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('quick')`))
			s.wait(`!document.querySelector('#quick-in')`)
			s.do("make the box cover the page", chromedp.Evaluate[chromedp.Void](`document.querySelector('#box').style.cssText = document.querySelector('#native').style.cssText = 'position: fixed; inset: 0; width: 100vw; height: 100vh; max-width: none; max-height: none; box-sizing: border-box'; undefined`))
			s.serve(heldBuild("build-failed", "boom.go:3:1"))
			s.wait(onTop)
			run(`document.querySelector('#box').showPopover()`)
			run(`document.querySelector('#box').hidePopover()`)
			if !old {
				run(`document.querySelector('#native').showModal()`)
			} else {
				s.do("open a dialog, fail again", chromedp.Evaluate[chromedp.Void](`document.querySelector('#native').showModal()`))
				s.serve(heldBuild("build-failed", "boom.go:3:2"))
				s.wait(onTop)
			}
			run(`document.querySelector('#native').close()`)
			run(`document.querySelector('#open').click()`)
			s.wait(`document.querySelector('#quick-in')`)
			s.wait(`document.querySelector('fui-dev-failure').closest('dialog')`)
			run(`window.__gofastr.closeWidget('quick')`)
			s.want(`!document.querySelector('fui-dev-failure').closest('dialog')`, "true")
		})
	}
}
