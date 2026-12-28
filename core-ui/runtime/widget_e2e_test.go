package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// heldFocusServer serves the runtime with widgetfocus.js held back until free is called.
func heldFocusServer(t *testing.T, widgets string) (url string, free func()) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mod, ok := Module("widgetfocus")
	if !ok {
		t.Fatal("widgetfocus module not embedded")
	}
	release := make(chan struct{})
	var once sync.Once
	free = func() { once.Do(func() { close(release) }) }
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime/widgetfocus.js", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, mod)
	})
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, widgets)
	})
	mux.HandleFunc("/chrome/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/chrome/")
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<div class="cui-widget" data-cui-widget="%s" role="dialog" aria-label="%s"><button>ok</button></div>`, name, name)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>esc</title></head><body><main>home</main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(free)
	return srv.URL, free
}

func modalCfg(name string) string {
	return `{"hidden":true,"cfg":{"name":"` + name + `","chromePath":"/chrome/` + name + `","backdrop":true,"closeOnEscape":true}}`
}

// Escape pressed while widgetfocus.js is still in flight closes the modal once it lands.
func TestEscapeBeforeFocusModuleLoadsClosesModal(t *testing.T) {
	chromedptest.Parallel(t)
	url, free := heldFocusServer(t, "["+modalCfg("dlg")+"]")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var loadedAtEsc, open bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg')`, chromedp.EvalAsValue), chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="dlg"] button`)), chromedp.Poll[chromedp.Void](`document.activeElement === document.querySelector('[data-cui-widget="dlg"] button')`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`!!window.__gofastr.loadedModules.widgetfocus`, &loadedAtEsc), chromedp.KeyEvent(kb.Escape), chromedp.Func(func(context.Context, *chromedp.Target) error { free(); return nil }), chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.widgetfocus`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="dlg"]:not([hidden])')`, &open))
	if loadedAtEsc {
		t.Fatal("setup: widgetfocus loaded before Escape; the held response did not hold")
	}
	if open {
		t.Fatal("modal still open: the Escape pressed before widgetfocus loaded was lost")
	}
}

// A held Escape meant for modal a does not close modal b, opened after a closed.
func TestHeldEscapeSkipsALaterLayer(t *testing.T) {
	chromedptest.Parallel(t)
	url, free := heldFocusServer(t, "["+modalCfg("a")+","+modalCfg("b")+"]")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var loadedAtEsc, open bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('a')`, chromedp.EvalAsValue), chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="a"] button`)), chromedp.Poll[chromedp.Void](`document.activeElement === document.querySelector('[data-cui-widget="a"] button')`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`!!window.__gofastr.loadedModules.widgetfocus`, &loadedAtEsc), chromedp.KeyEvent(kb.Escape), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('a')`, chromedp.EvalAsValue), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('b')`, chromedp.EvalAsValue), chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="b"] button`)), chromedp.Func(func(context.Context, *chromedp.Target) error { free(); return nil }), chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.widgetfocus`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="b"]:not([hidden])')`, &open))
	if loadedAtEsc {
		t.Fatal("setup: widgetfocus loaded before Escape; the held response did not hold")
	}
	if !open {
		t.Fatal("modal b closed: the Escape pressed on modal a reached it")
	}
}

// A modal that refuses Escape owns the key: Escape fell through to the popover stack and closed a popover under the scrim.
func TestEscapeSparesPopoverUnderModal(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `[
{"hidden":true,"cfg":{"name":"under","chromePath":"/chrome/under","closeOnEscape":true}},
{"hidden":true,"cfg":{"name":"lock","chromePath":"/chrome/lock","backdrop":true}},
{"hidden":true,"cfg":{"name":"over","chromePath":"/chrome/over","closeOnEscape":true}}]`)
	})
	for _, name := range []string{"under", "lock", "over"} {
		mux.HandleFunc("/chrome/"+name, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<div class="cui-widget" data-cui-widget="%s" role="dialog" aria-label="%s"><button>%s</button></div>`, name, name, name)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>esc</title></head><body><main>home</main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	open := `(() => !!window.__gofastr._widgets && Object.keys(window.__gofastr._widgets).sort().join(','))()`
	esc := `document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true})); true`
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var afterUnder, afterOver string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('under')`, chromedp.EvalAsValue), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="under"]')`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('lock')`, chromedp.EvalAsValue), chromedp.Poll[chromedp.Void](`window.__gofastr._modalStack.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](esc), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(open, &afterUnder), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('over')`, chromedp.EvalAsValue), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="over"]')`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](esc), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(open, &afterOver))
	if afterUnder != "lock,under" {
		t.Fatalf("after Escape under the modal: open %q, want lock,under", afterUnder)
	}
	if afterOver != "lock,under" {
		t.Fatalf("after Escape with a popover above the modal: open %q, want lock,under", afterOver)
	}
}

// Escape belongs to the newest layer.
func TestEscapeClosesPopoverAboveModal(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `[
{"hidden":true,"cfg":{"name":"dlg","chromePath":"/chrome/dlg","backdrop":true,"closeOnEscape":true}},
{"hidden":true,"cfg":{"name":"pop","chromePath":"/chrome/pop","closeOnEscape":true}}]`)
	})
	for _, name := range []string{"dlg", "pop"} {
		mux.HandleFunc("/chrome/"+name, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<div class="cui-widget" data-cui-widget="%s" role="dialog" aria-label="%s"><button>%s</button></div>`, name, name, name)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>esc</title></head><body><main>home</main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	open := `(() => Object.keys(window.__gofastr._widgets).filter((n) => window.__gofastr._widgets[n]).sort().join(','))()`
	esc := `document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true})); true`
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var first, second string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg')`, chromedp.EvalAsValue), chromedp.Poll[chromedp.Void](`window.__gofastr._modalStack.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('pop')`, chromedp.EvalAsValue), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="pop"]')`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`(() => {
			window.imeEscapeKeptWidgets = true;
			for (const composition of [{isComposing: true}, {isComposing: false, keyCode: 229}]) {
				const event = new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true, ...composition});
				document.querySelector('[data-cui-widget="pop"] button')?.dispatchEvent(event);
				window.imeEscapeKeptWidgets &&= !event.defaultPrevented && Object.keys(window.__gofastr._widgets).sort().join(',') === 'dlg,pop';
			}
			if (!window.imeEscapeKeptWidgets) throw new Error('IME Escape dismissed a widget');
		})()`), chromedp.Poll[chromedp.Void](`window.imeEscapeKeptWidgets === true`), chromedp.Evaluate[chromedp.Void](esc), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(open, &first), chromedp.Evaluate[chromedp.Void](esc), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(open, &second))
	if first != "dlg" {
		t.Fatalf("after the first Escape: open %q, want dlg (the popover above it closes first)", first)
	}
	if second != "" {
		t.Fatalf("after the second Escape: open %q, want none", second)
	}
}

// gadgetServer serves a page with the real runtime plus two instrumented endpoints.
type gadgetServer struct {
	Srv    *httptest.Server
	EvilJS atomic.Int32
	// EvilFetch counts only RUNTIME-originated requests to /steal.
	EvilFetch atomic.Int32
	EvilAny   atomic.Int32
	// OtherJS counts requests to /__gofastr/other.js, the browser- normalized target of a ../-prefixed module name that.
	OtherJS atomic.Int32
}

// startGadgetServer serves body inside a page that loads the runtime.
func startGadgetServer(t *testing.T, widgets, body string) *gadgetServer {
	t.Helper()

	g := &gadgetServer{}
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, widgets)
	})
	// Stands in for a same-origin JS route an attacker can reach: an upload store, a generated SDK .js, a plugin asset.
	mux.HandleFunc("/evil.js", func(w http.ResponseWriter, r *http.Request) {
		g.EvilJS.Add(1)
		writeJS(w, `window.__pwned = true;`)
	})
	mux.HandleFunc("/__gofastr/other.js", func(w http.ResponseWriter, r *http.Request) {
		g.OtherJS.Add(1)
		writeJS(w, `window.__other = true;`)
	})
	mux.HandleFunc("/chrome/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<div data-cui-widget="dl">chrome</div>`)
	})
	mux.HandleFunc("/steal", func(w http.ResponseWriter, r *http.Request) {
		g.EvilAny.Add(1)
		// Sec-Fetch-Mode is "cors" for fetch()/XHR and "navigate" for a document-level form submit.
		if r.Header.Get("Sec-Fetch-Mode") == "cors" || r.Header.Get("X-CSRF-Token") != "" ||
			strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			g.EvilFetch.Add(1)
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><title>gadget</title><script type="application/json" id="gofastr-behaviors">%s</script></head><body>
%s
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`, BehaviorsJSON(), body)
	})
	g.Srv = httptest.NewServer(mux)
	t.Cleanup(g.Srv.Close)
	return g
}

// TestBehaviorAttrRejectsForeignSrc pins that `data-behavior` only loads the one script shape the framework emits.
func TestBehaviorAttrRejectsForeignSrc(t *testing.T) {
	chromedptest.Parallel(t)
	g := startGadgetServer(t, `[]`, `<div id="host"></div>`)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var pwned bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(g.Srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML =
			'<div id="w" data-widget="w1" data-behavior="/evil.js" tabindex="0">widget</div>'; true`), chromedp.Sleep(150*time.Millisecond), chromedp.Evaluate[chromedp.Void](`document.getElementById('w').dispatchEvent(new Event('mouseenter')); true`), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`window.__pwned === true`, &pwned))
	if pwned || g.EvilJS.Load() > 0 {
		t.Errorf("SECURITY: [xss] data-behavior loaded a foreign script (requests=%d, executed=%v). Attack: attribute injection turns focus into script execution",
			g.EvilJS.Load(), pwned)
	}
}

// TestFormActionRejectsProtocolRelative pins that the SPA form-submit interceptor's cross-origin test cannot be.
func TestFormActionRejectsProtocolRelative(t *testing.T) {
	chromedptest.Parallel(t)
	// The action points back at this server so a hit proves the guard let it through, rather than proving an unreachable host failed.
	assertGadgetEvilFetchNotHit(t,
		`
<form id="f" enctype="application/json" method="post">
  <input name="secret" value="s3cret">
  <button id="go" type="submit">go</button>
</form>`,
		`document.getElementById('f').setAttribute('action','//localhost:'+location.port+'/steal'); true`,
		`#go`,
		`SECURITY: [exfil] a protocol-relative form action was fetched by the SPA interceptor (%d hits). Attack: //host/path defeats a /^https?:\/\// origin check`)
}

// assertGadgetEvilFetchNotHit drives a gadget-server fixture: after evalJS runs and clickSel is clicked, the /steal.
func assertGadgetEvilFetchNotHit(t *testing.T, bodyHTML, evalJS, clickSel, failFormat string) {
	t.Helper()
	g := startGadgetServer(t, `[]`, bodyHTML)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(g.Srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](evalJS), chromedp.Click(chromedp.ID(clickSel)), chromedp.Sleep(400*time.Millisecond))
	if h := g.EvilFetch.Load(); h > 0 {
		t.Errorf(failFormat, h)
	}
}

// TestRuntimeFetchRefusesForeignOrigin pins that a DOM-attribute-supplied RPC URL cannot point the runtime, and the.
func TestRuntimeFetchRefusesForeignOrigin(t *testing.T) {
	chromedptest.Parallel(t)
	// localhost and 127.0.0.1 are different origins to the browser
	// but the same server here, so a hit is unambiguous evidence.
	assertGadgetEvilFetchNotHit(t,
		`
<button id="rpc" data-cui-rpc="/placeholder" data-cui-rpc-method="POST">go</button>`,
		`document.getElementById('rpc').setAttribute('data-cui-rpc','http://localhost:'+location.port+'/steal'); true`,
		`#rpc`,
		"SECURITY: [csrf] data-cui-rpc fetched a foreign origin (%d hits) and forwarded the CSRF token with it")
}

