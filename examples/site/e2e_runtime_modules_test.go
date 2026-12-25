package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// E2E coverage for the code-split runtime (see
// docs/runtime-code-split-plan.md and core-ui/runtime/src/*.js).
//
// The contract these tests pin:
//
//   - Page WITHOUT a feature's marker NEVER fetches that feature's
//     runtime module. (The whole point of the split.)
//   - Page WITH a marker fetches the module via /__gofastr/runtime/<name>.js
//     by the time the user interacts. The marker scanner fires on
//     DOMContentLoaded + SPA-nav so a cold-cache visit still has the
//     module ready when the user clicks.
//   - Hovering a data-cui-prefetch="<module>" element triggers the
//     module fetch before any click, the "warm the cache on hover"
//     path.
//   - The manifest emitted in <head> binds each module to its content-
//     addressed `?v=<hash>` URL.

// collectRuntimeModuleURLs subscribes to chromedp's network events and
// returns every distinct `/__gofastr/runtime/<name>.js` URL the page
// fetched.
func collectRuntimeModuleURLs(ctx context.Context) (*sync.Map, func()) {
	urls := &sync.Map{}
	cancel := func() {}
	chromedp.Listen(ctx, func(ev any) {
		switch e := ev.(type) {
		case *network.EventRequestWillBeSent:
			if strings.Contains(e.Request.URL, "/__gofastr/runtime/") {
				urls.Store(e.Request.URL, true)
			}
		}
	})
	return urls, cancel
}

func TestE2E_BrowserGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const status = `document.querySelector('[data-site-browser-guide]')?.textContent || ''`
	const count = `performance.getEntriesByType('resource').filter(entry => entry.name.includes('/runtime/headless-datepicker.js')).length`
	var initial string
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(320, 568),
		chromedp.Navigate(base+"/docs/browser-runtime"), pageReady(),
		waitFor(`!!window.__gofastr?.loadedModules?.['site-browser-guide']`),
		chromedptest.EvalInto(status, &initial),
	); err != nil || !strings.Contains(initial, "Not loaded") || !strings.Contains(initial, "0 requests") {
		t.Fatalf("cold guide: %q, err=%v", initial, err)
	}
	for index, dates := range [][2]string{{"2026-11-15", "2026-11-16"}, {"2026-11-17", "2026-11-18"}} {
		var requests int
		var report string
		if err := chromedp.Do(ctx,
			chromedp.Click(chromedp.CSS(`#browser-guide a[href^="/components/datepicker"]`)),
			waitFor(`document.querySelector('[data-hui-datepicker]') && window.__gofastr.loadedModules['headless-datepicker']`),
			waitFor(`!document.querySelector('[data-cui-outlet$="#pager"] a') && !document.querySelector('[data-cui-outlet$="#rail"] a[href="#delta-navigation"]')`),
			chromedp.Click(chromedp.CSS(`#range [data-hui-date="`+dates[0]+`"]`)),
			chromedp.Click(chromedp.CSS(`#range [data-hui-date="`+dates[1]+`"]`)),
			waitFor(`document.querySelector('#range [data-hui-datepicker-input="start"]').value === '`+dates[0]+`' && document.querySelector('#range [data-hui-datepicker-input="end"]').value === '`+dates[1]+`'`),
			chromedp.Evaluate[chromedp.Void](`history.back()`),
			waitFor(`!!document.querySelector('#browser-guide') && !!document.querySelector('[data-cui-outlet$="#pager"] a[href="/get-started"]') && !!document.querySelector('[data-cui-outlet$="#rail"] a[href="#delta-navigation"]')`),
			chromedptest.EvalInto(count, &requests), chromedptest.EvalInto(status, &report),
		); err != nil {
			t.Fatalf("visit %d: %v", index+1, err)
		}
		if requests != 1 || !strings.Contains(report, "1 request") || !strings.Contains(report, "Sidebar preserved") || !strings.Contains(report, "Shared runtime reused") || !strings.Contains(report, "Date picker: "+[]string{"Loaded", "Reused"}[index]) {
			t.Fatalf("visit %d: %d requests, report %q", index+1, requests, report)
		}
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#inspect-the-response summary`)),
		waitFor(`document.querySelector('#inspect-the-response').innerText.includes('X-Gofastr-Swap')`),
		chromedp.Click(chromedp.CSS(`#try-a-shared-layout summary`)),
		waitFor(`document.querySelector('#try-a-shared-layout').innerText.includes('tree.Primary()')`),
	); err != nil {
		t.Fatal(err)
	}
}

