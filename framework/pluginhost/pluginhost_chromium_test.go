//go:build chromium

package pluginhost

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

var brokerQuick = chromedp.WithPollingTimeout(3 * time.Second)

func newChromiumCtx(t *testing.T, timeout time.Duration) context.Context {
	t.Helper()
	path, ok := browserpath.Find()
	if !ok {
		t.Skip("Chrome or Chromium is not installed")
	}
	alloc, cancelAlloc := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(path), chromedp.NoSandbox, chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second))...)
	t.Cleanup(cancelAlloc)
	browser, cancelBrowser := chromedp.NewContext(alloc)
	t.Cleanup(cancelBrowser)
	if timeout <= 0 {
		return browser
	}
	ctx, cancel := context.WithTimeout(browser, timeout)
	t.Cleanup(cancel)
	return ctx
}

func brokerAdapterMux(pageHandler http.HandlerFunc) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/broker.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write(brokerJSBytes)
	})
	mux.HandleFunc("/adapter.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, `window.__gofastrPluginHost.register("test", {manifest: {entry: "/frame.html", sandbox: ["allow-scripts"], minHeight: "100px", title: "Test plugin"}});`)
	})
	mux.HandleFunc("/", pageHandler)
	return mux
}

const workerProfileProbeJS = `(function () {
	const out = { eval: "pending", wasm: "pending" };
	let posted = false;
	const done = function () { if (!posted) { posted = true; postMessage(out); } };
	try { eval("1"); out.eval = "ok"; } catch (e) { out.eval = "err " + String((e && e.message) || e); }
	const bytes = new Uint8Array([0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00]);
	try {
		WebAssembly.compile(bytes).then(
			function () { out.wasm = "ok"; done(); },
			function (e) { out.wasm = "err " + String((e && e.message) || e); done(); }
		);
	} catch (e) { out.wasm = "err " + String((e && e.message) || e); done(); }
})();
`

const workerProfileHostPage = `<!doctype html><meta charset="utf-8"><title>worker profile proof</title><div id="hosteval">pending</div><div id="on">pending</div><div id="off">pending</div><script src="/__wp/probe.js"></script>`

const workerProfileHostProbeJS = `(function () {
	const set = function (id, text) { document.getElementById(id).textContent = text; };
	try { eval("1"); set("hosteval", "ok"); } catch (e) { set("hosteval", "err " + String((e && e.message) || e)); }
	const report = function (id) { return function (e) { const d = e.data || {}; set(id, d.eval + "/" + d.wasm); }; };
	const tt = window.trustedTypes ? trustedTypes.createPolicy("gofastr", { createScriptURL: String }) : null;
	const url = function (u) { return tt ? tt.createScriptURL(u) : u; };
	new Worker(url("/__wp/on.js")).onmessage = report("on");
	new Worker(url("/__wp/off.js")).onmessage = report("off");
})();
`

func assertCSPRefusal(t *testing.T, label, got string, keywords ...string) {
	t.Helper()
	low := strings.ToLower(got)
	for _, k := range keywords {
		if strings.Contains(low, k) {
			return
		}
	}
	t.Errorf("%s must be a CSP refusal, got %q", label, got)
}

