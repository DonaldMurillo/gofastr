//gofastr:test-reads framework/docs/content/runtime-contract.md
//gofastr:test-reads /README.md
//gofastr:test-reads framework/docs/content/
//gofastr:test-reads /framework/headless/
//gofastr:test-reads /framework/docs/content/runtime-contract.md

package runtime

import (
	"compress/gzip"
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/check"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
	base, hits := serveStaticCompCSS(t, `<link rel="stylesheet" href="/css/static-probe.css?v=1" data-cui-style="static-probe" id="cui-css-static-probe">`, "", `<script src="/__gofastr/runtime.js"></script>`)
	if links := countStaticProbeLinks(t, base); links != 1 {
		t.Fatalf("marked SSR link loaded %d times, want 1", links)
	}
	if hits.Load() != 1 {
		t.Fatalf("stylesheet fetched %d times, want 1", hits.Load())
	}
}

func TestStaticPage_UnmarkedSSRLinkIsLoadedAgain(t *testing.T) {
	chromedptest.Parallel(t)
	base, _ := serveStaticCompCSS(t, `<link rel="stylesheet" href="/css/static-probe.css?v=1">`, "", `<script src="/__gofastr/runtime.js"></script>`)
	if links := countStaticProbeLinks(t, base); links != 2 {
		t.Fatalf("unmarked SSR link loaded %d times, want 2", links)
	}
}

func TestInlineBundleLoadsNoLink(t *testing.T) {
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
	run, polls, acts := runStaticPollAction(t, false)
	if !run.wired || polls == 0 {
		t.Errorf("live page: wired=%v polls=%d; want armed and polled", run.wired, polls)
	}
	if acts != 1 || run.acted != "true" {
		t.Errorf("live action: hits=%d resolved=%q; want 1, true", acts, run.acted)
	}
}

func TestStaticBootSyncedNamesBootPage(t *testing.T) {
	chromedptest.Parallel(t)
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

const heldClickScript = `(() => {
	if (!document.startViewTransition || !('activeViewTransition' in document)) return false;
	document.startViewTransition({ update: () => new Promise((r) => { window.__release = r; }) });
	const b = document.querySelector('#goA').getBoundingClientRect();
	document.documentElement.dispatchEvent(new MouseEvent('click', {
		bubbles: true, cancelable: true, detail: 1,
		clientX: b.x + b.width / 2, clientY: b.y + b.height / 2,
	}));
	return true;
})()`

func vtDoc(title, routesJSON, navHTML, mainInner string) string {
	return htmlDoc(
		`<title>`+title+`</title><script type="application/json" id="gofastr-routes">`+routesJSON+`</script>`,
		`<div data-cui-layout="site" data-cui-layout-key="l:site"><nav>`+navHTML+`</nav>`+
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main" data-cui-vt="main">`+mainInner+`</main></div>`,
	)
}

func heldClickURL(t *testing.T) string {
	t.Helper()
	const routesJSON = `[{"path":"/","layouts":["l:site"]},{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]`
	doc := func(inner string) string {
		return vtDoc("order", routesJSON, `<a id="goA" href="/a">A</a> <a id="goB" href="/b">B</a>`, inner)
	}
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", body)
				w.Header().Set("X-Gofastr-Swap", "l:site")
				writeHTML(w, `<span id="page">`+body+`</span>`)
				return
			}
			writeHTML(w, doc(`<span id="page">`+body+`</span>`))
		}
	}
	return newRuntimeSite(t,
		route("/a", page("PAGE-A")),
		route("/b", page("PAGE-B")),
		route("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(w, r)
				return
			}
			writeHTML(w, doc(`HOME`))
		}),
	)
}

func TestHeldClickNeverLandsAfterALaterClick(t *testing.T) {
	chromedptest.Parallel(t)
	base := heldClickURL(t)
	for _, tc := range []struct{ name, between, wantPath, wantText string }{
		{"held click alone is delivered", ``, "/a", "PAGE-A"},
		{"later click wins", `document.querySelector('#goB').dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, detail: 1}));`, "/b", "PAGE-B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tab := openTab(t, base+"/")
			if !pollTrue(tab.ctx, `!!window.__gofastr.loadedModules?.transition`) {
				t.Fatal("transition module never loaded")
			}
			if !tab.evalBool(heldClickScript) {
				t.Skip("browser lacks view transitions with document.activeViewTransition")
			}
			if !pollTrue(tab.ctx, `typeof window.__release === 'function'`) {
				t.Fatal("held transition update never ran")
			}
			tab.eval(tc.between + ` 1`)
			tab.eval(`window.__release(); 1`)
			waitTextContent(t, tab.ctx, `#main`, tc.wantText)
			time.Sleep(500 * time.Millisecond)
			if p, txt := tab.evalStr(`window.__gofastr.currentPath`), tab.evalStr(`document.querySelector('#main').textContent`); p != tc.wantPath || txt != tc.wantText {
				t.Fatalf("landed on %s showing %q, want %s showing %q", p, txt, tc.wantPath, tc.wantText)
			}
		})
	}
}

func TestHeldClickKeepsPointerModality(t *testing.T) {
	chromedptest.Parallel(t)
	base := heldClickURL(t)
	t.Run("held pointer click lands without a ring", func(t *testing.T) {
		tab, x, y := openInTransition(t, base)
		tab.mouse(input.DispatchMouseEventTypeMousePressed, x, y)
		tab.mouse(input.DispatchMouseEventTypeMouseReleased, x, y)
		tab.eval(`window.__release(); 1`)
		waitTextContent(t, tab.ctx, `#main`, "PAGE-A")
		if heldClickRing(t, tab.ctx) {
			t.Error("held pointer click landed with focus ring")
		}
	})
	t.Run("Enter paints the ring", func(t *testing.T) {
		tab := openTab(t, base+"/")
		if !pollTrue(tab.ctx, `!!(window.__gofastr && window.__gofastr.navigate)`) {
			t.Fatal("runtime never booted")
		}
		tab.do(chromedp.Evaluate[chromedp.Void](`document.querySelector('#goA').focus(); 1`), chromedptest.PressEnter())
		waitTextContent(t, tab.ctx, `#main`, "PAGE-A")
		if !heldClickRing(t, tab.ctx) {
			t.Error("Enter on link landed without focus ring")
		}
	})
}

