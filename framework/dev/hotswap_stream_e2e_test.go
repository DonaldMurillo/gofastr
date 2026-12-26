package dev_test

import (
	"context"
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
			// Cut the stream alone: a page cut off while it loads leaves the
			// browser's error page.
			ctx, end := context.WithTimeout(r.Context(), 250*time.Millisecond)
			defer end()
			servers[streams.Add(1)%2].ServeHTTP(w, r.WithContext(ctx))
			panic(http.ErrAbortHandler)
		case "/":
			servers[loads.Add(1)%2].ServeHTTP(w, r)
		default:
			servers[0].ServeHTTP(w, r)
		}
	}))
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")))
	for deadline := time.Now().Add(30 * time.Second); streams.Load() <= 12; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the page asked for %d streams in 30s, want more than 12", streams.Load())
		}
	}
	if n := loads.Load(); n < 2 || n > 3 {
		t.Errorf("the page loaded %d times, want the visit and one or two reloads, one for each server", n)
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
	b.greeting, b.header = "edited", nil
	s.reloadTo(b, "something replaces the Server-Timing header")
	s.want(`document.querySelector('#greeting').textContent`, "edited")
}

func TestHotSwapReloadsWhenTheHeaderGoes(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	b.header, b.greeting = http.Header{"Server-Timing": {"db;dur=5"}}, "edited"
	s.reloadTo(b, "something replaces the Server-Timing header")
	s.want(`document.querySelector('#greeting').textContent`, "edited")
}

// The worker answers for an app that is gone, so its answer is no sign of one.
func TestHotSwapWithAServiceWorker(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.pwa = true
	s := newSwapSite(t, b)
	s.wait(`navigator.serviceWorker.controller`)
	s.do("load through the worker", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")))
	s.mark()
	gone := make(chan struct{})
	leave := sync.OnceFunc(func() {
		h := heldBuild("building", "")
		s.cur.Store(&h)
		close(gone)
	})
	b.primary, b.greeting = "#b00020", "never shown"
	b.css = func(http.ResponseWriter) bool {
		leave()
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

// An address the tab cannot read says nothing about the build, unless the tab
// could read it before.
func TestHotSwapPastAnAssetItCannotRead(t *testing.T) {
	t.Parallel()
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg"/>`)
	}))
	defer store.Close()
	away := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, store.URL+"/x.svg", http.StatusFound)
	}
	drops := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	pic := func(h http.HandlerFunc) func(*router.Router) {
		return func(rt *router.Router) { rt.Get("/pic.svg", h) }
	}
	for name, tc := range map[string]struct {
		first, next func(*router.Router)
		reason      string
	}{
		"a redirect to a file store": {pic(away), pic(away), ""},
		"one that never answers":     {pic(drops), pic(drops), ""},
		"one that answered before":   {drawing("a"), pic(drops), "/pic.svg could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw, b.mount = fixed(`<img alt="" src="/pic.svg">`), tc.first
			s := newSwapSite(t, b)
			s.wait(`performance.getEntriesByName(location.origin + '/pic.svg').length`)
			b.greeting, b.mount = "edited", tc.next
			if tc.reason != "" {
				s.reloadTo(b, tc.reason)
				return
			}
			s.swapTo(b)
			s.want(`document.querySelector('#greeting').textContent`, "edited")
		})
	}
}

// The app that no longer answers for a file is gone, and another is coming.
func TestHotSwapWaitsWhenTheAppGoesWhileItReadsAFile(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.raw, b.mount = fixed(`<img alt="" src="/pic.svg">`), drawing("a")
	s := newSwapSite(t, b)
	gone := make(chan struct{})
	leave := sync.OnceFunc(func() {
		h := heldBuild("building", "")
		s.cur.Store(&h)
		close(gone)
	})
	s.do("listen for errors", chromedp.Evaluate[chromedp.Void](`console.error = (...a) => { window.__wrong = a.join(' '); }; undefined`))
	next := b
	next.greeting = "never shown"
	next.mount = func(rt *router.Router) {
		rt.Get("/pic.svg", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leave(); panic(http.ErrAbortHandler) }))
	}
	s.serve(next.handler(t))
	select {
	case <-gone:
	case <-time.After(15 * time.Second):
		t.Fatal("the page never asked for the image")
	}
	s.do("let the failed read settle", chromedp.Sleep(500*time.Millisecond))
	s.want(`window.__kept + document.querySelector('#greeting').textContent + (window.__wrong || '')`, "truehello")
	b.greeting = "shown"
	s.swapTo(b)
	s.want(`document.querySelector('#greeting').textContent`, "shown")
}

