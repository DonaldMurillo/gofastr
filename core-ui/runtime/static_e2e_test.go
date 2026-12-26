package runtime

import (
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

var staticExportCSP = "default-src 'self'; img-src 'self' data:; object-src 'none'; worker-src 'self'; " +
	"form-action 'self'; frame-ancestors 'none'; base-uri 'none'; " + middleware.TrustedTypesDirectives()

const (
	staticProbeJS = `window.__cspErrors = [];
document.addEventListener('securitypolicyviolation', function(e){ window.__cspErrors.push(e.violatedDirective + ' ' + (e.sample || '')); });
window.addEventListener('error', function(e){ window.__cspErrors.push('error ' + e.message); });`

	staticPollActionBootJS = `window.__gofastr.loadModule('poll').then(function(){
  var e = {}; window.__gofastr._widgetPoll({pollMs: 200, statePath: '/poll', name: 'w'}, e); window.__wpWired = !!e.pollStop;
  return window.__gofastr.loadModule('action'); })
.then(function(){ return window.__gofastr.action.request('/act', 'POST'); })
.then(function(ok){ window.__acted = String(ok); });`

	toastProbe = `(() => {
  const el = [...document.querySelectorAll('[data-cui-toast-stack] *, [data-cui-toast-fallback] *, .cui-nav-toast')]
    .find((n) => /Needs the Go server/.test(n.textContent));
  if (!el) return {text: '', visible: false};
  const r = el.getBoundingClientRect();
  return {text: el.textContent, visible: r.width > 0 && r.height > 0 && getComputedStyle(el).visibility !== 'hidden'};
})()`
)

func composeBundle(t *testing.T, static bool) string {
	t.Helper()
	var (
		js  string
		err error
	)
	if static {
		js, err = StaticJS()
	} else {
		js, err = RuntimeJS()
	}
	if err != nil {
		t.Fatal(err)
	}
	return js
}

func startStaticModeServer(t *testing.T, static bool) (base string, widgetHits, moduleHits, rpcHits *int32) {
	base, widgetHits, moduleHits, rpcHits, _ = startStaticModeServerNav(t, static)
	return base, widgetHits, moduleHits, rpcHits
}

func startStaticModeServerNav(t *testing.T, static bool) (base string, widgetHits, moduleHits, rpcHits, navHits *int32) {
	t.Helper()
	js := composeBundle(t, static)
	var wh, mh, rh, nh int32
	base = newTestServer(t, func(mux *http.ServeMux) {
		mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) { writeJS(w, js) })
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
			writeJS(w, src)
		})
		mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&wh, 1)
			if r.URL.Query().Get("page") == "/next" {
				atomic.AddInt32(&nh, 1)
			}
			writeJSON(w, "[]")
		})
		mux.HandleFunc("/__gofastr/widgets.json", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, "[]") })
		mux.HandleFunc("/dead-rpc", func(w http.ResponseWriter, _ *http.Request) { atomic.AddInt32(&rh, 1); w.WriteHeader(200) })
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			attr := ""
			if static {
				attr = " data-cui-static"
			}
			writeHTML(w, fmt.Sprintf(`<!doctype html><html%s><head><title>static</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/next"}]</script></head><body><main>
  <button id="rpc" data-cui-rpc="/dead-rpc">rpc</button><button id="opener" data-cui-open="palette">open</button>
  <a id="nav" href="/next">next</a><span id="ready">ready</span>
  </main><script src="/__gofastr/runtime.js"></script></body></html>`, attr))
		})
	})
	return base, &wh, &mh, &rh, &nh
}

func TestStaticActionsSkipRequests(t *testing.T) {
	t.Parallel()
	for _, static := range []bool{true, false} {
		t.Run(fmt.Sprint(static), func(t *testing.T) { staticActionsSkipRequests(t, static) })
	}
}

