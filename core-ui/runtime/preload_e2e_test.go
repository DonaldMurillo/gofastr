package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

type preloadReq struct {
	Path     string
	Prefetch bool
}

func preloadDoc(routesJSON, key, side, inner string) string {
	return htmlDoc(
		`<title>t</title><script type="application/json" id="gofastr-routes">`+routesJSON+`</script>`,
		`<div data-cui-layout="site" data-cui-layout-key="`+key+`">`+side+
			`<main role="main" tabindex="-1" data-cui-layout-slot="`+key+`">`+inner+`</main></div>`,
	)
}

func newPreloadURL(t *testing.T) (string, func() []preloadReq) {
	t.Helper()
	var mu sync.Mutex
	var reqs []preloadReq
	record := func(r *http.Request) {
		mu.Lock()
		reqs = append(reqs, preloadReq{Path: r.URL.Path, Prefetch: r.Header.Get("X-Gofastr-Prefetch") == "1"})
		mu.Unlock()
	}
	requests := func() []preloadReq {
		mu.Lock()
		defer mu.Unlock()
		return append([]preloadReq(nil), reqs...)
	}
	const routesJSON = `[{"path":"/hub","layouts":["l:site"]},{"path":"/detail","layouts":["l:site"],"preload":"hover"},{"path":"/moved","layouts":["l:site"],"preload":"hover"},{"path":"/eager","layouts":["l:site"],"preload":"eager"},{"path":"/pop","layouts":["l:site"],"preload":"hover","intercept":{"from":"/hub","as":"drawer"}}]`
	const hubInner = `<h1 id="hub-screen">Hub</h1><a id="to-detail" href="/detail">Detail</a><a id="to-pop" href="/pop">Pop</a><a id="to-moved" href="/moved">Moved</a>`
	serve := func(title, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			record(r)
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", title)
				w.Header().Set("X-Gofastr-Swap", "l:site")
				writeHTML(w, body)
				return
			}
			writeHTML(w, preloadDoc(routesJSON, "l:site", "", body))
		}
	}
	base := newRuntimeSite(t,
		route("/hub", serve("Hub", hubInner)),
		route("/detail", serve("Detail", `<h1 id="detail-screen">Detail</h1>`)),
		route("/eager", serve("Eager", `<h1 id="eager-screen">Eager</h1>`)),
		route("/moved", func(w http.ResponseWriter, r *http.Request) {
			record(r)
			http.Redirect(w, r, "/detail", http.StatusSeeOther)
		}),
		route("/pop", func(w http.ResponseWriter, r *http.Request) {
			record(r)
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "Pop")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			writeHTML(w, `<div id="pop-overlay">Pop</div>`)
		}),
	)
	return base, requests
}

func countReqs(reqs []preloadReq, path string) (total, prefetch int) {
	for _, r := range reqs {
		if r.Path == path {
			total++
			if r.Prefetch {
				prefetch++
			}
		}
	}
	return
}

func hoverEl(tab *e2eTab, id string) {
	tab.t.Helper()
	tab.eval(fmt.Sprintf(`document.getElementById(%q).dispatchEvent(new PointerEvent('pointerover', {bubbles: true}))`, id))
}

func TestHoverPrefetchServesClick(t *testing.T) {
	t.Parallel()
	base, requests := newPreloadURL(t)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(500 * time.Millisecond)
	hoverEl(tab, "to-detail")
	time.Sleep(400 * time.Millisecond)
	tab.click("#to-detail")
	tab.waitVisible("#detail-screen")
	time.Sleep(200 * time.Millisecond)

	reqs := requests()
	if total, pf := countReqs(reqs, "/detail"); pf != 1 || total != 1 {
		t.Errorf("/detail total=%d prefetch=%d, want 1 and 1", total, pf)
	}
	if et, ep := countReqs(reqs, "/eager"); et == 0 || ep != et {
		t.Errorf("/eager total=%d prefetch=%d, want >0 all prefetch", et, ep)
	}
}

func TestPrefetchedRedirectNotCached(t *testing.T) {
	t.Parallel()
	base, requests := newPreloadURL(t)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	hoverEl(tab, "to-moved")
	time.Sleep(400 * time.Millisecond)
	tab.click("#to-moved")
	tab.waitVisible("#detail-screen")
	if _, pf := countReqs(requests(), "/moved"); pf != 1 {
		t.Fatalf("/moved prefetch = %d, want 1", pf)
	}
	if p := tab.evalStr(`location.pathname`); p != "/detail" {
		t.Errorf("redirected click left path %q, want /detail", p)
	}
}