// TestSetSignalRejectsProtoKey pins that a DOM-attribute-controlled signal name cannot re-parent the signal store.
func TestSetSignalRejectsProtoKey(t *testing.T) {
	chromedptest.Parallel(t)
	g := startGadgetServer(t, `[]`, `
<button id="pollute" data-cui-signal-set="__proto__:POLLUTED">pollute</button>`)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var polluted, leaked string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(g.Srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`pollute`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(({}).value)`, &polluted), chromedptest.EvalInto(`String(window.__gofastr.getSignal('never_set_anywhere'))`, &leaked))
	if polluted != "undefined" {
		t.Errorf("SECURITY: [prototype-pollution] setSignal wrote through __proto__ — ({}).value = %q", polluted)
	}
	if leaked != "undefined" {
		t.Errorf("SECURITY: [prototype-pollution] an unset signal read back %q — the store's prototype was replaced", leaked)
	}
}

// TestDeepLinkParamNeverReachesInnerHTML pins that a value seeded from location.search cannot be rendered as HTML.
func TestDeepLinkParamNeverReachesInnerHTML(t *testing.T) {
	chromedptest.Parallel(t)
	// hidden:true keeps the widget out of the boot auto-mount, so _syncDeepLinks is what opens it, that is the path that.
	catalog := `[{"hidden":true,"cfg":{"name":"dl","deepLinkParams":["x"],` +
		`"deepLinkKey":"pane","deepLinkValue":"dl","chromePath":"/chrome/dl",` +
		`"stylePath":"/chrome/dl.css"}}]`
	g := startGadgetServer(t, catalog, `
<div id="sink" data-cui-signal="x" data-cui-signal-mode="html">initial</div>`)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var sink string
	var pwned bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(g.Srv.URL+`/?pane=dl&x=%3Cimg+src%3Dx+onerror%3D%22window.__pwned%3Dtrue%22%3E`), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(`document.getElementById('sink').innerHTML`, &sink), chromedptest.EvalInto(`window.__pwned === true`, &pwned))
	if strings.Contains(sink, "<img") || pwned {
		t.Errorf("SECURITY: [xss] a query-string-seeded signal was written as HTML (executed=%v): %s", pwned, sink)
	}
	// The value must still reach the node, escaped. Dropping it
	// entirely would be a different bug.
	if !strings.Contains(sink, "onerror") {
		t.Errorf("deep-link value did not reach the node at all: %q", sink)
	}
}

// TestPrefetchAttrRejectsForeignModule pins that `data-cui-prefetch` only ever loads a module name of the shape the.
func TestPrefetchAttrRejectsForeignModule(t *testing.T) {
	chromedptest.Parallel(t)
	cases := []struct {
		label string
		attr  string
	}{
		{"traversal", `../../../evil`},  // normalizes to /evil.js
		{"relative-escape", `../other`}, // normalizes to /__gofastr/other.js
		{"happy-path", `poll`},          // real module; the loader must still work (menu and its kin retired)
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) { prefetchAttrStaysInRuntime(t, tc.label, tc.attr) })
	}
}

// prefetchAttrStaysInRuntime hovers a data-cui-prefetch=attr inserted
// after boot and checks the label case's outcome.
func prefetchAttrStaysInRuntime(t *testing.T, label, attr string) {
	g := startGadgetServer(t, `[]`, `<div id="host"></div>`)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var pwned, other, pollLoaded bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(g.Srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](fmt.Sprintf(
		`document.getElementById('host').innerHTML = '<div id="pf" data-cui-prefetch="%s" tabindex="0">pf</div>'; true`, attr)), chromedp.Sleep(150*time.Millisecond), chromedp.Evaluate[chromedp.Void](`document.getElementById('pf').dispatchEvent(new Event('pointerover', {bubbles: true})); true`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`window.__pwned === true`, &pwned), chromedptest.EvalInto(`window.__other === true`, &other), chromedptest.EvalInto(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.poll)`, &pollLoaded))
	switch label {
	case "traversal":
		if pwned || g.EvilJS.Load() > 0 {
			t.Errorf("SECURITY: [module-src] data-cui-prefetch=%q loaded a foreign script (requests=%d, executed=%v). Attack: attribute traversal normalizes the module URL onto an arbitrary same-origin JS route",
				attr, g.EvilJS.Load(), pwned)
		}
	case "relative-escape":
		if other || g.OtherJS.Load() > 0 {
			t.Errorf("SECURITY: [module-src] data-cui-prefetch=%q escaped the runtime-module path (requests=%d, executed=%v)",
				attr, g.OtherJS.Load(), other)
		}
	case "happy-path":
		if !pollLoaded {
			t.Errorf("data-cui-prefetch=%q no longer loads the real module 'poll' — a name guard must not reject the emitted shape",
				attr)
		}
	}
}

func TestFailedPanelDoesNotReopen(t *testing.T) {
	chromedptest.Parallel(t)
	for _, navigator := range []string{"plain", "envelope"} {
		t.Run(navigator, func(t *testing.T) { testFailedPanel(t, navigator == "envelope") })
	}
}

func testFailedPanel(t *testing.T, envelope bool) {
	t.Helper()
	server := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.srv.URL+"/rec/a"))
	if !pollTrue(ctx, `!!window.__gofastr?.loadedModules?.intercept`) {
		t.Fatal("intercept did not load")
	}
	if envelope {
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('main').insertAdjacentHTML('beforeend', '<aside data-cui-outlet="site#aside"></aside>')`))
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const original = window.fetch;
		let fail = true;
		window.__panelFetches = 0;
		window.fetch = function(url, options) {
			if (options?.headers?.['X-Gofastr-Intercept']) window.__panelFetches++;
			if (fail && new URL(url, location.href).pathname === '/list') {
				fail = false;
				return Promise.reject(new Error('offline'));
			}
			return original.apply(this, arguments);
		};
	})()`), chromedp.Click(chromedp.ID(`to-panel`)))
	if !pollTrue(ctx, `!!document.getElementById('cui-nav-toast') && location.pathname === '/rec/a'`) {
		t.Fatal("failed list navigation did not restore the record page")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/list'); true`))
	if !pollTrue(ctx, `!!document.getElementById('plain-screen')`) {
		t.Fatal("ordinary list navigation did not land")
	}
	var fetches int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__panelFetches`, &fetches))
	if fetches != 0 {
		t.Fatalf("ordinary list navigation fetched %d stale panels", fetches)
	}
}

func TestPanelFetchFailureOpensPage(t *testing.T) {
	chromedptest.Parallel(t)
	server := startInterceptStackServer(t)
	server.overlayMiss.Store("drop")
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.srv.URL+"/rec/a"), chromedp.WaitVisible(chromedp.ID(`to-panel`)))
	if !pollTrue(ctx, `!!window.__gofastr?.loadedModules?.intercept`) {
		t.Fatal("intercept did not load")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`to-panel`)))
	if !interceptWait(ctx, `location.pathname === '/rec/a' && !document.getElementById('cui-intercept') && !!document.querySelector('#full-main, #plain-screen')`) {
		t.Fatal("failed panel fetch left the user on the list")
	}
}

// TestToastButtonFallsBackWithoutStack: a data-cui-toast trigger on a page with no toast stack must still show the.
func TestToastButtonFallsBackWithoutStack(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head>`+
			`<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>`+
			`</head><body><main role="main" tabindex="-1">`+
			`<button id="tb" type="button" data-cui-toast='{"title":"Saved it"}'>Toast</button>`+
			`</main><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var text string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`tb`)), chromedp.Click(chromedp.ID(`tb`)), chromedp.Sleep(1500*time.Millisecond), chromedptest.EvalInto(`(document.querySelector('[data-cui-toast-fallback]') || {}).textContent || ''`, &text))
	if !strings.Contains(text, "Saved it") {
		t.Fatalf("no fallback toast after the click on a stackless page (fallback region text %q)", text)
	}
}

// The navigate re-fetch asks for the destination's page, not its URL: a link to /b?x=1 lands on /b, and a widget.
func TestNavCatalogDropsTheQuery(t *testing.T) {
	chromedptest.Parallel(t)

	var mu sync.Mutex
	var pages []string
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	// The server side of .Pages("/b"): the widget is offered on /b only.
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		mu.Lock()
		pages = append(pages, page)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if page != "/b" {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprint(w, `[{"hidden":true,"cfg":{"name":"scoped","chromePath":"/chrome/scoped"}}]`)
	})
	serveTwoScreens(mux, "/b?x=1")
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var synced string
	var inCatalog bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`window.__synced = new Promise((done) => addEventListener('gofastr:widgets-synced', (e) => { if (e.detail.path !== '/a') done(e.detail.path); })); true`), chromedp.Evaluate[chromedp.Void](`document.getElementById('to-b').click(); true`), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedptest.EvalInto(`window.__synced`, &synced, chromedp.EvalAwaitPromise), chromedptest.EvalInto(`!!(window.__gofastr._widgetCatalog && window.__gofastr._widgetCatalog.scoped)`, &inCatalog))
	mu.Lock()
	defer mu.Unlock()
	if synced != "/b" || !inCatalog {
		t.Fatalf("after a link to /b?x=1: widgets-synced path %q, scoped widget in catalog %v; catalog pages asked %q", synced, inCatalog, pages)
	}
}

// chromeCtxServer serves the runtime plus one hidden dialog widget whose chrome endpoint renders per-request state:.
type chromeCtxServer struct {
	Srv *httptest.Server

	mu         sync.Mutex
	principal  string
	perCtx     map[string]int
	totalFetch int
	// slowfail gate: the FIRST request for ctx "slowfail" blocks on release and then fails 500; later ones serve normally.
	slowSeen bool
	release  chan struct{}
}

// chromeBody is the widget chrome: a mark span showing what the server
// rendered, and a close button so tests can dismiss between opens.
func chromeBody(mark string) string {
	return `<div class="cui-widget cui-pos-center" data-cui-widget="dlg" role="dialog">` +
		`<span id="ctxmark">` + mark + `</span>` +
		`<button type="button" id="closer" data-cui-action="close">Close</button>` +
		`</div>`
}

func (c *chromeCtxServer) snapshot() (principal string, perCtx map[string]int, total int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := map[string]int{}
	for k, v := range c.perCtx {
		cp[k] = v
	}
	return c.principal, cp, c.totalFetch
}

func (c *chromeCtxServer) setPrincipal(p string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.principal = p
}

// waitSlowArrived blocks until the gated slowfail fetch has reached the server — proof it is in flight and its.
func (c *chromeCtxServer) waitSlowArrived(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		seen := c.slowSeen
		c.mu.Unlock()
		if seen {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("gated slowfail chrome fetch never reached the server")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// releaseSlow lets the gated fetch proceed to its 500. Idempotent.
func (c *chromeCtxServer) releaseSlow() {
	select {
	case <-c.release: // already closed
	default:
		close(c.release)
	}
}

func startChromeCtxServer(t *testing.T, body string) *chromeCtxServer {
	t.Helper()

	c := &chromeCtxServer{principal: "alice", perCtx: map[string]int{}, release: make(chan struct{})}
	catalog := `[{"hidden":true,"cfg":{"name":"dlg","position":"center","backdrop":false,` +
		`"closeOnEscape":false,"closeOnClick":false,` +
		`"stylePath":"/core-ui/widget/dlg/style.css","chromePath":"/chrome/dlg"}}]`
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, catalog)
	})
	mux.HandleFunc("/core-ui/widget/dlg/style.css", func(w http.ResponseWriter, _ *http.Request) {
		writeCSS(w, "")
	})
	mux.HandleFunc("/chrome/dlg", func(w http.ResponseWriter, r *http.Request) {
		ctxVal := r.URL.Query().Get("ctx")
		c.mu.Lock()
		c.perCtx[ctxVal]++
		c.totalFetch++
		first := ctxVal == "slowfail" && !c.slowSeen
		if first {
			c.slowSeen = true
		}
		p := c.principal
		c.mu.Unlock()
		if first {
			// Hold this fetch in flight until the test releases it,
			// then fail it. Everything later for slowfail serves 200.
			<-c.release
			http.Error(w, "chrome exploded", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, chromeBody("ctx="+ctxVal+"|user="+p))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			// The post-sign-out destination's render happens under the new (anonymous) principal — that is what session.
			c.setPrincipal("anon")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "After")
			fmt.Fprint(w, `<h2 id="after-mark">after</h2><button id="open2" data-cui-open="dlg">Open</button><button id="open-ctx" data-cui-open="dlg" data-cui-ctx="slowfail">Open ctx</button>`)
			return
		}
		fmt.Fprintf(w, `<!doctype html><html><head><title>chromectx</title>
<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/after"}]</script>
</head><body>
<main id="main-content">
%s
<span id="ready">ready</span>
</main>
%s
<script src="/__gofastr/runtime.js"></script>
</body></html>`, body, toastStackHTML())
	})
	c.Srv = httptest.NewServer(mux)
	t.Cleanup(c.Srv.Close)
	return c
}

// toastStackHTML renders the stack a module-built toast lands in, with the kit's row template: framework/ui is.
func toastStackHTML() string {
	tpl, _ := uiregistry.Template(context.Background(), "toast-stack")
	return `<div data-cui-comp="ui-toast-stack" data-cui-toast-stack="chromectx">` + string(tpl) + `</div>`
}

// closeWidget dismisses the open dialog and waits for its removal.
func closeWidget() chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Click(chromedp.ID(`closer`)),
		chromedp.WaitNotPresent(`[data-cui-widget="dlg"]`),
	)
}

// TestWidgetChromeCtx_DistinctPerCtxAndCachedPerCtx pins #321: two open triggers with different data-cui-ctx must.
func TestWidgetChromeCtx_DistinctPerCtxAndCachedPerCtx(t *testing.T) {
	chromedptest.Parallel(t)
	body := `
<button id="open-a" data-cui-open="dlg" data-cui-ctx="inv-42">A</button>
<button id="open-b" data-cui-open="dlg" data-cui-ctx="inv-99">B</button>`
	c := startChromeCtxServer(t, body)
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())

	var a1, b, a2 string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(c.Srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(200*time.Millisecond), chromedp.Click(chromedp.ID(`open-a`)), chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)), chromedptest.Into(&a1, chromedp.Text(chromedp.CSS(`#ctxmark`))), closeWidget(), chromedp.Click(chromedp.ID(`open-b`)), chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)), chromedptest.Into(&b, chromedp.Text(chromedp.CSS(`#ctxmark`))), closeWidget(), chromedp.Click(chromedp.ID(`open-a`)), chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)), chromedptest.Into(&a2, chromedp.Text(chromedp.CSS(`#ctxmark`))), closeWidget())

	if a1 != "ctx=inv-42|user=alice" {
		t.Errorf("first open (inv-42): mark = %q, want ctx=inv-42", a1)
	}
	if b != "ctx=inv-99|user=alice" {
		t.Errorf("open with different ctx (inv-99): mark = %q, want ctx=inv-99 — distinct ctx must not reuse inv-42's cached chrome", b)
	}
	if a2 != "ctx=inv-42|user=alice" {
		t.Errorf("reopen (inv-42): mark = %q, want ctx=inv-42", a2)
	}
	_, perCtx, total := c.snapshot()
	if got := perCtx["inv-42"]; got != 1 {
		t.Errorf("chrome fetches for inv-42 = %d, want 1 (second open must hit the client cache)", got)
	}
	if got := perCtx["inv-99"]; got != 1 {
		t.Errorf("chrome fetches for inv-99 = %d, want 1", got)
	}
	if total != 2 {
		t.Errorf("total chrome fetches = %d, want 2", total)
	}
}

