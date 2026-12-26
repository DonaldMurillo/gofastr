package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// Static-export mode: when <html> carries data-cui-static (injected only
// by framework/static.Builder), the runtime resolves server-backed
// affordances against the static tree instead of the live server.
// data-cui-open overlays still open, the static composition ships
// widgets-boot-static, which fetches the dumped /__gofastr/widgets.json
// catalog the exporter writes, and the per-widget chrome HTML the
// exporter dumps at /core-ui/widget/<name>/chrome. data-cui-rpc clicks
// are the one thing that genuinely need the server, so rpc-stub
// surfaces a "Needs the Go server" notice for them instead of firing
// a dead request. Client-only features (theme toggle, copy, signals)
// are unaffected.

// startStaticModeServer serves the appropriate runtime composition plus a
// page that optionally carries the static marker. When static=true the page
// is served the `static` composition (kernel+rpc-stub+signals+nav+
// widgets-boot-static), the composition IS the static-mode switch now,
// replacing the old runtime branch on <html data-cui-static>. When
// static=false the page gets the `full` composition (the regression
// guard). Counters record live widget, RPC-module, and dead RPC requests so
// static mode proves it neither loads nor dispatches RPC.
func startStaticModeServer(t *testing.T, static bool) (base string, widgetHits, moduleHits, rpcHits *int32) {
	base, widgetHits, moduleHits, rpcHits, _ = startStaticModeServerNav(t, static)
	return base, widgetHits, moduleHits, rpcHits
}

// startStaticModeServerNav is startStaticModeServer that also reports
// the live catalog requests made for /next, the destination of the
// page's #nav link: the gofastr:navigate catalog refresh.
func startStaticModeServerNav(t *testing.T, static bool) (base string, widgetHits, moduleHits, rpcHits, navHits *int32) {
	t.Helper()
	var js string
	var err error
	if static {
		js, err = StaticJS()
	} else {
		js, err = RuntimeJS()
	}
	if err != nil {
		t.Fatal(err)
	}
	var wh, mh, rh, nh int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		if name == "rpc" {
			atomic.AddInt32(&mh, 1)
		}
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(src))
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&wh, 1)
		if r.URL.Query().Get("page") == "/next" {
			atomic.AddInt32(&nh, 1)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("[]"))
	})
	// Static mode fetches the dumped catalog file (not the live session-gated
	// endpoint). Serve an empty catalog so the runtime resolves cleanly.
	mux.HandleFunc("/__gofastr/widgets.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("[]"))
	})
	mux.HandleFunc("/dead-rpc", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&rh, 1)
		w.WriteHeader(200)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		htmlAttr := ""
		if static {
			htmlAttr = " data-cui-static"
		}
		fmt.Fprintf(w, `<!doctype html><html%s><head><title>static</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/next"}]</script></head><body><main>
  <button id="rpc" data-cui-rpc="/dead-rpc">rpc</button>
  <button id="opener" data-cui-open="palette">open</button>
  <a id="nav" href="/next">next</a>
  <span id="ready">ready</span>
  </main><script src="/__gofastr/runtime.js"></script>
</body></html>`, htmlAttr)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, &wh, &mh, &rh, &nh
}