func staticActionsSkipRequests(t *testing.T, static bool) {
	var posts atomic.Int32
	js := composeBundle(t, static)
	t.Logf("static=%v gzip6=%d gzip1=%d", static, gzipSize(t, js), gzipSizeAt(t, js, gzip.BestSpeed))
	base := newRuntimeSite(t,
		jsRoute("/runtime.js", js),
		route("/__gofastr/action", func(w http.ResponseWriter, _ *http.Request) { posts.Add(1); writeJSON(w, `{}`) }),
		jsonRoute("/__gofastr/widgets.json", `[]`),
		jsRoute("/__gofastr/widget/late-comp.js", `window.__gofastr.register('late-comp', {mount: () => {window.mounts++; return window.__gofastr._serverActionFor('late-comp', 'load');}}); window.lateLoaded = true;`),
		htmlRoute("/", `<!doctype html><html><head><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/next"}]</script><script>window.__gofastr_actions={'late-comp':'h1'};</script></head><body><main>
<div data-component="server-demo"><i data-action-mount="mount"></i><button id="save" data-action="save">save</button><button id="local" data-action="local">local</button></div>
<a id="next" href="/next">next</a><div id="insert"></div></main><script src="/runtime.js"></script>
<script>window.mounts=0; window.localClicks=0; window.__gofastr.register('server-demo', {
mount: () => {window.mounts++; return window.__gofastr._serverActionFor('server-demo', 'load');},
save: async () => {await window.__gofastr._serverActionFor('server-demo', 'save'); window.saved=true;},
local: () => {window.localClicks++;}});</script></body></html>`),
	)
	tab := openTab(t, base, chromedptest.Timeout(45*time.Second))
	tab.waitJS(`document.readyState === 'complete' && !!window.__gofastr.loadedModules.actionloader`)
	tab.click("#save")
	tab.waitJS(`window.saved === true`)
	notice := tab.evalBool(`document.body.innerText.includes('Needs the Go server.')`)
	tab.click("#local")
	localClicks := tab.evalInt(`window.localClicks`)
	tab.eval(`window.addEventListener('gofastr:navigate', () => { window.naved = true; }, {once: true})`)
	tab.click("#next")
	tab.waitJS(`window.naved === true && location.pathname === '/next'`)
	tab.eval(`document.getElementById('insert').innerHTML = '<div data-component="late-comp"><i data-action-mount="mount"></i></div>'`)
	tab.waitJS(`window.lateLoaded === true`)

	wantMounts, wantPosts := int32(3), int32(4)
	if static {
		wantMounts, wantPosts = 0, 0
		time.Sleep(150 * time.Millisecond)
	}
	mounts := staticActionsMounts(t, tab.ctx, static, &posts, wantMounts, wantPosts)
	if localClicks != 1 {
		t.Errorf("client-only action fired %d times", localClicks)
	}
	if static {
		if posts.Load() != 0 || mounts != 0 || !notice {
			t.Errorf("static: posts=%d mounts=%d notice=%v; want 0, 0, true", posts.Load(), mounts, notice)
		}
	} else if posts.Load() != 4 || mounts != 3 {
		t.Errorf("live: posts=%d mounts=%d; want 4, 3", posts.Load(), mounts)
	}
}