func TestHotSwapWithAPasswordInTheAddress(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	s.do("open the page with a password", chromedp.Navigate(strings.Replace(s.srv.URL, "://", "://ann:secret@", 1)+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")))
	s.mark()
	b.greeting = "edited"
	s.swapTo(b)
	s.want(`document.querySelector('#greeting').textContent`, "edited")
}

// The build that dropped one request still answers, so no new one is coming.
func TestHotSwapReloadsWhenOnlyOneRequestFails(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	b.greeting = "edited"
	h := b.handler(t)
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && r.Header.Get("Sec-Fetch-Dest") == "empty" {
			panic(http.ErrAbortHandler)
		}
		h.ServeHTTP(w, r)
	}))
	s.wait(`document.readyState === 'complete' && !window.__kept`)
	s.want(`window.__gofastrLiveReload.reason + '/' + document.querySelector('#greeting').textContent`, "/ could not be read/edited")
}

// gofastr dev mcp reads the page once the tab is done with a restart.
func TestLiveReloadSaysItIsWaiting(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	const waiting = `window.__gofastrLiveReload.waiting`
	s.wait(waiting + ` === false`)
	s.serve(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	s.wait(waiting)
	s.serve(heldBuild("building", ""))
	s.do("let the tab ask what is building", chromedp.Sleep(700*time.Millisecond))
	s.want(waiting, "true")
	b.greeting = "edited"
	h := b.handler(t)
	s.do("note when it stops waiting", chromedp.Evaluate[chromedp.Void](`(() => {
		const look = setInterval(() => {
			if (window.__gofastrLiveReload.waiting) return;
			clearInterval(look);
			window.__shown = document.querySelector('#greeting').textContent;
		}, 1);
	})()`))
	s.serve(h)
	s.wait(`window.__shown`)
	s.want(`window.__shown`, "edited")
	s.serve(h)
	s.do("drop the stream alone", chromedp.Sleep(700*time.Millisecond))
	s.want(waiting, "false")
	s.serve(heldBuild("build-failed", "boom"))
	s.wait(`document.querySelector('fui-dev-failure')`)
	s.wait(waiting + ` === false`)
}

// Two saves close together: the stream drops again while the first swap loads
// its stylesheet, and gofastr dev sends nothing while it builds.
func TestLiveReloadWaitsForTheSecondOfTwoSaves(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	b.greeting, b.primary = "second", "#b00020"
	asked := make(chan struct{}, 9)
	b.css = func(http.ResponseWriter) bool {
		asked <- struct{}{}
		time.Sleep(time.Second)
		return false
	}
	h := b.handler(t)
	var streams atomic.Int32
	drop := make(chan struct{})
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != dev.LiveReloadStreamURL:
			h.ServeHTTP(w, r)
		case streams.Add(1) == 1:
			ctx, cancel := context.WithCancel(r.Context())
			go func() { <-drop; cancel() }()
			h.ServeHTTP(w, r.WithContext(ctx))
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	<-asked
	close(drop)
	s.wait(`document.querySelector('#greeting').textContent === 'second'`)
	s.do("let the swap end", chromedp.Sleep(500*time.Millisecond))
	s.want(`window.__gofastrLiveReload.waiting`, "true")
}

// The app stops answering in the middle of a swap, and its stream has not
// dropped yet.
func TestLiveReloadWaitsWhenTheAppGoesDuringASwap(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	h, held := b.handler(t), heldBuild("building", "")
	var gone atomic.Bool
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gone.Load() && r.URL.Path != dev.LiveReloadStreamURL {
			held.ServeHTTP(w, r)
			return
		}
		gone.CompareAndSwap(false, r.URL.Path == "/")
		h.ServeHTTP(w, r)
	}))
	s.wait(`performance.getEntriesByName(location.origin + '/__livereload.js').length > 1`)
	s.do("let the swap end", chromedp.Sleep(300*time.Millisecond))
	s.want(`window.__gofastrLiveReload.waiting + '/' + window.__kept`, "true/true")
}