// openInTransition opens base in a view transition that runs until
// window.__release is called, and returns the middle of the link to /a.
func openInTransition(t *testing.T, base string) (tab *e2eTab, x, y float64) {
	t.Helper()
	tab = openTab(t, base+"/")
	if !pollTrue(tab.ctx, `!!window.__gofastr.loadedModules?.transition`) {
		t.Fatal("transition module never loaded")
	}
	var at struct {
		Armed bool    `json:"armed"`
		X     float64 `json:"x"`
		Y     float64 `json:"y"`
	}
	tab.evalJSON(`(() => {
		if (!document.startViewTransition || !('activeViewTransition' in document)) return {armed: false};
		document.startViewTransition({ update: () => new Promise((r) => { window.__release = r; }) });
		const b = document.querySelector('#goA').getBoundingClientRect();
		return {armed: true, x: b.x + b.width / 2, y: b.y + b.height / 2};
	})()`, &at)
	if !at.Armed {
		t.Skip("browser lacks view transitions with document.activeViewTransition")
	}
	if !pollTrue(tab.ctx, `typeof window.__release === 'function'`) {
		t.Fatal("held transition update never ran")
	}
	return tab, at.X, at.Y
}

func TestPressDuringATransitionStillClicks(t *testing.T) {
	chromedptest.Parallel(t)
	base := heldClickURL(t)
	for _, tc := range []struct {
		name     string
		pressOff float64
		want     string
	}{
		{"released on the link after the transition", 0, "PAGE-A"},
		{"dragged onto the link", 200, "HOME"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tab, x, y := openInTransition(t, base)
			tab.mouse(input.DispatchMouseEventTypeMousePressed, x, y+tc.pressOff)
			tab.eval(`window.__release(); 1`)
			if !pollTrue(tab.ctx, `!document.activeViewTransition`) {
				t.Fatal("the transition never ended")
			}
			tab.eval(`window.__clicked = false; addEventListener('click', () => { window.__clicked = true; }, { capture: true, once: true }); 1`)
			tab.mouse(input.DispatchMouseEventTypeMouseReleased, x, y)
			if !pollTrue(tab.ctx, `window.__clicked`) {
				t.Fatal("the browser sent no click")
			}
			if tc.want == "HOME" {
				time.Sleep(300 * time.Millisecond)
			}
			waitTextContent(t, tab.ctx, `#main`, tc.want)
		})
	}
}

func TestHeldClickPreservesModifiersAndClearsPress(t *testing.T) {
	chromedptest.Parallel(t)
	base := heldClickURL(t)
	t.Run("modified held click forwards modifiers and does not hijack link", func(t *testing.T) {
		checkHeldClickModifiers(t, base)
	})
	t.Run("pointercancel clears press and html click keeps click-outside alive", func(t *testing.T) {
		checkHeldClickPressAndOutside(t, base)
	})
}

func checkHeldClickModifiers(t *testing.T, base string) {
	t.Helper()
	tab, x, y := openInTransition(t, base)
	tab.eval(`(() => {
		window.__mod = null;
		document.querySelector('#goA').addEventListener('click', (e) => {
			window.__mod = { ctrl: e.ctrlKey, meta: e.metaKey, shift: e.shiftKey, alt: e.altKey, button: e.button, buttons: e.buttons };
			e.preventDefault();
		});
		document.documentElement.dispatchEvent(new MouseEvent('click', {
			bubbles: true, cancelable: true, detail: 1,
			clientX: ` + fmt.Sprintf("%v", x) + `, clientY: ` + fmt.Sprintf("%v", y) + `,
			ctrlKey: true, metaKey: true, shiftKey: true, altKey: true, button: 0, buttons: 1,
		}));
		window.__release();
	})(); 1`)
	if !pollTrue(tab.ctx, `window.__mod !== null`) {
		t.Fatal("re-dispatched modified click never reached #goA")
	}
	time.Sleep(300 * time.Millisecond)
	var got struct {
		Ctrl, Meta, Shift, Alt bool
		Button, Buttons        int
		Path                   string
	}
	tab.evalJSON(`({ ...window.__mod, path: window.__gofastr.currentPath })`, &got)
	if !got.Ctrl || !got.Meta || !got.Shift || !got.Alt || got.Button != 0 || got.Buttons != 1 {
		t.Fatalf("modifier/button fields lost on held click: %+v", got)
	}
	if got.Path != "/" {
		t.Fatalf("modified held click hijacked SPA navigation to %q", got.Path)
	}
}

func checkHeldClickPressAndOutside(t *testing.T, base string) {
	t.Helper()
	tab, x, y := openInTransition(t, base)
	// Press during transition, then cancel it before the transition ends.
	tab.eval(`(() => {
		window.__outside = 0;
		document.addEventListener('click', () => { window.__outside++; });
		document.documentElement.dispatchEvent(new PointerEvent('pointerdown', {
			bubbles: true, cancelable: true, clientX: ` + fmt.Sprintf("%v", x) + `, clientY: ` + fmt.Sprintf("%v", y) + `,
		}));
		document.documentElement.dispatchEvent(new PointerEvent('pointercancel', { bubbles: true }));
		window.__release();
	})(); 1`)
	if !pollTrue(tab.ctx, `!document.activeViewTransition`) {
		t.Fatal("transition never ended")
	}
	dispatchHTMLClick(tab, x, y)
	time.Sleep(300 * time.Millisecond)
	if got := tab.evalStr(`window.__gofastr.currentPath`); got != "/" {
		t.Fatalf("cancelled press leaked into later html click and navigated to %q", got)
	}
	if n := tab.evalInt(`window.__outside`); n != 1 {
		t.Fatalf("document click-outside count after pointercancel = %d, want 1", n)
	}
	checkHTMLOutsideAndStalePress(t, tab, x, y)
}