func staticActionsMounts(t *testing.T, ctx context.Context, static bool, posts *atomic.Int32, wantMounts, wantPosts int32) int {
	t.Helper()
	var mounts int
	deadline := time.Now().Add(10 * time.Second)
	for {
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.mounts`, &mounts))
		if static || (int32(mounts) >= wantMounts && posts.Load() >= wantPosts) || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return mounts
}

func countStaticProbeLinks(t *testing.T, base string) int {
	t.Helper()
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.eval(`window.__gofastr && window.__gofastr.scanAndLoadCSS && window.__gofastr.scanAndLoadCSS(document.body); true`)
	return tab.evalInt(`document.querySelectorAll('link[rel="stylesheet"][href^="/css/static-probe.css"]').length`)
}

func serveStaticCompCSS(t *testing.T, headTag, headScript, bodyScript string) (string, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	base := newRuntimeSite(t,
		route("/css/static-probe.css", func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); writeCSS(w, `body{}`) }),
		htmlRoute("/", `<!doctype html><html><head>`+headTag+
			`<script>window.__gofastr_catalog={"static-probe":{stylePath:"/css/static-probe.css",version:"1"}};</script>`+
			headScript+`</head><body><span data-cui-comp="static-probe">styled</span><span id="ready">ready</span>`+
			bodyScript+`</body></html>`),
	)
	return base, &hits
}

func TestStaticPage_MarkedSSRLinkIsNotLoadedTwice(t *testing.T) {
	t.Parallel()
	base, hits := serveStaticCompCSS(t, `<link rel="stylesheet" href="/css/static-probe.css?v=1" data-cui-style="static-probe" id="cui-css-static-probe">`, "", `<script src="/__gofastr/runtime.js"></script>`)
	if links := countStaticProbeLinks(t, base); links != 1 {
		t.Fatalf("marked SSR link loaded %d times, want 1", links)
	}
	if hits.Load() != 1 {
		t.Fatalf("stylesheet fetched %d times, want 1", hits.Load())
	}
}

func TestStaticPage_UnmarkedSSRLinkIsLoadedAgain(t *testing.T) {
	t.Parallel()
	base, _ := serveStaticCompCSS(t, `<link rel="stylesheet" href="/css/static-probe.css?v=1">`, "", `<script src="/__gofastr/runtime.js"></script>`)
	if links := countStaticProbeLinks(t, base); links != 2 {
		t.Fatalf("unmarked SSR link loaded %d times, want 2", links)
	}
}

func TestInlineBundleLoadsNoLink(t *testing.T) {
	t.Parallel()
	const script = `<script src="/__gofastr/runtime.js"></script>`
	for _, tc := range []struct{ name, head, body string }{
		{"body", "", script},
		{"synchronous head", script, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, hits := serveStaticCompCSS(t, `<style data-cui-bundle="static-probe">body{}</style>`, tc.head, tc.body)
			if links := countStaticProbeLinks(t, base); links != 0 {
				t.Fatalf("runtime linked inlined component %d times", links)
			}
			if hits.Load() != 0 {
				t.Fatalf("inlined sheet fetched %d times", hits.Load())
			}
		})
	}
}

func TestStaticMode_SkipsServerBackedRequests(t *testing.T) {
	t.Parallel()
	base, widgetHits, moduleHits, rpcHits := startStaticModeServer(t, true)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.click("#rpc")
	tab.click("#opener")
	tab.eval(`window.__staticNavMark = 1`)
	tab.click("#nav")
	tab.waitJS(`location.pathname === '/next'`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(600 * time.Millisecond)
	if !tab.evalBool(`window.__staticNavMark === 1`) {
		t.Fatal("#nav click was a full page load, not client navigation")
	}
	if atomic.LoadInt32(widgetHits) != 0 {
		t.Errorf("static composition hit live /__gofastr/widgets %d times", atomic.LoadInt32(widgetHits))
	}
	if atomic.LoadInt32(moduleHits) != 0 {
		t.Errorf("static composition demand-loaded rpc %d times", atomic.LoadInt32(moduleHits))
	}
	if atomic.LoadInt32(rpcHits) != 0 {
		t.Errorf("static mode dispatched RPC %d times", atomic.LoadInt32(rpcHits))
	}
}

func TestStaticMode_LiveStillFiresRequests(t *testing.T) {
	t.Parallel()
	base, widgetHits, moduleHits, rpcHits, navHits := startStaticModeServerNav(t, false)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	time.Sleep(400 * time.Millisecond)
	tab.click("#rpc")
	time.Sleep(400 * time.Millisecond)
	tab.click("#nav")
	tab.waitJS(`location.pathname === '/next'`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(400 * time.Millisecond)
	if atomic.LoadInt32(navHits) == 0 || atomic.LoadInt32(widgetHits) == 0 || atomic.LoadInt32(moduleHits) == 0 || atomic.LoadInt32(rpcHits) == 0 {
		t.Errorf("live mode missing requests: nav=%d widgets=%d rpcMod=%d rpc=%d",
			atomic.LoadInt32(navHits), atomic.LoadInt32(widgetHits), atomic.LoadInt32(moduleHits), atomic.LoadInt32(rpcHits))
	}
}

func TestStaticMode_RPCShowsNotice(t *testing.T) {
	t.Parallel()
	base, _, _, rpcHits := startStaticModeServer(t, true)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.click("#rpc")
	tab.waitVisible("#cui-nav-toast")
	if txt := tab.evalStr(`document.getElementById('cui-nav-toast').textContent`); !strings.Contains(txt, "Needs the Go server") {
		t.Errorf("static RPC toast = %q, want 'Needs the Go server'", txt)
	}
	if atomic.LoadInt32(rpcHits) != 0 {
		t.Errorf("static mode hit RPC %d times", atomic.LoadInt32(rpcHits))
	}
}

func TestStaticMode_WidgetOpensFromStaticCatalog(t *testing.T) {
	t.Parallel()
	js := composeBundle(t, true)
	const widgetCatalog = `[{"hidden":true,"cfg":{"name":"palette","position":"center","backdrop":true,"closeOnEscape":true,"closeOnClick":true,"chromePath":"/core-ui/widget/palette/chrome","stylePath":"/core-ui/widget/palette/style.css"}}]`
	const chromeMarker = "palette-chrome-mounted-xyz789"
	var jsonHits, chromeHits atomic.Int32
	base := newRuntimeSite(t,
		jsRoute("/__gofastr/runtime.js", js),
		route("/__gofastr/widgets.json", func(w http.ResponseWriter, _ *http.Request) { jsonHits.Add(1); writeJSON(w, widgetCatalog) }),
		route("/core-ui/widget/palette/chrome", func(w http.ResponseWriter, _ *http.Request) {
			chromeHits.Add(1)
			writeHTML(w, `<div data-cui-widget="palette"><p id="palette-marker">`+chromeMarker+`</p></div>`)
		}),
		cssRoute("/core-ui/widget/palette/style.css", ""),
		htmlRoute("/", `<!doctype html><html data-cui-static><head><title>static</title></head><body><button id="opener" data-cui-open="palette">open</button><a id="nav" href="/next">next</a><span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	time.Sleep(500 * time.Millisecond)
	tab.click("#opener")
	tab.waitVisible("#palette-marker")
	if jsonHits.Load() == 0 || chromeHits.Load() == 0 || !strings.Contains(tab.evalStr(`document.getElementById('palette-marker').textContent`), chromeMarker) {
		t.Fatalf("static widget open failed: jsonHits=%d chromeHits=%d", jsonHits.Load(), chromeHits.Load())
	}
}

type staticRun struct {
	acted, toast   string
	wired, visible bool
	errs           []string
}

func runStaticPollAction(t *testing.T, static bool) (staticRun, int32, int32) {
	t.Helper()
	js := composeBundle(t, static)
	var polls, acts atomic.Int32
	attr := ""
	if static {
		attr = " data-cui-static"
	}
	base := newRuntimeSite(t,
		jsRoute("/__gofastr/runtime.js", js),
		jsonRoute("/__gofastr/widgets.json", "[]"),
		jsRoute("/probe.js", staticProbeJS),
		jsRoute("/boot.js", staticPollActionBootJS),
		route("/poll", func(w http.ResponseWriter, _ *http.Request) { polls.Add(1); writeHTML(w, "tick") }),
		route("/act", func(w http.ResponseWriter, _ *http.Request) { acts.Add(1); w.WriteHeader(204) }),
		route("/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Security-Policy", staticExportCSP)
			writeHTML(w, `<!doctype html><html`+attr+`><head><title>s</title><script src="/probe.js"></script></head><body><main><div id="p" data-cui-poll="200ms" data-cui-poll-src="/poll">p</div><span id="ready">ready</span></main><script src="/__gofastr/runtime.js"></script><script src="/boot.js"></script></body></html>`)
		}),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`window.__acted !== undefined`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(900 * time.Millisecond)
	var run staticRun
	run.acted = tab.evalStr(`window.__acted`)
	run.wired = tab.evalBool(`!!document.getElementById('p').__fuiPollWired || window.__wpWired`)
	var probe struct {
		Text    string `json:"text"`
		Visible bool   `json:"visible"`
	}
	tab.evalJSON(toastProbe, &probe)
	run.toast, run.visible = probe.Text, probe.Visible
	tab.evalJSON(`window.__cspErrors`, &run.errs)
	return run, polls.Load(), acts.Load()
}