// Off this machine the app serves no stream, so nothing is to come.
func TestLiveReloadWaitsForNoStreamItWasRefused(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	h := b.handler(t)
	var asked atomic.Int32
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == dev.LiveReloadStreamURL {
			http.NotFound(w, r)
			if r.Referer() != s.srv.URL+"/" {
				asked.Add(1)
			}
			return
		}
		h.ServeHTTP(w, r)
	}))
	s.do("open a page", chromedp.Navigate(s.srv.URL+"/other"), chromedp.WaitReady(chromedp.CSS("#panel")))
	for deadline := time.Now().Add(5 * time.Second); asked.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	s.do("let the tab hear of it", chromedp.Sleep(300*time.Millisecond))
	s.want(`window.__gofastrLiveReload.waiting`, "false")
}

func TestHotSwapReloadsUnderAnOverlay(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	asked, release := make(chan struct{}), make(chan struct{})
	answer := sync.OnceFunc(func() { close(release) })
	defer answer()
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
	answer()
	s.wait(`document.readyState === 'complete' && !window.__kept`)
	s.want(`window.__gofastrLiveReload.reason + location.pathname`, "the page moved on while the swap was loading/other")
}

// follow asks a stream that drops ever less often, and gives up on one that a
// server keeps refusing unless it is told to insist.
// followed answers each path the page follows: with a stream that ends at
// once when opens says so for that request, with a 404 otherwise.
type followed struct {
	asks  atomic.Int32
	opens func(ask int32) bool
}

func (f *followed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !f.opens(f.asks.Add(1)) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprint(w, "event: ready\ndata: 1\n\n")
}

func TestFollowSlowsDownAndGivesUp(t *testing.T) {
	t.Parallel()
	path := chromedptest.BrowserPath(t)
	if strings.Count(devmode.FollowJS, "? 2000 :") != 1 {
		t.Fatal("follow.js no longer waits 2000 ms after a refusal")
	}
	never := func(int32) bool { return false }
	later := &followed{opens: func(ask int32) bool { return ask == 1 }}
	insist, refused := &followed{opens: never}, &followed{opens: never}
	ends := &followed{opens: func(int32) bool { return true }}
	// Refused 15 times, open once, refused again: the count starts over.
	back := &followed{opens: func(ask int32) bool { return ask == 1 || ask == 17 }}
	mux := http.NewServeMux()
	mux.Handle("/later", later)
	mux.Handle("/insist", insist)
	mux.Handle("/never", refused)
	mux.Handle("/ends", ends)
	mux.Handle("/back", back)
	mux.HandleFunc("/dead", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `<!doctype html><script src="/follow.js"></script>`)
	})
	mux.HandleFunc("/follow.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = fmt.Fprint(w, strings.Replace(devmode.FollowJS, "? 2000 :", "? 10 :", 1)+`
			window.refusals = window.drops = window.nevers = 0;
			follow('/later', () => {}, { refused: () => window.refusals++ });
			follow('/insist', () => {}, { insist: true });
			follow('/dead', () => {}, { down: () => window.drops++ });
			follow('/ends', () => {});
			follow('/never', () => {}, { refused: () => window.nevers++ });
			follow('/back', () => {});`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.Sleep(6*time.Second))
	var refusals, drops, nevers int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.refusals`, &refusals), chromedptest.EvalInto(`window.drops`, &drops),
		chromedptest.EvalInto(`window.nevers`, &nevers))
	for _, c := range []struct {
		what     string
		got      int
		min, max int
	}{
		{"asks of a stream refused after it was open", int(later.asks.Load()), 21, 21},
		{"refusals it reported", refusals, 20, 20},
		{"asks of a refused stream with insist", int(insist.asks.Load()), 30, 1 << 30},
		{"asks of a dead address in six seconds", drops, 15, 30},
		{"asks of a stream that opens and ends", int(ends.asks.Load()), drops + 5, 1 << 30},
		{"asks of a stream that never opened", int(refused.asks.Load()), 1, 1},
		{"refusals it reported", nevers, 0, 0},
		{"asks of a stream that opened between refusals", int(back.asks.Load()), 37, 37},
	} {
		if c.got < c.min || c.got > c.max {
			t.Errorf("%s: %d, want %d to %d", c.what, c.got, c.min, c.max)
		}
	}
}