func dispatchHTMLClick(tab *e2eTab, x, y float64) {
	tab.eval(fmt.Sprintf(`document.documentElement.dispatchEvent(new MouseEvent('click', {
		bubbles: true, cancelable: true, detail: 1, clientX: %v, clientY: %v,
	})); 1`, x, y))
}

func checkHTMLOutsideAndStalePress(t *testing.T, tab *e2eTab, x, y float64) {
	t.Helper()
	tab.eval(`(() => {
		document.body.style.height = '80px';
		document.body.style.margin = '0';
		document.startViewTransition({ update: () => new Promise((r) => { window.__release2 = r; }) });
	})(); 1`)
	if !pollTrue(tab.ctx, `typeof window.__release2 === 'function'`) {
		t.Fatal("second transition update never ran")
	}
	tab.eval(`(() => {
		const hy = window.innerHeight - 5;
		window.__htmlPoint = document.elementFromPoint(5, hy) === document.documentElement;
		document.documentElement.dispatchEvent(new PointerEvent('pointerdown', {
			bubbles: true, cancelable: true, clientX: 5, clientY: hy,
		}));
		window.__release2();
	})(); 1`)
	if !pollTrue(tab.ctx, `!document.activeViewTransition`) {
		t.Fatal("second transition never ended")
	}
	if !tab.evalBool(`window.__htmlPoint`) {
		t.Fatal("test point did not hit document.documentElement")
	}
	tab.eval(`(() => {
		window.__outside = 0;
		const hy = window.innerHeight - 5;
		document.documentElement.dispatchEvent(new MouseEvent('click', {
			bubbles: true, cancelable: true, detail: 1, clientX: 5, clientY: hy,
		}));
	})(); 1`)
	if n := tab.evalInt(`window.__outside`); n != 1 {
		t.Fatalf("document click-outside count when !vt and _at(e)===html = %d, want 1", n)
	}
	dispatchHTMLClick(tab, x, y)
	time.Sleep(300 * time.Millisecond)
	if got := tab.evalStr(`window.__gofastr.currentPath`); got != "/" {
		t.Fatalf("stale _press was not cleared after click and navigated to %q", got)
	}
}

func heldClickRing(t *testing.T, ctx context.Context) bool {
	t.Helper()
	if !pollTrue(ctx, `document.activeElement && document.activeElement.id === 'main'`) {
		t.Fatalf("navigation never focused #main; focus is on %s", wrapTab(t, ctx).evalStr(`document.activeElement ? document.activeElement.outerHTML.slice(0, 80) : 'none'`))
	}
	return wrapTab(t, ctx).evalBool(`document.activeElement.matches(':focus-visible')`)
}

func TestTransitionFailureRestoresURL(t *testing.T) {
	chromedptest.Parallel(t)
	for _, navigator := range []string{"plain", "envelope", "envelope after primary"} {
		t.Run(navigator, func(t *testing.T) {
			base := transitionFailureURL(t, navigator)
			tab := openTab(t, base)
			if !pollTrue(tab.ctx, `!!window.__gofastr.loadedModules?.transition`) {
				t.Fatal("transition module did not load")
			}
			failureTarget, want := "main", "HOME"
			if navigator == "envelope after primary" {
				failureTarget, want = "aside", "NEXT"
			}
			tab.eval(fmt.Sprintf(`(() => {
				if (!document.startViewTransition) throw new Error('view transitions unavailable');
				const d = Object.getOwnPropertyDescriptor(Element.prototype, 'innerHTML');
				Object.defineProperty(document.getElementById(%q), 'innerHTML', {
					get() { return d.get.call(this); },
					set() { window.__applyThrew = true; throw new Error('apply failed'); }
				});
			})()`, failureTarget))
			tab.click("#go")
			tab.waitJS(`window.__applyThrew === true`, chromedp.WithPollingTimeout(3*time.Second))
			tab.waitJS(`location.pathname === '/' && !!document.getElementById('cui-nav-toast') && !document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(3*time.Second))
			if got := tab.evalStr(`document.getElementById('main').textContent`); !strings.Contains(got, want) {
				t.Fatalf("primary content after failure = %q, want %s", got, want)
			}
		})
	}
}

func transitionFailureURL(t *testing.T, navigator string) string {
	t.Helper()
	outlet := ""
	if navigator != "plain" {
		outlet = `<aside id="aside" data-cui-outlet="l:site#aside">Old aside</aside>`
	}
	return newRuntimeSite(t,
		route("/next", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			if navigator != "plain" {
				w.Header().Set("X-Gofastr-Envelope", "2")
				writeHTML(w, `<template data-cui-fill="l:site"><p>NEXT</p></template><template data-cui-fill="l:site#aside">Updated aside</template>`)
				return
			}
			writeHTML(w, `<p>NEXT</p>`)
		}),
		htmlRoute("/", htmlDoc(
			`<title>Home</title><script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:site"]},{"path":"/next","layouts":["l:site"]}]</script>`,
			`<div data-cui-layout-key="l:site"><main id="main" data-cui-layout-slot="l:site" data-cui-vt="main"><p>HOME</p><a href="/next" id="go">Next</a></main>`+outlet+`</div>`,
		)),
	)
}

func TestReducedMotionRetainsCachedTransitionPick(t *testing.T) {
	chromedptest.Parallel(t)
	for _, envelope := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "envelope"}[envelope], func(t *testing.T) {
			site := newResolveSite(t, envelope)
			site.pickOf["/a"], site.pickOf["/b"] = "slide", "fade"
			tab := openTab(t, "")
			tab.do(
				chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}}),
				chromedp.Navigate(site.srv.URL),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.transition`),
			)
			readTypes := captureTypes(tab.ctx)
			for _, dst := range []struct{ sel, text, pick string }{{"#goA", "A", "slide"}, {"#goB", "B", "fade"}} {
				tab.click(dst.sel)
				waitTextContent(t, tab.ctx, "#main", dst.text)
				if pick := tab.evalStr(`history.state.vt || ''`); pick != dst.pick {
					t.Errorf("reduced-motion history pick = %q, want %q", pick, dst.pick)
				}
			}
			if types := readTypes(); len(types) != 0 {
				t.Fatalf("reduced motion animated: %v", types)
			}
			tab.do(
				chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "no-preference"}}}),
				chromedp.Evaluate[chromedp.Void](`addEventListener('gofastr:navigate', e => window.__replayed = e.detail.cached)`),
				chromedp.Click(chromedp.CSS("#goA")),
				chromedp.WaitVisible(chromedp.ID("page-a")),
				chromedp.Poll[chromedp.Void](`!document.documentElement.hasAttribute('aria-busy')`),
			)
			if types := readTypes(); !tab.evalBool(`window.__replayed`) || len(types) != 1 || strings.Join(types[0], ",") != "forward,slide" {
				t.Fatalf("cached replay transition types=%v, want forward,slide", types)
			}
		})
	}
}

func TestSkippedTransitionRaisesNoUnhandledRejection(t *testing.T) {
	chromedptest.Parallel(t)
	const routesJSON = `[{"path":"/","layouts":["l:site"]},{"path":"/a","layouts":["l:site"]}]`
	doc := func(inner string) string { return vtDoc("skip", routesJSON, `<a id="goA" href="/a">A</a>`, inner) }
	base := newRuntimeSite(t,
		route("/a", spaPartial(nil, "A", "l:site", `<span id="page-a">A</span>`, doc(`<span id="page-a">A</span>`))),
		route("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(w, r)
				return
			}
			writeHTML(w, doc(`HOME`))
		}),
	)
	tab := openTab(t, base+"/")
	if !pollTrue(tab.ctx, `!!window.__gofastr.loadedModules?.transition`) {
		t.Fatal("transition module never loaded")
	}
	if !tab.evalBool(`(() => {
		window.__rejections = []; window.__started = 0;
		window.addEventListener('unhandledrejection', (e) => window.__rejections.push(String(e.reason && (e.reason.message || e.reason))));
		const sVT = document.startViewTransition;
		if (!sVT || !('activeViewTransition' in document)) return false;
		document.startViewTransition = function (opts) {
			const vt = sVT.call(document, opts); window.__started++;
			document.documentElement.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, clientX: 1, clientY: 1 }));
			return vt;
		};
		return true;
	})()`) {
		t.Skip("browser lacks view transitions with document.activeViewTransition")
	}
	tab.click("#goA")
	waitTextContent(t, tab.ctx, `#main`, "A")
	if !pollTrue(tab.ctx, `window.__started >= 1`) {
		t.Fatal("navigation never started a view transition")
	}
	time.Sleep(300 * time.Millisecond)
	var rejections []string
	tab.evalJSON(`window.__rejections`, &rejections)
	if len(rejections) != 0 {
		t.Fatalf("skipped view transition raised unhandled rejections: %q", rejections)
	}
}