// Visiting a page with no hooks (/philosophy) must NOT trigger fetches for runtime
// modules whose markers aren't on the page. The site mounts a
// site-wide toast stack on every page, so headless-feedback.js (the
// toast runtime) is legitimately loaded; it is excluded. The split's
// payoff is asserting headless/menu DON'T load. (sse.js no longer
// loads here either: the module opens only for a page that takes
// pushes — an island or the offline banner — and the home page has
// neither, meta or no meta.)
func TestE2E_RuntimeSplit_NoMarkersNoFetch(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	urls, cancel := collectRuntimeModuleURLs(ctx)
	defer cancel()

	if err := chromedp.Do(ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		// /philosophy is prose, a TOC and a table: no headless or menu
		// hook. (The home page no longer qualifies: its customers mock is
		// a ui.DataTable, whose data-hui-table hook needs the module.)
		chromedp.Navigate(base+"/philosophy"),
		// Wait through DOMContentLoaded + the marker scanner (every
		// module script it inserted has registered), then one idle
		// callback queued after boot (idle-time loads run first), then
		// ready again so a module that idle pass inserted has been
		// fetched. Anything fetched after this is overflow we don't want.
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`window.__idleSeen = false; requestIdleCallback(() => { window.__idleSeen = true; })`),
		waitFor(`window.__idleSeen === true`),
		pageReady(),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// The page has no headless hooks, no menu, those modules
	// should not load. (toasts load legitimately because of the
	// site-wide widget above; sse does not load at all — the home page
	// takes no pushes.)
	for _, mod := range []string{"headless", "menu"} {
		urls.Range(func(k, _ any) bool {
			u := k.(string)
			if strings.Contains(u, "/runtime/"+mod+".js") {
				t.Errorf("/philosophy should NOT fetch %s module; got %s", mod, u)
			}
			return true
		})
	}
}