func TestInterceptedRouteNeverPrefetched(t *testing.T) {
	t.Parallel()
	base, requests := newPreloadURL(t)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	hoverEl(tab, "to-pop")
	time.Sleep(400 * time.Millisecond)
	if _, pf := countReqs(requests(), "/pop"); pf != 0 {
		t.Errorf("intercepting route prefetched %d times, want 0", pf)
	}
}

func TestPrefetchTTLExpiryRefetches(t *testing.T) {
	t.Parallel()
	base, requests := newPreloadURL(t)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	tab.eval(`__gofastr._preloadTTLms = 50`)
	hoverEl(tab, "to-detail")
	time.Sleep(500 * time.Millisecond)
	tab.click("#to-detail")
	tab.waitVisible("#detail-screen")
	if total, pf := countReqs(requests(), "/detail"); pf != 1 || total != 2 {
		t.Errorf("/detail total=%d prefetch=%d, want 2 and 1", total, pf)
	}
}

func TestInvalidateEvictsPrefetched(t *testing.T) {
	t.Parallel()
	base, requests := newPreloadURL(t)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	hoverEl(tab, "to-detail")
	time.Sleep(400 * time.Millisecond)
	tab.eval(`__gofastr.invalidate('/detail')`)
	tab.click("#to-detail")
	tab.waitVisible("#detail-screen")
	if total, pf := countReqs(requests(), "/detail"); pf != 1 || total != 2 {
		t.Errorf("/detail total=%d prefetch=%d, want 2 and 1", total, pf)
	}
}

type prefetchPriorities struct {
	mu   sync.Mutex
	prio map[string]string
}

func listenPrefetchPriorities(ctx context.Context) *prefetchPriorities {
	p := &prefetchPriorities{prio: map[string]string{}}
	chromedp.Listen(ctx, func(ev any) {
		e, ok := ev.(*network.EventRequestWillBeSent)
		if !ok {
			return
		}
		if v, _ := e.Request.Headers["X-Gofastr-Prefetch"].(string); v != "1" {
			return
		}
		if u, err := url.Parse(e.Request.URL); err == nil {
			p.mu.Lock()
			p.prio[u.Path] = string(e.Request.InitialPriority)
			p.mu.Unlock()
		}
	})
	return p
}

func (p *prefetchPriorities) get(path string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.prio[path]
	return v, ok
}

func (p *prefetchPriorities) seen(path string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		for {
			if _, ok := p.get(path); ok {
				return nil
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("no prefetch of %s: %w", path, ctx.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
	})
}

func TestPrefetchPriorityFollowsIntent(t *testing.T) {
	t.Parallel()
	base, _ := newPreloadURL(t)
	tab := openTab(t, "", chromedptest.Timeout(90*time.Second))
	prio := listenPrefetchPriorities(tab.ctx)
	tab.do(
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/hub"),
		chromedp.WaitVisible(chromedp.ID(`hub-screen`)),
		prio.seen("/eager"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.preload`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-detail').dispatchEvent(new PointerEvent('pointerover', {bubbles: true}))`),
		prio.seen("/detail"),
	)
	eager, _ := prio.get("/eager")
	hover, _ := prio.get("/detail")
	if !strings.Contains(eager, "Low") {
		t.Errorf("eager prefetch priority = %q, want Low or VeryLow", eager)
	}
	if strings.Contains(hover, "Low") {
		t.Errorf("hover prefetch priority = %q, must not yield", hover)
	}
}

func TestPollFetchIsLowPriority(t *testing.T) {
	t.Parallel()
	base := newRuntimeSite(t,
		pageRoute("/", `<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>`),
		htmlRoute("/fresh", `<span>fresh</span>`),
	)
	tab := openTab(t, "")
	var mu sync.Mutex
	var got string
	chromedp.Listen(tab.ctx, func(ev any) {
		if e, ok := ev.(*network.EventRequestWillBeSent); ok && strings.HasSuffix(e.Request.URL, "/fresh") {
			mu.Lock()
			got = string(e.Request.InitialPriority)
			mu.Unlock()
		}
	})
	tab.do(
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`document.getElementById('region').textContent === 'fresh'`, chromedp.WithPollingInterval(200*time.Millisecond)),
	)
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got, "Low") {
		t.Errorf("poll fetch priority = %q, want Low or VeryLow", got)
	}
}