func TestStaticPageStartsNoPollOrAction(t *testing.T) {
	t.Parallel()
	run, polls, acts := runStaticPollAction(t, true)
	if run.wired || polls != 0 || acts != 0 || run.acted != "false" {
		t.Errorf("static poll/action ran: wired=%v polls=%d acts=%d acted=%q", run.wired, polls, acts, run.acted)
	}
	if !strings.Contains(run.toast, "Needs the Go server") || !run.visible {
		t.Errorf("static action toast = %q (visible %v)", run.toast, run.visible)
	}
	if len(run.errs) > 0 {
		t.Errorf("static page broke export CSP: %q", run.errs)
	}
}

func TestLivePageStillPollsAndActs(t *testing.T) {
	t.Parallel()
	run, polls, acts := runStaticPollAction(t, false)
	if !run.wired || polls == 0 {
		t.Errorf("live page: wired=%v polls=%d; want armed and polled", run.wired, polls)
	}
	if acts != 1 || run.acted != "true" {
		t.Errorf("live action: hits=%d resolved=%q; want 1, true", acts, run.acted)
	}
}

func TestStaticBootSyncedNamesBootPage(t *testing.T) {
	t.Parallel()
	js := composeBundle(t, true)
	release := make(chan struct{})
	base := newRuntimeSite(t,
		jsRoute("/__gofastr/runtime.js", js),
		route("/__gofastr/widgets.json", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			writeJSON(w, "[]")
		}),
		route("/release", func(http.ResponseWriter, *http.Request) { close(release) }),
		route("/", func(w http.ResponseWriter, r *http.Request) {
			writeHTML(w, fmt.Sprintf(`<!doctype html><html data-cui-static><head><title>static</title>
  <script>window.__synced = window.__synced || []; addEventListener('gofastr:widgets-synced', (e) => window.__synced.push(e.detail.path));</script>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/next"}]</script></head><body><main>
  <a id="nav" href="/next">next</a><span id="ready">%s</span></main><script src="/__gofastr/runtime.js"></script></body></html>`, r.URL.Path))
		}),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	tab.click("#nav")
	tab.waitJS(`location.pathname === '/next' && document.getElementById('ready').textContent === '/next'`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`fetch('/release').then(() => true)`)
	tab.waitJS(`window.__synced.length >= 2`, chromedp.WithPollingTimeout(10*time.Second))
	var synced []string
	tab.evalJSON(`window.__synced`, &synced)
	sort.Strings(synced)
	if !slices.Equal(synced, []string{"/", "/next"}) {
		t.Errorf("widgets-synced paths %q, want [/ /next]", synced)
	}
}