func TestTransitionPickUsesIncomingVocab(t *testing.T) {
	chromedptest.Parallel(t)
	const routesJSON = `[{"path":"/"},{"path":"/a","layouts":["l:site"]}]`
	doc := func(inner string) string {
		return vtDoc("vocab", routesJSON, `<a id="goA" href="/a">A</a>`, `<aside data-cui-outlet="l:site#aside"></aside>`+inner)
	}
	base := newRuntimeSite(t,
		route("/a", func(w http.ResponseWriter, r *http.Request) {
			const body = `<div data-cui-vt-kinds="slide"><span id="page-a">A</span></div>`
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", "A")
				w.Header().Set("X-Gofastr-Swap", "l:site")
				w.Header().Set("X-Gofastr-Transition", "slide")
				writeHTML(w, body)
				return
			}
			writeHTML(w, doc(body))
		}),
		route("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(w, r)
				return
			}
			writeHTML(w, doc(`HOME`))
		}),
	)
	tab := openTab(t, base+"/")
	if !pollTrue(tab.ctx, `!!window.__gofastr.loadedModules?.transition`) {
		t.Fatal("transition module never loaded")
	}
	read := captureTypes(tab.ctx)
	tab.click("#goA")
	waitTextContent(t, tab.ctx, `#main`, "A")
	if got := read(); len(got) != 1 || strings.Join(got[0], ",") != "forward,slide" {
		t.Fatalf("transition types = %v, want [[forward slide]]", got)
	}
	if vt := tab.evalStr(`(history.state && history.state.vt) || ''`); vt != "slide" {
		t.Fatalf("entry recorded vt %q, want slide", vt)
	}
	tab.eval(`window.__gofastr.navigate('/'); true`)
	waitTextExact(t, tab.ctx, `#main`, "HOME")
	tab.eval(`window.__gofastr.navigate('/a'); true`)
	waitTextExact(t, tab.ctx, `#main`, "A")
	if got := read(); len(got) < 3 || strings.Join(got[len(got)-1], ",") != "forward,slide" {
		t.Fatalf("cached transition types = %v, want forward,slide", got)
	}
}

// The bespoke-behaviour modules are retired: ConditionalField, FileUpload and FileDropzone render their behaviour.
var retiredModuleNames = []string{
	"conditionalfield", "fileupload", "dropzone",
	"numberinput", "slider", "rangeslider", "taginput", "formrepeater",
	"animatedcounter", "backtotop", "banner", "copy", "networkretrybanner",
	"themeswitch", "toasts",
	"scrollspy", "toc", "disclosure", "menu", "shortcut", "combobox", "tabs", "carousel", "panehost", "sidebar", "infinitescroll",
	"tree", "multiselect", "sortablelist",
}

func TestBespokeBehaviourModulesAreRetired(t *testing.T) {
	checkRetiredNotServed(t)
	checkRetiredNotInBootOrPreload(t)
	for _, gone := range []string{"optimisticaction", "toggleaction"} {
		if _, ok := registry.LookupBehavior(gone); ok {
			t.Errorf("the registered behaviour %q is still live — the headless action module owns the button; delete the adapter's registration with its source", gone)
		}
	}
	for _, moved := range []string{"searchinput", "filedropzone"} {
		if _, ok := embeddedModule(moved); ok {
			t.Errorf("%s is embedded in the kernel again — framework/ui registers it beside the component it drives; the kernel names no kit class", moved)
		}
	}
}