// TestWidgetChromeCacheClearedOnPrincipalChange pins #329: the chrome cache lives on window and SPA navigation keeps.
func TestWidgetChromeCacheClearedOnPrincipalChange(t *testing.T) {
	chromedptest.Parallel(t)
	body := `
<button id="open1" data-cui-open="dlg">Open</button>
<a id="nav-out" href="/after">Sign out</a>`
	c := startChromeCtxServer(t, body)
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())

	var before, after, path string
	step := func(name string, acts ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		if err := chromedp.Do(ctx, acts...); err != nil {
			t.Fatalf("step %s: %v", name, err)
		}
		t.Logf("step %s ok", name)
	}
	step("nav0", chromedp.Navigate(c.Srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(200*time.Millisecond))
	step("open1", chromedp.Click(chromedp.ID(`open1`)), chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)), chromedptest.Into(&before, chromedp.Text(chromedp.CSS(`#ctxmark`))))
	step("close1", closeWidget())
	step("signout-nav", chromedp.Click(chromedp.ID(`nav-out`)))
	step("after-visible", chromedp.WaitVisible(chromedp.ID(`after-mark`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`location.pathname`, &path))
	step("open2", chromedp.Click(chromedp.ID(`open2`)), chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)), chromedptest.Into(&after, chromedp.Text(chromedp.CSS(`#ctxmark`))))
	step("close2", closeWidget())

	if path != "/after" {
		t.Errorf("SPA nav did not reach /after, at %q", path)
	}
	if before != "ctx=|user=alice" {
		t.Errorf("pre-signout chrome = %q, want user=alice", before)
	}
	if after != "ctx=|user=anon" {
		t.Errorf("post-signout chrome = %q, want user=anon — the cache must not serve the previous principal's chrome across a principal change", after)
	}
	_, _, total := c.snapshot()
	if total != 2 {
		t.Errorf("total chrome fetches = %d, want 2 (the cache must refetch after the principal change)", total)
	}
}

// TestWidgetChromeCtx_CacheCapped pins the bound on the (name, ctx) cache: a page with one delete dialog per row.
func TestWidgetChromeCtx_CacheCapped(t *testing.T) {
	chromedptest.Parallel(t)
	var body strings.Builder
	for i := range 34 {
		fmt.Fprintf(&body, `<button id="open-%d" data-cui-open="dlg" data-cui-ctx="c%d">%d</button>`+"\n", i, i, i)
	}
	c := startChromeCtxServer(t, body.String())
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())

	acts := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(c.Srv.URL + "/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Sleep(200 * time.Millisecond),
	}
	for i := range 34 {
		acts = append(acts,
			chromedp.Click(chromedp.ID(fmt.Sprintf(`#open-%d`, i))),
			chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)),
			closeWidget(),
		)
	}
	// Re-open the first: evicted twice over (c0 dropped at insert 33, c2
	// dropped at the re-open insert), so it must refetch.
	acts = append(acts,
		chromedp.Click(chromedp.ID(`open-0`)),
		chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)),
		closeWidget(),
	)
	chromedptest.MustDof(t, ctx, "chromedp", acts...)

	_, perCtx, total := c.snapshot()
	if got := perCtx["c0"]; got != 2 {
		t.Errorf("chrome fetches for c0 = %d, want 2 (LRU must evict it past the cap and refetch on re-open)", got)
	}
	if got := perCtx["c33"]; got != 1 {
		t.Errorf("chrome fetches for c33 = %d, want 1 (recent entries must stay cached)", got)
	}
	if total != 35 {
		t.Errorf("total chrome fetches = %d, want 35 (34 first opens + 1 evicted re-open)", total)
	}
}

// TestWidgetChromeCtx_FailedFetchAfterNavKeepsNewCache pins the error path of the chrome cache: a fetch that fails.
func TestWidgetChromeCtx_FailedFetchAfterNavKeepsNewCache(t *testing.T) {
	chromedptest.Parallel(t)
	body := `
<button id="open-slow" data-cui-open="dlg" data-cui-ctx="slowfail">Slow</button>
<a id="nav-out" href="/after">Go</a>`
	c := startChromeCtxServer(t, body)
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())

	var mark string
	step := func(name string, acts ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		if err := chromedp.Do(ctx, acts...); err != nil {
			t.Fatalf("step %s: %v", name, err)
		}
		t.Logf("step %s ok", name)
	}

	step("nav0", chromedp.Navigate(c.Srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(200*time.Millisecond))
	// Open with the gated ctx: the chrome fetch blocks server-side, so
	// it is provably in flight (and cached) before the navigation runs.
	step("open-slow", chromedp.Click(chromedp.ID(`open-slow`)))
	c.waitSlowArrived(t)
	// SPA-navigate: gofastr:navigate replaces the cache object.
	step("nav-after", chromedp.Click(chromedp.ID(`nav-out`)),
		chromedp.WaitVisible(chromedp.ID(`after-mark`)),
		chromedp.Sleep(300*time.Millisecond))
	// Open the same ctx on the new page: fresh cache, new fetch, mounts.
	opened := time.Now()
	step("open-after", chromedp.Click(chromedp.ID(`open-ctx`)),
		chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)),
		chromedptest.Into(&mark, chromedp.Text(chromedp.CSS(`#ctxmark`))))
	if d := time.Since(opened); d > 5*time.Second {
		t.Errorf("the post-navigation open took %v behind the held fetch for the same URL; the chrome fetch must skip the HTTP cache (cache: 'no-store')", d.Round(time.Millisecond))
	}
	// Now let the PRE-navigation fetch fail. Its error path must evict
	// only the entry in the cache it started against.
	c.releaseSlow()
	step("settle", chromedp.Sleep(400*time.Millisecond))
	// #339 + #345 review: that failure belongs to a click the user walked away from, so it must NOT toast here.
	var staleToasts int
	step("no-stale-toast",
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-toast-id]').length`, &staleToasts))
	step("close-after", closeWidget())
	if staleToasts != 0 {
		t.Errorf("a pre-navigation fetch failure raised %d toast(s) on the page the user moved to; the panel it names is open", staleToasts)
	}
	// Re-open on the new page: served from the new cache (2 fetches total), not refetched because the failed old fetch.
	step("reopen-after", chromedp.Click(chromedp.ID(`open-ctx`)),
		chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)))

	if mark != "ctx=slowfail|user=anon" {
		t.Errorf("post-nav chrome mark = %q, want ctx=slowfail|user=anon", mark)
	}
	_, perCtx, total := c.snapshot()
	if got := perCtx["slowfail"]; got != 2 {
		t.Errorf("chrome fetches for slowfail = %d, want 2 (pre-nav failure + post-nav success; the re-open must hit the new cache, not refetch because the failed pre-nav fetch deleted from it)", got)
	}
	if total != 2 {
		t.Errorf("total chrome fetches = %d, want 2", total)
	}
}

// TestWidgetChromeCtx_LRURecency pins the RECENCY half of the LRU, which the cap test above does not: a cache HIT.
func TestWidgetChromeCtx_LRURecency(t *testing.T) {
	chromedptest.Parallel(t)
	var body strings.Builder
	// c0..c32: 33 distinct ctx buttons.
	for i := range 33 {
		fmt.Fprintf(&body, `<button id="open-%d" data-cui-open="dlg" data-cui-ctx="c%d">%d</button>`+"\n", i, i, i)
	}
	c := startChromeCtxServer(t, body.String())
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())

	click := func(id string) chromedp.Action[chromedp.Void] {
		return chromedp.Steps(
			chromedp.Click(chromedp.ID(id)),
			chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)),
			closeWidget(),
		)
	}
	acts := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(c.Srv.URL + "/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Sleep(200 * time.Millisecond),
	}
	for i := range 32 { // fill: c0..c31, exactly the cap, no eviction
		acts = append(acts, click(fmt.Sprintf(`#open-%d`, i)))
	}
	acts = append(acts,
		click(`#open-0`),  // HIT: refreshes c0 to most-recent
		click(`#open-32`), // overflow insert: must evict c1 (LRU), not c0
		click(`#open-0`),  // c0 survived the eviction → served from cache
		click(`#open-1`),  // c1 was the eviction victim → refetches
	)
	chromedptest.MustDof(t, ctx, "chromedp", acts...)

	_, perCtx, total := c.snapshot()
	if got := perCtx["c0"]; got != 1 {
		t.Errorf("chrome fetches for c0 = %d, want 1 (a cache hit must refresh recency: c0 re-opened BEFORE the overflow insert must survive it)", got)
	}
	if got := perCtx["c1"]; got != 2 {
		t.Errorf("chrome fetches for c1 = %d, want 2 (c1, not the refreshed c0, is the least-recently-used entry the overflow must evict)", got)
	}
	if got := perCtx["c32"]; got != 1 {
		t.Errorf("chrome fetches for c32 = %d, want 1 (the newest entry stays cached)", got)
	}
	if total != 34 {
		t.Errorf("total chrome fetches = %d, want 34 (32 fills + c32 insert + c1 evicted re-open; both c0 re-opens hit cache)", total)
	}
}

// TestWidgetChromeCtx_FailedFetchSurfacesToast pins #339: when a ctx-carrying trigger drops SSR-inlined chrome (its.
func TestWidgetChromeCtx_FailedFetchSurfacesToast(t *testing.T) {
	chromedptest.Parallel(t)
	body := `
<div data-cui-widget="dlg" hidden><span>ssr chrome</span></div>
<button id="open-ok" data-cui-open="dlg" data-cui-ctx="okctx">OK</button>
<button id="open-slow" data-cui-open="dlg" data-cui-ctx="slowfail">Slow</button>`
	c := startChromeCtxServer(t, body)
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())

	var okMark, toastTitle string
	var happyToasts, failToasts, dlgNodes int
	step := func(name string, acts ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		if err := chromedp.Do(ctx, acts...); err != nil {
			t.Fatalf("step %s: %v", name, err)
		}
		t.Logf("step %s ok", name)
	}

	step("nav", chromedp.Navigate(c.Srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(200*time.Millisecond))
	// Success first, while no toast could exist yet: a healthy ctx open
	// drops the SSR node, fetches fresh chrome, mounts — and stays quiet.
	step("open-ok", chromedp.Click(chromedp.ID(`open-ok`)),
		chromedp.WaitVisible(chromedp.CSS(`#ctxmark`)),
		chromedptest.Into(&okMark, chromedp.Text(chromedp.CSS(`#ctxmark`))),
		chromedptest.EvalInto(`document.querySelectorAll('[data-hui-toast-id]').length`, &happyToasts))
	step("close-ok", closeWidget())
	// Failure: the SSR node is gone (open-ok dropped it), so this open is
	// a pure chrome fetch — the gated one, released into a 500.
	step("open-slow", chromedp.Click(chromedp.ID(`open-slow`)))
	c.waitSlowArrived(t)
	// #347: click again while the first fetch is still in flight.
	step("open-slow-again", chromedp.Click(chromedp.ID(`open-slow`)))
	c.releaseSlow()
	// The styled toast module (headless-feedback) is linked into this binary's registry and served by the test server's.
	step("toast-visible", chromedp.WaitVisible(chromedp.CSS(`[data-hui-toast-id]`)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.Into(&toastTitle, chromedp.Text(chromedp.CSS(`.fui-notification__title`))),
		chromedptest.EvalInto(`document.querySelectorAll('[data-hui-toast-id]').length`, &failToasts),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-widget="dlg"]').length`, &dlgNodes))

	if okMark != "ctx=okctx|user=alice" {
		t.Errorf("healthy open mark = %q, want ctx=okctx|user=alice", okMark)
	}
	if failToasts != 1 {
		t.Errorf("two clicks on one failing fetch produced %d toast(s), want exactly 1: the request dedups on the cached promise, so the reporting must too", failToasts)
	}
	if happyToasts != 0 {
		t.Errorf("successful ctx open produced %d toast(s) — the happy path must stay quiet", happyToasts)
	}
	if dlgNodes != 0 {
		t.Errorf("%d [data-cui-widget] node(s) after the failed open — the dropped SSR chrome must not be re-inserted (#321)", dlgNodes)
	}
	if toastTitle != "Could not open that panel." {
		t.Errorf("toast title = %q, want the failed-open message", toastTitle)
	}
	_, perCtx, total := c.snapshot()
	if got := perCtx["slowfail"]; got != 1 {
		t.Errorf("chrome fetches for slowfail = %d, want 1", got)
	}
	if got := perCtx["okctx"]; got != 1 {
		t.Errorf("chrome fetches for okctx = %d, want 1", got)
	}
	if total != 2 {
		t.Errorf("total chrome fetches = %d, want 2", total)
	}
}

// This file pins the SSR-inline half of #321: a Hidden().DeepLink() widget IS SSR-inlined when the request URL.

// ssrCtxServer is chromeCtxServer's SSR-inline twin: the page is served at the deep-link URL with the widget chrome.
type ssrCtxServer struct {
	Srv *httptest.Server

	mu         sync.Mutex
	perCtx     map[string]int
	totalFetch int
}

func (s *ssrCtxServer) snapshot() (perCtx map[string]int, total int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := map[string]int{}
	for k, v := range s.perCtx {
		cp[k] = v
	}
	return cp, s.totalFetch
}

// ssrChromeBody is the widget chrome: a mark span showing what the server rendered, and a close button so tests can.
func ssrChromeBody(mark string) string {
	return `<div class="cui-widget cui-pos-center" data-cui-widget="user-edit" role="dialog">` +
		`<span id="ctxmark">` + mark + `</span>` +
		`<button type="button" id="closer" data-cui-action="close">Close</button>` +
		`</div>`
}

func startSSRChromeCtxServer(t *testing.T) *ssrCtxServer {
	t.Helper()

	s := &ssrCtxServer{perCtx: map[string]int{}}
	// The catalog entry a real host serves for
	// Hidden().DeepLink("modal","user-edit").DeepLinkParam("user_id").
	catalog := `[{"hidden":true,"cfg":{"name":"user-edit","position":"center","backdrop":false,` +
		`"closeOnEscape":false,"closeOnClick":false,"deepLinkKey":"modal",` +
		`"deepLinkValue":"user-edit","deepLinkParams":["user_id"],` +
		`"stylePath":"/core-ui/widget/user-edit/style.css","chromePath":"/chrome/user-edit"}}]`
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, catalog)
	})
	mux.HandleFunc("/core-ui/widget/user-edit/style.css", func(w http.ResponseWriter, _ *http.Request) {
		writeCSS(w, "")
	})
	mux.HandleFunc("/chrome/user-edit", func(w http.ResponseWriter, r *http.Request) {
		ctxVal := r.URL.Query().Get("ctx")
		s.mu.Lock()
		s.perCtx[ctxVal]++
		s.totalFetch++
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, ssrChromeBody("ctx="+ctxVal+"|user=alice"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// Exactly the page injectWidgetSSR produces for GET /?modal=user-edit&user_id=42: the dialog chrome — rendered.
		fmt.Fprintf(w, `<!doctype html><html><head><title>ssr-chromectx</title>
<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>
</head><body>
<main id="main-content">
<button id="open-a" data-cui-open="user-edit" data-cui-deeplink="user_id=42" data-cui-ctx="inv-42">Edit 42</button>
<button id="open-b" data-cui-open="user-edit" data-cui-ctx="inv-99">Edit 99</button>
<span id="ready">ready</span>
</main>
%s
<script src="/__gofastr/runtime.js"></script>
</body></html>`, ssrChromeBody("ctx=|user=alice"))
	})
	s.Srv = httptest.NewServer(mux)
	t.Cleanup(s.Srv.Close)
	return s
}

