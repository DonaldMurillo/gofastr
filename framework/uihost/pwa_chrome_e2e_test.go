package uihost

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
)

// TestPWAChromeE2E drives the full PWA lifecycle in a real Chrome:
// registration + installability metadata, offline fallback against a
// genuinely dead server (listener closed, no CDP network emulation,
// which does not reliably reach service-worker fetches), and
// cache-version cleanup across a v1 → v2 deployment on the same origin.
// Serialized by design: phases share one browser and one origin.
func TestPWAChromeE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("boots Chrome")
	}

	l := &pwaLab{}
	l.current.Store(pwaHost(""))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.addr = ln.Addr().String()
	l.base = "http://" + l.addr
	srv := &http.Server{Handler: http.HandlerFunc(l.serve)}
	go srv.Serve(ln)

	l.ctx = chromedptest.Context(t, chromedptest.Timeout(120*time.Second))

	// ── Phase 1: registration + installability metadata ─────────────
	l.installable(t)
	// ── Phase 1.5: SPA partial navigation flows THROUGH the worker ──
	l.partialsBypassTheCache(t)
	v1Keys := l.cacheKeys(t)
	if len(v1Keys) != 1 || !strings.HasPrefix(v1Keys[0], "gofastr-pwa-pwa-demo.") {
		t.Fatalf("expected one owned cache, got %v", v1Keys)
	}
	v1Cache := v1Keys[0]

	// ── Phase 2: offline fallback against a dead server ─────────────
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	l.offlineFallback(t)

	// ── Phase 3: v2 deploy → new cache version, old cache removed ───
	srv2 := l.deployV2(t)
	defer srv2.Close()
	l.oldCacheCleanedUp(t, v1Cache)
}

// pwaLab is the app's origin, which keeps its address across a
// redeploy, the host it serves now, and the tab that drives it.
type pwaLab struct {
	ctx         context.Context
	addr, base  string
	current     atomic.Pointer[UIHost]
	partialHits atomic.Int64
}

func pwaHost(extraCSS string) *UIHost {
	a := app.NewApp("PWA Demo")
	a.Register("/", &plainComp{}, nil)
	a.Register("/other", &plainComp{}, nil)
	opts := []Option{WithPWA(PWAConfig{ThemeColor: "#112233"})}
	if extraCSS != "" {
		// Changing app.css rotates the deployment fingerprint.
		// This is what makes v2 a "new asset fingerprint" deploy.
		opts = append(opts, WithCustomCSS(extraCSS))
	}
	return New(a, opts...)
}

// serve counts partial navigations and serves the current host.
func (l *pwaLab) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Gofastr-Navigate") == "1" {
		l.partialHits.Add(1)
	}
	l.current.Load().ServeHTTP(w, r)
}

// do runs actions on the tab and stops the test on an error.
func (l *pwaLab) do(t *testing.T, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(l.ctx, actions...); err != nil {
		t.Fatal(err)
	}
}

// poll waits for expr and stops the test, naming step, on a timeout.
func (l *pwaLab) poll(t *testing.T, expr string, timeout time.Duration, step string) {
	t.Helper()
	if err := chromedptest.Poll(l.ctx, expr, timeout); err != nil {
		t.Fatalf("%s: %v", step, err)
	}
}

// load navigates to url and waits for its body, naming step on an error.
func (l *pwaLab) load(t *testing.T, url, step string) {
	t.Helper()
	if err := chromedp.Do(l.ctx,
		chromedp.Navigate(url),
		chromedp.WaitReady(chromedp.CSS("body")),
	); err != nil {
		t.Fatalf("%s: %v", step, err)
	}
}

func (l *pwaLab) installable(t *testing.T) {
	l.load(t, l.base+"/", "navigate")
	var hasManifestLink bool
	l.do(t, chromedptest.EvalInto(
		`!!document.querySelector('link[rel="manifest"][href="/manifest.webmanifest"]')`, &hasManifestLink))
	if !hasManifestLink {
		t.Errorf("page should carry the manifest link")
	}
	l.do(t, chromedp.Evaluate[chromedp.Void](
		`fetch('/manifest.webmanifest').then(r => r.json()).then(m => { window.__m = m; }); true`))
	l.poll(t, `!!window.__m`, 10*time.Second, "manifest fetch")
	var manifest map[string]any
	l.do(t, chromedptest.EvalInto(`window.__m`, &manifest))
	if manifest["name"] != "PWA Demo" || manifest["start_url"] != "/" ||
		manifest["scope"] != "/" || manifest["display"] != "standalone" ||
		manifest["theme_color"] != "#112233" {
		t.Errorf("installability metadata wrong: %v", manifest)
	}

	// Registration: register.js runs on load; the worker precaches the
	// shell, activates, and claims the page.
	l.poll(t, `!!(navigator.serviceWorker && navigator.serviceWorker.controller)`, 30*time.Second, "service worker never took control")
}