func checkRetiredNotServed(t *testing.T) {
	t.Helper()
	listed := make(map[string]bool)
	for _, name := range ModuleNames() {
		listed[name] = true
	}
	for _, name := range retiredModuleNames {
		if _, ok := Module(name); ok {
			t.Errorf("a module named %s is still served — the headless module owns this behaviour; two modules binding one control is the double-arm the retirement exists to prevent", name)
		}
		if listed[name] {
			t.Errorf("%s is listed in the module manifest", name)
		}
	}
}

func checkRetiredNotInBootOrPreload(t *testing.T) {
	t.Helper()
	boot, err := fs.ReadFile(fragFS, "frag/boot.js")
	if err != nil {
		t.Fatalf("read boot fragment: %v", err)
	}
	retired := make(map[string]bool, len(retiredModuleNames))
	for _, name := range retiredModuleNames {
		retired[name] = true
		if strings.Contains(string(boot), "'"+name+"'") {
			t.Errorf("frag/boot.js still demand-loads %s", name)
		}
	}
	for _, m := range demandLoadMarkers {
		if retired[m.Module] {
			t.Fatalf("preload still maps %q to a retired module", m.Marker)
		}
	}
}

// The color-scheme bootstrap is the one script that blocks first paint, so it ships minified like every runtime.
func TestColorSchemeJSShipsMinified(t *testing.T) {
	if !minify.Enabled() {
		t.Skip("minification disabled by the environment")
	}
	raw, err := os.ReadFile("colorscheme.js")
	if err != nil {
		t.Fatal(err)
	}
	js, err := ColorSchemeJS()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(js, "// GoFastr color-scheme") {
		t.Error("served bootstrap still carries its source comments")
	}
	if len(js) >= len(raw)*2/3 {
		t.Errorf("served bootstrap is %d bytes of %d source bytes; want it minified", len(js), len(raw))
	}
	if !strings.Contains(js, "gofastr.colorScheme") {
		t.Error("minified bootstrap lost its storage key")
	}
}

// TestRuntimeModule_Desktop pins the desktop bridge module's shape: the transport contract with battery/desktop.
func TestRuntimeModule_Desktop(t *testing.T) {
	src, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	for _, want := range []string{
		"__gofastr_desktop",        // host-injected availability flag
		"/__gofastr/desktop/call/", // the single chokepoint
		"X-CSRF-Token",             // forwarded when the app ships a csrf meta
		"_dispatch",                // native event entry point
		"loadedModules",            // self-registers as loaded
		"NS.desktop",               // namespace the generated bridge.js extends
		"manifest",                 // null until the generated bridge sets it
		"startDrag",                // window-drag entry point (window namespace)
		"data-cui-window-drag",     // the drag-handle attribute the module wires
		"messageHandlers",          // the drag rides the WebView message channel
		"chrome.webview",           // WebView2's native message channel
	} {
		if !strings.Contains(src, want) {
			t.Errorf("desktop module missing %q", want)
		}
	}
	// Names are shape-gated before they can touch a URL (the regex is
	// hoisted into a const; the minifier keeps NAME.test).
	if !strings.Contains(src, "NAME.test(cap)") || !strings.Contains(src, "NAME.test(method)") {
		t.Error("desktop module must validate cap/method names against the anchored identifier class before building the URL")
	}
	// The module must never log payloads; the only console call names
	// the event, not the payload.
	if strings.Contains(src, "console.error('desktop listener failed', payload") {
		t.Error("desktop module logs payloads in listener failures — name only")
	}
	// Per-module raw-size ceiling, same shape as the modules above.
	if size := ModuleSize("desktop"); size > 5000 {
		t.Errorf("desktop module is %d bytes — budget is 5000", size)
	}
	// Structural syntax check (the repo has no JS parser; the ws/menu modules get the same class of structural pin):.
	trimmed := strings.TrimSpace(src)
	if !strings.HasPrefix(trimmed, "(()=>{'use strict'") && !strings.HasPrefix(trimmed, "(() => {") {
		t.Errorf("desktop module should be an arrow IIFE, got %q", truncate(trimmed, 40))
	}
	if !strings.HasSuffix(trimmed, "})();") {
		t.Error("desktop module should end with })();")
	}
	for _, pair := range [][2]string{{"{", "}"}, {"(", ")"}, {"[", "]"}} {
		if strings.Count(src, pair[0]) != strings.Count(src, pair[1]) {
			t.Errorf("desktop module unbalanced %q: %d open vs %d close", pair[0], strings.Count(src, pair[0]), strings.Count(src, pair[1]))
		}
	}
}

// TestRuntimeModule_DesktopWindowID pins the cross-window additions: windowID is exposed on the namespace, and every.
func TestRuntimeModule_DesktopWindowID(t *testing.T) {
	src, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	for _, want := range []string{
		"windowID",                 // exposed on the namespace
		"X-Gofastr-Window",         // sent on every call
		"__gofastr_desktop.window", // read from the host marker
	} {
		if !strings.Contains(src, want) {
			t.Errorf("desktop module missing %q", want)
		}
	}
	// The header rides the one shared headers builder (csrf), not a second fetch site: one transport, one place the claim attaches.
	if !strings.Contains(src, "headers['X-Gofastr-Window']=windowID()") &&
		!strings.Contains(src, "headers['X-Gofastr-Window'] = windowID()") {
		t.Error("the window header must be set inside csrf(headers), the one shared headers builder")
	}
	// A marker with no window field falls back to "main".
	if !strings.Contains(src, "||'main'") && !strings.Contains(src, "|| 'main'") {
		t.Error("windowID must fall back to 'main' when the marker carries no window field")
	}
}