func TestWorkerProfileLoadsAndCompiles(t *testing.T) {
	ctx := newChromiumCtx(t, 60*time.Second)
	srv := NewAssetServer(fstest.MapFS{}, "/__wp", nil)
	srv.AddBytes("/__wp/host.html", "text/html; charset=utf-8", false, []byte(workerProfileHostPage))
	srv.AddBytes("/__wp/probe.js", "text/javascript; charset=utf-8", false, []byte(workerProfileHostProbeJS))
	srv.AddBytes("/__wp/on.js", "text/javascript; charset=utf-8", false, []byte(workerProfileProbeJS),
		WithWorkerCSP(WorkerCSP{ScriptKeywords: []string{"'unsafe-eval'"}, ConnectSources: []string{"'self'"}, WASM: true}), WithCache(CachePrivateNoStore))
	srv.AddBytes("/__wp/off.js", "text/javascript; charset=utf-8", false, []byte(workerProfileProbeJS))
	rt := router.New()
	srv.Register(rt)
	hs := httptest.NewServer(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(rt))
	defer hs.Close()

	var raw string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(hs.URL+"/__wp/host.html"),
		chromedptest.PollInto(`(function () {
			var a = document.getElementById('hosteval').textContent, b = document.getElementById('on').textContent, c = document.getElementById('off').textContent;
			return (a === 'pending' || b === 'pending' || c === 'pending') ? '' : a + '|' + b + '|' + c;
		})()`, &raw, chromedp.WithPollingInterval(100*time.Millisecond)),
	); err != nil {
		t.Fatalf("drive worker profile page: %v", err)
	}
	parts := strings.Split(raw, "|")
	if len(parts) != 3 {
		t.Fatalf("malformed probe output: %q", raw)
	}
	hostEval, on, off := parts[0], parts[1], parts[2]
	if !strings.HasPrefix(hostEval, "err") {
		t.Errorf("host document must refuse eval: %q", hostEval)
	}
	assertCSPRefusal(t, "host eval", hostEval, "unsafe-eval", "content security policy", "csp")
	if on != "ok/ok" {
		t.Errorf("worker WITH profile got %q, want ok/ok", on)
	}
	for _, half := range strings.Split(off, "/") {
		if !strings.HasPrefix(half, "err") {
			t.Errorf("worker WITHOUT profile must fail: %q", off)
			break
		}
	}
	assertCSPRefusal(t, "strict worker", off, "unsafe-eval", "wasm-eval", "content security policy", "csp")
}

func TestBrokerFollowsSwappedMarkers(t *testing.T) {
	browser := newChromiumCtx(t, 0)
	srv := httptest.NewServer(brokerAdapterMux(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/frame.html" {
			fmt.Fprint(w, "<!doctype html><title>Plugin frame</title>")
			return
		}
		noObs := ""
		if r.URL.Query().Has("noobserver") {
			noObs = `<script>window.MutationObserver = undefined;</script>`
		}
		fmt.Fprintf(w, `<!doctype html><html><head>%s<script defer src="/broker.js"></script><script defer src="/adapter.js"></script></head><body><div id="keep"><div data-fui-plugin="test"></div></div><div id="swap"><div data-fui-plugin="test"></div></div></body></html>`, noObs)
	}))
	defer srv.Close()
	for _, tc := range []struct{ name, query string }{{"observer", ""}, {"no observer", "?noobserver"}} {
		t.Run(tc.name, func(t *testing.T) { brokerFollowsSwappedMarkers(t, browser, srv.URL+"/"+tc.query, tc.query != "") })
	}
}

func brokerFollowsSwappedMarkers(t *testing.T, browser context.Context, url string, noObserver bool) {
	ctx, cancel := context.WithTimeout(browser, 30*time.Second)
	defer cancel()
	ctx, cancelTab := chromedp.NewContext(ctx)
	defer cancelTab()
	step := func(what string, actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		chromedptest.MustDof(t, ctx, what, actions...)
	}
	step("boot mounts both markers",
		chromedp.Navigate(url),
		chromedp.Poll[chromedp.Void](`document.querySelectorAll("[data-fui-plugin] iframe").length === 2`, brokerQuick),
		chromedp.Evaluate[chromedp.Void](`window.keepFrame = document.querySelector("#keep iframe"); window.gone = document.querySelector("#swap [data-fui-plugin]"); document.querySelector("#swap").innerHTML = '<div data-fui-plugin="test" id="fresh"></div>'; window.dispatchEvent(new CustomEvent("gofastr:navigate", {detail: {path: "/b"}}));`),
	)
	step("fresh marker mounts", chromedp.Poll[chromedp.Void](`!!document.querySelector("#fresh iframe")`, brokerQuick))
	step("removed marker torn down", chromedp.Poll[chromedp.Void](`window.gone.querySelector("iframe") === null`, brokerQuick))
	step("wait out teardown budget", chromedp.Sleep(400*time.Millisecond))
	var kept bool
	step("read retained marker", chromedptest.EvalInto(`document.querySelectorAll("#keep iframe").length === 1 && document.querySelector("#keep iframe") === window.keepFrame`, &kept))
	if !kept {
		t.Fatal("navigation replaced retained marker")
	}
	if !noObserver {
		brokerFollowsIslandMarkers(t, ctx)
	}
}