// Partials are per-user no-store responses. The controlled page's
// fetch is not mode:"navigate", so it lands in the worker's asset
// branch, which must pass it to the network every time, never
// answer it from Cache Storage. Two fetches, two server hits.
func (l *pwaLab) partialsBypassTheCache(t *testing.T) {
	l.do(t, chromedp.Evaluate[chromedp.Void](
		`fetch('/other', {headers: {'X-Gofastr-Navigate': '1', 'X-Gofastr-Markup': '2', 'X-Gofastr-From': '/'}})
			.then(r => { window.__p1 = r.headers.get('X-Gofastr-Partial'); })
			.then(() => fetch('/other', {headers: {'X-Gofastr-Navigate': '1', 'X-Gofastr-Markup': '2', 'X-Gofastr-From': '/'}}))
			.then(r => { window.__p2 = r.headers.get('X-Gofastr-Partial'); }); true`))
	l.poll(t, `!!window.__p2`, 10*time.Second, "partial fetches under the worker never resolved")
	var p1, p2 string
	l.do(t,
		chromedptest.EvalInto(`window.__p1`, &p1),
		chromedptest.EvalInto(`window.__p2`, &p2),
	)
	if p1 != "true" || p2 != "true" {
		t.Errorf("partial responses lost their X-Gofastr-Partial header under the worker (p1=%q p2=%q)", p1, p2)
	}
	if got := l.partialHits.Load(); got != 2 {
		t.Errorf("SPA partials under the worker hit the server %d times, want 2 — a cached partial would replay per-user HTML", got)
	}
}

// cacheKeys lists the origin's Cache Storage names.
func (l *pwaLab) cacheKeys(t *testing.T) []string {
	t.Helper()
	l.do(t, chromedp.Evaluate[chromedp.Void](
		`caches.keys().then(k => { window.__ck = k; }); true`))
	l.poll(t, `Array.isArray(window.__ck)`, 10*time.Second, "caches.keys")
	var keys []string
	l.do(t, chromedptest.EvalInto(`window.__ck`, &keys))
	l.do(t, chromedp.Evaluate[chromedp.Void](`delete window.__ck; true`))
	return keys
}

func (l *pwaLab) offlineFallback(t *testing.T) {
	l.load(t, l.base+"/other", "offline navigation")
	var offlineBody string
	l.do(t, chromedptest.EvalInto(`document.body.innerText`, &offlineBody))
	if !strings.Contains(offlineBody, "You're offline") {
		t.Errorf("offline navigation should render the offline screen, got: %q", offlineBody)
	}
}

// deployV2 serves a v2 host on the same address and waits for its
// worker to install its cache.
func (l *pwaLab) deployV2(t *testing.T) *http.Server {
	l.current.Store(pwaHost("/* v2 */"))
	var ln2 net.Listener
	var err error
	for deadline := time.Now().Add(10 * time.Second); ; {
		ln2, err = net.Listen("tcp", l.addr)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rebind %s: %v", l.addr, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	srv2 := &http.Server{Handler: http.HandlerFunc(l.serve)}
	go srv2.Serve(ln2)

	// A normal page load re-registers, which doubles as the update
	// check; the v2 worker installs its cache and waits.
	l.load(t, l.base+"/", "v2 navigate")
	l.poll(t, `(function(){ caches.keys().then(k => { window.__n = k.length; }); return window.__n === 2; })()`, 30*time.Second, "v2 install never created its cache")
	return srv2
}

// The old worker keeps controlling until its clients go away, no
// forced skipWaiting. Release the origin (about:blank), let the v2
// worker activate and clean up, then come back and verify only the
// v2 cache remains.
func (l *pwaLab) oldCacheCleanedUp(t *testing.T, v1Cache string) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := chromedp.Do(l.ctx,
			chromedp.Navigate("about:blank"),
			chromedp.Sleep(500*time.Millisecond),
			chromedp.Navigate(l.base+"/"),
			chromedp.WaitReady(chromedp.CSS("body")),
		); err != nil {
			t.Fatalf("release/return cycle: %v", err)
		}
		keys := l.cacheKeys(t)
		if len(keys) == 1 {
			if keys[0] == v1Cache {
				t.Fatalf("v2 activation kept the OLD cache: %v", keys)
			}
			if !strings.HasPrefix(keys[0], "gofastr-pwa-pwa-demo.") {
				t.Fatalf("surviving cache not owned by the app: %v", keys)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("old cache never cleaned up, still: %v", keys)
		}
	}
}