// The waits of follow, read from a page whose timers are done at once.
func TestFollowWaits(t *testing.T) {
	t.Parallel()
	path := chromedptest.BrowserPath(t)
	mux := http.NewServeMux()
	mux.Handle("/refused", &followed{opens: func(ask int32) bool { return ask == 1 }})
	mux.HandleFunc("/dead", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `<!doctype html><script src="/follow.js"></script>`)
	})
	mux.HandleFunc("/follow.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = fmt.Fprint(w, devmode.FollowJS+`
			const later = setTimeout, waits = window.waits = { '/dead': [], '/refused': [] }, said = window.said = [];
			console.warn = (...a) => said.push(a.join(' '));
			let on = '';
			window.setTimeout = (f, ms) => { const at = on; waits[at].push(ms); return later(() => { on = at; f(); }, 0); };
			const Stream = EventSource;
			window.EventSource = class extends Stream {
				constructor(url) { super(url); this.addEventListener('error', () => { on = url; }); }
			};
			follow('/dead', () => {});
			follow('/refused', () => {});`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	s := &swapSite{t: t, srv: srv, ctx: chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))}
	s.do("open the page", chromedp.Navigate(srv.URL+"/"))
	s.wait(`waits['/dead'].length > 100 && said.length`)
	s.want(`[0, 19, 20, 40, 79, 99].map((i) => waits['/dead'][i]).join()`, "150,150,525,1025,2000,2000")
	s.want(`waits['/refused'].join()`, "150"+strings.Repeat(",2000", 19))
	s.want(`said.join()`, "[gofastr] the server refused /refused 20 times in a row, so this tab no longer follows it. Reload the page.")
}

func TestFailurePanelByKeyboard(t *testing.T) {
	t.Parallel()
	const at = `(document.activeElement.shadowRoot?.activeElement || document.activeElement).localName + '/' + document.activeElement.id`
	key := func(s *swapSite, combo string) {
		s.t.Helper()
		s.do("press "+combo, chromedp.KeyEvent(combo))
	}
	b := firstBuild()
	s := newSwapSite(t, b)
	s.do("open the modal", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#quick-in")))
	// Tab in a modal needs a module the broken build cannot serve.
	s.wait(`document.activeElement.id === 'quick-in' && window.__gofastr.loadedModules.overlay`)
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

// One more broken build does not take the focus off the report, and a screen
// reader hears its title.
func TestFailurePanelWhileItIsRead(t *testing.T) {
	t.Parallel()
	s := newSwapSite(t, firstBuild())
	fail := func(out string) {
		t.Helper()
		s.serve(heldBuild("build-failed", out))
		s.wait(`document.querySelector('fui-dev-failure')?.shadowRoot.querySelector('pre')?.textContent === '` + out + `'`)
	}
	fail("boom.go:3:1")
	s.do("read the output", chromedp.Evaluate[chromedp.Void](`document.querySelector('fui-dev-failure').shadowRoot.querySelector('pre').focus()`))
	fail("boom.go:4:1")
	s.want(`document.activeElement.shadowRoot?.activeElement.localName`, "pre")
	s.want(`(() => { const p = document.querySelector('fui-dev-failure'), said = p.shadowRoot.querySelector('[role=alert]').textContent; return said !== '' && said === p.getAttribute('aria-label'); })()`, "true")
}

func TestFailurePanelOverAPopover(t *testing.T) {
	t.Parallel()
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

// The dialog or popover on top is the one opened last, wherever it is in the
// page. Everything outside a modal dialog is inert.
func TestFailurePanelInsideTheLastOneOpened(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ markup, open, top string }{
		"dialogs":            {`<dialog id="a"><p>a</p></dialog><dialog id="b"><p>b</p></dialog>`, `document.querySelector('#b').showModal(); document.querySelector('#a').showModal()`, "a"},
		"again":              {`<dialog id="a"><p>a</p></dialog><dialog id="b"><p>b</p></dialog>`, `const [a, b] = document.querySelectorAll('dialog'); a.showModal(); b.showModal(); a.close(); a.showModal()`, "a"},
		"closed":             {`<dialog id="a"><p>a</p></dialog><dialog id="b"><p>b</p></dialog>`, `const [a, b] = document.querySelectorAll('dialog'); a.showModal(); b.showModal(); b.close()`, "a"},
		"before this script": {`<dialog id="a"><p>a</p></dialog><script>document.querySelector('#a').showModal()</script>`, ``, "a"},
		"a manual popover":   {`<dialog id="a"><p>a</p><div id="t" popover="manual">t</div></dialog>`, `document.querySelector('#a').showModal(); document.querySelector('#t').showPopover()`, "a"},
		"a popover behind":   {`<dialog id="a"><p>a</p></dialog><div id="t" popover>t</div>`, `document.querySelector('#a').showModal(); document.querySelector('#t').showPopover()`, "a"},
		"popovers":           {`<div id="a" popover>a</div><div id="b" popover><button popovertarget="a">a</button></div>`, `document.querySelector('#b').showPopover(); document.querySelector('#b button').click()`, "a"},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(tc.markup)
			s := newSwapSite(t, b)
			s.do("open them", chromedp.Evaluate[chromedp.Void](`(() => { `+tc.open+`; })()`))
			s.serve(heldBuild("build-failed", "boom.go:3:1"))
			s.wait(`document.querySelector('fui-dev-failure')?.matches(':popover-open')`)
			s.want(`document.querySelector('fui-dev-failure').parentNode.id`, tc.top)
			var x, y float64
			_, _ = fmt.Sscan(s.eval(`(() => { const r = document.querySelector('fui-dev-failure').shadowRoot.querySelector('button').getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2].join(' '); })()`), &x, &y)
			s.do("hide the report", chromedp.MouseClickXY(x, y))
			s.want(`document.querySelector('fui-dev-failure')`, "null")
			s.want(`document.querySelector('#`+tc.top+`').matches(':modal, :popover-open')`, "true")
		})
	}
}

// A script of the page may take out the dialog that the report is in.
func TestFailurePanelOutlivesItsDialog(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.raw = fixed(`<div id="box"><dialog id="d"><p>d</p></dialog></div>`)
	s := newSwapSite(t, b)
	s.do("open the dialog", chromedp.Evaluate[chromedp.Void](`document.querySelector('#d').showModal()`))
	s.serve(heldBuild("build-failed", "boom.go:3:1"))
	s.wait(`document.querySelector('fui-dev-failure')?.parentNode.id === 'd'`)
	s.do("take it out", chromedp.Evaluate[chromedp.Void](`document.querySelector('#box').replaceChildren()`))
	s.wait(`document.querySelector('fui-dev-failure')?.matches(':popover-open')`)
}

// Whatever opens or closes while the report shows, the report stays on top.
// Older browsers send no toggle event for a dialog.
func TestFailurePanelStaysOnTop(t *testing.T) {
	t.Parallel()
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