// /components/fileupload carries the headless module's [data-hui-drop]
// marker; the behaviours block the kernel reads MUST trigger a fetch for
// the headless module.
func TestE2E_RuntimeSplit_FileuploadLoadsOnMarker(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	urls, cancel := collectRuntimeModuleURLs(ctx)
	defer cancel()

	if err := chromedp.Do(ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/components/fileupload"),
		pageReady(),
		waitFor(`!!document.querySelector('script[src*="/runtime/headless.js"]') && !!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.headless)`),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	found := false
	urls.Range(func(k, _ any) bool {
		if strings.Contains(k.(string), "/runtime/headless.js") {
			found = true
		}
		return true
	})
	if !found {
		var listed []string
		urls.Range(func(k, _ any) bool { listed = append(listed, k.(string)); return true })
		t.Errorf("/components/fileupload should fetch the headless module for its data-hui-drop marker; runtime urls observed: %v", listed)
	}
}

// /components/drawer has a drawer widget mounted, so the drawer
// module must load when the page is visited.
func TestE2E_RuntimeSplit_DrawerLoadsOnMarker(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	urls, cancel := collectRuntimeModuleURLs(ctx)
	defer cancel()

	if err := chromedp.Do(ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/components/drawer"),
		pageReady(),
		waitFor(`!!document.querySelector('script[src*="/__gofastr/runtime/"]')`),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	found := false
	urls.Range(func(k, _ any) bool {
		if strings.Contains(k.(string), "/runtime/") {
			found = true
		}
		return true
	})
	if !found {
		var listed []string
		urls.Range(func(k, _ any) bool { listed = append(listed, k.(string)); return true })
		t.Errorf("/components/drawer should fetch at least one runtime module; urls observed: %v", listed)
	}
}

// /components/toast has a toast stack widget mounted, so the
// headless-feedback module must load.
func TestE2E_RuntimeSplit_ToastsLoadOnMarker(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	urls, cancel := collectRuntimeModuleURLs(ctx)
	defer cancel()

	if err := chromedp.Do(ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/components/toast"),
		pageReady(),
		waitFor(`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-feedback'])`),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	found := false
	urls.Range(func(k, _ any) bool {
		if strings.Contains(k.(string), "/runtime/headless-feedback.js") {
			found = true
		}
		return true
	})
	if !found {
		t.Errorf("/components/toast should fetch headless-feedback (the toast runtime module)")
	}
}

// The framework emits a JSON manifest in <head> mapping each module
// name to its content-hash. Loader uses it to construct ?v=<hash>
// URLs so a deploy auto-busts the cache.
func TestE2E_RuntimeSplit_ManifestIsContentAddressed(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var manifest, requestedURL string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/fileupload"),
		pageReady(),
		// Live pages carry the module manifest via /__gofastr/manifest.js
		// (the window global); the inline block remains only in export mode.
		chromedptest.EvalInto(`JSON.stringify(window.__gofastr_runtime_modules || null) || document.getElementById('gofastr-runtime-modules')?.textContent || ''`, &manifest),
		waitFor(`!!document.querySelector('script[src*="/runtime/headless.js"]')`),
		// Pull the actual src= of any loaded headless script tag
		chromedptest.EvalInto(`(() => {
            const s = document.querySelector('script[src*="/runtime/headless.js"]');
            return s ? s.getAttribute('src') : '';
        })()`, &requestedURL),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !strings.Contains(manifest, `"headless"`) {
		t.Errorf("manifest should declare the headless module's hash; got %q", manifest)
	}
	if requestedURL == "" {
		t.Fatal("headless script not present — demand-load marker contract regressed")
	}
	if !strings.Contains(requestedURL, "?v=") {
		t.Errorf("headless script URL should carry ?v=<hash> cache-buster; got %q", requestedURL)
	}
}

// A user who clicks a `data-cui-open` button BEFORE the framework's
// /__gofastr/widgets catalog fetch resolves must not lose the click.
// Today the click delegator is installed inside the catalog .then()
// callback, meaning on slow networks (Slow 3G, cold cache, a deploy
// in flight) the very first click on an open trigger hits no handler
// at all. The button looks dead and the user clicks again, often
// after the catalog has loaded, at which point the second click works
// and the first click feels lost.
//
// The fix: install the click delegator in CORE at boot, before the
// catalog fetch. The handler awaits loadModule('widgets') itself, so
// state-on-namespace + the openWidget stub bridge the gap.
func TestE2E_RuntimeSplit_ClickBeforeCatalogStillOpens(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	// Spin a custom httptest.Server that stalls /__gofastr/widgets by
	// 800ms (server-side). Stalling at the network layer is the most
	// faithful repro of a real cold-cache deploy: the page paints,
	// the catalog request is in flight, and the user clicks during
	// the wait. If the click delegator is gated on the catalog .then,
	// the click hits no listener and dies.
	app := newTestApp(t)
	stall := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/widgets" {
			time.Sleep(800 * time.Millisecond) // deliberate: server-side stall the click must outlive
		}
		app.Router().ServeHTTP(w, r)
	})
	srv := httptest.NewServer(stall)
	t.Cleanup(srv.Close)
	base := srv.URL
	ctx := newE2EBrowserCtx(t)

	var opened bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/drawer"),
		chromedp.WaitVisible(chromedp.CSS(`button[data-cui-open="site-demo-drawer"]`)),
		// Click during the catalog stall. Must be queued (awaited),
		// not lost. After the stall + grace window, widget MUST be open.
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button[data-cui-open="site-demo-drawer"]').click()`),
		waitFor(`(() => {
            const w = document.querySelector('[data-cui-widget="site-demo-drawer"]');
            return !!w && !w.hasAttribute('hidden');
        })()`),
		chromedptest.EvalInto(`(() => {
            const w = document.querySelector('[data-cui-widget="site-demo-drawer"]');
            if (!w) return false;
            return !w.hasAttribute('hidden');
        })()`, &opened),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !opened {
		t.Errorf("data-cui-open click fired before /__gofastr/widgets catalog resolved did NOT open " +
			"the widget — click delegator is gated on catalog .then() and drops cold-cache clicks.")
	}
}