// TestWidgetChromeCtx_SSRInlinedDeepLinkOpensPerCtx is the release blocker: a Hidden().DeepLink() widget SSR-inlined.
func TestWidgetChromeCtx_SSRInlinedDeepLinkOpensPerCtx(t *testing.T) {
	chromedptest.Parallel(t)
	s := startSSRChromeCtxServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())

	var mark string
	mounted := `window.__gofastr && window.__gofastr._widgets && !!window.__gofastr._widgets['user-edit']`
	unmounted := `window.__gofastr && window.__gofastr._widgets && !window.__gofastr._widgets['user-edit']`

	// 1. Arrive on the deep-link URL. The inlined chrome paints with no
	// ctx and NO chrome fetch: _syncDeepLinks hydrates the node.
	chromedptest.MustDof(t, ctx, "navigate/hydrate", chromedp.Navigate(s.Srv.URL+"/?modal=user-edit&user_id=42"), chromedp.Poll[chromedp.Void](mounted, chromedp.WithPollingTimeout(10_000)), chromedptest.Into(&mark, chromedp.Text(chromedp.ID(`ctxmark`))))
	if mark != "ctx=|user=alice" {
		t.Fatalf("SSR-inlined chrome mark = %q, want the ctx-less inline %q", mark, "ctx=|user=alice")
	}
	if perCtx, total := s.snapshot(); total != 0 {
		t.Fatalf("arrival hydration fetched chrome (%d fetches, perCtx=%v); the inline must hydrate with no fetch", total, perCtx)
	}

	// 2. Close it. A hydrated node stays in the DOM (hidden) after dismiss — that residual node is exactly what used.
	chromedptest.MustDof(t, ctx, "close hydrated dialog", chromedp.Click(chromedp.ID(`closer`)), chromedp.Poll[chromedp.Void](unmounted+` && document.querySelector('[data-cui-widget="user-edit"]')`, chromedp.WithPollingTimeout(10_000)))

	// 3. THE BUG: open from a trigger carrying ctx. Must render chrome
	// for inv-42, not re-show the ctx-less inline.
	chromedptest.MustDof(t, ctx, "open with ctx inv-42", chromedp.Click(chromedp.ID(`open-a`)), chromedp.WaitVisible(chromedp.ID(`ctxmark`)), chromedptest.Into(&mark, chromedp.Text(chromedp.ID(`ctxmark`))))
	if mark != "ctx=inv-42|user=alice" {
		t.Fatalf("chrome after ctx=inv-42 trigger shows %q — the SSR-inlined ctx-less chrome leaked into a ctx-carrying open", mark)
	}

	// 4. Close (this chrome was fetched, so dismiss removes the node),
	// then a second ctx must get its own distinct chrome.
	chromedptest.MustDof(t, ctx, "close + reopen with ctx inv-99", chromedp.Click(chromedp.ID(`closer`)), chromedp.Poll[chromedp.Void](unmounted, chromedp.WithPollingTimeout(10_000)), chromedp.Click(chromedp.ID(`open-b`)), chromedp.WaitVisible(chromedp.ID(`ctxmark`)), chromedptest.Into(&mark, chromedp.Text(chromedp.ID(`ctxmark`))))
	if mark != "ctx=inv-99|user=alice" {
		t.Fatalf("chrome after ctx=inv-99 trigger shows %q, want ctx=inv-99|user=alice", mark)
	}

	// 5. Exactly one fetch per ctx, and the ctx-less chrome endpoint was
	// never hit: the inline was replaced, not re-fetched.
	perCtx, total := s.snapshot()
	if perCtx["inv-42"] != 1 || perCtx["inv-99"] != 1 || perCtx[""] != 0 || total != 2 {
		t.Fatalf("chrome fetches: perCtx=%v total=%d, want exactly inv-42:1, inv-99:1, no ctx-less fetch", perCtx, total)
	}
}

// ctxSwitchServer serves one hidden popover-style widget ("row", closes on an outside click) whose chrome names the.
func ctxSwitchServer(t *testing.T, head string) string {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `[{"hidden":true,"cfg":{"name":"row","chromePath":"/chrome/row","closeOnClick":true,"closeOnEscape":true,"stylePath":"/row.css"}}]`)
	})
	mux.HandleFunc("/row.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
	})
	mux.HandleFunc("/chrome/row", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("ctx") {
		case "slow":
			time.Sleep(300 * time.Millisecond)
		case "slower":
			time.Sleep(900 * time.Millisecond)
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<div class="cui-widget" data-cui-widget="row" role="dialog" aria-label="row"><span id="rowmark">%s</span></div>`, r.URL.Query().Get("ctx"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>rows</title>%s</head><body><main>
<button id="a" data-cui-open="row" data-cui-ctx="1">Row 1</button>
<button id="b" data-cui-open="row" data-cui-ctx="2">Row 2</button>
<button id="s" data-cui-open="row" data-cui-ctx="slow">Slow row</button>
<button id="t" data-cui-open="row" data-cui-ctx="slower">Slower row</button>
<p id="away">elsewhere</p>
</main><span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`, head)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/"
}

// A per-entity widget follows the trigger that opened it.
func TestWidgetOpenWithOtherCtxRemounts(t *testing.T) {
	chromedptest.Parallel(t)
	url := ctxSwitchServer(t, "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var mark string
	var roots int
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`a`)), chromedp.Poll[chromedp.Void](`(document.getElementById('rowmark') || {}).textContent === '1'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`b`)), chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(`(document.getElementById('rowmark') || {}).textContent || ''`, &mark), chromedptest.EvalInto(`document.querySelectorAll('[data-cui-widget="row"]').length`, &roots))
	if mark != "2" || roots != 1 {
		t.Fatalf("after opening row 2 over row 1: chrome shows ctx %q with %d roots, want ctx 2 in one root", mark, roots)
	}
	// The same trigger again keeps the open chrome (no remount churn),
	// and an outside click still closes it.
	var again string
	var left int
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__mountedRoot = document.querySelector('[data-cui-widget="row"]'); true`), chromedp.Click(chromedp.ID(`b`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`document.querySelector('[data-cui-widget="row"]') === window.__mountedRoot ? 'same' : 'remounted'`, &again), chromedp.Click(chromedp.ID(`away`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`document.querySelectorAll('[data-cui-widget="row"]').length`, &left))
	if again != "same" {
		t.Fatalf("re-clicking the open row's own trigger %s the chrome, want it kept", again)
	}
	if left != 0 {
		t.Fatalf("an outside click left %d roots open", left)
	}
}

// A popover dismissed in the same task that mounted it (a fui:widget-open listener closing it at once) must leave no.
func TestWidgetDismissedAtMountLeavesNoOutsideHandler(t *testing.T) {
	chromedptest.Parallel(t)
	url := ctxSwitchServer(t, `<script>
(() => {
  const add = EventTarget.prototype.addEventListener, rem = EventTarget.prototype.removeEventListener;
  const wrapped = new WeakMap();
  window.__outsideRuns = 0;
  document.addEventListener = function (t, f, o) {
    if (t === 'click' && typeof f === 'function' && String(f).indexOf('[data-cui-open="') >= 0) {
      const w = function (e) { window.__outsideRuns++; return f.call(this, e); };
      wrapped.set(f, w);
      return add.call(this, t, w, o);
    }
    return add.call(this, t, f, o);
  };
  document.removeEventListener = function (t, f, o) { return rem.call(this, t, wrapped.get(f) || f, o); };
  add.call(document, 'fui:widget-open', (e) => { if (window.__closeAtOnce) window.__gofastr.closeWidget(e.detail.name); });
})();
</script>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var runs int
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__closeAtOnce = true`), chromedp.Click(chromedp.ID(`a`)), chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgetCatalog && !window.__gofastr._widgets.row && !!window.__gofastr._chromeCache['row\u00001']`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__outsideRuns = 0; true`), chromedp.Click(chromedp.ID(`away`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`window.__outsideRuns`, &runs))
	if runs != 0 {
		t.Fatalf("a click after the popover closed ran %d outside-click handlers, want 0 (a stale listener outlived its mount)", runs)
	}
}

// The newest trigger wins whatever order the chromes land in: a click on the slow row and then on the slower one.
func TestWidgetLateChromeOfEarlierOpenMountsNothing(t *testing.T) {
	chromedptest.Parallel(t)
	url := ctxSwitchServer(t, "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var mark string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgetCatalog && !!window.__gofastr._mountByName`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('s').click(); document.getElementById('t').click(); true`), chromedp.Sleep(1600*time.Millisecond), chromedptest.EvalInto(`[...document.querySelectorAll('#rowmark')].map((n) => n.textContent).join(',')`, &mark))
	if mark != "slower" {
		t.Fatalf("after clicking the slow row then the slower row: chrome shows %q, want slower", mark)
	}
}

// dialogChrome is the markup core-ui/widget's defaultSkeleton emits for a
// centered modal (TestModalChromeIsADialog pins the server side).
func dialogChrome(name, attrs string) string {
	return `<dialog class="cui-widget cui-pos-center" data-cui-widget="` + name + `" aria-label="` + name + `" open` + attrs + `>` +
		`<div class="cui-panel"><div class="cui-slot cui-slot-body"><button id="` + name + `-a">a</button><button id="` + name + `-b">b</button></div></div></dialog>`
}

// dialogServer serves the runtime, a page with a trigger and an outside
// button, and chrome from the map. widgetfocus.js is held until free.
func dialogServer(t *testing.T, widgets string, chrome map[string]string) (url string, free func()) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mod, ok := Module("widgetfocus")
	if !ok {
		t.Fatal("widgetfocus module not embedded")
	}
	release := make(chan struct{})
	var once sync.Once
	free = func() { once.Do(func() { close(release) }) }
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime/widgetfocus.js", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, mod)
	})
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, widgets)
	})
	mux.HandleFunc("/chrome/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, chrome[strings.TrimPrefix(r.URL.Path, "/chrome/")])
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>dlg</title></head><body><main>
<button id="trigger">open</button><button id="outside">outside</button></main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(free)
	return srv.URL, free
}

func dialogCfg(name string, escape, click bool) string {
	return fmt.Sprintf(`{"hidden":true,"cfg":{"name":%q,"chromePath":"/chrome/%s","backdrop":true,"closeOnEscape":%t,"closeOnClick":%t}}`, name, name, escape, click)
}

func openDialog(name string) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Focus(chromedp.ID(`trigger`)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('`+name+`')`, chromedp.EvalAsValue),
		chromedp.Poll[chromedp.Void](`document.activeElement?.id === '`+name+`-a'`, chromedp.WithPollingTimeout(10*time.Second)),
	)
}

// A default-chrome modal opens as a modal <dialog>: in the top layer, no
// backdrop div, and the page scroll locked.
func TestModalWidgetOpensAsNativeDialog(t *testing.T) {
	chromedptest.Parallel(t)
	url, _ := dialogServer(t, "["+dialogCfg("dlg", true, true)+"]", map[string]string{"dlg": dialogChrome("dlg", "")})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var got struct {
		Modal, Backdrop, Locked bool
	}
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), openDialog("dlg"), chromedptest.EvalInto(`({
			Modal: document.querySelector('[data-cui-widget="dlg"]').matches(':modal'),
			Backdrop: !!document.querySelector('[data-cui-backdrop]'),
			Locked: document.documentElement.style.overflow === 'hidden',
		})`, &got))
	if !got.Modal {
		t.Error("the modal widget's <dialog> is not :modal; showModal() was not called")
	}
	if got.Backdrop {
		t.Error("a backdrop div was created for a <dialog> root; ::backdrop paints the scrim")
	}
	if !got.Locked {
		t.Error("page scroll is not locked while the dialog is open")
	}
}

// #753: Tab pressed before widgetfocus loads never moves focus out of the
// modal, because the browser makes the page inert from the moment it opens.
func TestTabBeforeFocusModuleStaysInDialog(t *testing.T) {
	chromedptest.Parallel(t)
	url, _ := dialogServer(t, "["+dialogCfg("dlg", true, true)+"]", map[string]string{"dlg": dialogChrome("dlg", "")})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var escaped []string
	var tabs []chromedp.Action[chromedp.Void]
	for range 5 {
		tabs = append(tabs, chromedp.KeyEvent(kb.Tab), chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			var id string
			if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => { const a = document.activeElement; return a && a.closest('main') ? a.id : ''; })()`, &id)); err != nil {
				return err
			}
			if id != "" {
				escaped = append(escaped, id)
			}
			return nil
		}))
	}
	var loaded bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), openDialog("dlg"), chromedp.Steps(tabs...), chromedptest.EvalInto(`!!window.__gofastr.loadedModules.widgetfocus`, &loaded))
	if loaded {
		t.Fatal("setup: widgetfocus loaded; the held response did not hold")
	}
	if len(escaped) > 0 {
		t.Fatalf("Tab moved focus out of the open modal to %v", escaped)
	}
}