func brokerFollowsIslandMarkers(t *testing.T, ctx context.Context) {
	chromedptest.MustDof(t, ctx, "island insert mounts",
		chromedp.Evaluate[chromedp.Void](`document.body.insertAdjacentHTML("beforeend", '<div data-fui-plugin="test" id="island"></div>')`),
		chromedp.Poll[chromedp.Void](`!!document.querySelector("#island iframe")`, brokerQuick))
	chromedptest.MustDof(t, ctx, "island removal tears down",
		chromedp.Evaluate[chromedp.Void](`window.islandMarker = document.querySelector("#island"); window.islandMarker.remove()`),
		chromedp.Poll[chromedp.Void](`window.islandMarker.querySelector("iframe") === null`, brokerQuick))
	chromedptest.MustDof(t, ctx, "marker remounts",
		chromedp.Evaluate[chromedp.Void](`document.body.appendChild(window.islandMarker)`),
		chromedp.Poll[chromedp.Void](`window.islandMarker.querySelectorAll("iframe").length === 1`, brokerQuick))
	var leaked bool
	chromedptest.MustDof(t, ctx, "blink marker stays unmounted",
		chromedp.Evaluate[chromedp.Void](`window.blink = document.createElement("div"); window.blink.setAttribute("data-fui-plugin", "test"); document.body.appendChild(window.blink); window.blink.remove();`),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`window.blink.querySelector("iframe") !== null`, &leaked))
	if leaked {
		t.Fatal("blink marker mounted off-document")
	}
}

func TestBrokerWaitsForDeferredAdapters(t *testing.T) {
	ctx := newChromiumCtx(t, 30*time.Second)
	srv := httptest.NewServer(brokerAdapterMux(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/frame.html" {
			fmt.Fprint(w, "<!doctype html><title>Plugin frame</title>")
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><script defer src="/broker.js"></script><script defer src="/adapter.js"></script></head><body><div data-fui-plugin="test"></div></body></html>`)
	}))
	defer srv.Close()
	var mounted bool
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL), chromedptest.EvalInto(`!!document.querySelector('[data-fui-plugin="test"] iframe')`, &mounted)); err != nil {
		t.Fatal(err)
	}
	if !mounted {
		t.Fatal("deferred broker scanned before following adapter registered")
	}
}

func TestBrokerInjectedAfterDOMContentLoaded(t *testing.T) {
	ctx := newChromiumCtx(t, 15*time.Second)
	mux := brokerAdapterMux(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><script>document.addEventListener("DOMContentLoaded", () => window.domReady = true);</script><img src="/hold.png" alt="">`)
	})
	mux.HandleFunc("/hold.png", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := chromedp.Do(ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, cdppage.Navigate, cdppage.NavigateParams{URL: srv.URL})
			return err
		}),
		chromedp.Poll[chromedp.Void](`window.domReady === true && document.readyState === "interactive"`),
		chromedp.Evaluate[chromedp.Void](`(() => { const add = window.addEventListener; window.addEventListener = function(type, ...args) { if (type === "gofastr:navigate") window.brokerBooted = true; return add.call(this, type, ...args); }; const s = document.createElement("script"); s.src = "/broker.js"; document.head.appendChild(s); })()`),
		chromedp.Poll[chromedp.Void](`window.brokerBooted === true`, brokerQuick),
	); err != nil {
		t.Fatalf("late broker failed to boot: %v", err)
	}
}