// When `/__gofastr/runtime/headless-feedback.js` fails to load (deploy
// mid-flight, CDN cache miss, transient 5xx), the X-Gofastr-Toast
// header path used to swallow the rejection via `.catch(() => {})`,
// and the user's toast (often a "Save failed" error) silently
// vanished. Core must show a fallback notice, visibly, even when the
// module cannot load.
func TestE2E_RuntimeSplit_ToastModuleFailureShowsFallback(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	app := newTestApp(t)
	srv500 := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/runtime/headless-feedback.js" {
			// Force headless-feedback.js to 500, simulates a deploy mid-flight.
			http.Error(w, "broken", http.StatusInternalServerError)
			return
		}
		app.Router().ServeHTTP(w, r)
	})
	srv := httptest.NewServer(srv500)
	t.Cleanup(srv.Close)
	base := srv.URL
	ctx := newE2EBrowserCtx(t)

	var fallbackResult string
	// Navigate to the home page: its site-wide toast stack's boot scan
	// fetches headless-feedback.js, which 500s here, so the module
	// never evaluates. Then manually trigger the toast push path and
	// exercise the fallback the way the kernel's own dispatcher would.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		// Not pageReady: it waits for every runtime module script to
		// register, and headless-feedback.js 500s here by design.
		waitFor(`document.readyState === 'complete' && typeof window.__gofastr?.loadModule === 'function'`),
		// Trigger an RPC manually that responds with X-Gofastr-Toast.
		// We eval fetch + then poke the runtime's RPC header dispatcher
		// to mimic what dispatchRPC does.
		chromedp.Evaluate[chromedp.Void](`(async () => {
            const r = await fetch('/__site/toast/push', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({}),
            });
            const header = r.headers.get('X-Gofastr-Toast');
            // Mimic the kernel's _toastOrFallback dispatch path: kick
            // off loadModule('headless-feedback') then call NS.toast.
            // The module 500s, so the .catch path must show a
            // fallback.
            window.__gofastr.loadModule('headless-feedback').then(() => {
                try {
                    const parsed = JSON.parse(header);
                    const arr = Array.isArray(parsed) ? parsed : [parsed];
                    for (const cfg of arr) window.__gofastr.toast(cfg);
                } catch (_) {}
            }).catch((err) => {
                // The fallback contract: core must surface the toast
                // payload visibly even when the module fails.
                if (window.__gofastr._fallbackToast) {
                    try {
                        const parsed = JSON.parse(header);
                        const arr = Array.isArray(parsed) ? parsed : [parsed];
                        for (const cfg of arr) window.__gofastr._fallbackToast(cfg);
                    } catch (_) {}
                }
            });
        })()`),
		// The fallback should produce SOME visible toast-shaped node
		// with the title text the server sent. POLL for it rather than
		// sampling once after a fixed sleep: loadModule inserts module
		// <script>s with async=false, so they join the document's
		// in-order script to settle. The home page queues several
		// modules at boot (headless-feedback, sse, widgets, …); on a
		// starved CI runner any of those fetches can outlive a fixed
		// sleep, which delays the headless-feedback.js onerror →
		// fallback render past the sample point. The fallback is
		// delayed, never lost, so wait on the real signal with a
		// generous budget.
		// Issue #278: a starved CI runner once let that in-order
		// chain outlive 10s, so the budget is now 30s (the per-test
		// tab context is 45s) and the timeout path resolves a
		// diagnostic snapshot (fallback node state, runtime script
		// srcs, loaded modules) instead of a bare false.
		// Pin the poll promise on window: CDP holds only a weak
		// reference to an awaited promise, and once the tick chain
		// stops at resolve nothing else pins it — GC then reports
		// "Promise was collected" (-32000) and the diagnostic is
		// lost instead of delivered.
		chromedptest.EvalInto(`window.__toastFallbackPoll = new Promise((resolve) => {
            const t0 = performance.now();
            const tick = () => {
                const fallback = document.querySelector('[data-cui-toast-fallback]');
                if (fallback && fallback.textContent.includes('Saved')) { resolve('ok'); return; }
                if (performance.now() - t0 > 30000) {
                    resolve(JSON.stringify({
                        fallbackPresent: !!fallback,
                        fallbackText: fallback ? fallback.textContent : null,
                        runtimeScripts: Array.from(document.querySelectorAll('script[src*="/__gofastr/runtime/"]')).map(s => s.src),
                        loadedModules: Object.keys((window.__gofastr && window.__gofastr.loadedModules) || {}),
                    }));
                    return;
                }
                setTimeout(tick, 100);
            };
            tick();
		})`, &fallbackResult, chromedp.EvalAwaitPromise),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if fallbackResult != "ok" {
		t.Errorf("X-Gofastr-Toast header fired with headless-feedback.js returning 500 should render a fallback "+
			"notice carrying the server-sent title; nothing visible was found. Diagnostic: %s", fallbackResult)
	}
}