// Escape, with widgetfocus never loaded, closes the dialog and hands focus
// back to the trigger; a modal that refuses Escape stays open.
func TestDialogEscapeClosesWithoutFocusModule(t *testing.T) {
	chromedptest.Parallel(t)
	url, _ := dialogServer(t, "["+dialogCfg("dlg", true, true)+","+dialogCfg("stay", false, false)+"]", map[string]string{
		"dlg":  dialogChrome("dlg", ""),
		"stay": dialogChrome("stay", ` closedby="none"`),
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var closed, back, stayOpen, unlocked bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), openDialog("dlg"), chromedp.KeyEvent(kb.Escape), chromedptest.PollInto(`!document.querySelector('[data-cui-widget="dlg"]')`, &closed, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.EvalInto(`document.activeElement?.id === 'trigger'`, &back), chromedptest.EvalInto(`document.documentElement.style.overflow === ''`, &unlocked), openDialog("stay"), chromedp.KeyEvent(kb.Escape), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="stay"]')?.matches(':modal')`, &stayOpen))
	if !closed {
		t.Fatal("Escape did not close the <dialog> modal")
	}
	if !back {
		t.Error("focus did not return to the trigger after Escape")
	}
	if !unlocked {
		t.Error("page scroll stayed locked after the dialog closed")
	}
	if !stayOpen {
		t.Error("Escape closed a modal declared closeOnEscape=false")
	}
}

// A click on the scrim closes the dialog; a press that starts in the panel
// and ends on the scrim (a dragged text selection) does not.
func TestDialogBackdropClickCloses(t *testing.T) {
	chromedptest.Parallel(t)
	url, _ := dialogServer(t, "["+dialogCfg("dlg", true, true)+"]", map[string]string{"dlg": dialogChrome("dlg", "")})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var afterDrag, afterClick bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.EmulateViewport(800, 600), chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), openDialog("dlg"), chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		var r struct{ X, Y float64 }
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => { const b = document.getElementById('dlg-a').getBoundingClientRect(); return {X: b.x + 2, Y: b.y + 2}; })()`, &r)); err != nil {
			return err
		}
		return chromedp.Do(ctx,
			chromedp.MouseEvent("mousePressed", r.X, r.Y, chromedp.ButtonLeft, chromedp.ClickCount(1)),
			chromedp.MouseEvent("mouseMoved", 5, 5, chromedp.ButtonLeft),
			chromedp.MouseEvent("mouseReleased", 5, 5, chromedp.ButtonLeft, chromedp.ClickCount(1)),
		)
	}), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="dlg"]')`, &afterDrag), chromedp.MouseClickXY(5, 5), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="dlg"]')`, &afterClick))
	if !afterDrag {
		t.Error("a press started in the panel and released on the scrim closed the dialog")
	}
	if afterClick {
		t.Error("a click on the scrim did not close the dialog")
	}
}

// A panel opened over a <dialog> modal mounts inside it, so it is not inert
// under the top layer, and goes back to <body> when the modal closes.
func TestPanelOverDialogMountsInside(t *testing.T) {
	chromedptest.Parallel(t)
	panel := `{"hidden":true,"cfg":{"name":"pop","chromePath":"/chrome/pop","closeOnEscape":true}}`
	url, free := dialogServer(t, "["+dialogCfg("dlg", true, true)+","+panel+"]", map[string]string{
		"dlg": dialogChrome("dlg", ""),
		"pop": `<div class="cui-widget cui-pos-top-right" data-cui-widget="pop"><button id="pop-btn">pop</button></div>`,
	})
	free()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var inside, clickable, popEsc, dlgOpen, outBody bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), openDialog("dlg"), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('pop')`, chromedp.EvalAsValue), chromedp.WaitVisible(chromedp.ID(`pop-btn`)), chromedptest.EvalInto(`document.querySelector('[data-cui-widget="dlg"]').contains(document.getElementById('pop-btn'))`, &inside), chromedptest.EvalInto(`(() => { const b = document.getElementById('pop-btn').getBoundingClientRect(); return document.elementFromPoint(b.x + b.width / 2, b.y + b.height / 2)?.id === 'pop-btn'; })()`, &clickable), chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.widgetfocus`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Focus(chromedp.ID(`pop-btn`)), chromedp.KeyEvent(kb.Escape), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`!document.querySelector('[data-cui-widget="pop"]')`, &popEsc), chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="dlg"]')?.matches(':modal')`, &dlgOpen), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('pop')`, chromedp.EvalAsValue), chromedp.WaitVisible(chromedp.ID(`pop-btn`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('dlg')`), chromedptest.EvalInto(`document.querySelector('[data-cui-widget="pop"]')?.parentElement === document.body`, &outBody))
	if !inside {
		t.Error("the panel opened over the dialog was not mounted inside it")
	}
	if !clickable {
		t.Error("the panel opened over the dialog does not take the pointer")
	}
	if !popEsc {
		t.Error("Escape did not close the panel above the modal")
	}
	if !dlgOpen {
		t.Error("the Escape that closed the panel above the modal also closed the modal")
	}
	if !outBody {
		t.Error("the panel did not move back to <body> when the dialog under it closed")
	}
}

// A modal opened from inside a modal stacks: the inner one is on top and owns Tab, Escape and the scrim click, each.
func TestStackedDialogsCloseOneAtATime(t *testing.T) {
	chromedptest.Parallel(t)
	outer := `<dialog class="cui-widget cui-pos-center" data-cui-widget="a" aria-label="a" open><div class="cui-panel"><div class="cui-slot cui-slot-body">` +
		`<button id="a-a">a</button><button id="a-b" data-cui-open="b">open b</button></div></div></dialog>`
	url, free := dialogServer(t, "["+dialogCfg("a", true, true)+","+dialogCfg("b", true, true)+"]", map[string]string{"a": outer, "b": dialogChrome("b", "")})
	free()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	type state struct {
		A, B, BOnTop, Locked bool
		Active               string
	}
	const read = `(() => { const A = document.querySelector('[data-cui-widget="a"]'), B = document.querySelector('[data-cui-widget="b"]');
		const r = B && B.querySelector('#b-a').getBoundingClientRect();
		return { A: !!A?.matches(':modal'), B: !!B?.matches(':modal'),
			BOnTop: !!r && !!document.elementFromPoint(r.x + 2, r.y + 2)?.closest('[data-cui-widget="b"]'),
			Locked: document.documentElement.style.overflow === 'hidden',
			Active: document.activeElement?.id || '' }; })()`
	openB := chromedp.Steps(
		chromedp.Click(chromedp.ID(`a-b`)),
		chromedp.Poll[chromedp.Void](`document.activeElement?.id === 'b-a'`, chromedp.WithPollingTimeout(10*time.Second)),
	)
	var open, tabbed, esc, scrim, last state
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.EmulateViewport(800, 600), chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), openDialog("a"), chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.widgetfocus`, chromedp.WithPollingTimeout(10*time.Second)), openB, chromedptest.EvalInto(read, &open), chromedp.KeyEvent(kb.Tab), chromedp.KeyEvent(kb.Tab), chromedp.KeyEvent(kb.Tab), chromedptest.EvalInto(read, &tabbed), chromedp.KeyEvent(kb.Escape), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(read, &esc))
	if !open.A || !open.B || !open.BOnTop || !open.Locked {
		t.Fatalf("with b opened from a, want both modal, b on top, page locked; got %+v", open)
	}
	if tabbed.Active != "b-b" {
		t.Errorf("Tab left the inner modal: focus on %q after three Tabs from b-a, want b-b", tabbed.Active)
	}
	if !esc.A || esc.B || esc.Active != "a-b" || !esc.Locked {
		t.Fatalf("Escape must close only b and return focus to its trigger in a; got %+v", esc)
	}
	chromedptest.MustDof(t, ctx, "chromedp", openB, chromedp.MouseClickXY(5, 5), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(read, &scrim), chromedp.KeyEvent(kb.Escape), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(read, &last))
	if !scrim.A || scrim.B || scrim.Active != "a-b" || !scrim.Locked {
		t.Errorf("a click on b's scrim must close only b and keep focus in a; got %+v", scrim)
	}
	if last.A || last.Locked || last.Active != "trigger" {
		t.Errorf("Escape on a alone must close it, release the lock and return focus to the page trigger; got %+v", last)
	}
}

// Clicking a modal's backdrop, tapping its close button, or closing it on a navigation/drag dismiss must not leave.
func TestDialogBackdropClickDoesNotFocusLandmark(t *testing.T) {
	chromedptest.Parallel(t)
	chrome := `<dialog class="cui-widget cui-pos-center" data-cui-widget="dlg" aria-label="dlg" open>` +
		`<div class="cui-panel"><div class="cui-slot cui-slot-body">` +
		`<button id="dlg-close" type="button" data-cui-action="close">Close</button>` +
		`</div></div></dialog>`
	url, _ := dialogServer(t, "["+dialogCfg("dlg", true, true)+"]", map[string]string{
		"dlg": chrome,
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var activeAfterBackdrop, activeAfterCloseClick, activeAfterCloseKey, activeAfterDetachedNav string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`(() => { const m = document.querySelector('main'); m.tabIndex = -1; m.id = 'page-landmark'; m.focus(); })()`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg', { btn: document.getElementById('trigger') })`), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="dlg"]')?.matches(':modal')`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.MouseClickXY(5, 5), chromedp.Poll[chromedp.Void](`!document.querySelector('[data-cui-widget="dlg"]')`, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.EvalInto(`document.activeElement?.id || document.activeElement?.tagName || ''`, &activeAfterBackdrop), chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('page-landmark').focus(); window.__gofastr.openWidget('dlg', { btn: document.getElementById('trigger') }); })()`), chromedp.Poll[chromedp.Void](`!!document.querySelector('#dlg-close')`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Click(chromedp.ID(`dlg-close`)), chromedp.Poll[chromedp.Void](`!document.querySelector('[data-cui-widget="dlg"]')`, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.EvalInto(`document.activeElement?.id || document.activeElement?.tagName || ''`, &activeAfterCloseClick), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg', { btn: document.getElementById('trigger') })`), chromedp.Poll[chromedp.Void](`document.activeElement?.id === 'dlg-close'`, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.PressEnter(), chromedp.Poll[chromedp.Void](`!document.querySelector('[data-cui-widget="dlg"]')`, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.EvalInto(`document.activeElement?.id || document.activeElement?.tagName || ''`, &activeAfterCloseKey), chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('page-landmark').focus(); window.__gofastr.openWidget('dlg', { btn: document.getElementById('trigger') }); })()`), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="dlg"]')?.matches(':modal')`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('trigger').remove(); window.__gofastr.closeWidget('dlg'); })()`), chromedp.Poll[chromedp.Void](`!document.querySelector('[data-cui-widget="dlg"]')`, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.EvalInto(`document.activeElement?.id || document.activeElement?.tagName || ''`, &activeAfterDetachedNav))
	if activeAfterBackdrop == "page-landmark" {
		t.Errorf("backdrop click left focus on tabindex=-1 landmark %q", activeAfterBackdrop)
	}
	if activeAfterCloseClick != "trigger" {
		t.Errorf("pointer click on close button focused %q; want \"trigger\"", activeAfterCloseClick)
	}
	if activeAfterCloseKey != "trigger" {
		t.Errorf("keyboard Enter on close button focused %q; want \"trigger\"", activeAfterCloseKey)
	}
	if activeAfterDetachedNav == "page-landmark" {
		t.Errorf("close with detached trigger left focus on tabindex=-1 landmark %q", activeAfterDetachedNav)
	}
}

func TestPrototypeNamedWidgetsMount(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"notes", "toString", "valueOf"}
	var catalog, buttons []string
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	handleRuntimeModules(t, mux)
	for _, name := range names {
		catalog = append(catalog, fmt.Sprintf(
			`{"hidden":true,"cfg":{"name":%q,"position":"center","chromePath":"/chrome/%s","stylePath":"/style.css"}}`,
			name, name))
		buttons = append(buttons, fmt.Sprintf(`<button id="open-%s" data-cui-open=%q>%s</button>`, name, name, name))
		chrome := fmt.Sprintf(`<div class="cui-widget" data-cui-widget=%q role="dialog">`+
			`<button type="button" id="close-%s" data-cui-action="close">Close</button></div>`, name, name)
		mux.HandleFunc("/chrome/"+name, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, chrome)
		})
	}
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, "["+strings.Join(catalog, ",")+"]")
	})
	mux.HandleFunc("/style.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>names</title>
<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>
<script>
window.__opens=[];window.__closes=[];
document.addEventListener('fui:widget-open',function(event){window.__opens.push(event.detail.name);});
document.addEventListener('fui:widget-close',function(event){window.__closes.push(event.detail.name);});
</script>
</head><body><main>`+strings.Join(buttons, "")+`</main>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	wait := chromedp.WithPollingTimeout(5 * time.Second)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`open-notes`)), chromedp.Poll[chromedp.Void](`typeof __gofastr.loadModule === 'function'`, wait))
	for _, name := range names {
		root := fmt.Sprintf(`document.querySelectorAll('[data-cui-widget=%q]').length`, name)
		var mounted, opens, closes, remaining int
		if err := chromedp.Do(ctx,
			chromedp.Click(chromedp.ID(`#open-`+name)),
			chromedp.Poll[chromedp.Void](root+` === 1`, wait),
			chromedp.Poll[chromedp.Void](fmt.Sprintf(`Object.prototype.hasOwnProperty.call(__gofastr._widgets, %q)`, name), wait),
			chromedptest.EvalInto(fmt.Sprintf(`(() => {
  const entry = __gofastr._widgets[%q];
  __gofastr.mountWidget(entry.cfg, document.querySelector('[data-cui-widget=%q]').outerHTML);
  return %s;
})()`, name, name, root), &mounted),
			chromedptest.EvalInto(fmt.Sprintf(`window.__opens.filter(name => name === %q).length`, name), &opens),
			chromedp.Click(chromedp.ID(`#close-`+name)),
			chromedp.Poll[chromedp.Void](root+` === 0`, wait),
			chromedptest.EvalInto(fmt.Sprintf(`window.__closes.filter(name => name === %q).length`, name), &closes),
			chromedptest.EvalInto(root, &remaining),
		); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if mounted != 1 {
			t.Errorf("%s: a second mount of the mounted widget left %d roots, want 1", name, mounted)
		}
		if opens != 1 {
			t.Errorf("%s: fui:widget-open fired %d times, want 1", name, opens)
		}
		if closes != 1 {
			t.Errorf("%s: fui:widget-close fired %d times, want 1", name, closes)
		}
		if remaining != 0 {
			t.Errorf("%s: %d roots left after close, want 0", name, remaining)
		}
	}
}