// TestRuntimeModule_DesktopSetPath pins the navigation report: the module listens for the router's gofastr:navigate.
func TestRuntimeModule_DesktopSetPath(t *testing.T) {
	src, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	for _, want := range []string{
		"gofastr:navigate",  // the router's post-swap event
		"setPath",           // the bridge method the report rides
		"location.pathname", // the at-load report of the entry path
		"e.detail",          // the event's path wins over location
		".path",             // (detail.path, minifier-safe spelling)
	} {
		if !strings.Contains(src, want) {
			t.Errorf("desktop module missing %q", want)
		}
	}
	// The report is fire-and-forget: a rejected setPath (remembering
	// off, an app that never Runs) must not surface as an error.
	if !strings.Contains(src, ".catch(()=>{})") && !strings.Contains(src, ".catch(() => {})") {
		t.Error("setPath report must swallow its rejection")
	}
	// A path not starting with "/" is never sent (the server would
	// refuse it anyway; the client check keeps broken pages quiet).
	if !strings.Contains(src, "charAt(0)==='/'") && !strings.Contains(src, "charAt(0) === '/'") {
		t.Error("setPath report must check the leading slash before sending")
	}
}

// TestRuntimeModule_DesktopChromeClasses pins the phase 13 chrome contract: the boot marker's Reduce Transparency.
func TestRuntimeModule_DesktopChromeClasses(t *testing.T) {
	src, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	for _, want := range []string{
		"desktop-reduce-transparency", // the flattened-glass class
		"desktop-inactive",            // the inactive-window class
		"reduce_transparency",         // the change event
		"window_focus",                // key events
		"window_blur",
		"reduceTransparency", // the boot marker field
		"documentElement",    // the classes land on <html>
	} {
		if !strings.Contains(src, want) {
			t.Errorf("desktop module missing %q", want)
		}
	}
	// The id check gates the focus classes: a blur naming another window must not dim this page.
	if !strings.Contains(src, "p.id===windowID()") && !strings.Contains(src, "p.id === windowID()") {
		t.Error("window_focus/window_blur classes must be gated on the event's id matching this window")
	}
	// The boot-time read happens once, before any event can arrive.
	if !strings.Contains(src, "__gofastr_desktop.reduceTransparency") {
		t.Error("the module must read the marker's reduceTransparency at load for the first paint")
	}
}

// docManifest extracts the frozen DOC_MANIFEST arrays from runtime.js source.
func docManifest(t *testing.T) map[string][]string {
	t.Helper()
	raw := composedRuntime(t)
	out := map[string][]string{}
	for _, key := range []string{"htmlAttrs", "bodyClasses", "singletons"} {
		// Matches the manifest source form: htmlAttrs: Object.freeze('a b c'.split(' ')),
		re := regexp.MustCompile(key + `:\s*Object\.freeze\('([^']*)'\.split`)
		m := re.FindStringSubmatch(string(raw))
		if m == nil {
			t.Fatalf("doc MANIFEST.%s not found in runtime.js — the doc module's frozen manifest is a contract (framework/docs/content/runtime-contract.md, Global document state)", key)
		}
		out[key] = strings.Fields(m[1])
		sort.Strings(out[key])
	}
	return out
}

// architectureDocTable parses the "Global document state" table in framework/docs/content/runtime-contract.md and.

func architectureDocTable(t *testing.T) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "framework", "docs", "content", "runtime-contract.md"))
	if err != nil {
		t.Fatalf("read runtime-contract.md: %v", err)
	}
	sections := strings.Split(string(raw), "### Global document state")
	if len(sections) < 2 {
		t.Fatal(`framework/docs/content/runtime-contract.md has no "Global document state" section — it must document the runtime DOC_MANIFEST`)
	}
	// Stop at the next heading so unrelated tables aren't swept in.
	body := sections[1]
	if i := strings.Index(body, "\n#"); i >= 0 {
		body = body[:i]
	}
	kindKey := map[string]string{
		"attr":      "htmlAttrs",
		"class":     "bodyClasses",
		"singleton": "singletons",
	}
	row := regexp.MustCompile("(?m)^\\|\\s*`<(?:html|body)>`\\s+(attr|class|singleton)\\s*\\|\\s*`([^`]+)`")
	out := map[string][]string{}
	for _, m := range row.FindAllStringSubmatch(body, -1) {
		key := kindKey[m[1]]
		out[key] = append(out[key], m[2])
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

// TestDocManifestMatchesArchitectureTable enforces hard rule 5 for global document state: the frozen DOC_MANIFEST in.
func TestDocManifestMatchesArchitectureTable(t *testing.T) {
	js := docManifest(t)
	md := architectureDocTable(t)
	for _, key := range []string{"htmlAttrs", "bodyClasses", "singletons"} {
		if got, want := strings.Join(md[key], ", "), strings.Join(js[key], ", "); got != want {
			t.Errorf("%s drift between runtime.js DOC_MANIFEST and the runtime-contract.md Global-document-state table:\n  runtime.js:          %s\n  runtime-contract.md: %s",
				key, want, got)
		}
	}
}

// TestFormDispatcher_SingleSourceOfTruth pins the single-listener contract.
func TestFormDispatcher_SingleSourceOfTruth(t *testing.T) {
	runtimeJS, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	widgetsJS, ok := Module("widgets")
	if !ok {
		t.Fatal("widgets module not embedded")
	}
	rpcJS, ok := Module("rpc")
	if !ok {
		t.Fatal("rpc module not embedded")
	}

	if !strings.Contains(runtimeJS, "data-cui-rpc") {
		t.Error("runtime.js missing data-cui-rpc form-submit branch")
	}
	if strings.Count(runtimeJS, `document.addEventListener('submit'`) != 1 {
		t.Error("runtime.js must install exactly one document-level submit bridge")
	}
	if !strings.Contains(rpcJS, "redirect:'follow'") &&
		!strings.Contains(rpcJS, "redirect: 'follow'") {
		t.Error("rpc module missing Location-follow path")
	}

	if strings.Contains(rpcJS, `document.addEventListener('submit'`) {
		t.Error("rpc module installs a document-level submit listener")
	}

	// widgets.js must NOT install a second document-scope submit handler.
	docSubmit := strings.Count(widgetsJS, `document.addEventListener('submit'`)
	if docSubmit != 0 {
		t.Errorf("widgets.js still installs %d document-level submit handler(s) — should be 0 (delegated to runtime.js)", docSubmit)
	}
}

// TestRuntimeJSIsCleanText guards against control-byte corruption in the embedded runtime sources (colorscheme.js.
func TestRuntimeJSIsCleanText(t *testing.T) {
	for _, name := range []string{"colorscheme.js"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !utf8.Valid(raw) {
			t.Errorf("%s is not valid UTF-8", name)
		}
		for i, b := range raw {
			if b == '\t' || b == '\n' || b == '\r' {
				continue
			}
			if b < 0x20 || b == 0x7f {
				t.Errorf("%s: control byte 0x%02x at offset %d", name, b, i)
			}
		}
	}
}

// TestModuleSourcesAreCleanText extends the same guarantee to every fragment under frag/ (what the composed bundle.
func TestModuleSourcesAreCleanText(t *testing.T) {
	for _, dir := range []string{"frag", "src"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s dir: %v", dir, err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				checkCleanTextFile(t, dir+"/"+e.Name())
			}
		}
	}
}