// TestE2E_RuntimeSplit_Toast500NotMaskedByStalePortCache primes an immutable 200
// and rebinds the same origin to a 500 server in a separate browser context (#278).
// Kept serial: rebinds a freed port.
func TestE2E_RuntimeSplit_Toast500NotMaskedByStalePortCache(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	app := newTestApp(t)

	// Phase 1 primes the first browser context's cache with an immutable 200.
	prime := httptest.NewUnstartedServer(app.Router())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	prime.Listener = ln
	prime.Start()
	primeURL := prime.URL

	ctxPrime := newE2EBrowserCtx(t)
	if err := chromedp.Do(ctxPrime,
		chromedp.Navigate(primeURL+"/"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-feedback'] === true`, chromedp.WithPollingInterval(100*1e6)),
		// Let the network service commit the immutable entry before
		// the port is handed back.
		// deliberate: the HTTP cache commit has no page-observable signal.
		chromedp.Sleep(500*time.Millisecond),
	); err != nil {
		// Drop the SSE client first: a live EventSource blocks Close()
		// until the 5-minute stream bound, turning a poll failure into a
		// suite-length hang.
		prime.CloseClientConnections()
		prime.Close()
		t.Fatalf("prime: %v", err)
	}

	// Free port P, then rebind the SAME address for the 500 server.
	addr := ln.Addr().String()
	// Chrome's SSE EventSource holds an active connection to the
	// prime server; plain Close() would block on it forever.
	prime.CloseClientConnections()
	prime.Close()

	var feedbackHits atomic.Int64
	srv500 := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/runtime/headless-feedback.js" {
			feedbackHits.Add(1)
			http.Error(w, "broken", http.StatusInternalServerError)
			return
		}
		app.Router().ServeHTTP(w, r)
	})
	broken := httptest.NewUnstartedServer(srv500)
	var ln500 net.Listener
	for attempt := 0; ; attempt++ {
		ln500, err = net.Listen("tcp", addr)
		if err == nil {
			break
		}
		if attempt >= 4 {
			t.Fatalf("rebind %s: %v", addr, err)
		}
		time.Sleep(100 * time.Millisecond) // deliberate: backoff before retrying the rebind
	}
	broken.Listener = ln500
	broken.Start()
	// Same SSE-hang guard as the prime server: the second context holds an
	// EventSource to this server when the test ends.
	t.Cleanup(func() { broken.CloseClientConnections(); broken.Close() })
	if broken.URL != primeURL {
		t.Fatalf("rebind produced a different origin: primed %s, rebound %s", primeURL, broken.URL)
	}

	// Phase 2 uses a separate browser context to fetch the same URL and render
	// the fallback from the 500 response.
	ctx := newE2EBrowserCtx(t)
	urls, _ := collectRuntimeModuleURLs(ctx)

	var fallbackResult string
	if err := chromedp.Do(ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(broken.URL+"/"),
		// Not pageReady: headless-feedback.js 500s here by design.
		waitFor(`document.readyState === 'complete' && typeof window.__gofastr?.loadModule === 'function'`),
		// Same header-dispatch mimic as the parent test: kick
		// loadModule('headless-feedback') and let the .catch render
		// the fallback when the 500 lands.
		chromedp.Evaluate[chromedp.Void](`(async () => {
            const r = await fetch('/__site/toast/push', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({}),
            });
            const header = r.headers.get('X-Gofastr-Toast');
            window.__gofastr.loadModule('headless-feedback').then(() => {
                try {
                    const parsed = JSON.parse(header);
                    const arr = Array.isArray(parsed) ? parsed : [parsed];
                    for (const cfg of arr) window.__gofastr.toast(cfg);
                } catch (_) {}
            }).catch((err) => {
                if (window.__gofastr._fallbackToast) {
                    try {
                        const parsed = JSON.parse(header);
                        const arr = Array.isArray(parsed) ? parsed : [parsed];
                        for (const cfg of arr) window.__gofastr._fallbackToast(cfg);
                    } catch (_) {}
                }
            });
        })()`),
		// Same poll-and-diagnose shape as the parent test (promise
		// pinned on window so CDP keeps a strong reference).
		chromedptest.EvalInto(`window.__toastFallbackPoll = new Promise((resolve) => {
            const t0 = performance.now();
            const tick = () => {
                const fallback = document.querySelector('[data-cui-toast-fallback]');
                if (fallback && fallback.textContent.includes('Saved')) { resolve('ok'); return; }
                if (performance.now() - t0 > 30000) {
                    resolve(JSON.stringify({
                        fallbackPresent: !!fallback,
                        fallbackText: fallback ? fallback.textContent : null,
                        runtimeScripts: Array.from(document.querySelectorAll('script[src*="/__gofastr/runtime/"]')).map(s => s.src),
                        loadedModules: Object.keys((window.__gofastr && window.__gofastr.loadedModules) || {}),
                    }));
                    return;
                }
                setTimeout(tick, 100);
            };
            tick();
        })`, &fallbackResult, chromedp.EvalAwaitPromise),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	var observed []string
	feedbackRequested := false
	urls.Range(func(k, _ any) bool {
		u := k.(string)
		observed = append(observed, u)
		if strings.Contains(u, "/runtime/headless-feedback.js") {
			feedbackRequested = true
		}
		return true
	})
	if fallbackResult != "ok" {
		t.Errorf("the second browser context should render the fallback after the same-origin headless-feedback.js 500. "+
			"Diagnostic: %s; headless-feedback.js requests observed: %v; "+
			"500-server headless-feedback.js hits: %d; all runtime URLs: %v",
			fallbackResult, feedbackRequested, feedbackHits.Load(), observed)
		return
	}
	if !feedbackRequested {
		t.Errorf("the headless-feedback.js request should have hit the 500 server (observed runtime URLs: %v)", observed)
	}
	if n := feedbackHits.Load(); n == 0 {
		t.Errorf("the 500 server never saw a headless-feedback.js request (hits=0); the module loaded without touching the injection server")
	}
}