type widgetLifecycleSite struct {
	srv        *httptest.Server
	chromeHits *atomic.Int32
}

// startWidgetLifecycleServer wires two disjoint single-layout chains (/one/* under l:one, /two/* under l:two;.
func startWidgetLifecycleServer(t *testing.T) *widgetLifecycleSite {
	t.Helper()

	var chromeHits atomic.Int32
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `[
{"hidden":false,"cfg":{"name":"appwide-panel","chromePath":"/chrome/panel","stylePath":"/style.css"}},
{"hidden":true,"cfg":{"name":"appwide-drawer","chromePath":"/chrome/drawer","stylePath":"/style.css","backdrop":true,"closeOnEscape":true,"closeOnClick":true}}
]`)
	})
	mux.HandleFunc("/chrome/panel", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<div data-cui-widget="appwide-panel" id="panel-fetched">Fetched panel</div>`)
	})
	mux.HandleFunc("/chrome/drawer", func(w http.ResponseWriter, _ *http.Request) {
		chromeHits.Add(1)
		writeHTML(w, `<div data-cui-widget="appwide-drawer" id="drawer-root"><button data-cui-action="close">×</button>Drawer</div>`)
	})
	mux.HandleFunc("/style.css", func(w http.ResponseWriter, _ *http.Request) {
		writeCSS(w, "[hidden]{display:none}")
	})

	routes := `<script type="application/json" id="gofastr-routes">` +
		`[{"path":"/one/a","layouts":["l:one"]},{"path":"/one/b","layouts":["l:one"]},` +
		`{"path":"/two","layouts":["l:two"]},{"path":"/two/b","layouts":["l:two"]}]` +
		`</script>`
	header := `<header><a id="to-b" href="/one/b">B</a><a id="to-one-a" href="/one/a">OneA</a>` +
		`<a id="to-two" href="/two">Two</a><a id="to-two-b" href="/two/b">TwoB</a>` +
		`<button id="open-drawer" data-cui-open="appwide-drawer">Drawer</button></header>`
	events := `<script>
window.__wopens=[];window.__wcloses=[];
document.addEventListener('fui:widget-open',function(e){window.__wopens.push(e.detail);});
document.addEventListener('fui:widget-close',function(e){window.__wcloses.push(e.detail);});
</script>`
	onePage := func(screen string) string {
		return `<!doctype html><html><head><title>t</title>` + routes + `</head><body>` + events +
			`<div data-cui-layout="one" data-cui-layout-key="l:one">` + header +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:one"><h1 id="` + screen + `">` + screen + `</h1></main>` +
			`<div data-cui-widget="appwide-panel" id="panel-root">Panel SSR chrome</div>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	twoPage := func(screen string) string {
		return `<!doctype html><html><head><title>t</title>` + routes + `</head><body>` + events +
			`<div data-cui-layout="two" data-cui-layout-key="l:two">` + header +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:two"><h1 id="` + screen + `">` + screen + `</h1></main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	partial := func(w http.ResponseWriter, swap, screen string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", screen)
		w.Header().Set("X-Gofastr-Swap", swap)
		fmt.Fprint(w, `<h1 id="`+screen+`">`+screen+`</h1>`)
	}
	for path, screen := range map[string]string{"/one/a": "screen-one-a", "/one/b": "screen-one-b"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				partial(w, "l:one", screen)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, onePage(screen))
		})
	}
	for path, screen := range map[string]string{"/two": "screen-two", "/two/b": "screen-two-b"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				partial(w, "l:two", screen)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, twoPage(screen))
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &widgetLifecycleSite{srv: srv, chromeHits: &chromeHits}
}

var widgetPollOpts = chromedp.WithPollingTimeout(10 * time.Second)

// TestAppwideWidgetRootsSurviveShellSwap pins the DOM lifetime contract for app-wide widgets (#409):
func TestAppwideWidgetRootsSurviveShellSwap(t *testing.T) {
	chromedptest.Parallel(t)
	site := startWidgetLifecycleServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var panelHydrated map[string]any
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Navigate(site.srv.URL+"/one/a"),
		chromedp.WaitVisible(chromedp.ID(`screen-one-a`)),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr&&window.__gofastr._widgets&&window.__gofastr._widgets['appwide-panel'])`, widgetPollOpts),
		// The panel hydrated the SSR-inlined node in place (inside the
		// shell), and the open event names that exact element.
		chromedptest.EvalInto(`(function(){
var o=window.__wopens.filter(function(d){return d.name==='appwide-panel';});
var root=document.getElementById('panel-root');
return o.length===1&&o[0].root===root&&o[0].hydrated===true&&o[0].reinserted===false&&
  root.isConnected&&!!root.closest('[data-cui-layout-key]')?
  {ok:true,rootIsBodyChild:false}:o;})()`, &panelHydrated),
	)
	if ok, _ := panelHydrated["ok"].(bool); !ok {
		t.Errorf("panel hydrate/open event wrong on /one/a: %+v", panelHydrated)
	}

	// Open the drawer: fetched chrome, root on <body>.
	var drawerOpen bool
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Click(chromedp.ID(`open-drawer`)),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="appwide-drawer"]')`, widgetPollOpts),
		chromedptest.EvalInto(`(function(){
var o=window.__wopens.filter(function(d){return d.name==='appwide-drawer';});
var root=document.querySelector('[data-cui-widget="appwide-drawer"]');
return o.length===1&&o[0].root===root&&o[0].hydrated===false&&o[0].reinserted===false&&
  root.parentElement===document.body&&
  !!document.querySelector('[data-cui-backdrop="appwide-drawer"]');})()`, &drawerOpen),
	)
	if !drawerOpen {
		t.Error("drawer open event must carry the fetched [data-cui-widget] root appended to <body>")
	}
	if got := site.chromeHits.Load(); got != 1 {
		t.Errorf("drawer chrome fetches after first open = %d, want 1", got)
	}

	// In-chain navigation: the open drawer (modal) is closed and its
	// root dropped; the panel above the swap slot is untouched.
	var inChain map[string]any
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.WaitVisible(chromedp.ID(`screen-one-b`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`(function(){
var c=window.__wcloses.filter(function(d){return d.name==='appwide-drawer';});
var panelEvents=window.__wopens.filter(function(d){return d.name==='appwide-panel';});
var G=window.__gofastr;
return {
 drawerClosedEvent:c.length===1&&!!c[0].root,
 drawerGone:!document.querySelector('[data-cui-widget="appwide-drawer"]')&&
   !G._widgets['appwide-drawer'],
 backdropGone:!document.querySelector('[data-cui-backdrop="appwide-drawer"]'),
 panelUntouched:panelEvents.length===1&&document.getElementById('panel-root').isConnected&&
   !!document.getElementById('panel-root').closest('[data-cui-layout-key]'),
};})()`, &inChain),
	)
	for k, v := range inChain {
		if ok, _ := v.(bool); !ok {
			t.Errorf("in-chain nav /one/a -> /one/b: %s failed (state %+v)", k, inChain)
		}
	}

	// Reopen on /one/b: the navigate cleared the chrome cache, so this
	// re-fetches (the documented drawer lifetime) and fires open again.
	var reopened bool
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Click(chromedp.ID(`open-drawer`)),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="appwide-drawer"]')`, widgetPollOpts),
		chromedptest.EvalInto(`window.__wopens.filter(function(d){return d.name==='appwide-drawer';}).length===2`, &reopened),
	)
	if !reopened {
		t.Error("reopening the drawer after close must announce fui:widget-open again")
	}
	if got := site.chromeHits.Load(); got != 2 {
		t.Errorf("drawer chrome fetches after reopen = %d, want 2 (cache cleared on navigate)", got)
	}

	// Cross-chain navigation: whole-shell swap.
	var crossChain map[string]any
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Click(chromedp.ID(`to-two`)),
		chromedp.WaitVisible(chromedp.ID(`screen-two`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`(function(){
var re=window.__wopens.filter(function(d){return d.name==='appwide-panel'&&d.reinserted===true;});
var root=document.getElementById('panel-root');
return {
 panelAlive:root&&root.isConnected&&root.parentElement===document.body,
 panelReinserted:re.length===1&&re[0].root===root&&re[0].hydrated===true,
 drawerClosed:window.__wcloses.filter(function(d){return d.name==='appwide-drawer';}).length===2,
 drawerGone:!document.querySelector('[data-cui-widget="appwide-drawer"]'),
};})()`, &crossChain),
	)
	for k, v := range crossChain {
		if ok, _ := v.(bool); !ok {
			t.Errorf("cross-chain nav /one/b -> /two: %s failed (state %+v)", k, crossChain)
		}
	}

	// In-chain on the new chain: the reattached root sits on <body>,
	// outside the swapped slot, so it stays put with no new event.
	var settled bool
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Click(chromedp.ID(`to-two-b`)),
		chromedp.WaitVisible(chromedp.ID(`screen-two-b`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`(function(){
var n=window.__wopens.filter(function(d){return d.name==='appwide-panel';}).length;
var root=document.getElementById('panel-root');
return n===2&&root.isConnected&&root.parentElement===document.body;})()`, &settled),
	)
	if !settled {
		t.Error("reattached panel root must stay on <body> across in-chain swaps with no new open event")
	}
}

// TestSwappedSSRPanelMovesToFreshInline pins the other half of the lifetime contract: when the destination page.
func TestSwappedSSRPanelMovesToFreshInline(t *testing.T) {
	chromedptest.Parallel(t)
	site := startWidgetLifecycleServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var done map[string]any
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(site.srv.URL+"/one/a"), chromedp.WaitVisible(chromedp.ID(`screen-one-a`)), chromedp.Poll[chromedp.Void](`!!(window.__gofastr&&window.__gofastr._widgets&&window.__gofastr._widgets['appwide-panel'])`, widgetPollOpts), chromedp.Evaluate[chromedp.Void](`document.getElementById('panel-root').dataset.stamp='old'`), chromedp.Click(chromedp.ID(`to-two`)), chromedp.WaitVisible(chromedp.ID(`screen-two`)), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="appwide-panel"][data-stamp="old"]')&&document.querySelector('[data-cui-widget="appwide-panel"][data-stamp="old"]').parentElement===document.body`, widgetPollOpts), chromedp.Click(chromedp.ID(`to-one-a`)), chromedp.WaitVisible(chromedp.ID(`screen-one-a`)), chromedp.Poll[chromedp.Void](`(function(){
var G=window.__gofastr;
var reg=G._widgets&&G._widgets['appwide-panel'];
if(!reg||!reg.root||reg.root.dataset.stamp==='old')return false;
return reg.root.isConnected&&!!reg.root.closest('[data-cui-layout-key]')&&
  !document.querySelector('[data-cui-widget="appwide-panel"][data-stamp="old"]');})()`, widgetPollOpts), chromedptest.EvalInto(`(function(){
var old=document.querySelector('[data-cui-widget="appwide-panel"][data-stamp="old"]');
var G=window.__gofastr;
var reg=G._widgets['appwide-panel'];
var cl=window.__wcloses.filter(function(d){return d.name==='appwide-panel'&&d.root&&d.root.dataset.stamp==='old';});
var op=window.__wopens.filter(function(d){return d.name==='appwide-panel'&&d.root===reg.root;});
return {oldGone:!old, registrationMoved:reg.root.id==='panel-root',
 closeAnnounced:cl.length===1, openAnnounced:op.length===1&&op[0].hydrated===true&&op[0].reinserted===false};})()`, &done))
	for k, v := range done {
		if ok, _ := v.(bool); !ok {
			t.Errorf("return nav /two -> /one/a: %s failed (state %+v)", k, done)
		}
	}
}

// Pages for the data-cui-open anchor contract (R7, tracker round 2): #bell is an ANCHOR widget trigger — a real.
func openAnchorPage() string {
	return `<!doctype html><html><head><title>open-anchor</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/inbox"}]</script>