type stateRequests struct {
	mu    sync.Mutex
	prios []string
}

func listenStateRequests(ctx context.Context) *stateRequests {
	s := &stateRequests{}
	chromedp.Listen(ctx, func(ev any) {
		if e, ok := ev.(*network.EventRequestWillBeSent); ok && strings.HasSuffix(e.Request.URL, "/poller/state") {
			s.mu.Lock()
			s.prios = append(s.prios, string(e.Request.InitialPriority))
			s.mu.Unlock()
		}
	})
	return s
}

func (s *stateRequests) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prios...)
}

func (s *stateRequests) await(want int, every time.Duration, fail func(int, error) error) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		for {
			if n := len(s.snapshot()); n >= want {
				return nil
			}
			select {
			case <-ctx.Done():
				return fail(len(s.snapshot()), ctx.Err())
			case <-time.After(every):
			}
		}
	})
}

func TestWidgetPollFetchIsLowPriority(t *testing.T) {
	t.Parallel()
	const widgetHTML = `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="poller" role="status"><span data-cui-signal="count">0</span></div>`
	base := newRuntimeSite(t,
		pageRoute("/", widgetHTML),
		jsonRoute("/__gofastr/widgets", `[{"hidden":false,"cfg":{"name":"poller","position":"bottom-right","stylePath":"/core-ui/widget/poller/style.css","chromePath":"/core-ui/widget/poller/chrome","statePath":"/core-ui/widget/poller/state","pollMs":1000}}]`),
		jsonRoute("/core-ui/widget/poller/state", `{"count":1}`),
		htmlRoute("/core-ui/widget/poller/chrome", widgetHTML),
		cssRoute("/core-ui/widget/poller/style.css", ""),
	)
	tab := openTab(t, "")
	reqs := listenStateRequests(tab.ctx)
	tab.do(
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"),
		reqs.await(3, 100*time.Millisecond, func(n int, err error) error { return fmt.Errorf("saw %d state requests: %w", n, err) }),
	)
	ticks := reqs.snapshot()
	for i, p := range ticks[1:] {
		if !strings.Contains(p, "Low") {
			t.Errorf("scheduled state poll %d priority = %q, want Low or VeryLow (%v)", i+1, p, ticks)
		}
	}
	tab.do(
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._widgets.poller.pollNow()`),
		reqs.await(len(ticks)+1, 20*time.Millisecond, func(_ int, err error) error { return fmt.Errorf("pollNow sent no state request: %w", err) }),
	)
	if p := reqs.snapshot()[len(ticks)]; strings.Contains(p, "Low") {
		t.Errorf("pollNow priority = %q; must not yield", p)
	}
}

func TestPrefetchRetriesAfterFailedFetch(t *testing.T) {
	t.Parallel()
	mod, ok := Module("widgetfocus")
	if !ok {
		t.Fatal("widgetfocus module not embedded")
	}
	var hits atomic.Int32
	base := newRuntimeSite(t,
		route("/hits", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, `{"hits":`+strconv.FormatInt(int64(hits.Load()), 10)+`}`)
		}),
		route("/__gofastr/runtime/widgetfocus.js", func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				http.NotFound(w, r)
				return
			}
			writeJS(w, mod)
		}),
		pageRoute("/", `<div id="wrap" data-cui-prefetch="widgetfocus">strip</div>`),
	)
	tab := openTab(t, base+"/")
	tab.waitVisible("#wrap")
	hoverEl(tab, "wrap")
	tab.waitJS(`fetch('/hits').then(r => r.json()).then(j => j.hits >= 1)`, chromedp.WithPollingInterval(50*time.Millisecond))
	if tab.evalBool(`!!window.__gofastr.loadedModules?.widgetfocus`) || hits.Load() != 1 {
		t.Fatalf("first fetch must fail without loading module (hits=%d)", hits.Load())
	}
	hoverEl(tab, "wrap")
	tab.waitJS(`!!window.__gofastr.loadedModules?.widgetfocus`, chromedp.WithPollingInterval(50*time.Millisecond))
	if hits.Load() < 2 {
		t.Fatalf("widgetfocus.js requests = %d, want >= 2", hits.Load())
	}
}

func TestPrefetchDecodesEncodedSwapKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, side string
		outlet     bool
	}{
		{"plain", "", false},
		{"envelope", `<div data-cui-outlet="l:café#side" id="side">SIDE</div>`, true},
	} {
		t.Run(tc.name, func(t *testing.T) { prefetchEncodedSwapKeyCase(t, tc.side, tc.outlet) })
	}
}

func prefetchEncodedSwapKeyCase(t *testing.T, side string, outlet bool) {
	const key, encoded = "l:café", "l:caf%C3%A9"
	const routesJSON = `[{"path":"/hub","layouts":["` + key + `"]},{"path":"/detail","layouts":["` + key + `"],"preload":"hover"}]`
	var mu sync.Mutex
	hits := map[string]int{}
	serve := func(inner string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") != "1" {
				writeHTML(w, preloadDoc(routesJSON, key, side, inner))
				return
			}
			mu.Lock()
			hits[r.URL.Path]++
			mu.Unlock()
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "t")
			w.Header().Set("X-Gofastr-Swap", encoded)
			if outlet && r.Header.Get("X-Gofastr-Fills") == "2" {
				w.Header().Set("X-Gofastr-Envelope", "2")
				writeHTML(w, `<template data-cui-fill="`+key+`">`+inner+`</template><template data-cui-fill="`+key+`#side">SIDE</template>`)
				return
			}
			writeHTML(w, inner)
		}
	}
	base := newRuntimeSite(t,
		route("/hub", serve(`<h1 id="hub">hub</h1><a id="to-detail" href="/detail">detail</a>`)),
		route("/detail", serve(`<h1 id="detail">detail</h1>`)),
	)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#hub")
	tab.eval(`window.__stamp = 'alive'`)
	tab.waitJS(`!!window.__gofastr.loadedModules?.preload`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__gofastr._navHooks.envelope || (document.querySelector('[data-cui-outlet]') && window.__gofastr.loadModule('envelope'))`)
	time.Sleep(300 * time.Millisecond)
	hoverEl(tab, "to-detail")
	time.Sleep(500 * time.Millisecond)
	tab.click("#to-detail")
	tab.waitVisible("#detail")
	time.Sleep(200 * time.Millisecond)
	if tab.evalStr(`window.__stamp || 'gone'`) != "alive" {
		t.Fatal("click left the document")
	}
	mu.Lock()
	n := hits["/detail"]
	mu.Unlock()
	if n != 1 {
		t.Errorf("/detail navigate requests = %d, want 1", n)
	}
}