// TestStaticMode_SkipsServerBackedRequests: the `static` composition
// fetches the dumped catalog at /__gofastr/widgets.json (written by
// framework/static.Builder.dumpWidgetAssets), NOT the live session-gated
// endpoint /__gofastr/widgets?page=…, which would 404 on a serverless
// host. rpc-stub still intercepts data-cui-rpc clicks and surfaces a
// notice. The live widget endpoint stays at zero hits; the RPC endpoint
// stays at zero hits.
func TestStaticMode_SkipsServerBackedRequests(t *testing.T) {
	chromedptest.Parallel(t)
	base, widgetHits, moduleHits, rpcHits := startStaticModeServer(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var ready string
	var stayed bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedptest.EvalInto(`document.getElementById('ready').textContent`, &ready),
		chromedp.Click(chromedp.ID(`rpc`)),
		chromedp.Click(chromedp.ID(`opener`)),
		// One client-side navigation: gofastr:navigate must not reach
		// the live catalog endpoint either. The window mark proves the
		// navigation stayed in the document (a hard load would pass
		// vacuously).
		chromedp.Evaluate[chromedp.Void](`window.__staticNavMark = 1`),
		chromedp.Click(chromedp.ID(`nav`)),
		chromedp.Poll[chromedp.Void](`location.pathname === '/next'`, chromedp.WithPollingTimeout(10*time.Second)),
		// Let any in-flight fetches land.
		chromedp.Sleep(600*time.Millisecond),
		chromedptest.EvalInto(`window.__staticNavMark === 1`, &stayed),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !stayed {
		t.Fatal("the #nav click was a full page load, not a client-side navigation: the navigate path went untested")
	}
	if got := atomic.LoadInt32(widgetHits); got != 0 {
		t.Errorf("static composition must not hit the live /__gofastr/widgets?page endpoint (it fetches the dumped /__gofastr/widgets.json instead), got %d hits", got)
	}
	if got := atomic.LoadInt32(moduleHits); got != 0 {
		t.Errorf("static composition must not demand-load the RPC module, got %d module request(s)", got)
	}
	if got := atomic.LoadInt32(rpcHits); got != 0 {
		t.Errorf("static mode must skip RPC dispatch, got %d hits", got)
	}
}

// TestStaticMode_LiveStillFiresRequests is the regression guard: the
// guard must be a no-op on a live page (no marker), the catalog fetch
// fires on boot and an RPC click still reaches the server.
func TestStaticMode_LiveStillFiresRequests(t *testing.T) {
	chromedptest.Parallel(t)
	base, widgetHits, moduleHits, rpcHits, navHits := startStaticModeServerNav(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		// Catalog fetch fires on boot; give it a beat.
		chromedp.Sleep(400*time.Millisecond),
		chromedp.Click(chromedp.ID(`rpc`)),
		chromedp.Sleep(400*time.Millisecond),
		// A client-side navigation re-fetches the page-scoped catalog.
		chromedp.Click(chromedp.ID(`nav`)),
		chromedp.Poll[chromedp.Void](`location.pathname === '/next'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if got := atomic.LoadInt32(navHits); got == 0 {
		t.Error("live mode should re-fetch the widget catalog for the destination page on gofastr:navigate")
	}
	if got := atomic.LoadInt32(widgetHits); got == 0 {
		t.Error("live mode should fetch the widget catalog (guard must be a no-op without the marker)")
	}
	if got := atomic.LoadInt32(moduleHits); got == 0 {
		t.Error("live mode should prefetch the RPC module when an RPC marker is present")
	}
	if got := atomic.LoadInt32(rpcHits); got == 0 {
		t.Error("live mode should dispatch the RPC on click (guard must be a no-op without the marker)")
	}
}

// TestStaticMode_RPCShowsNotice: on a static page, clicking a data-cui-rpc
// control must NOT fail silently, it surfaces a "Needs the Go server" notice
// so the user understands why the demo is dead and how to run it live. The
// notice renders synchronously into #cui-nav-toast (the CSP-clean mini toast).
func TestStaticMode_RPCShowsNotice(t *testing.T) {
	chromedptest.Parallel(t)
	base, _, _, rpcHits := startStaticModeServer(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var toastText string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Click(chromedp.ID(`rpc`)),
		// _showNavToast renders synchronously into #cui-nav-toast (no
		// async module fetch) so it's visible immediately after click.
		chromedp.WaitVisible(chromedp.ID(`cui-nav-toast`)),
		chromedptest.EvalInto(`document.getElementById('cui-nav-toast').textContent`, &toastText),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !strings.Contains(toastText, "Needs the Go server") {
		t.Errorf("static RPC click should show a 'Needs the Go server' notice; got toast text %q", toastText)
	}
	if got := atomic.LoadInt32(rpcHits); got != 0 {
		t.Errorf("static mode must not hit the RPC endpoint, got %d hits", got)
	}
}

// TestStaticMode_WidgetOpensFromStaticCatalog is the regression guard for
// restoring widget mounting to the `static` composition. A data-cui-open
// click on a static page must still OPEN the overlay, resolving the widget
// from the dumped /__gofastr/widgets.json catalog and fetching its chrome
// HTML from the per-widget file the exporter dumps. This is the capability
// that was lost when widgets-boot was dropped from the static composition
// and replaced with a rpc-stub interceptor that surfaced a "Needs the Go
// server" notice for every data-cui-open click.
//
// Against the regressed code (rpc-stub intercepts data-cui-open) the
// chrome endpoint is never hit, so chromeHits stays at 0 and the test
// fails on the chromedp.WaitVisible (no widget ever mounts), exactly the
// silent-failure mode the composition safety rule exists to prevent.
func TestStaticMode_WidgetOpensFromStaticCatalog(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := StaticJS()
	if err != nil {
		t.Fatal(err)
	}
	widgetsModule, ok := Module("widgets")
	if !ok {
		t.Fatal("embedded widgets module missing — required to exercise openWidget end-to-end")
	}

	// One hidden modal widget in the dumped catalog. Hidden => not
	// auto-mounted at boot, so opening it goes through the full
	// openWidget -> _mountByName -> chrome fetch path (the path the
	// rpc-stub interceptor used to swallow).
	widgetCatalog := `[{"hidden":true,"cfg":{` +
		`"name":"palette",` +
		`"position":"center",` +
		`"backdrop":true,` +
		`"closeOnEscape":true,` +
		`"closeOnClick":true,` +
		`"chromePath":"/core-ui/widget/palette/chrome",` +
		`"stylePath":"/core-ui/widget/palette/style.css"` +
		`}}]`

	// Chrome HTML carries a unique marker the test can read out of the
	// DOM, proving the runtime mounted the bytes it fetched (not just
	// that the fetch landed server-side). The data-cui-widget attribute
	// matches what mountWidget expects to find as the root.
	const chromeMarker = "palette-chrome-mounted-xyz789"

	var jsonHits, chromeHits int32
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/widgets.json", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&jsonHits, 1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(widgetCatalog))
	})
	mux.HandleFunc("/__gofastr/runtime/widgets.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(widgetsModule))
	})
	mux.HandleFunc("/core-ui/widget/palette/chrome", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&chromeHits, 1)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<div data-cui-widget="palette"><p id="palette-marker">%s</p></div>`, chromeMarker)
	})
	mux.HandleFunc("/core-ui/widget/palette/style.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		// Empty body, the test does not exercise CSS application.
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html data-cui-static><head><title>static</title></head><body>
  <button id="opener" data-cui-open="palette">open</button>
  <a id="nav" href="/next">next</a>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var mountedText string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		// Let widgets-boot-static's catalog fetch + loadModule('widgets')
		// settle so the eager click delegator's _wready has resolved.
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Click(chromedp.ID(`opener`)),
		// Click chains through loadModule('widgets') → _wready →
		// openWidget → _mountByName → chrome fetch → mountWidget DOM
		// insertion. Wait for the marker that proves the chrome mounted.
		chromedp.WaitVisible(chromedp.ID(`palette-marker`)),
		chromedptest.EvalInto(`document.getElementById('palette-marker').textContent`, &mountedText),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if got := atomic.LoadInt32(&jsonHits); got == 0 {
		t.Error("static composition should fetch /__gofastr/widgets.json at boot (widgets-boot-static)")
	}
	if got := atomic.LoadInt32(&chromeHits); got == 0 {
		t.Error("static data-cui-open click must fetch widget chrome — regressed to a 'Needs the Go server' notice when widgets-boot-static was absent")
	}
	if !strings.Contains(mountedText, chromeMarker) {
		t.Errorf("static data-cui-open should mount the widget chrome into the DOM; got %q", mountedText)
	}
}