</head><body>
  <div style="display:flex"><span style="flex:1"></span>
    <a id="bell" href="/inbox" data-cui-open="notes" data-cui-popover-anchor="bottom">Notifications</a>
  </div>
  <main>home screen</main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`
}

func openAnchorServer(t *testing.T, spaFetches *atomic.Int32) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	// A minimal live widget catalog: one hidden popover-style widget
	// whose chrome and style the delegator will fetch on open.
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, `[{"cfg":{"name":"notes","closeOnEscape":true,
			"closeOnClick":true,"chromePath":"/chrome/notes","stylePath":"/style/notes.css"},
			"hidden":true}]`)
	})
	mux.HandleFunc("/chrome/notes", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<div class="cui-widget cui-pos-top-right" data-cui-widget="notes" role="dialog" aria-label="Notifications"><p id="note-body">a note</p></div>`)
	})
	mux.HandleFunc("/style/notes.css", func(w http.ResponseWriter, r *http.Request) {
		writeCSS(w, `.cui-widget { position: fixed; }
.cui-widget[data-cui-popover-side] { max-inline-size: 360px; background: #fff; }`)
	})
	// A right-to-left page with the trigger mid-line and a popover wider
	// than it, so start and left alignment land in different places.
	mux.HandleFunc("/rtl", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html dir="rtl"><head><title>rtl</title>
  <style>.cui-widget[data-cui-popover-side] { inline-size: 240px; }</style>
</head><body>
  <div style="display:flex;justify-content:center"><a id="bell" href="/inbox" data-cui-open="notes" data-cui-popover-anchor="bottom">Notifications</a></div>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	mux.HandleFunc("/", spaPartial(spaFetches, "inbox", "", `<p>inbox screen</p>`, openAnchorPage()))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestOpenAnchorClickOpensWidgetWithoutNavigating: an anchor carrying data-cui-open is a widget trigger, not a navigation.
func TestOpenAnchorClickOpensWidgetWithoutNavigating(t *testing.T) {
	chromedptest.Parallel(t)
	var fetches atomic.Int32
	srv := openAnchorServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var state string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__stamp = 'live'; window.__navs = 0;
			window.addEventListener('gofastr:navigate', () => window.__navs++);`), chromedp.Click(chromedp.ID(`bell`)), chromedp.Sleep(700*time.Millisecond), chromedptest.EvalInto(`(() => {
			const w = document.querySelector('[data-cui-widget="notes"]');
			const r = w.getBoundingClientRect();
			return JSON.stringify({
				url: location.pathname,
				navs: window.__navs,
				stamp: window.__stamp || '',
				open: !!w && !w.hasAttribute('hidden'),
				x: Math.round(r.x), w: Math.round(r.width), vw: innerWidth,
			});
		})()`, &state))
	t.Logf("state: %s", state)
	var got struct {
		URL   string `json:"url"`
		Navs  int    `json:"navs"`
		Stamp string `json:"stamp"`
		Open  bool   `json:"open"`
		X     int    `json:"x"`
		W     int    `json:"w"`
		VW    int    `json:"vw"`
	}
	if err := json.Unmarshal([]byte(state), &got); err != nil {
		t.Fatalf("state parse: %v (%s)", err, state)
	}
	if got.URL != "/" {
		t.Errorf("a data-cui-open click navigated to %q — the URL must not change", got.URL)
	}
	if got.Stamp != "live" {
		t.Errorf("the document reloaded (stamp wiped) — the click became a hard navigation")
	}
	if got.Navs != 0 {
		t.Errorf("gofastr:navigate fired %d time(s) — the router must stand down for widget triggers", got.Navs)
	}
	if n := fetches.Load(); n != 0 {
		t.Errorf("the router fetched the href partial %d time(s) — a widget trigger is not a navigation", n)
	}
	if !got.Open {
		t.Fatal("the widget did not open — the trigger must still work as a widget trigger")
	}
	// The anchored placement must reflect the APPLIED stylesheet: with max-inline-size 360px in /style/notes.css, a.
	if got.W > got.VW-16 {
		t.Errorf("popover width %d on a %d viewport — measured before its stylesheet applied", got.W, got.VW)
	}
	if got.X <= 8 {
		t.Errorf("popover pinned to the left margin (x=%d) — the stylesheet race is back", got.X)
	}
	if got.X < 0 || got.X+got.W > got.VW {
		t.Errorf("popover box [%d,%d] escapes the %d viewport", got.X, got.X+got.W, got.VW)
	}
}

// On a right-to-left page a popover below its trigger lines up with
// the trigger's right edge, the start of the line, not its left.
func TestAnchoredPopoverAlignsToStartInRTL(t *testing.T) {
	chromedptest.Parallel(t)
	var fetches atomic.Int32
	srv := openAnchorServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var edges []int
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/rtl"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`bell`)), chromedp.Sleep(700*time.Millisecond), chromedptest.EvalInto(`(() => {
			const w = document.querySelector('[data-cui-widget="notes"]').getBoundingClientRect();
			const b = document.getElementById('bell').getBoundingClientRect();
			return [Math.round(w.right), Math.round(b.right), Math.round(w.left), Math.round(b.left)];
		})()`, &edges))
	if len(edges) != 4 {
		t.Fatalf("edges = %v", edges)
	}
	if d := edges[0] - edges[1]; d < -1 || d > 1 {
		t.Errorf("popover right %d, trigger right %d: an RTL popover lines up with the trigger's start (right) edge; lefts %d, %d",
			edges[0], edges[1], edges[2], edges[3])
	}
}

// The mirror of TestStaleChromeSkipsNextPage: a widget opened WHILE a navigation is already in flight belongs to the.
func TestOpenDuringNavigationSurvivesCommit(t *testing.T) {
	chromedptest.Parallel(t)
	t.Run("chrome held", func(t *testing.T) { midNavOpenCase(t, "/chrome/late", false) })
	t.Run("widgetlinks held", func(t *testing.T) { midNavOpenCase(t, "/__gofastr/runtime/widgetlinks.js", false) })
	t.Run("modal lands before commit", func(t *testing.T) { midNavOpenCase(t, "", true) })
}

// midNavOpenCase starts a navigation to /b and holds its answer, opens the widget with the request at held hanging.
func midNavOpenCase(t *testing.T, held string, modal bool) {
	g := newMidNavGates(t)
	srv := midNavServer(t, held, modal, g)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var mounted bool
	var search, who string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr._widgetCatalog && window.__gofastr._widgetCatalog.late)`, chromedp.WithPollingTimeout(10*time.Second)),
		// A script click, not chromedp.Click: no hover, so no prefetch
		// answers /b around the held navigation request.
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-b').click(); true`),
		// The navigation is in flight: the URL moved, the DOM did not.
		chromedp.Poll[chromedp.Void](`location.pathname === '/b' && !!document.getElementById('screen-a')`, chromedp.WithPollingTimeout(10*time.Second)),
		// Not awaited: the request at held hangs until freeOpen.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('late', {pushUrl: true, params: {who: 'fresh'}}); true`),
		midNavAwaitOpenHeld(held, modal, g.reached),
		// The commit's catalog re-fetch ends with gofastr:widgets-synced for /b, right after its deep-link sync: the one.
		chromedp.Evaluate[chromedp.Void](`window.__synced = new Promise((done) => {
			addEventListener('gofastr:widgets-synced', function on(e) {
				if (e.detail.path !== '/b') return;
				removeEventListener('gofastr:widgets-synced', on);
				done(!!window.__gofastr._widgets.late);
			});
		}); true`),
		chromedp.Func(func(context.Context, *chromedp.Target) error { g.freeNav(); return nil }),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		midNavSyncKeepsWidget(held),
		chromedp.Func(func(context.Context, *chromedp.Target) error { g.freeOpen(); return nil }),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.late && String(window.__gofastr.getSignal('who') ?? '') === 'fresh'`,
			chromedp.WithPollingTimeout(5*time.Second)),
		// Read the outcome only once the commit's catalog re-fetch has
		// synced deep links: the one sync that could close the widget.
		chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
			var kept bool
			return awaitSynced(c, &kept)
		}),
		// And for the open's own deep-link write, the last step it takes.
		midNavAwaitDeepLink(),
	); err != nil {
		_ = chromedp.Do(ctx,
			chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="late"]') && !!window.__gofastr._widgets.late`, &mounted),
			chromedptest.EvalInto(`location.search`, &search),
			chromedptest.EvalInto(`String(window.__gofastr.getSignal('who') ?? '')`, &who))
		t.Fatalf("an open issued during the navigation to /b was dropped when /b committed "+
			"(mounted=%v search=%q who=%q): %v", mounted, search, who, err)
	}
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="late"]') && !!window.__gofastr._widgets.late`, &mounted),
		chromedptest.EvalInto(`location.pathname + location.search`, &search),
	)
	if !mounted {
		t.Errorf("the widget opened during the navigation to /b is not open on /b after it committed")
	}
	if search != "/b?panel=late&who=fresh" {
		t.Errorf("URL = %q, want the open's deep link on the page it opened on (/b?panel=late&who=fresh)", search)
	}
}

// midNavGates holds the navigation to /b and the open's request until the test frees each; reached closes when the.
type midNavGates struct {
	nav, open, reached             chan struct{}
	freeNav, freeOpen, markReached func()
}

func newMidNavGates(t *testing.T) *midNavGates {
	t.Helper()
	gate := func() (chan struct{}, func()) {
		ch := make(chan struct{})
		var once sync.Once
		free := func() { once.Do(func() { close(ch) }) }
		t.Cleanup(free)
		return ch, free
	}
	g := &midNavGates{}
	g.nav, g.freeNav = gate()
	g.open, g.freeOpen = gate()
	g.reached, g.markReached = gate()
	return g
}

// hold waits for ch to close, reporting false when the request ends
// first; holding the open marks it reached.
func (g *midNavGates) hold(r *http.Request, ch chan struct{}) bool {
	if ch == g.open {
		g.markReached()
	}
	select {
	case <-ch:
		return true
	case <-r.Context().Done():
		return false
	}
}

// page serves path showing screen, holding a navigation to /b.
func (g *midNavGates) page(path, screen, routes string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body := `<h1 id="` + screen + `">` + screen + `</h1><a id="to-b" href="/b">B</a>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			if path == "/b" && !g.hold(r, g.nav) {
				return
			}
			w.Header().Set("X-Gofastr-Partial", "true")
			fmt.Fprint(w, body)
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+routes+`</head><body>`+
			`<main role="main" tabindex="-1">`+body+`</main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	}
}