func checkCleanTextFile(t *testing.T, name string) {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if !utf8.Valid(raw) {
		t.Errorf("%s is not valid UTF-8", name)
	}
	for i, b := range raw {
		if b != '\t' && b != '\n' && b != '\r' && (b < 0x20 || b == 0x7f) {
			t.Errorf("%s: control byte 0x%02x at offset %d", name, b, i)
		}
	}
}

// The kernel names no kit class and no data-fui-* attribute: its vocabulary is data-cui-*/cui-*, and the hooks it.
func TestKernelNamesNoKitVocabulary(t *testing.T) {
	js, err := check.LintLayerPrefixJS(".")
	if err != nil {
		t.Fatal(err)
	}
	if js.HasErrors() {
		t.Errorf("the runtime names the kit's vocabulary:\n%s", strings.TrimSpace(js.Error()))
	}

	vdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(vdir, "vacuity.js"),
		[]byte("(function(){ const p = document.createElement('p'); p.className = 'fui-field__error'; })();\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vres, err := check.LintLayerPrefixJS(vdir)
	if err != nil {
		t.Fatal(err)
	}
	if !vres.HasErrors() {
		t.Error("VACUITY: LintLayerPrefixJS no longer fires on the v0.86 formerrors spelling")
	}
}

// TestSignalModulesTearDownOnNavigate guards against the signal-listener leak in the animate + computed runtime modules.
func TestSignalModulesTearDownOnNavigate(t *testing.T) {
	for _, name := range []string{"animate", "computed"} {
		raw, err := os.ReadFile("src/" + name + ".js")
		if err != nil {
			t.Fatalf("read src/%s.js: %v", name, err)
		}
		src := string(raw)

		if !strings.Contains(src, "gofastr:navigate") {
			t.Errorf("src/%s.js: no gofastr:navigate handler — per-page signal "+
				"listeners leak across SPA swaps", name)
		}
		// The teardown must actually remove listeners from a signal slot, not merely re-scan.
		if !strings.Contains(src, ".listeners.splice(") {
			t.Errorf("src/%s.js: does not splice stale closures out of "+
				"G._signals[...].listeners — the leak is not torn down", name)
		}
		// And it must only remove DETACHED elements (isConnected gate), otherwise
		// it would tear down still-live subscriptions.
		if !strings.Contains(src, "isConnected") {
			t.Errorf("src/%s.js: teardown lacks an isConnected gate — it must only "+
				"reclaim detached elements", name)
		}
	}
}

// TestKernelMarkupMatchesGo: the generation the kernel sends in X-Gofastr-Markup is the one hosts compare against.
func TestKernelMarkupMatchesGo(t *testing.T) {
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	flat := strings.ReplaceAll(js, " ", "")
	if want := "_markup:'" + MarkupVersion + "'"; !strings.Contains(flat, want) {
		t.Fatalf("runtime.js does not declare %s: frag/kernel.js and MarkupVersion disagree", want)
	}
	if want := "'X-Gofastr-Markup':'" + MarkupVersion + "'"; !strings.Contains(flat, want) {
		t.Fatalf("runtime.js does not send %s: frag/nav.js and MarkupVersion disagree", want)
	}
}

// TestMinifiedBundle runs the minifier's corpus and security checks on the composed full bundle, which only this.
func TestMinifiedBundle(t *testing.T) {
	src := composedRuntime(t)
	out := minify.Minify(src)
	if out == "" || len(out) >= len(src) {
		t.Fatalf("minify did not shrink the bundle (in=%d out=%d)", len(src), len(out))
	}
	if again := minify.Minify(out); again != out {
		t.Errorf("minify is not idempotent on the bundle (len1=%d len2=%d)", len(out), len(again))
	}
	for _, want := range []string{"data-cui-os", "__gofastr", "_isUnsafeSignalUrl", "'javascript:'", "'vbscript:'", "'data:'"} {
		if !strings.Contains(out, want) {
			t.Errorf("SECURITY: minified bundle lost %q", want)
		}
	}
	if in, got := strings.Count(strings.ToLower(src), "</script>"), strings.Count(strings.ToLower(out), "</script>"); got > in {
		t.Errorf("SECURITY: [script-closer] minify introduced </script> (in=%d out=%d)", in, got)
	}
}

// composedRuntime is the full composition RuntimeJS minifies, unminified:
// the source the gate tests read.
func composedRuntime(t testing.TB) string {
	t.Helper()
	src, err := composeFull()
	if err != nil {
		t.Fatalf("composeFull: %v", err)
	}
	return src
}

// TestComputeMarkerMatchesRuntimeJS: the composed bundle's demand-load
// scanner names the compute module and its data-cui-compute marker.
func TestComputeMarkerMatchesRuntimeJS(t *testing.T) {
	src := composedRuntime(t)
	if !strings.Contains(src, `{ name: 'compute',`) ||
		!strings.Contains(src, `selector: '[data-cui-compute]'`) {
		t.Fatal("runtime scanner missing data-cui-compute marker")
	}
}

// The passwordinput module is retired: ui.PasswordInput renders through headless.Password and the headless behaviour.
func TestPasswordInputModuleIsRetired(t *testing.T) {
	if _, ok := Module("passwordinput"); ok {
		t.Fatal("a module named passwordinput is still served — the headless module's reveal owns this behaviour; two modules binding one control is the double-arm the retirement exists to prevent")
	}
	for _, name := range ModuleNames() {
		if name == "passwordinput" {
			t.Fatal("passwordinput is listed in the module manifest")
		}
	}
	// The kernel's marker table (frag/boot.js) and the preload map
	// must not point at it either: a stale row demand-loads a 404.
	boot, err := fs.ReadFile(fragFS, "frag/boot.js")
	if err != nil {
		t.Fatalf("read boot fragment: %v", err)
	}
	if strings.Contains(string(boot), "passwordinput") {
		t.Fatal("frag/boot.js still demand-loads passwordinput")
	}
	for _, m := range demandLoadMarkers {
		if m.Module == "passwordinput" {
			t.Fatalf("preload still maps %q to the retired module", m.Marker)
		}
	}
}

var publishedCoreSize = regexp.MustCompile(`~(\d+) KB gzip`)

// Every page that quotes the core runtime's size quotes the size this tree builds, to the nearest KiB.

func TestPublishedCoreSizeMatchesTheBuild(t *testing.T) {
	core, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprint((gzipSize(t, core) + 512) / 1024)
	root := filepath.Join("..", "..")
	docs, err := filepath.Glob(filepath.Join(root, "framework", "docs", "content", "*.md"))
	if err != nil || len(docs) == 0 {
		t.Fatalf("no docs found: %v", err)
	}
	quotes := map[string]int{}
	for _, path := range append(docs, filepath.Join(root, "README.md")) {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range publishedCoreSize.FindAllSubmatch(body, -1) {
			quotes[filepath.Base(path)]++
			if got := string(m[1]); got != want {
				t.Errorf("%s says the core runtime is ~%s KB gzipped; it measures ~%s KB", path, got, want)
			}
		}
	}
	// A reworded claim must not slip out of the check.
	for _, doc := range []string{"README.md", "comparison.md", "plugin-platform.md"} {
		if quotes[doc] == 0 {
			t.Errorf("%s no longer quotes the size as %q; update publishedCoreSize with it", doc, publishedCoreSize)
		}
	}
}

var ownRaiseStep = regexp.MustCompile(`catch\s*\(\w*\)\s*\{[^}]*removeAttribute\(\s*'popover'\s*\)`)

// TestRaiseIsTheOneManualPopoverStep keeps the kernel's _raise the only show-as-manual-popover-or-drop-the-attribute.
func TestRaiseIsTheOneManualPopoverStep(t *testing.T) {
	callers := map[string]bool{
		filepath.Join("src", "popover.js"):                                  true,
		filepath.Join("..", "..", "framework", "headless", "feedback.js"):   true,
		filepath.Join("..", "..", "framework", "headless", "disclosure.js"): true,
	}
	kernel := filepath.Join("frag", "kernel.js")
	for _, dir := range []string{"frag", "src", filepath.Join("..", "..", "framework", "headless")} {
		matches, err := filepath.Glob(filepath.Join(dir, "*.js"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range matches {
			checkRaiseSource(t, f, kernel, callers)
		}
	}
	for f := range callers {
		t.Errorf("%s was not read", f)
	}
}

func checkRaiseSource(t *testing.T, f, kernel string, callers map[string]bool) {
	t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	switch {
	case f == kernel:
		if !strings.Contains(src, "_raise(el) {") || !ownRaiseStep.MatchString(src) {
			t.Errorf("%s no longer defines _raise with its refusal drop", f)
		}
	case ownRaiseStep.MatchString(src):
		t.Errorf("%s raises a manual popover with its own refusal drop; call NS._raise", f)
	}
	if callers[f] {
		delete(callers, f)
		if !strings.Contains(src, "NS._raise(") {
			t.Errorf("%s no longer calls NS._raise", f)
		}
	}
}

func TestRegisterStringsRefusesAZeroPhrase(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("RegisterStrings took a zero Phrase")
		}
	}()
	RegisterStrings(i18n.Phrase{})
}

// The kernel's policy name is the one the default CSP allows.
func TestRuntimePolicyIsTheOneTheCSPAllows(t *testing.T) {
	want := "createPolicy('" + middleware.TrustedTypesPolicy + "'"
	core, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	embed, err := EmbedJS()
	if err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{"runtime.js": core, "embed runtime": embed} {
		if strings.Count(src, "createPolicy(") != 1 || !strings.Contains(src, want) {
			t.Errorf("%s does not create exactly one Trusted Types policy, %s", name, want)
		}
	}
}

func TestHelperDocsMatchRuntime(t *testing.T) {
	const path = "../../framework/docs/content/runtime-contract.md"
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(body), "\n")
	for _, check := range []struct {
		attribute string
		want      []string
	}{
		{"data-cui-charcount-source", []string{`data-cui-charcount-source="<selector>"`, "CSS selector"}},
		{"data-cui-fill-input", []string{`data-cui-fill-text="<text>"`, "literal", "text content"}},
		{"data-cui-disable-when-invalid", []string{"On a submit button or image input", "On a form"}},
		{"data-cui-tick-elapsed", []string{"200 ms", "tenths", "milliseconds"}},
	} {
		row := findAttrDocRow(lines, check.attribute)
		for _, want := range check.want {
			if !strings.Contains(row, want) {
				t.Errorf("%s: %s row must include %q", path, check.attribute, want)
			}
		}
	}
}

func findAttrDocRow(lines []string, attribute string) string {
	prefix := "| `" + attribute
	for _, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

func TestStringReadersRunThePreparers(t *testing.T) {
	c := i18n.NewMapCatalog()
	c.Set("es", "runtimetest.block", i18n.Message{Text: "bloque"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(c, "en"))
	listed, block := i18n.Define("runtimetest.listed", "listed"), i18n.Define("runtimetest.block", "block")

	registry.OnPrepare(func() { RegisterStrings(listed) })
	if _, ok := RegisteredStrings()[listed.Key()]; !ok {
		t.Error("RegisteredStrings leaves out a phrase a preparer registers")
	}
	registry.OnPrepare(func() { RegisterStrings(block) })
	if got := string(StringsJSON(ctx)); !strings.Contains(got, "bloque") {
		t.Errorf("StringsJSON = %s, which leaves out a translated phrase a preparer registers", got)
	}
}