// Inserting a marker into the DOM via island RPC, signal swap, or any
// other in-place mutation MUST trigger the module loader. Today the
// marker scanner runs only on DOMContentLoaded + gofastr:navigate;
// a newly-injected [data-hui-drop] zone (e.g. an RPC response
// that replaces innerHTML) used to be dead, the module never loaded.
//
// The MutationObserver in core handles component/widget hydration on
// inserted nodes; it MUST also kick the module scanner so newly-
// inserted markers cause the corresponding module to load.
func TestE2E_RuntimeSplit_MutationObserverLoadsNewMarker(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	urls, cancel := collectRuntimeModuleURLs(ctx)
	defer cancel()

	if err := chromedp.Do(ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		// Home page has no data-hui-* hooks, so the headless module
		// is NOT pre-loaded, exactly the cold-cache case we want.
		chromedp.Navigate(base+"/"),
		pageReady(),
		// Inject a fresh drop zone via DOM mutation. This is the same
		// shape an island swap or RPC innerHTML replacement would
		// produce: new subtree appended under document.body containing
		// the module's marker attribute.
		chromedp.Evaluate[chromedp.Void](`(() => {
            const wrap = document.createElement('div');
            wrap.innerHTML = window.__gofastr._html('<div data-hui-drop data-hui-drop-input="mut"><input type="file" id="mut"></div>');
            document.body.appendChild(wrap);
        })()`),
		waitFor(`!!document.querySelector('script[src*="/runtime/headless.js"]')`),
		pageReady(),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	found := false
	urls.Range(func(k, _ any) bool {
		if strings.Contains(k.(string), "/runtime/headless.js") {
			found = true
		}
		return true
	})
	if !found {
		t.Errorf("appending a [data-hui-drop] subtree to the DOM should trigger the " +
			"module loader via the MutationObserver, but headless.js was never fetched.")
	}
}

// After a SPA-nav swaps `<main>` content, every ALREADY-LOADED runtime
// module must re-run its initializer against the fresh DOM. Without
// this, a page like /components/toast loads the toast runtime
// (headless-feedback) on first paint, the user navs to a different
// page that has its own SSR-inlined toast stack with TTL items, and
// those new items NEVER get their auto-dismiss timers armed,
// _initToasts only ran once at module-load time before that DOM
// existed.
//
// The test injects a fresh SSR-style toast item with a 300ms TTL into
// the DOM AFTER headless-feedback is loaded, then fires
// `gofastr:navigate`. If the per-module rescan contract is wired, the
// item's auto-dismiss timer arms inside the rescan and the item is
// removed within ~500ms. If not, the item lingers forever.
func TestE2E_RuntimeSplit_SPANavRescansLoadedModules(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var present, armedBeforeNav, dismissed bool
	if err := chromedp.Do(ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/components/toast"),
		pageReady(),
		// The toast runtime module is demand-loaded by marker, and this
		// page carries no stack of its own — load it the way the kernel
		// would when a marker appears, then wait for its loaded flag.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('headless-feedback')`),
		chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-feedback'] === true`, chromedp.WithPollingInterval(100*1e6), chromedp.WithPollingTimeout(8*time.Second)),
		// Inject a brand-new toast-stack with a TTL item, simulating
		// the post-SPA-nav case where a freshly-swapped <main> brings
		// a stack the module never saw at load time. The insertion
		// observer also runs loaded modules' scanners on added nodes,
		// so the module's scanner is held back while the stack goes in
		// (observer callbacks run before this script's task ends) and
		// restored in the next step: only the navigate rescan is left
		// to arm the item.
		chromedp.Evaluate[chromedp.Void](`(() => {
            const G = window.__gofastr;
            window.__heldScanner = G._moduleScanners['headless-feedback'];
            delete G._moduleScanners['headless-feedback'];
            const stack = document.createElement('div');
            stack.setAttribute('data-hui-toast-stack', 'spa-nav-rescan-test');
            stack.innerHTML = window.__gofastr._html('<div data-hui-toast-id="rescan-target" data-hui-toast-ttl-ms="300">' +
                '<div class="fui-notification fui-notification--info">SPA nav rescan target</div>' +
                '</div>');
            document.body.appendChild(stack);
        })()`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners['headless-feedback'] = window.__heldScanner`),
		// The item is in the DOM with no timer: only the rescan can arm
		// it, so its removal below is the rescan's doing.
		chromedptest.EvalInto(`!!document.querySelector('[data-hui-toast-id="rescan-target"]')`, &present),
		chromedptest.EvalInto(`window.__gofastr._toastTimers.has('rescan-target')`, &armedBeforeNav),
		// The contract: core dispatches gofastr:navigate after the
		// swap, and every loaded module's scanner re-runs against the
		// fresh DOM.
		chromedp.Evaluate[chromedp.Void](`window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { path: '/x' } }))`),
		waitFor(`!document.querySelector('[data-hui-toast-id="rescan-target"]')`), // TTL is 300ms, dismiss anim ~200ms
		chromedptest.EvalInto(`!document.querySelector('[data-hui-toast-id="rescan-target"]')`, &dismissed),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !present {
		t.Fatal("the injected toast item is not in the DOM; the test has nothing to watch")
	}
	if armedBeforeNav {
		t.Fatal("the injected toast was armed before gofastr:navigate fired; the test cannot tell the rescan did it")
	}
	if !dismissed {
		t.Errorf("SSR toast with TTL=300ms injected after headless-feedback loaded was NOT dismissed " +
			"after gofastr:navigate fired — modules don't re-init on SPA nav.")
	}
}

// Hovering an element with data-cui-prefetch fires loadModule for the
// named module, the "warm the cache before click" contract. We
// dispatch a synthetic pointerover (no actual mouse needed) and
// verify the module URL appears in the request log.
func TestE2E_RuntimeSplit_HoverPrefetch(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	urls, cancel := collectRuntimeModuleURLs(ctx)
	defer cancel()

	if err := chromedp.Do(ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		// /components/ index has no popover triggers, so popover
		// won't be auto-loaded by the marker scanner. Inject a
		// synthetic data-cui-prefetch element and dispatch a hover
		// event to prove the prefetch path is wired.
		chromedp.Navigate(base+"/"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`(() => {
            const btn = document.createElement('button');
            btn.setAttribute('data-cui-prefetch', 'popover');
            btn.textContent = 'prefetch test';
            document.body.appendChild(btn);
            btn.dispatchEvent(new PointerEvent('pointerover', { bubbles: true }));
        })()`),
		waitFor(`!!document.querySelector('script[src*="/runtime/popover.js"]')`),
		pageReady(),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	found := false
	urls.Range(func(k, _ any) bool {
		if strings.Contains(k.(string), "/runtime/popover.js") {
			found = true
		}
		return true
	})
	if !found {
		var listed []string
		urls.Range(func(k, _ any) bool { listed = append(listed, k.(string)); return true })
		t.Errorf("pointerover on data-cui-prefetch element should fetch the popover module; runtime urls observed: %v", listed)
	}
}