// midNavServer serves /a, /b and the late widget, holding the request
// at held for the open; modal gives the widget a backdrop.
func midNavServer(t *testing.T, held string, modal bool, g *midNavGates) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		backdrop := ""
		if modal {
			backdrop = `"backdrop":true,"stylePath":"/style.css",`
		}
		fmt.Fprint(w, `[{"hidden":true,"cfg":{"name":"late",`+backdrop+`"chromePath":"/chrome/late","deepLinkKey":"panel","deepLinkValue":"late","deepLinkParams":["who"]}}]`)
	})
	mux.HandleFunc("/chrome/late", func(w http.ResponseWriter, r *http.Request) {
		if held == r.URL.Path && !g.hold(r, g.open) {
			return
		}
		writeHTML(w, `<div class="cui-widget" data-cui-widget="late" role="dialog" aria-label="late">late</div>`)
	})
	mux.HandleFunc("/__gofastr/runtime/widgetlinks.js", func(w http.ResponseWriter, r *http.Request) {
		if held == r.URL.Path && !g.hold(r, g.open) {
			return
		}
		src, _ := Module("widgetlinks")
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, src)
	})
	routes := `<script type="application/json" id="gofastr-routes">[{"path":"/a"},{"path":"/b"}]</script>`
	for path, screen := range map[string]string{"/a": "screen-a", "/b": "screen-b"} {
		mux.HandleFunc(path, g.page(path, screen, routes))
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// midNavAwaitOpenHeld waits, as a step of chromedp.Do, for the modal's
// chrome and deep link, or else for the open to reach the held request.
func midNavAwaitOpenHeld(held string, modal bool, reached <-chan struct{}) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
		if modal {
			// The modal's chrome and deep link land while /b is held.
			return chromedp.Do(c, chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.late && location.search !== ''`,
				chromedp.WithPollingTimeout(5*time.Second)))
		}
		select {
		case <-reached:
			return nil
		case <-time.After(5 * time.Second):
			return fmt.Errorf("the open never reached the held request %s", held)
		}
	})
}

// midNavSyncKeepsWidget checks, as a step of chromedp.Do, when held is the widgetlinks module, that the post-commit.
func midNavSyncKeepsWidget(held string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
		if held != "/__gofastr/runtime/widgetlinks.js" {
			return nil
		}
		// The widget mounted while /b was held (only widgetlinks.js is), so the commit's catalog re-fetch syncs deep links.
		var kept bool
		if err := awaitSynced(c, &kept); err != nil {
			return err
		}
		if !kept || !hasLate(c) {
			return fmt.Errorf("the post-commit deep-link sync closed the widget whose open was still writing its deep link")
		}
		return nil
	})
}

// midNavAwaitDeepLink waits, as a step of chromedp.Do, for the open's
// own deep-link write, the last step it takes.
func midNavAwaitDeepLink() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
		err := chromedp.Do(c, chromedp.Poll[chromedp.Void](`location.pathname + location.search === '/b?panel=late&who=fresh'`,
			chromedp.WithPollingTimeout(5*time.Second)))
		if err != nil {
			return fmt.Errorf("the open never wrote its deep link on /b: %w", err)
		}
		return nil
	})
}

// awaitSynced waits, at most 5 s, for the gofastr:widgets-synced the
// page's window.__synced promise is listening for.
func awaitSynced(c context.Context, kept *bool) error {
	c, cancel := context.WithTimeout(c, 5*time.Second)
	defer cancel()
	if err := chromedp.Do(c, chromedptest.EvalInto(`window.__synced`, kept, chromedp.EvalAwaitPromise)); err != nil {
		return fmt.Errorf("no gofastr:widgets-synced for /b after the commit: %w", err)
	}
	return nil
}

// hasLate reports whether the widget is open now.
func hasLate(c context.Context) bool {
	var open bool
	return chromedp.Do(c, chromedptest.EvalInto(`!!window.__gofastr._widgets.late`, &open)) == nil && open
}

// An SSR-inlined widget is hydrated in place and re-hidden on close, so every reopen mounts the same root.
func TestHydratedWidgetReopenWiresOnce(t *testing.T) {
	chromedptest.Parallel(t)
	testHydratedWidgetReopen(t, "")
}

func testHydratedWidgetReopen(t *testing.T, statePath string) {
	t.Helper()

	var posts atomic.Int64
	catalog := `[{"hidden":true,"cfg":{"name":"dlg","position":"center","backdrop":false,` +
		`"closeOnEscape":false,"closeOnClick":false,"stylePath":"/style.css","chromePath":"/chrome/dlg"}}]`
	if statePath != "" {
		catalog = strings.Replace(catalog, `"name":"dlg"`, fmt.Sprintf(`"name":"dlg","statePath":%q`, statePath), 1)
	}
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		src, ok := Module(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, catalog)
	})
	mux.HandleFunc("/style.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
	})
	mux.HandleFunc("/act", func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>reopen</title>
<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>
</head><body><main><button id="open" data-cui-open="dlg">Open</button></main>
<div class="cui-widget" data-cui-widget="dlg" role="dialog" hidden>
<button type="button" id="act" data-cui-rpc="/act">Act</button>
<button type="button" id="close" data-cui-action="close">Close</button>
</div>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	shown := `!document.querySelector('[data-cui-widget="dlg"]').hidden`
	hidden := `document.querySelector('[data-cui-widget="dlg"]')?.hidden === true`
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var rootLeft bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`open`)), chromedp.Poll[chromedp.Void](`typeof __gofastr.loadModule === 'function'`), chromedp.Click(chromedp.ID(`open`)), chromedp.Poll[chromedp.Void](shown, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Click(chromedp.ID(`close`)), chromedp.Poll[chromedp.Void](hidden, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Click(chromedp.ID(`open`)), chromedp.Poll[chromedp.Void](shown, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Click(chromedp.ID(`act`)), chromedp.Sleep(500*time.Millisecond), chromedp.Click(chromedp.ID(`close`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(hidden, &rootLeft))
	if n := posts.Load(); n != 1 {
		t.Errorf("one click on the reopened dialog sent %d requests, want 1", n)
	}
	if !rootLeft {
		t.Error("second close removed the SSR root instead of re-hiding it")
	}
}

// A signal control inside a widget root did nothing: the document delegate skipped widget roots and the widget's own.
func TestSignalControlsWorkInWidget(t *testing.T) {
	chromedptest.Parallel(t)

	var posts atomic.Int64
	catalog := `[{"hidden":true,"cfg":{"name":"dlg","position":"center","backdrop":false,` +
		`"closeOnEscape":false,"closeOnClick":false,"stylePath":"/style.css","chromePath":"/chrome/dlg"}}]`
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		src, ok := Module(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, catalog)
	})
	mux.HandleFunc("/style.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
	})
	mux.HandleFunc("/act", func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>signals</title>
<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>
</head><body><main><button id="open" data-cui-open="dlg">Open</button></main>
<div class="cui-widget" data-cui-widget="dlg" role="dialog" hidden>
<span id="count" data-cui-signal="n">0</span>
<button type="button" id="inc" data-cui-signal-inc="n">Inc</button>
<button type="button" id="set" data-cui-signal-set="tab:2">Tab 2</button>
<button type="button" id="toggle" data-cui-signal-toggle="on">Toggle</button>
<button type="button" id="both" data-cui-signal-set="tab:3" data-cui-rpc="/act">Both</button>
<button type="button" id="act" data-cui-rpc="/act">Act</button>
</div>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	shown := `!document.querySelector('[data-cui-widget="dlg"]').hidden`
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var count, tab string
	var on bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`open`)), chromedp.Poll[chromedp.Void](`typeof __gofastr.loadModule === 'function'`), chromedp.Click(chromedp.ID(`open`)), chromedp.Poll[chromedp.Void](shown, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Click(chromedp.ID(`inc`)), chromedp.Click(chromedp.ID(`inc`)), chromedp.Click(chromedp.ID(`set`)), chromedp.Click(chromedp.ID(`toggle`)), chromedp.Sleep(200*time.Millisecond), chromedptest.Into(&count, chromedp.Text(chromedp.ID(`count`))), chromedptest.EvalInto(`String(__gofastr.getSignal('tab'))`, &tab), chromedptest.EvalInto(`__gofastr.getSignal('on') === true`, &on))
	if count != "2" {
		t.Errorf("two inc clicks in a widget left the bound count at %q, want 2", count)
	}
	if tab != "2" {
		t.Errorf("a signal-set click in a widget left tab = %q, want 2", tab)
	}
	if !on {
		t.Error("a signal-toggle click in a widget did not flip the signal")
	}

	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`both`)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('tab'))`, &tab))
	if tab != "3" {
		t.Errorf("a signal-and-rpc node in a widget left tab = %q, want 3", tab)
	}
	if n := posts.Load(); n != 0 {
		t.Errorf("a signal-and-rpc node in a widget sent %d requests, want 0 (the signal wins)", n)
	}

	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`act`)), chromedp.Poll[chromedp.Void](`true`), chromedp.Sleep(400*time.Millisecond))
	if n := posts.Load(); n != 1 {
		t.Errorf("an rpc button in a widget sent %d requests, want 1", n)
	}
}

// An RPC control inside SSR-inlined widget chrome works before the widget catalog mounts that chrome.
func TestSSRWidgetRPCWorksBeforeMount(t *testing.T) {
	chromedptest.Parallel(t)

	var hits atomic.Int32
	release := make(chan struct{})
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		writeJSON(w, `[{"hidden":false,"cfg":{"name":"panel","stylePath":"/panel.css"}}]`)
	})
	mux.HandleFunc("/panel.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
	})
	mux.HandleFunc("/act", func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		writeJSON(w, `{}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>ssr widget</title></head><body><main>home</main>
<div class="cui-widget" data-cui-widget="panel"><input type="button" id="act" data-cui-rpc="/act" value="Act"></div>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`act`)), chromedp.Click(chromedp.ID(`act`)), chromedp.Sleep(800*time.Millisecond))
	if n := hits.Load(); n != 1 {
		t.Fatalf("a click on unmounted SSR widget chrome sent %d requests, want 1", n)
	}
	close(release)
	chromedptest.MustDof(t, ctx, "after mount", chromedp.Poll[chromedp.Void](`!!(window.__gofastr._widgets.panel && window.__gofastr._widgets.panel.root)`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`act`)), chromedp.Sleep(800*time.Millisecond))
	if n := hits.Load(); n != 2 {
		t.Fatalf("after the widget mounted, one more click left %d requests in total, want 2 (one per click)", n)
	}
	// A dismissed hydrated root keeps its node (hidden) but loses its
	// listener: shown again by anything but a mount, the bridge serves it.
	chromedptest.MustDof(t, ctx, "after dismiss", chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('panel'); document.querySelector('[data-cui-widget="panel"]').removeAttribute('hidden'); true`), chromedp.Click(chromedp.ID(`act`)), chromedp.Sleep(800*time.Millisecond))
	if n := hits.Load(); n != 3 {
		t.Fatalf("a click on a dismissed root left %d requests in total, want 3", n)
	}
}

// A widget opened on /a whose chrome is still loading when the reader navigates to /b must not open on /b.
func TestStaleChromeSkipsNextPage(t *testing.T) {
	chromedptest.Parallel(t)
	t.Run("chrome held", func(t *testing.T) { staleOpenCase(t, "/chrome/late") })
	t.Run("modal stylesheet held", func(t *testing.T) { staleOpenCase(t, "/late.css") })
	t.Run("widgetlinks held", func(t *testing.T) { staleOpenCase(t, "/__gofastr/runtime/widgetlinks.js") })
}

func staleWidgetServer(t *testing.T, held string, release <-chan struct{}) *httptest.Server {

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	var modalConfig string
	if held == "/late.css" {
		modalConfig = `"backdrop":true,"stylePath":"/late.css",`
	}
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `[{"hidden":true,"cfg":{`+modalConfig+`"name":"late","chromePath":"/chrome/late","deepLinkKey":"panel","deepLinkValue":"late","deepLinkParams":["who"]}}]`)
	})
	hold := func(r *http.Request) bool {
		if r.URL.Path != held {
			return true
		}
		select {
		case <-release:
			return true
		case <-r.Context().Done():
			return false
		}
	}
	mux.HandleFunc("/late.css", func(w http.ResponseWriter, r *http.Request) {
		if hold(r) {
			w.Header().Set("Content-Type", "text/css")
		}
	})
	mux.HandleFunc("/chrome/late", func(w http.ResponseWriter, r *http.Request) {
		if !hold(r) {
			return
		}
		writeHTML(w, `<div class="cui-widget" data-cui-widget="late" role="dialog" aria-label="late">late</div>`)
	})
	mux.HandleFunc("/__gofastr/runtime/widgetlinks.js", func(w http.ResponseWriter, r *http.Request) {
		if !hold(r) {
			return
		}
		src, _ := Module("widgetlinks")
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, src)
	})
	serveTwoScreens(mux, "/b")
	return httptest.NewServer(mux)
}

// staleOpenCase opens the widget on /a with the request at held hanging,
// navigates to /b, then lets the request finish.
func staleOpenCase(t *testing.T, held string) {
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	srv := staleWidgetServer(t, held, release)
	t.Cleanup(srv.Close)
	t.Cleanup(free)
	waitForRequest := chromedp.Sleep(300 * time.Millisecond)
	if held == "/late.css" {
		waitForRequest = chromedp.Poll[chromedp.Void](`document.querySelector('link[data-cui-style="late"]') && performance.getEntriesByName(location.origin + '/chrome/late').length > 0`)
	}

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var openedEarly, mounted bool
	var search, who string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Poll[chromedp.Void](`!!(window.__gofastr._widgetCatalog && window.__gofastr._widgetCatalog.late)`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('late', {pushUrl: true, params: {who: 'stale'}}); true`), waitForRequest, chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="late"]')`, &openedEarly), chromedp.Click(chromedp.ID(`to-b`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Func(func(context.Context, *chromedp.Target) error { free(); return nil }), chromedp.Sleep(800*time.Millisecond), chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="late"]') || !!window.__gofastr._widgets.late`, &mounted), chromedptest.EvalInto(`location.search`, &search), chromedptest.EvalInto(`String(window.__gofastr.getSignal('who') ?? '')`, &who))
	if held == "/chrome/late" || held == "/late.css" {
		if openedEarly {
			t.Errorf("widget mounted before %s was ready", held)
		}
		if mounted {
			t.Errorf("widget opened on /a mounted on /b after %s arrived late", held)
		}
	}
	if who != "" {
		t.Errorf("signal who = %q on /b, want unset (the stale open applied its deep-link params)", who)
	}
	if search != "" {
		t.Errorf("location.search = %q on /b, want empty (the stale open pushed its deep link)", search)
	}
}

// serveTwoScreens registers the pages /a and /b on mux: each is a full document on a plain load and its body alone.
func serveTwoScreens(mux *http.ServeMux, toB string) {
	routes := `<script type="application/json" id="gofastr-routes">[{"path":"/a"},{"path":"/b"}]</script>`
	for path, screen := range map[string]string{"/a": "screen-a", "/b": "screen-b"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			body := `<h1 id="` + screen + `">` + screen + `</h1><a id="to-b" href="` + toB + `">B</a>`
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				fmt.Fprint(w, body)
				return
			}
			fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+routes+`</head><body>`+
				`<main role="main" tabindex="-1">`+body+`</main>`+
				`<script src="/__gofastr/runtime.js"></script></body></html>`)
		})
	}
}

func TestWidgetLifecycleUpdatesTriggerARIA(t *testing.T) {
	chromedptest.Parallel(t)
	site := startWidgetLifecycleServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(site.srv.URL+"/one/a"), chromedp.Click(chromedp.ID(`open-drawer`)), chromedp.Poll[chromedp.Void](`document.getElementById('open-drawer').getAttribute('aria-expanded') === 'true' && document.getElementById('open-drawer').getAttribute('aria-controls') === 'drawer-root'`, widgetPollOpts), chromedp.Click(`[data-cui-widget="appwide-drawer"] [data-cui-action="close"]`), chromedp.Poll[chromedp.Void](`document.getElementById('open-drawer').getAttribute('aria-expanded') === 'false'`, widgetPollOpts))
}

// When the widgets module fails to load at boot, the catalog boot path must settle and stop.
func TestWidgetsLoadFailureStopsBoot(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		name    string
		compose func() (string, error)
		catalog string
	}{
		{"live", RuntimeJS, "/__gofastr/widgets"},
		{"static", StaticJS, "/__gofastr/widgets.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js, err := tc.compose()
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
				writeJS(w, js)
			})
			mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
				// Every demand module fails, the widgets module included.
				http.Error(w, "down", http.StatusBadGateway)
			})
			mux.HandleFunc(tc.catalog, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, `[{"cfg":{"name":"w"},"hidden":true}]`)
			})
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				writeHTML(w, `<!doctype html><html><head><title>boot</title>
  <script>
    window.__zeroTimers = 0;
    var realST = window.setTimeout;
    window.setTimeout = function (f, d) { if (!d) window.__zeroTimers++; return realST.apply(window, arguments); };
  </script></head><body>
  <main role="main"><span id="ready">ready</span></main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)

			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDof(t, ctx, "chromedp",
				chromedp.Navigate(srv.URL+"/"),
				chromedp.WaitVisible(chromedp.ID(`ready`)),
			)
			time.Sleep(1500 * time.Millisecond)
			var before, after int
			chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`window.__zeroTimers`, &before))
			time.Sleep(1000 * time.Millisecond)
			chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`window.__zeroTimers`, &after))
			if after-before > 5 {
				t.Fatalf("%d zero-delay timers armed in one idle second after the widgets module failed to load, want the boot path stopped", after-before)
			}
			// The catalog is data, not module code: it is kept even when the module failed, so openWidget's own retry of the.
			var kept bool
			chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`!!(window.__gofastr._widgetCatalog && window.__gofastr._widgetCatalog.w)`, &kept))
			if !kept {
				t.Fatal("widget catalog dropped when the widgets module failed to load; a later openWidget finds nothing")
			}
		})
	}
}