func TestCachedFrameIsFetchedOnce(t *testing.T) {
	ctx := newChromiumCtx(t, 30*time.Second)
	const js = `parent.postMessage("up", "*")`
	assets := NewAssetServer(fstest.MapFS{}, "/__p", nil)
	assets.AddBytes("/__p/frame.abc.html", "text/html; charset=utf-8", true, []byte("<!doctype html><title>Frame</title><script>"+js+"</script>"),
		WithInlineScript([]byte(js)), WithCache(CachePublicImmutable))
	rt := router.New()
	assets.Register(rt)
	var fetched atomic.Int32
	mux := brokerAdapterMux(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__p/") {
			fetched.Add(1)
			rt.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><script>addEventListener("message", (e) => { if (e.data === "up") window.up = true; });</script><script defer src="/broker.js"></script><script defer src="/cached.js"></script><div data-fui-plugin="cached"></div>`)
	})
	mux.HandleFunc("/cached.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, `window.__gofastrPluginHost.register("cached", {manifest: {entry: "/__p/frame.abc.html", cached: true}});`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, page := range []string{"/one", "/two", "/three"} {
		chromedptest.MustDof(t, ctx, "open "+page, chromedp.Navigate(srv.URL+page), chromedp.Poll[chromedp.Void](`window.up === true`, brokerQuick))
	}
	if n := fetched.Load(); n != 1 {
		t.Errorf("three pages fetched the frame %d times", n)
	}
}

const wasmTierFrameDoc = `<!doctype html><meta charset="utf-8"><script src="probe.js"></script>`
const wasmTierProbeJS = `(function () {
	var tag = new URLSearchParams(location.search).get("tag") || "?";
	var bytes = new Uint8Array([0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00]);
	WebAssembly.instantiate(bytes).then(
		function () { parent.postMessage({ tag: tag, ok: true }, "*"); },
		function (e) { parent.postMessage({ tag: tag, ok: false, err: String((e && e.message) || e) }, "*"); }
	);
})();
`
const wasmTierHostPage = `<!doctype html><meta charset="utf-8"><title>wasm tier proof</title><iframe sandbox="allow-scripts" src="/__wt/on/frame.html?tag=on" width="8" height="8"></iframe><iframe sandbox="allow-scripts" src="/__wt/off/frame.html?tag=off" width="8" height="8"></iframe><div id="on">pending</div><div id="off">pending</div><script>window.addEventListener("message", function (e) { var d = e.data; if (!d || !d.tag) return; var el = document.getElementById(d.tag); if (el) el.textContent = d.ok ? "ok" : "err " + d.err; });</script>`

func TestWasmTierInstantiatesInFrame(t *testing.T) {
	ctx := newChromiumCtx(t, 60*time.Second)
	specs := []AssetSpec{{Name: "frame.html", ContentType: "text/html; charset=utf-8", Framed: true}, {Name: "probe.js", ContentType: "text/javascript; charset=utf-8", Framed: true}}
	fsys := fstest.MapFS{"frame.html": {Data: []byte(wasmTierFrameDoc)}, "probe.js": {Data: []byte(wasmTierProbeJS)}}
	rt := router.New()
	NewAssetServer(fsys, "/__wt/on", specs).WithCSP([]string{"'wasm-unsafe-eval'"}).Register(rt)
	NewAssetServer(fsys, "/__wt/off", specs).Register(rt)
	host := NewAssetServer(fstest.MapFS{}, "/__wt", nil)
	host.AddBytes("/__wt/host.html", "text/html; charset=utf-8", false, []byte(wasmTierHostPage))
	host.Register(rt)
	srv := httptest.NewServer(rt)
	defer srv.Close()

	var res string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/__wt/host.html"),
		chromedptest.PollInto(`(function () { var a = document.getElementById('on').textContent, b = document.getElementById('off').textContent; return (a === 'pending' || b === 'pending') ? '' : a + '|' + b; })()`, &res, chromedp.WithPollingInterval(100*time.Millisecond)),
	); err != nil {
		t.Fatalf("drive wasm tier page: %v", err)
	}
	on, off, _ := strings.Cut(res, "|")
	if on != "ok" {
		t.Errorf("tier-on got %q, want ok", on)
	}
	if !strings.HasPrefix(off, "err") {
		t.Errorf("tier-off got %q, want err", off)
	}
	assertCSPRefusal(t, "tier-off", off, "wasm-unsafe-eval", "content security policy", "csp")
}