func TestInflightPrefetchInvalidated(t *testing.T) {
	t.Parallel()
	var version atomic.Int64
	version.Store(1)
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	const routesJSON = `[{"path":"/hub","layouts":["l:site"]},{"path":"/orders","layouts":["l:site"],"preload":"hover"}]`
	base := newRuntimeSite(t,
		htmlRoute("/hub", preloadDoc(routesJSON, "l:site", "", `<h1 id="hub-screen">Hub</h1><a id="to-orders" href="/orders">Orders</a>`)),
		route("/orders", func(w http.ResponseWriter, r *http.Request) {
			body := fmt.Sprintf(`<h1 id="orders-screen">orders v%d</h1>`, version.Load())
			if r.Header.Get("X-Gofastr-Prefetch") == "1" {
				select {
				case arrived <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "Orders")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			writeHTML(w, body)
		}),
		route("/mutate", func(w http.ResponseWriter, _ *http.Request) {
			version.Store(2)
			w.Header().Set("X-Gofastr-Invalidate", `["/orders"]`)
			w.WriteHeader(http.StatusNoContent)
		}),
	)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	hoverEl(tab, "to-orders")
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for prefetch")
	}
	tab.do(chromedp.Evaluate[chromedp.Void](`fetch('/mutate', {method: 'POST'}).then((r) => { __gofastr._inval(r); return 1; })`, chromedp.EvalAwaitPromise))
	close(release)
	time.Sleep(400 * time.Millisecond)
	tab.click("#to-orders")
	tab.waitVisible("#orders-screen")
	if got := tab.text("#orders-screen"); got != "orders v2" {
		t.Errorf("click painted %q, want orders v2", got)
	}
}

func TestHoverPrefetchKeepsQuery(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var detail []string
	const routesJSON = `[{"path":"/hub","layouts":["l:site"]},{"path":"/detail","layouts":["l:site"],"preload":"hover"}]`
	base := newRuntimeSite(t,
		htmlRoute("/hub", preloadDoc(routesJSON, "l:site", "", `<h1 id="hub">Hub</h1><a id="to-detail" href="/detail?page=2">Page 2</a>`)),
		route("/detail", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			detail = append(detail, fmt.Sprintf("%s prefetch=%v", r.URL.RequestURI(), r.Header.Get("X-Gofastr-Prefetch") == "1"))
			mu.Unlock()
			body := `<h1 id="detail">page ` + r.URL.Query().Get("page") + `</h1>`
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Swap", "l:site")
				writeHTML(w, body)
				return
			}
			writeHTML(w, preloadDoc(routesJSON, "l:site", "", body))
		}),
	)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#hub")
	hoverEl(tab, "to-detail")
	time.Sleep(600 * time.Millisecond)
	tab.click("#to-detail")
	tab.waitVisible("#detail")
	shown := tab.text("#detail")
	mu.Lock()
	defer mu.Unlock()
	if shown != "page 2" || len(detail) != 1 || detail[0] != "/detail?page=2 prefetch=true" {
		t.Fatalf("shown %q, /detail requests %q", shown, detail)
	}
}

func TestPrefetchDroppedAtSessionEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, expiresIn string
		bodyDelay, wait time.Duration
		want            string
	}{
		{"session ends first", "1", 0, 1500 * time.Millisecond, "orders fetched"},
		{"ttl ends first", "600", 0, 1500 * time.Millisecond, "orders prefetched"},
		{"slow body", "1", 1500 * time.Millisecond, 200 * time.Millisecond, "orders fetched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := clickAfterPrefetch(t, tc.expiresIn, tc.bodyDelay, tc.wait); got != tc.want {
				t.Errorf("click painted %q, want %q", got, tc.want)
			}
		})
	}
}

func clickAfterPrefetch(t *testing.T, expiresIn string, bodyDelay, wait time.Duration) string {
	t.Helper()
	landed := make(chan struct{}, 1)
	const routesJSON = `[{"path":"/hub","layouts":["l:site"]},{"path":"/orders","layouts":["l:site"],"preload":"hover"}]`
	base := newRuntimeSite(t,
		htmlRoute("/hub", preloadDoc(routesJSON, "l:site", "", `<h1 id="hub-screen">Hub</h1><a id="to-orders" href="/orders">Orders</a>`)),
		route("/orders", func(w http.ResponseWriter, r *http.Request) {
			body := `<h1 id="orders-screen">orders fetched</h1>`
			isPF := r.Header.Get("X-Gofastr-Prefetch") == "1"
			if isPF {
				body = `<h1 id="orders-screen">orders prefetched</h1>`
				w.Header().Set("X-Gofastr-Session-Expires-In", expiresIn)
				defer func() {
					select {
					case landed <- struct{}{}:
					default:
					}
				}()
			}
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "Orders")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if tcDelay := bodyDelay; tcDelay > 0 && isPF {
				w.WriteHeader(http.StatusOK)
				_ = http.NewResponseController(w).Flush()
				time.Sleep(tcDelay)
			}
			fmt.Fprint(w, body)
		}),
	)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	hoverEl(tab, "to-orders")
	select {
	case <-landed:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for prefetch")
	}
	time.Sleep(wait)
	tab.click("#to-orders")
	tab.waitVisible("#orders-screen")
	return tab.text("#orders-screen")
}

func TestVisiblePreloadDropsDetachedLinks(t *testing.T) {
	t.Parallel()
	base, _ := newPreloadURL(t)
	tab := openTab(t, "")
	tab.do(
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `
window.__observedLinks = new Set();
window.IntersectionObserver = class {
  observe(t) { window.__observedLinks.add(t); }
  unobserve(t) { window.__observedLinks.delete(t); }
  disconnect() { window.__observedLinks.clear(); }
};`})
			return err
		}),
		chromedp.Navigate(base+"/hub"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.preload`),
		chromedp.Evaluate[chromedp.Void](`(() => {
  window.__gofastr_routes.push({path:'/unseen', preload:'visible'});
  for (const name of ['first', 'second']) {
    const link = document.createElement('a');
    link.href = '/unseen'; link.id = name;
    document.querySelector('main').appendChild(link);
  }
  window.dispatchEvent(new CustomEvent('gofastr:navigate'));
})()`),
		chromedp.Poll[chromedp.Void](`window.__observedLinks.size === 2`),
		chromedp.Click(chromedp.ID(`to-detail`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('detail-screen') !== null`),
		chromedp.Poll[chromedp.Void](`window.__observedLinks.size === 0`, chromedp.WithPollingTimeout(time.Second)),
	)
}
