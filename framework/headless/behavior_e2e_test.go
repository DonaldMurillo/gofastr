package headless

// Browser coverage for the behaviour module: the kernel loads it on a
// marker and not without one, each behaviour does to the rendered
// markup what its component's doc comment promises, and markup that
// arrives after load is armed by the kernel's insertion scan. The
// harness mirrors core-ui/runtime/behavior_e2e_test.go: an httptest
// server that serves the real runtime.js, the module the way the host
// does, and one page per test whose body is the rendered component at
// the nil Classes. The real registration is used, never
// registry.IsolateForTest: these tests exist to prove the registration
// itself serves.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// A page whose DOM carries a marker fetches the module exactly once,
// and a page without one never does. The second half is the waste the
// marker contract exists to prevent: bytes and a binding pass spent on
// markup that cannot use them.
func TestE2E_ModuleLoadsOnAMarkerOnly(t *testing.T) {
	b := startBehaviorServer(t,
		string(Password(PasswordProps{Name: "token", ID: "token"}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the password marker never loaded the module")
	}
	if n := b.hits.Load(); n != 1 {
		t.Fatalf("headless.js fetched %d times for one marker, want exactly 1", n)
	}

	bare := startBehaviorServer(t, string(Badge(BadgeProps{Label: "running"}, nil)))
	ctx2 := behaviorPage(t, bare)
	if !pollTrue(ctx2, bootSettledExpr) {
		t.Fatal("the page never finished booting")
	}
	// A late fetch would land in this bounded window; none may.
	for range 5 {
		if n := bare.hits.Load(); n != 0 {
			t.Fatalf("a page with no marker fetched headless.js %d times: a marker is matching markup it cannot bind", n)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestE2E_HydrationLeavesGETFormsToHost(t *testing.T) {
	ctx := behaviorBrowserCtx(t)
	mux := http.NewServeMux()
	mux.Handle("GET /__gofastr/", widget.HydrationHandler())
	mux.HandleFunc("GET /search", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "Results for ", r.URL.Query().Get("q"))
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><body><form data-cui-spa action="/search" method="get">
			<input name="q" value="red hat"><button>Find</button></form>`, widget.HydrationTag())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"))
	mustPoll(t, ctx, bootSettledExpr, "runtime never started")
	mustEval(t, ctx, `document.querySelector('button').click()`)
	mustPoll(t, ctx, `location.pathname === '/search' && document.body.textContent === 'Results for red hat'`, "host did not receive the native query")
}

func TestE2E_HydrationRPCNavigation(t *testing.T) {
	ctx := behaviorBrowserCtx(t)
	mux := http.NewServeMux()
	mux.Handle("GET /__gofastr/", widget.HydrationHandler())
	mux.HandleFunc("POST /save", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><body><button data-cui-rpc="/save" data-cui-rpc-method="POST" data-cui-rpc-navigate="/saved">Save</button>`, widget.HydrationTag())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"))
	mustPoll(t, ctx, bootSettledExpr, "runtime never started")
	mustEval(t, ctx, `window.addEventListener('gofastr:requestnavigate', e => {
		e.preventDefault();
		window.hostNavigation = e.detail;
	})`)
	mustEval(t, ctx, `window.__gofastr.navigate('https://example.invalid/other')`)
	if evalBool(t, ctx, `!!window.hostNavigation`) {
		t.Fatal("passed an off-origin destination to the host")
	}
	mustEval(t, ctx, `document.querySelector('button').click()`)
	mustPoll(t, ctx, `window.hostNavigation?.href === location.origin + '/saved' && window.hostNavigation.force && location.pathname === '/'`, "RPC did not hand the destination to the host router")
}

func TestE2E_RuntimeHandlerHydratesInsertedTabs(t *testing.T) {
	t.Run("full", func(t *testing.T) {
		checkInsertedTabs(t, widget.RuntimeHandler(), widget.RuntimeTag())
	})
	t.Run("hydration", checkHydrationBundleBehavior)
	t.Run("in-flight-second-insertion", checkInFlightSecondTabInsertion)
	t.Run("startup-transport-loadModule", checkStartupTransportLoadModule)
}

func checkHydrationBundleBehavior(t *testing.T) {
	ctx := checkInsertedTabs(t, widget.HydrationHandler(), widget.HydrationTag())
	mustEval(t, ctx, `(() => {
		const btn = document.createElement('button');
		btn.setAttribute('data-cui-toast', JSON.stringify({ title: 'Saved it' }));
		document.body.appendChild(btn);
		btn.click();
	})()`)
	mustPoll(t, ctx, `document.querySelector('[data-cui-toast-fallback]')?.textContent.includes('Saved it')`, "toast click lost without widget discovery")
	if evalBool(t, ctx, `!!window.__gofastr.invalidate || !!document.__fuiOpenDispatch`) {
		t.Fatal("hydration took over navigation or widget dispatch")
	}
	if evalBool(t, ctx, `performance.getEntriesByType('resource').some(e => ['/__gofastr/widgets','/__gofastr/runtime/activelink.js'].includes(new URL(e.name).pathname))`) {
		t.Fatal("hydration requested the widget catalog or active links")
	}
	// A node added and removed in the same mutation batch is not scanned.
	mustEval(t, ctx, `(() => {
		const el = document.createElement('div');
		el.setAttribute('data-cui-poll', '/never');
		document.body.appendChild(el);
		el.remove();
		setTimeout(() => { window.__batchSettled = true; }, 50);
	})()`)
	mustPoll(t, ctx, `window.__batchSettled === true`, "mutation batch never settled")
	if evalBool(t, ctx, `performance.getEntriesByType('resource').some(e => new URL(e.name).pathname === '/__gofastr/runtime/poll.js')`) {
		t.Fatal("a node added and removed in the same batch triggered a module load")
	}
}

func checkInFlightSecondTabInsertion(t *testing.T) {
	ctx := behaviorBrowserCtx(t)
	var hits atomic.Int32
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	releaseModule := sync.OnceFunc(func() { close(release) })
	base := widget.HydrationHandler()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__gofastr/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/runtime/headless-tabs.js" && hits.Add(1) == 1 {
			started <- struct{}{}
			<-release
		}
		base.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><body><main id="area"></main>`, widget.HydrationTag())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(releaseModule)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, bootSettledExpr, "runtime never started")
	mustEval(t, ctx, `window.__tabClicks = 0;
		document.querySelector('main').addEventListener('click', (e) => {
			if (e.target.closest?.('[role="tab"]')) window.__tabClicks++;
		});`)
	mustEval(t, ctx, fmt.Sprintf(`document.querySelector('main').insertAdjacentHTML('beforeend', %q)`, tabsStrip("first", "A", "B", "C")))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first tabs insertion never requested headless-tabs.js")
	}
	mustEval(t, ctx, fmt.Sprintf(`document.querySelector('main').insertAdjacentHTML('beforeend', %q)`, tabsStrip("second", "A", "B", "C")))
	releaseModule()
	mustPoll(t, ctx, modLoadedExpr(TabsBehaviorName), "tabs module never loaded")
	for i, name := range []string{"first", "second"} {
		mustFocus(t, ctx, "#"+name+"-tab-0")
		dispatchKey(t, ctx, "", "ArrowRight")
		mustPoll(t, ctx, fmt.Sprintf(`document.activeElement.matches('#%s-tab-1[aria-selected="true"]') &&
			document.querySelector('#%s-panel-0').hasAttribute('hidden') &&
			!document.querySelector('#%s-panel-1').hasAttribute('hidden')`, name, name, name), "tabs did not hydrate after concurrent insertion")
		if got := evalInt(t, ctx, `window.__tabClicks`); got != i+1 {
			t.Fatalf("after %s ArrowRight got %d tab clicks, want %d", name, got, i+1)
		}
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("concurrent insertions sent %d headless-tabs.js requests, want 1", n)
	}
}

func checkStartupTransportLoadModule(t *testing.T) {
	ctx := behaviorBrowserCtx(t)
	mux := http.NewServeMux()
	mux.Handle("GET /__gofastr/", widget.RuntimeHandler())
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><body><script>
			window.__gofastr_transport = function(input, init) {
				if (!window.__earlyLoad) {
					window.__earlyLoad = window.__gofastr.loadModule('headless-tabs').then(() => 'ok', (e) => String(e));
				}
				return fetch(input, init);
			};
		</script>`, widget.RuntimeTag())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, `!!window.__earlyLoad`, "startup transport never ran")
	mustEval(t, ctx, `window.__earlyLoad.then(v => { window.__earlyResult = v; })`)
	mustPoll(t, ctx, `window.__earlyResult === 'ok' && `+modLoadedExpr(TabsBehaviorName), "loadModule during startup transport failed")
}

func TestE2E_HydrationRoot(t *testing.T) {
	host := string(tabsStrip("host", "A", "B")) + `
		<button id="outside" data-cui-signal-set="count:9">Host</button>
		<output id="foreign" data-cui-signal="count">untouched</output>
		<script>window.__gofastr_behaviors = {poll:{s:['[data-cui-poll]']}}</script>`
	inside := `<button id="increment" data-cui-signal-inc="count">Add</button>
		<output id="count" data-cui-signal="count">0</output>
		<div id="emptyslot" data-cui-signal="slot">filled</div><div data-cui-poll></div>`
	ctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("area"), host, inside)
	checkTabInsertions(t, ctx)
	mustFocus(t, ctx, "#host-tab-0")
	dispatchKey(t, ctx, "", "ArrowRight")
	if !evalBool(t, ctx, `document.activeElement.id === 'host-tab-0' && document.querySelector('#host-tab-0').getAttribute('aria-selected') === 'true'`) {
		t.Error("host tabs reacted to the hydration root's keyboard handler")
	}
	mustEval(t, ctx, `document.querySelector('#increment').click(); document.querySelector('#outside').click()`)
	if !evalBool(t, ctx, `document.querySelector('#count').textContent === '1' && document.querySelector('#foreign').textContent === 'untouched'`) {
		t.Error("signal click or update crossed the hydration root")
	}
	// Emptying a signal element inside a scoped container rescans it.
	mustEval(t, ctx, `(() => {
		window.__emptyRescanned = false;
		const orig = window.__gofastr._moduleScanners['headless-tabs'];
		window.__gofastr._moduleScanners['headless-tabs'] = (r) => {
			if (r && r.id === 'emptyslot') window.__emptyRescanned = true;
			if (orig) orig(r);
		};
		window.__gofastr.setSignal('slot', '');
	})()`)
	mustPoll(t, ctx, `window.__emptyRescanned === true`, "scoped container did not rescan an emptied signal element")
	// Explicit loads are checked before the module cache and refuse out-of-scope, prototype and traversal names.
	mustEval(t, ctx, `(() => {
		window.__gofastr.loadedModules.poll = true;
		Promise.all(['poll', 'toString', '../evil'].map((n) =>
			window.__gofastr.loadModule(n).then(() => false, () => true)
		)).then((res) => { window.__refusals = res; });
	})()`)
	mustPoll(t, ctx, `Array.isArray(window.__refusals) && window.__refusals.length === 3 && window.__refusals.every(Boolean)`, "explicit loads bypassed scoped allowlist or pre-cache check")
	if evalBool(t, ctx, `performance.getEntriesByType('resource').some(e => new URL(e.name).pathname === '/__gofastr/runtime/poll.js')`) {
		t.Error("document-wide module loaded inside the root")
	}

	t.Run("seeded-counter", func(t *testing.T) {
		seedHost := `<script id="gofastr-signals" type="application/json">{"count":7}</script>`
		seedInside := `<button id="inc" data-cui-signal-inc="count">Add</button><output id="val" data-cui-signal="count">7</output>`
		sctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("area"), seedHost, seedInside)
		mustPoll(t, sctx, bootSettledExpr, "runtime never started")
		mustEval(t, sctx, `document.querySelector('#inc').click()`)
		mustPoll(t, sctx, `document.querySelector('#val').textContent === '8'`, "seeded counter in scoped container did not increment from 7 to 8")
	})

	t.Run("filled-while-detached", func(t *testing.T) {
		dctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("area"), "", "")
		mustPoll(t, dctx, bootSettledExpr, "runtime never started")
		mustEval(t, dctx, fmt.Sprintf(`(() => {
			const area = document.querySelector('#area');
			area.remove();
			area.insertAdjacentHTML('beforeend', %q);
			document.body.appendChild(area);
		})()`, tabsStrip("detached", "A", "B", "C")))
		mustPoll(t, dctx, modLoadedExpr(TabsBehaviorName), "tabs inserted while container was detached never hydrated")
		mustFocus(t, dctx, "#detached-tab-0")
		dispatchKey(t, dctx, "", "ArrowRight")
		mustPoll(t, dctx, `document.activeElement.matches('#detached-tab-1[aria-selected="true"]') &&
			document.querySelector('#detached-panel-0').hasAttribute('hidden') &&
			!document.querySelector('#detached-panel-1').hasAttribute('hidden')`, "detached container tabs did not switch panels")
	})
}

func TestE2E_HydrationRootIsTheTabStrip(t *testing.T) {
	strip := strings.Replace(string(tabsStrip("profile", "A", "B")), "<div", `<div id="strip"`, 1)
	ctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("strip"), "", strip)
	mustPoll(t, ctx, modLoadedExpr(TabsBehaviorName), "root tab strip never hydrated")
	mustFocus(t, ctx, "#profile-tab-0")
	dispatchKey(t, ctx, "", "ArrowRight")
	mustPoll(t, ctx, `document.querySelector('#strip').dataset.active === '1' &&
		document.querySelector('#profile-panel-0').hasAttribute('hidden') &&
		!document.querySelector('#profile-panel-1').hasAttribute('hidden')`, "root signal did not switch the visible panel")
}

func TestE2E_HydrationRootNumbers(t *testing.T) {
	const output = `<output id="total" data-cui-signal="amount" data-cui-signal-mode="number"></output>`
	const host = `<output id="foreign" data-cui-signal="amount" data-cui-signal-mode="number">host</output>`
	ctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("area"), host, "")
	mustPoll(t, ctx, bootSettledExpr, "runtime never started")
	if evalBool(t, ctx, modLoadedExpr(NumbersBehaviorName)) {
		t.Fatal("host binding loaded the numbers module")
	}
	mustEval(t, ctx, `document.documentElement.lang = 'de'; window.__gofastr.setSignal('amount', 4821);
		document.querySelector('#area').insertAdjacentHTML('beforeend', '`+output+`')`)
	mustPoll(t, ctx, `document.querySelector('#total').textContent === '4.821'`, "late binding missed the existing signal or inherited language")
	mustEval(t, ctx, `document.querySelector('#area').lang = 'en'; window.__gofastr.setSignal('amount', 4822)`)
	mustPoll(t, ctx, `document.querySelector('#total').textContent === '4,822'`, "signal update missed the root language")
	if !evalBool(t, ctx, `document.querySelector('#foreign').textContent === 'host'`) {
		t.Error("number formatting escaped the hydration root")
	}

	ctx = hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("total"), host, output)
	mustPoll(t, ctx, modLoadedExpr(NumbersBehaviorName), "root binding did not load the numbers module")
	mustEval(t, ctx, `document.documentElement.lang = 'de'; window.__gofastr.setSignal('amount', 4823)`)
	mustPoll(t, ctx, `document.querySelector('#total').textContent === '4.823'`, "root binding missed the update")
}

func TestE2E_HydrationRootWhen(t *testing.T) {
	const host = `<input id="foreign" form="settings" name="plan" value="pro">
		<section id="host" data-hui-when="other" data-hui-when-value="yes"><input id="untouched"></section>`
	region := ConditionalField(ConditionalFieldProps{When: "plan", Value: "pro", ID: "details"}, nil,
		Input(InputProps{Name: "detail", ID: "detail"}, nil))
	ctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("settings"), host,
		`<form id="settings">`+string(region)+`</form>`)
	const hidden = `document.querySelector('#details').hidden && document.querySelector('#detail').disabled`
	const visible = `!document.querySelector('#details').hidden && !document.querySelector('#detail').disabled`
	mustPoll(t, ctx, modLoadedExpr(WhenBehaviorName), "conditional field did not hydrate")
	mustPoll(t, ctx, hidden, "external form member drove the condition")
	mustEval(t, ctx, `const outer = document.querySelector('#area');
		outer.dataset.huiWhen = 'other'; outer.dataset.huiWhenValue = 'yes'; outer.hidden = true;
		document.querySelector('#settings').insertAdjacentHTML('afterbegin', '<input id="plan" name="plan" value="pro">')`)
	mustPoll(t, ctx, visible, "late control did not reveal the field inside the root")
	mustEval(t, ctx, `document.querySelector('#plan').value = 'free';
		document.querySelector('#foreign').dispatchEvent(new Event('input', {bubbles:true}))`)
	if !evalBool(t, ctx, visible) {
		t.Error("host input triggered conditional fields inside the root")
	}
	mustEval(t, ctx, `document.querySelector('#plan').dispatchEvent(new Event('change', {bubbles:true}))`)
	mustPoll(t, ctx, hidden, "change did not disable the field")
	mustEval(t, ctx, `document.querySelector('#settings').reset()`)
	mustPoll(t, ctx, visible, "reset did not restore the field")
	if !evalBool(t, ctx, `!document.querySelector('#host').hidden && !document.querySelector('#untouched').disabled && document.querySelector('#area').hidden`) {
		t.Error("conditional fields changed a host region")
	}
}

func TestE2E_HydrationRootControls(t *testing.T) {
	host := string(Counter(CounterProps{Signal: "qty", Label: "Host", Value: 91}, nil)) +
		`<div><input id="outside" type="number" value="6"><button id="step" data-hui-number-input-increment data-hui-number-input-for="outside"></button></div>`
	ctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("area"), host, "")
	mustPoll(t, ctx, bootSettledExpr, "runtime never started")
	if evalBool(t, ctx, modLoadedExpr(ControlsBehaviorName)) {
		t.Fatal("an outside control loaded the module")
	}
	controls := Counter(CounterProps{Signal: "qty", Label: "Inside", Value: 4}, nil) +
		Slider(SliderProps{Name: "cpu", Label: "CPU", Value: 40, ShowValue: true}, nil)
	mustEval(t, ctx, fmt.Sprintf(`document.querySelector('#area').insertAdjacentHTML('beforeend', %q)`, controls))
	mustPoll(t, ctx, `window.__gofastr.getSignal('qty') === 4`, "inserted counter missed its seed")
	mustEval(t, ctx, `document.querySelector('#area [data-cui-signal-inc="qty"]').click();
		document.querySelector('#step').click();
		const slider = document.querySelector('#cpu');
		slider.value = 70; slider.dispatchEvent(new Event('input', {bubbles:true}))`)
	mustPoll(t, ctx, `document.querySelector('#area [data-cui-signal]').textContent === '5' &&
		document.querySelector('[data-hui-slider-output]').textContent === '70'`, "controls inside the root did not update")
	if !evalBool(t, ctx, `document.querySelector('[data-cui-signal]').textContent === '91' && document.querySelector('#outside').value === '6'`) {
		t.Error("controls changed host values")
	}
}

func TestE2E_HydrationRootControlAncestors(t *testing.T) {
	const inside = `<div data-hui-slider><output data-hui-slider-output>host</output>
		<input type="number" id="n" value="3">
		<div id="step" data-hui-number-input-decrement data-hui-number-input-for="n">
		<input type="range" id="range" value="5"></div></div>`
	ctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("step"), "", inside)
	mustPoll(t, ctx, modLoadedExpr(ControlsBehaviorName), "root marker did not load controls")
	mustEval(t, ctx, `document.querySelector('#step').click();
		document.querySelector('#range').dispatchEvent(new Event('input', {bubbles:true}))`)
	if !evalBool(t, ctx, `document.querySelector('#n').value === '3' && document.querySelector('output').textContent === 'host'`) {
		t.Error("a control resolved a row or slider outside its root")
	}
}

func TestE2E_HydrationRootCopy(t *testing.T) {
	const host = `<span id="outside">host</span><button id="foreign" data-hui-copy data-hui-copy-target="code">Copy</button>`
	const inside = `<pre id="code">inside</pre><button id="local" data-hui-copy data-hui-copy-target="code">Copy</button>
		<button id="escape" data-hui-copy data-hui-copy-target="outside">Copy</button>`
	ctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("area"), host, inside)
	mustPoll(t, ctx, modLoadedExpr(CopyBehaviorName), "copy did not hydrate")
	mustEval(t, ctx, `window.copies = []; Object.defineProperty(navigator, 'clipboard', {value:{
		writeText(text) { copies.push(text); return Promise.resolve(); }
	}});
	for (const id of ['foreign','escape','local']) document.getElementById(id).click()`)
	mustPoll(t, ctx, `document.getElementById('local').dataset.huiCopyState === 'done'`, "copy did not finish")
	if !evalBool(t, ctx, `JSON.stringify(copies) === '["inside"]'`) {
		t.Error("copy read a host target or handled a host click")
	}
}

func TestE2E_HydrationRootValidity(t *testing.T) {
	const host = `<input form="signup" id="external" required><form id="other"><div data-hui-validation-live><ul></ul></div></form>`
	const body = `<div data-hui-field><label for="email">Email</label><input id="email" required></div>`
	summary := ValidationSummary(ValidationSummaryProps{ID: "errors", Live: true}, nil)
	ctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor("signup"), host,
		`<form id="signup">`+string(summary)+body+`</form>`)
	mustPoll(t, ctx, modLoadedExpr(ValidityBehaviorName), "validation did not hydrate")
	mustEval(t, ctx, `document.querySelector('#signup').checkValidity();
		document.querySelector('#email').checkValidity();
		setTimeout(() => { window.checked = true }, 0)`)
	mustPoll(t, ctx, `window.checked === true`, "scripted validity checks did not settle")
	if !evalBool(t, ctx, `document.querySelector('#errors').hidden &&
		!document.querySelector('#email').hasAttribute('aria-invalid') && document.activeElement.id !== 'errors'`) {
		t.Error("scripted checks marked an untouched field or focused the summary")
	}
	mustEval(t, ctx, `document.querySelector('#signup').requestSubmit()`)
	mustPoll(t, ctx, `!!document.querySelector('#errors a[href="#email"]')`, "local invalid field missing from summary")
	if !evalBool(t, ctx, `!document.querySelector('#errors a[href="#external"]') &&
		!document.querySelector('#external').hasAttribute('aria-invalid') &&
		!document.querySelector('#other').noValidate && !document.querySelector('#signup').noValidate`) {
		t.Error("scoped validation changed native form validation or included a host field")
	}
}

func TestE2E_HydrationRootHostRPC(t *testing.T) {
	ctx := behaviorBrowserCtx(t)
	mux := http.NewServeMux()
	mux.Handle("GET /__gofastr/", widget.HydrationHandler())
	mux.HandleFunc("GET /fragment", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<section data-cui-comp="host"><div data-island="plans">`, tabsStrip("plans", "Basic", "Plus"), `</div></section>`)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><body>
			<script>window.__gofastr_catalog = {host:{stylePath:'/host.css'}}</script>
			<aside data-cui-signal="result" data-cui-signal-mode="html">host</aside>
			<main id="area" data-cui-signal="result" data-cui-signal-mode="html"></main>`,
			widget.HydrationTagFor("area"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, bootSettledExpr, "runtime never started")
	mustEval(t, ctx, `void window.__gofastr.fetch('/fragment', {mode:'same-origin',redirect:'error'})
		.then(r => r.text()).then(html => window.__gofastr.setSignal('result', html))`)
	mustPoll(t, ctx, modLoadedExpr(TabsBehaviorName), "returned island did not hydrate")
	mustFocus(t, ctx, "#plans-tab-0")
	dispatchKey(t, ctx, "", "ArrowRight")
	mustPoll(t, ctx, `document.activeElement.id === 'plans-tab-1'`, "tabs in the response stayed inert")
	if !evalBool(t, ctx, `document.querySelector('aside').textContent === 'host' &&
		!document.querySelector('link[data-cui-style="host"]') &&
		!performance.getEntriesByType('resource').some(e => new URL(e.name).pathname === '/host.css')`) {
		t.Error("HTML signal wrote outside the root or consulted the host widget catalog")
	}
}

func TestE2E_HydrationRootMissingOrAmbiguous(t *testing.T) {
	for id, host := range map[string]string{"missing": "", "area": `<aside id="area"></aside>`} {
		t.Run(id, func(t *testing.T) {
			ctx := hydrationPage(t, widget.HydrationHandler(), widget.HydrationTagFor(id), host, "")
			if evalBool(t, ctx, `!!window.__gofastr`) {
				t.Fatal("missing or ambiguous root started a document runtime")
			}
		})
	}
}

func checkInsertedTabs(t *testing.T, handler http.Handler, tag string) context.Context {
	t.Helper()
	ctx := hydrationPage(t, handler, tag, "", "")
	checkTabInsertions(t, ctx)
	return ctx
}

func hydrationPage(t *testing.T, handler http.Handler, tag, host, inside string) context.Context {
	t.Helper()
	ctx := behaviorBrowserCtx(t)
	mux := http.NewServeMux()
	mux.Handle("GET /__gofastr/", handler)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><body>`, host, `<main id="area">`, inside, `</main><script>function loadPage(){}</script>`, tag)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/legacy"))
	return ctx
}

func checkTabInsertions(t *testing.T, ctx context.Context) {
	t.Helper()
	mustPoll(t, ctx, bootSettledExpr, "runtime never started")
	const requests = `performance.getEntriesByType('resource').filter(e => new URL(e.name).pathname === '/__gofastr/runtime/headless-tabs.js').length`
	if evalInt(t, ctx, requests) != 0 {
		t.Fatal("tabs module fetched before any tabs appeared in the hydration scope")
	}
	mustEval(t, ctx, `window.__tabClicks = 0;
		document.querySelector('main').addEventListener('click', (e) => {
			if (e.target.closest?.('[role="tab"]')) window.__tabClicks++;
		});`)
	for i, name := range []string{"first", "second"} {
		mustEval(t, ctx, fmt.Sprintf(`document.querySelector('main').insertAdjacentHTML('beforeend', %q)`, tabsStrip(name, "A", "B", "C")))
		mustPoll(t, ctx, modLoadedExpr(TabsBehaviorName), "tabs module never loaded")
		mustFocus(t, ctx, "#"+name+"-tab-0")
		dispatchKey(t, ctx, "", "ArrowRight")
		mustPoll(t, ctx, fmt.Sprintf(`document.activeElement.matches('#%s-tab-1[aria-selected="true"]') &&
			document.querySelector('#%s-panel-0').hasAttribute('hidden') &&
			!document.querySelector('#%s-panel-1').hasAttribute('hidden')`, name, name, name), "tabs did not hydrate or switch panels")
		if got := evalInt(t, ctx, `window.__tabClicks`); got != i+1 {
			t.Fatalf("after %s ArrowRight got %d tab clicks, want %d", name, got, i+1)
		}
		if n := evalInt(t, ctx, requests); n != 1 {
			t.Fatalf("after %s insertion got %d tabs module requests, want 1", name, n)
		}
	}
}

// The reveal button is a toggle button (the APG pattern): it retypes
// the input, flips aria-pressed, keeps focus and the caret, and swaps
// back, while its name and its visible word stay put. It used to swap
// both to "Hide password" / "Hide", so a screen reader heard "Hide
// password, pressed" — the state said twice.
func TestE2E_RevealTogglesWithAStableName(t *testing.T) {
	b := startBehaviorServer(t,
		string(Password(PasswordProps{Name: "token", ID: "token"}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	chromedptest.MustDof(t, ctx, "typing into the password", chromedp.SendKeys(chromedp.CSS(`[data-hui-affix-input]`), "hunter2"))

	var state struct {
		Type    string `json:"type"`
		Pressed string `json:"pressed"`
		Label   string `json:"label"`
		Text    string `json:"text"`
		Focused bool   `json:"focused"`
		At      int    `json:"at"`
		Len     int    `json:"len"`
	}
	probe := func() {
		t.Helper()
		chromedptest.MustDof(t, ctx, "reading the control's state", chromedptest.EvalInto(`(() => {
			const input = document.querySelector('[data-hui-affix-input]');
			const btn = document.querySelector('[data-hui-reveal]');
			return {
				type: input.type,
				pressed: btn.getAttribute('aria-pressed'),
				label: btn.getAttribute('aria-label'),
				text: btn.textContent,
				focused: document.activeElement === input,
				at: input.selectionStart === null ? -1 : input.selectionStart,
				len: input.value.length,
			};
		})()`, &state))
	}

	chromedptest.MustDof(t, ctx, "clicking reveal", chromedp.Click(chromedp.CSS(`[data-hui-reveal]`)))
	probe()
	if state.Type != "text" || state.Pressed != "" {
		t.Fatalf("after the first click: type=%q aria-pressed=%q, want text and empty", state.Type, state.Pressed)
	}
	if state.Label != "Hide password" || state.Text != "Hide" {
		t.Fatalf("after the first click: aria-label=%q text=%q, want Hide password and Hide", state.Label, state.Text)
	}
	if !state.Focused || state.At != state.Len || state.Len != 7 {
		t.Fatalf("after the first click: focused=%v caret=%d len=%d, want focus at the end of 7 characters", state.Focused, state.At, state.Len)
	}

	chromedptest.MustDof(t, ctx, "clicking reveal again", chromedp.Click(chromedp.CSS(`[data-hui-reveal]`)))
	probe()
	if state.Type != "password" || state.Pressed != "" {
		t.Fatalf("after the second click: type=%q aria-pressed=%q, want password and empty", state.Type, state.Pressed)
	}
	if state.Label != "Show password" || state.Text != "Show" {
		t.Fatalf("after the second click: aria-label=%q text=%q, want Show password and Show", state.Label, state.Text)
	}
}

// The swatch and the hex text stay one value, in both directions, and
// a value the picker cannot show is marked rather than rewritten.
func TestE2E_ColorSyncsBothWays(t *testing.T) {
	b := startBehaviorServer(t,
		string(Color(ColorProps{Name: "accent", ID: "accent", Value: "#10b981"}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}

	var state struct {
		Swatch  string `json:"swatch"`
		Text    string `json:"text"`
		Invalid bool   `json:"invalid"`
	}
	probe := func() {
		t.Helper()
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
			const shell = document.querySelector('[data-hui-color]');
			return {
				swatch: shell.querySelector('[data-hui-affix-swatch]').value,
				text: shell.querySelector('[data-hui-affix-input]').value,
				invalid: shell.hasAttribute('data-invalid'),
			};
		})()`, &state)); err != nil {
			t.Fatalf("reading the colour control: %v", err)
		}
	}

	// Real typing into the hex field, replacing what was selected.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-color] [data-hui-affix-input]').select()`),
		chromedp.SendKeys(chromedp.CSS(`[data-hui-color] [data-hui-affix-input]`), "#abc"),
	); err != nil {
		t.Fatalf("typing a short hex: %v", err)
	}
	probe()
	if state.Swatch != "#aabbcc" {
		t.Fatalf("typing #abc set the swatch to %q, want the expanded #aabbcc", state.Swatch)
	}
	if state.Invalid {
		t.Fatal("a parseable hex left data-invalid on the shell")
	}

	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-color] [data-hui-affix-input]').select()`),
		chromedp.SendKeys(chromedp.CSS(`[data-hui-color] [data-hui-affix-input]`), "var(--x)"),
	); err != nil {
		t.Fatalf("typing a token reference: %v", err)
	}
	probe()
	if !state.Invalid {
		t.Fatal("an unparseable non-empty value did not mark the shell data-invalid")
	}
	if state.Text != "var(--x)" {
		t.Fatalf("the unparseable value was rewritten to %q; it must stay verbatim", state.Text)
	}

	// From the swatch: there is no way to type into a colour picker, so
	// its input event is dispatched the way the picker itself fires it.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const swatch = document.querySelector('[data-hui-affix-swatch]');
		swatch.value = '#00ff00';
		swatch.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)); err != nil {
		t.Fatalf("picking a colour: %v", err)
	}
	probe()
	if state.Text != "#00FF00" {
		t.Fatalf("picking #00ff00 wrote %q to the text, want the uppercase #00FF00", state.Text)
	}
	if state.Invalid {
		t.Fatal("a pickable colour left data-invalid on the shell")
	}
}

// A conditional region hides with its controls disabled, shows with
// exactly those re-enabled, and a control the page disabled itself is
// left alone throughout.
func TestE2E_WhenHidesDisablesAndRestores(t *testing.T) {
	region := ConditionalField(ConditionalFieldProps{When: "mode", Value: "custom"}, nil,
		Input(InputProps{Name: "detail", ID: "detail"}, nil),
		`<button type="button" id="pageoff" disabled>stays off</button>`,
	)
	sel := Select(SelectProps{Name: "mode", ID: "mode", Options: []Option{
		{Value: "auto", Label: "Auto"}, {Value: "custom", Label: "Custom"},
	}, Selected: "auto"}, nil)
	b := startBehaviorServer(t, string(Form(FormProps{Action: "/x"}, nil, sel, region)))
	ctx := behaviorPage(t, b)

	var state struct {
		Hidden    bool `json:"hidden"`
		InputOff  bool `json:"inputOff"`
		InputMark bool `json:"inputMark"`
		PageOff   bool `json:"pageOff"`
		PageMark  bool `json:"pageMark"`
	}
	probe := func() {
		t.Helper()
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
			const region = document.querySelector('[data-hui-when]');
			const input = document.getElementById('detail');
			const page = document.getElementById('pageoff');
			return {
				hidden: region.hidden,
				inputOff: input.disabled,
				inputMark: input.hasAttribute('data-hui-when-off'),
				pageOff: page.disabled,
				pageMark: page.hasAttribute('data-hui-when-off'),
			};
		})()`, &state)); err != nil {
			t.Fatalf("reading the region: %v", err)
		}
	}

	// The select ships on "auto", so the region must arrive hidden by
	// the arrival pass.
	if !pollTrue(ctx, `document.querySelector('[data-hui-when]').hidden`) {
		t.Fatal("the region was never hidden for the unwatched value")
	}
	probe()
	if !state.Hidden || !state.InputOff || !state.InputMark {
		t.Fatalf("hidden: region.hidden=%v input.disabled=%v marked=%v, want hidden, disabled and marked", state.Hidden, state.InputOff, state.InputMark)
	}
	if !state.PageOff || state.PageMark {
		t.Fatalf("the page's own disabled button was touched: disabled=%v marked=%v, want disabled and unmarked", state.PageOff, state.PageMark)
	}

	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const sel = document.querySelector('[name=mode]');
		sel.value = 'custom';
		sel.dispatchEvent(new Event('change', {bubbles: true}));
	})()`)); err != nil {
		t.Fatalf("changing the watched select: %v", err)
	}
	if !pollTrue(ctx, `!document.querySelector('[data-hui-when]').hidden`) {
		t.Fatal("the region was never shown for the watched value")
	}
	probe()
	if state.Hidden || state.InputOff || state.InputMark {
		t.Fatalf("shown: region.hidden=%v input.disabled=%v marked=%v, want shown, enabled and unmarked", state.Hidden, state.InputOff, state.InputMark)
	}
	if !state.PageOff || state.PageMark {
		t.Fatalf("showing the region touched the page's disabled button: disabled=%v marked=%v", state.PageOff, state.PageMark)
	}
}

// A failed submit moves focus to the summary once per form element: a
// swap that brings a NEW form with the same errors focuses its summary
// (the reader submitted again), and a second scan over the same
// element does not steal focus back after the reader tabbed away.
func TestE2E_FormErrorsFocusTheSummaryOnce(t *testing.T) {
	summary := ValidationSummary(ValidationSummaryProps{
		ID: "f-errors", Errors: []FieldError{{For: "f-name", Message: "Name is required."}},
	}, nil)
	form := Form(FormProps{Action: "/x", Errors: summary}, nil,
		Input(InputProps{Name: "name", ID: "f-name"}, nil))
	// A second form with errors on the same page: only the first
	// summary is focused, and the second is marked in the same pass,
	// so a later scan does not hand it the focus from wherever the
	// reader has moved to.
	second := Form(FormProps{Action: "/y", ID: "second", Errors: ValidationSummary(ValidationSummaryProps{
		ID: "g-errors", Errors: []FieldError{{For: "g-name", Message: "Name is required."}},
	}, nil)}, nil, Input(InputProps{Name: "name", ID: "g-name"}, nil))
	b := startBehaviorServer(t, `<div id="host">`+string(form)+`</div>`+string(second))
	ctx := behaviorPage(t, b)
	const focused = `document.activeElement === document.querySelector('[role="alert"][tabindex="-1"]')`
	if !pollTrue(ctx, focused) {
		t.Fatal("the summary never received focus after load")
	}
	var later string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		document.activeElement.blur();
		window.__gofastr._moduleScanners.headless(document);
		return document.activeElement.tagName;
	})()`, &later)); err != nil {
		t.Fatalf("rescanning with a second form: %v", err)
	}
	if later != "BODY" {
		t.Fatalf("a later scan moved focus to %s: the second form was left unmarked by the first pass", later)
	}

	// Replace the form: same errors, new element. Focus must move to
	// the new summary exactly once.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const host = document.getElementById('host');
		host.innerHTML = host.innerHTML;
	})()`)); err != nil {
		t.Fatalf("swapping the form: %v", err)
	}
	if !pollTrue(ctx, focused) {
		t.Fatal("a new form with the same errors never focused its summary")
	}

	// Blur, then hand the same document to the scanner the way the
	// kernel does after a navigation: the once-guard must hold.
	var active string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		document.activeElement.blur();
		window.__gofastr._moduleScanners.headless(document);
		return document.activeElement.tagName;
	})()`, &active)); err != nil {
		t.Fatalf("rescanning: %v", err)
	}
	if active != "BODY" {
		t.Fatalf("a second scan over the same form moved focus to %s; the once-guard failed", active)
	}
}

// Choosing files lists their names and says the sentence with the
// count and the joined names, from the words the component rendered.
func TestE2E_DropListsFilesAndSaysHowMany(t *testing.T) {
	b := startBehaviorServer(t, string(FileUpload(FileUploadProps{
		Name: "backup", ID: "backup", Multiple: true,
		Label: "Drag archives here, or ", CTA: "choose files",
		Hint: "Text files", Accept: ".txt, text/csv, text/markdown",
	}, nil))+string(FileUpload(FileUploadProps{
		Name: "single", ID: "single",
		Label: "Drag one archive here, or ", CTA: "choose a file",
	}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}

	var state struct {
		Items  []string `json:"items"`
		Status string   `json:"status"`
		Count  int      `json:"count"`
	}
	probe := func() {
		t.Helper()
		chromedptest.MustDof(t, ctx, "reading the drop zone", chromedptest.EvalInto(`(() => {
			const root = document.querySelector('[data-hui-drop]');
			return {
				items: [...root.querySelectorAll('[data-hui-drop-list] li')].map((li) => li.textContent),
				status: root.querySelector('[data-hui-drop-status]').textContent,
				count: document.getElementById('backup').files.length,
			};
		})()`, &state))
	}

	chromedptest.MustDof(t, ctx, "choosing two files", chromedp.Evaluate[chromedp.Void](`(() => {
		const dt = new DataTransfer();
		dt.items.add(new File(['a'], 'one.txt', {type: 'text/plain'}));
		dt.items.add(new File(['b'], 'two.txt', {type: 'text/plain'}));
		const input = document.getElementById('backup');
		input.files = dt.files;
		input.dispatchEvent(new Event('change', {bubbles: true}));
	})()`))
	probe()
	if len(state.Items) != 2 || state.Items[0] != "one.txt" || state.Items[1] != "two.txt" {
		t.Fatalf("two files listed %v, want one.txt and two.txt", state.Items)
	}
	if want := "2 files selected: one.txt, two.txt."; state.Status != want {
		t.Fatalf("the many sentence was %q, want %q", state.Status, want)
	}

	chromedptest.MustDof(t, ctx, "choosing one file", chromedp.Evaluate[chromedp.Void](`(() => {
		const dt = new DataTransfer();
		dt.items.add(new File(['a'], 'solo.csv', {type: 'text/csv'}));
		const input = document.getElementById('backup');
		input.files = dt.files;
		input.dispatchEvent(new Event('change', {bubbles: true}));
	})()`))
	probe()
	if len(state.Items) != 1 || state.Items[0] != "solo.csv" {
		t.Fatalf("one file listed %v, want solo.csv", state.Items)
	}
	if want := "solo.csv selected."; state.Status != want {
		t.Fatalf("the one sentence was %q, want %q", state.Status, want)
	}

	// A drop on the zone assigns the files and repaints the list, the
	// path a reader who never opens the picker takes.
	chromedptest.MustDof(t, ctx, "dropping on the zone", chromedp.Evaluate[chromedp.Void](`(() => {
		const dt = new DataTransfer();
		dt.items.add(new File(['x'], 'dropped.md', {type: 'text/markdown'}));
		dt.items.add(new File(['y'], 'second.md', {type: 'text/markdown'}));
		document.querySelector('[data-hui-drop]')
			.dispatchEvent(new DragEvent('drop', {bubbles: true, dataTransfer: dt}));
	})()`))
	probe()
	if state.Count != 2 {
		t.Fatalf("the drop left %d files on the input, want 2", state.Count)
	}
	if len(state.Items) != 2 || state.Items[0] != "dropped.md" || state.Items[1] != "second.md" {
		t.Fatalf("the drop listed %v, want dropped.md and second.md", state.Items)
	}
	if want := "2 files selected: dropped.md, second.md."; state.Status != want {
		t.Fatalf("after the drop the sentence was %q, want %q", state.Status, want)
	}
	// A zone whose input takes one file keeps one from a drop of two,
	// the rule the picker already applies.
	var single struct {
		Count  int    `json:"count"`
		Status string `json:"status"`
	}
	chromedptest.MustDof(t, ctx, "dropping two files on a single-file zone", chromedptest.EvalInto(`(() => {
		const dt = new DataTransfer();
		dt.items.add(new File(['x'], 'first.md', {type: 'text/markdown'}));
		dt.items.add(new File(['y'], 'extra.md', {type: 'text/markdown'}));
		const root = document.querySelector('[data-hui-drop-input="single"]');
		root.dispatchEvent(new DragEvent('drop', {bubbles: true, dataTransfer: dt}));
		return {
			count: document.getElementById('single').files.length,
			status: root.querySelector('[data-hui-drop-status]').textContent,
		};
	})()`, &single))
	if single.Count != 1 || single.Status != "first.md selected." {
		t.Fatalf("a single-file zone took %d files and said %q, want one file and its sentence", single.Count, single.Status)
	}
}

// A file over the limit is refused beside the picker and leaves the
// input; the next pick takes the refusal away, and Remove empties it.
// Until one of them happens the form does not go out without the file.
func TestE2E_DropRefusesALargeFileAndTakesOneBack(t *testing.T) {
	b := startBehaviorServer(t, `<form id="f" onsubmit="event.preventDefault(); window.__sent = (window.__sent || 0) + 1"><div data-hui-field>`+string(FileUpload(FileUploadProps{
		Name: "backup", ID: "backup", Label: "Drag an archive here, or ", CTA: "choose a file", MaxMB: 1, Clearable: true,
	}, nil))+`</div><button>Send</button></form>`)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	pick := func(name string, size int) string {
		t.Helper()
		var got string
		chromedptest.MustDof(t, ctx, "choosing "+name, chromedptest.EvalInto(fmt.Sprintf(`(() => {
			const dt = new DataTransfer(), input = document.getElementById('backup');
			if (%[2]d) { dt.items.add(new File([new Uint8Array(%[2]d)], %[1]q)); input.files = dt.files; input.dispatchEvent(new Event('change', {bubbles: true})); }
			else document.querySelector('[data-hui-drop-clear]').click();
			const err = document.querySelector('[data-hui-field] > [data-hui-field-error]');
			window.__sent = 0;
			document.getElementById('f').requestSubmit();
			return [input.files.length, document.querySelector('[data-hui-drop-clear]').hidden, err ? err.textContent : '', window.__sent].join('|');
		})()`, name, size), &got))
		return got
	}
	for _, step := range []struct {
		name string
		size int
		want string
	}{
		{"big.zip", 3<<20 - 5, "0|false|big.zip is 3 MB, which is too large. Choose a smaller file.|0"},
		{"small.zip", 100, "1|false||1"},
		{"", 0, "0|true||1"},
		{"big.zip", 3<<20 - 5, "0|false|big.zip is 3 MB, which is too large. Choose a smaller file.|0"},
		{"", 0, "0|true||1"},
	} {
		if got := pick(step.name, step.size); got != step.want {
			t.Errorf("after %q: %q, want %q", step.name, got, step.want)
		}
	}
}

// A file chosen before the module loads is checked as it arrives, and a
// refusal tells the page's other change listeners the field is empty.
func TestE2E_LateUploadCheckAnnouncesTheEmptyField(t *testing.T) {
	b := startBehaviorServer(t, `<div data-hui-field>`+string(FileUpload(FileUploadProps{
		Name: "backup", ID: "backup", Label: "Drag an archive here", Accept: ".zip", Clearable: true,
	}, nil))+`</div><script>{
		const dt = new DataTransfer(), input = document.getElementById('backup');
		dt.items.add(new File(['a'], 'notes.txt', {type: 'text/plain'}));
		input.files = dt.files;
		document.addEventListener('change', e => { window.__heard = e.target.files.length; });
	}</script>`)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr+` && !!window.__gofastr.loadedModules['headless-upload']`) {
		t.Fatal("the modules never loaded")
	}
	got := evalString(t, ctx, `[document.getElementById('backup').files.length, window.__heard,
		document.querySelectorAll('[data-hui-drop-error]').length, document.querySelector('[data-hui-drop-list]').children.length].join('|')`)
	if got != "0|0|1|0" {
		t.Errorf("files|files other listeners saw|errors|names = %s, want 0|0|1|0", got)
	}
}

// Every refused file holds its form back, not only the first one's: a
// field with no Remove button cannot, and the next one still does.
func TestE2E_EveryRefusedFileHoldsTheForm(t *testing.T) {
	field := func(id string, clearable bool) string {
		return `<div data-hui-field>` + string(FileUpload(FileUploadProps{
			Name: id, ID: id, Label: "Drag " + id, Accept: ".zip", Clearable: clearable,
		}, nil)) + `</div>`
	}
	// The third field belongs to the form from outside it.
	outside := strings.Replace(field("three", true), `<input `, `<input form="f" `, 1)
	b := startBehaviorServer(t, `<form id="f" onsubmit="event.preventDefault(); window.__sent = 1">`+field("one", false)+field("two", true)+`<button>Send</button></form>`+outside)
	ctx := behaviorPage(t, b)
	// formerrors clears a field's error as the reader changes it, and must
	// leave the one this pick just caused.
	if !pollTrue(ctx, `(window.__gofastr.loadModule('formerrors'), true)`) ||
		!pollTrue(ctx, moduleLoadedExpr+` && !!window.__gofastr.loadedModules['headless-upload'] && !!window.__gofastr.loadedModules.formerrors`) {
		t.Fatal("the modules never loaded")
	}
	got := evalString(t, ctx, `(() => {
		window.__sent = 0;
		const pick = (id) => {
			const dt = new DataTransfer(), input = document.getElementById(id);
			dt.items.add(new File(['a'], 'notes.txt', {type: 'text/plain'}));
			input.files = dt.files;
			input.dispatchEvent(new Event('change', {bubbles: true}));
			return input;
		};
		pick('one');
		pick('two');
		const f = document.getElementById('f');
		f.requestSubmit();
		const errors = document.querySelectorAll('[data-hui-drop-error]').length;
		document.querySelector('#f [data-hui-drop-clear]:not([hidden])')?.click();
		pick('three');
		f.requestSubmit();
		const held = errors + '|' + window.__sent;
		// A release behind this module never sent the type sentence.
		document.getElementById('one').closest('[data-hui-drop]').removeAttribute('data-hui-drop-type');
		let threw = '';
		window.addEventListener('error', e => { threw = e.message; });
		return [held, pick('one').files.length, threw].join('|');
	})()`)
	if got != "2|0|1|" {
		t.Errorf("errors|sent|files kept by a field with no type sentence|its error = %s, want 2|0|1|", got)
	}
}

// A form's reset empties its file field, so what was said about its files goes too: the refusal that held the
// form back, Remove and the list of names. Another form's field keeps its own.
func TestE2E_DropFollowsAFormReset(t *testing.T) {
	form := func(id string) string {
		return `<form id="` + id + `" onsubmit="event.preventDefault(); window.__sent = this.id"><div data-hui-field>` + string(FileUpload(FileUploadProps{
			Name: "file", ID: "file-" + id, Label: "Drag a file here", MaxMB: 1, Clearable: true,
		}, nil)) + `</div><button>Send</button></form>`
	}
	b := startBehaviorServer(t, form("f")+form("g"))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr+` && !!window.__gofastr.loadedModules['headless-upload']`) {
		t.Fatal("the modules never loaded")
	}
	pick := func(id string, size int) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`{ const dt = new DataTransfer(), input = document.getElementById(%q); dt.items.add(new File([new Uint8Array(%d)], 'plan.zip')); input.files = dt.files; input.dispatchEvent(new Event('change', {bubbles: true})); }`, "file-"+id, size))
	}
	state := func(id string) string {
		return `(() => { const f = document.getElementById('` + id + `'); return [f.querySelector('input').files.length, f.querySelector('[data-hui-drop-clear]').hidden, f.querySelectorAll('[data-hui-field-error]').length, f.querySelector('[data-hui-drop-list]').children.length].join('|'); })()`
	}
	for _, size := range []int{3 << 20, 100} {
		chromedptest.MustDo(t, ctx, pick("f", size), pick("g", 100), chromedp.Evaluate[chromedp.Void](`document.getElementById('f').reset()`))
		if !pollTrue(ctx, state("f")+` === '0|true|0|0'`) {
			var got string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(state("f"), &got))
			t.Errorf("a file of %d bytes, then a reset: files|Remove hidden|errors|names = %s", size, got)
		}
		var other, sent string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(state("g"), &other), chromedptest.EvalInto(`(window.__sent = '', document.getElementById('f').requestSubmit(), window.__sent)`, &sent))
		if other != "1|false|0|1" || sent != "f" {
			t.Errorf("the other form reads %s; the reset form sent %q", other, sent)
		}
	}
	// A reset somebody cancels empties nothing.
	var kept string
	chromedptest.MustDo(t, ctx, pick("f", 100), chromedp.Evaluate[chromedp.Void](`{ const f = document.getElementById('f'); f.addEventListener('reset', (e) => e.preventDefault()); f.reset(); }`),
		chromedptest.EvalInto(`new Promise((r) => setTimeout(() => r(`+state("f")+`), 50))`, &kept, chromedp.EvalAwaitPromise))
	if kept != "1|false|0|1" {
		t.Errorf("after a cancelled reset: %s", kept)
	}
}

func TestE2E_FormModeUploadSwapsSameURL200HTMLAndAllowsSoftReject(t *testing.T) {
	var extraGets atomic.Int32
	var gotNames atomic.Value
	b := startBehaviorServer(t, `<main><form id="f" action="/same-html#main" method="post" enctype="multipart/form-data"><div data-hui-field>`+string(FileUpload(FileUploadProps{
		Name: "doc", ID: "doc", Label: "Docs", Multiple: true, Clearable: true,
		Queue:    DropQueueOptions{Append: true, MaxFiles: 1},
		Transfer: &DropTransferOptions{Mode: "form"},
	}, nil))+`</div><button>Save</button></form></main>`, func(mux *http.ServeMux) {
		mux.HandleFunc("GET /same-html", func(w http.ResponseWriter, _ *http.Request) {
			extraGets.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><title>Refetched</title><main><p id="ok-html">Refetched via GET</p></main>`)
		})
		mux.HandleFunc("POST /same-html", func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseMultipartForm(1 << 20)
			var names []string
			if r.MultipartForm != nil {
				for _, fh := range r.MultipartForm.File["doc"] {
					names = append(names, fh.Filename)
				}
			}
			gotNames.Store(strings.Join(names, ","))
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><title>Saved!</title><main><p id="ok-html">Saved via 200 HTML</p></main>`)
		})
	})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr+` && !!window.__gofastr.loadedModules['headless-upload'] && !!window.__gofastr.loadedModules['headless-upload-transfer'] && !!window.__gofastr.loadedModules['headless-upload-form']`) {
		t.Fatal("upload modules never loaded")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		window.__sameDoc = 1;
		const inp = document.getElementById('doc');
		const pick = (name) => {
			const dt = new DataTransfer();
			dt.items.add(new File(['ok'], name, {type: 'text/plain'}));
			inp.files = dt.files;
			inp.dispatchEvent(new Event('change', {bubbles: true}));
		};
		pick('a.txt');
		pick('b.txt'); // soft MaxFiles rejection keeps a.txt and must still allow submit
		document.getElementById('f').requestSubmit();
	})()`))
	if !pollTrue(ctx, `document.getElementById('ok-html')?.textContent === 'Saved via 200 HTML' && document.title === 'Saved!' && window.__sameDoc === 1`) {
		t.Fatalf("200 HTML answer did not swap in place; title=%q sameDoc=%q body=%q", evalString(t, ctx, `document.title`), evalString(t, ctx, `String(window.__sameDoc)`), evalString(t, ctx, `document.body.textContent`))
	}
	if n := extraGets.Load(); n != 0 {
		t.Fatalf("same-URL 200 HTML triggered %d extra GET request(s), want 0", n)
	}
	if got, _ := gotNames.Load().(string); got != "a.txt" {
		t.Fatalf("uploaded doc filenames = %q, want %q", got, "a.txt")
	}
}

// A rolled-back optimistic mutation announces its failure sentence in
// the polite status span, the words coming from the root's
// data-hui-action-failed. The 422 is a real response from the test
// server: the primitive's fetch, rollback and event all run, and the
// announcement is what a reader hears of the whole chain.
func TestE2E_ActionFailureIsAnnounced(t *testing.T) {
	b := startBehaviorServer(t, string(OptimisticAction(OptimisticActionProps{
		Endpoint: "/__hui/fail", IdleLabel: "Follow", SuccessLabel: "Following",
	}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`[data-hui-action]`)),
	); err != nil {
		t.Fatalf("clicking the action: %v", err)
	}
	const said = `document.querySelector('[data-hui-action-status]').textContent === document.querySelector('[data-hui-action]').getAttribute('data-hui-action-failed')`
	if !pollTrue(ctx, said) {
		t.Fatal("the status span never said the failure sentence from the root")
	}
	var sentence, state string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-hui-action-status]').textContent`, &sentence),
		chromedptest.EvalInto(`document.querySelector('[data-hui-action]').getAttribute('data-state')`, &state),
	); err != nil {
		t.Fatalf("reading the outcome: %v", err)
	}
	if sentence != "Could not save. Try again." {
		t.Fatalf("the failure sentence was %q, want the Strings default", sentence)
	}
	// The rollback passes through error and returns to idle, so the
	// button can be tried again.
	if !pollTrue(ctx, `document.querySelector('[data-hui-action]').getAttribute('data-state') === 'idle'`) {
		t.Fatalf("the rolled-back button stayed in %q", state)
	}
}

// A failed toggle announces too: the primitive dispatches
// action:rolled-back for a failed commit on either button, where the
// old toggle module reverted in silence.
func TestE2E_ToggleFailureIsAnnounced(t *testing.T) {
	b := startBehaviorServer(t, string(ToggleAction(ToggleActionProps{
		Endpoint: "/__hui/fail", IdleLabel: "Watch", CommittedLabel: "Watching",
	}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`[data-hui-action]`)),
	); err != nil {
		t.Fatalf("clicking the toggle: %v", err)
	}
	const said = `document.querySelector('[data-hui-action-status]').textContent === document.querySelector('[data-hui-action]').getAttribute('data-hui-action-failed')`
	if !pollTrue(ctx, said) {
		t.Fatal("a failed toggle never announced its failure sentence")
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-action]').getAttribute('data-state') === 'idle'`) {
		t.Fatal("the failed toggle never returned to idle")
	}
}

// An action button that arrives after load is bound by the kernel's
// insertion scan, the arrival the module's registered scanner exists
// for: replace the region through innerHTML, click the new button,
// and it commits against the real endpoint.
func TestE2E_ActionRebindsAfterSwap(t *testing.T) {
	b := startBehaviorServer(t, `<div id="region">`+string(OptimisticAction(OptimisticActionProps{
		Endpoint: "/__hui/ok", IdleLabel: "Follow", SuccessLabel: "Following",
	}, nil))+`</div>`)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('region').innerHTML = `+"`"+string(OptimisticAction(OptimisticActionProps{
			Endpoint: "/__hui/ok", IdleLabel: "Join", SuccessLabel: "Joined",
		}, nil))+"`"),
	); err != nil {
		t.Fatalf("swapping the region: %v", err)
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`[data-hui-action]`)),
	); err != nil {
		t.Fatalf("clicking the new button: %v", err)
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-action]').getAttribute('data-state') === 'committed'`) {
		t.Fatal("the swapped-in action button never committed")
	}
	var label string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('[data-hui-action-done]').textContent`, &label),
	); err != nil {
		t.Fatalf("reading the committed label: %v", err)
	}
	if label != "Joined" {
		t.Fatalf("the committed label was %q, want the swapped-in button's own", label)
	}
}

// Dismissing a system banner remembers it for the session, and the
// same message arriving again (an island swap) is hidden on arrival.
func TestE2E_SystemDismissIsRemembered(t *testing.T) {
	banner := SystemBanner(SystemBannerProps{
		ID: "sys-e2e", Title: "A new version is ready", Shown: true,
	}, nil)
	b := startBehaviorServer(t, `<div id="host">`+string(banner)+`</div>`)
	ctx := behaviorPage(t, b)
	// The dismiss handler exists only once the module has evaluated; a
	// click before that lands on nothing.
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}

	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`[data-hui-system-dismiss]`))); err != nil {
		t.Fatalf("clicking dismiss: %v", err)
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-system]').hidden`) {
		t.Fatal("the banner was never hidden by its dismiss")
	}
	var stored string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(
		`sessionStorage.getItem('hui.system.dismissed')`, &stored)); err != nil {
		t.Fatalf("reading the session store: %v", err)
	}
	if !strings.Contains(stored, "sys-e2e") {
		t.Fatalf("the dismissed set was %q, want it to hold sys-e2e", stored)
	}

	// The same banner, shown again by a swap of the same markup: it
	// must arrive hidden.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const host = document.getElementById('host');
		host.innerHTML = host.innerHTML;
	})()`)); err != nil {
		t.Fatalf("swapping the banner back in: %v", err)
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-system]').hidden`) {
		t.Fatal("a dismissed message shown again was not hidden on arrival")
	}
}

// The offline banner follows the connection the framework reports:
// hidden before any retry is scheduled, shown once one is, hidden
// again on reconnect.
func TestE2E_OfflineBannerFollowsTheConnection(t *testing.T) {
	no := false
	b := startBehaviorServer(t, string(SystemBanner(SystemBannerProps{
		ID: "sys-off", Tone: "warning", Offline: true, Dismiss: &no, Title: "Connection lost",
	}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}

	var hidden []bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const banner = document.querySelector('[data-hui-system-offline]');
		const hidden = [];
		const fire = (connected, retryCount) => {
			document.dispatchEvent(new CustomEvent('gofastr:sse-status', {detail: {connected, retryCount}}));
			hidden.push(banner.hidden);
		};
		fire(false, 0);
		fire(false, 1);
		fire(true, 1);
		return hidden;
	})()`, &hidden)); err != nil {
		t.Fatalf("driving the connection: %v", err)
	}
	if len(hidden) != 3 || !hidden[0] || hidden[1] || !hidden[2] {
		t.Fatalf("the offline banner's states were %v, want hidden, shown, hidden", hidden)
	}
}

// A region outside every form watches a name two forms carry. It
// must follow the FIRST control in document order deterministically —
// and, more to the point, it must resync at all: the old listener
// scoped the sync to the changed control's form, so a region no form
// owns never resynced after boot and sat frozen on its initial
// branch, its controls wrongly disabled and their values dropped
// from whichever form the reader did submit.
func TestE2E_WhenOutsideTheFormsFollowsTheFirstControl(t *testing.T) {
	plan := func(id, sel string) render.HTML {
		return Select(SelectProps{Name: "plan", ID: id, Options: []Option{
			{Value: "auto", Label: "Auto"}, {Value: "pro", Label: "Pro"},
		}, Selected: sel}, nil)
	}
	region := ConditionalField(ConditionalFieldProps{When: "plan", Value: "pro"}, nil,
		Input(InputProps{Name: "detail", ID: "outside-detail"}, nil))
	b := startBehaviorServer(t,
		`<form id="fa" action="/a">`+string(plan("plan-a", "auto"))+`</form>`+
			`<form id="fb" action="/b">`+string(plan("plan-b", "auto"))+`</form>`+
			string(region))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `document.querySelector('[data-hui-when]').hidden`) {
		t.Fatal("the region was never hidden for the unwatched value")
	}

	set := func(id, val string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
			const sel = document.getElementById('`+id+`');
			sel.value = '`+val+`';
			sel.dispatchEvent(new Event('change', {bubbles: true}));
		})()`)); err != nil {
			t.Fatalf("changing %s: %v", id, err)
		}
	}
	set("plan-b", "pro")
	if !pollTrue(ctx, `document.querySelector('[data-hui-when]').hidden`) {
		t.Fatal("the second form's control moved a region that follows the first")
	}
	set("plan-a", "pro")
	if !pollTrue(ctx, `!document.querySelector('[data-hui-when]').hidden`) {
		t.Fatal("changing the first control in document order never showed the region — it is frozen out of every form's sync")
	}
	var disabled bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('outside-detail').disabled`, &disabled)); err != nil {
		t.Fatalf("reading the control: %v", err)
	}
	if disabled {
		t.Fatal("a shown region left its control disabled, so its value would drop from the submit")
	}
}

// A region inside a form may watch a control no form owns: its own
// form is looked in first, and when it holds no control of that name
// the document is, preferring the form-less one. The old scope read
// the form alone, so the region was hidden whatever the switch said.
func TestE2E_WhenWatchesAControlOutsideItsForm(t *testing.T) {
	mode := Select(SelectProps{Name: "mode", ID: "free-mode", Options: []Option{
		{Value: "basic", Label: "Basic"}, {Value: "custom", Label: "Custom"},
	}, Selected: "basic"}, nil)
	region := ConditionalField(ConditionalFieldProps{When: "mode", Value: "custom"}, nil,
		Input(InputProps{Name: "detail", ID: "in-form-detail"}, nil))
	b := startBehaviorServer(t, string(mode)+
		`<form action="/x">`+string(region)+`</form>`)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `document.querySelector('[data-hui-when]').hidden`) {
		t.Fatal("the region was never hidden for the unwatched value")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const sel = document.getElementById('free-mode');
		sel.value = 'custom';
		sel.dispatchEvent(new Event('change', {bubbles: true}));
	})()`)); err != nil {
		t.Fatalf("changing the form-less switch: %v", err)
	}
	if !pollTrue(ctx, `!document.querySelector('[data-hui-when]').hidden`) {
		t.Fatal("a region inside a form never followed the form-less control it watches")
	}
}

// Regions nest, and a region inside a hidden region is out whatever
// its own condition says. The old sync gave every region the one
// re-enable mark, so an inner region whose condition held re-enabled
// the controls the outer region's hiding had disabled — reaching
// past the outer condition both on screen and into the submit.
func TestE2E_NestedWhenRegionsBuryTheInnerOne(t *testing.T) {
	mode := Select(SelectProps{Name: "mode", ID: "mode", Options: []Option{
		{Value: "auto", Label: "Auto"}, {Value: "custom", Label: "Custom"},
	}, Selected: "auto"}, nil)
	inner := ConditionalField(ConditionalFieldProps{When: "level", Value: "extra"}, nil,
		Select(SelectProps{Name: "level", ID: "level", Options: []Option{
			{Value: "basic", Label: "Basic"}, {Value: "extra", Label: "Extra"},
		}, Selected: "extra"}, nil),
		Input(InputProps{Name: "detail", ID: "nested-detail"}, nil))
	outer := ConditionalField(ConditionalFieldProps{When: "mode", Value: "custom"}, nil,
		Input(InputProps{Name: "outer", ID: "outer-note"}, nil),
		inner)
	b := startBehaviorServer(t, string(Form(FormProps{Action: "/x"}, nil, mode, outer)))
	ctx := behaviorPage(t, b)

	var state struct {
		Outer  bool `json:"outer"`
		Inner  bool `json:"inner"`
		Detail bool `json:"detail"`
	}
	probe := func() {
		t.Helper()
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
			const regions = document.querySelectorAll('[data-hui-when]');
			return {
				outer: regions[0].hidden,
				inner: regions[1].hidden,
				detail: document.getElementById('nested-detail').disabled,
			};
		})()`, &state)); err != nil {
			t.Fatalf("reading the nest: %v", err)
		}
	}
	if !pollTrue(ctx, `document.querySelectorAll('[data-hui-when]').length === 2 && document.querySelectorAll('[data-hui-when]')[0].hidden`) {
		t.Fatal("the outer region was never hidden for the unwatched value")
	}
	probe()
	if !state.Outer || !state.Inner || !state.Detail {
		t.Fatalf("boot: outer.hidden=%v inner.hidden=%v detail.disabled=%v, want all hidden/disabled while the outer condition fails and the inner one holds", state.Outer, state.Inner, state.Detail)
	}

	set := func(id, val string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
			const sel = document.getElementById('`+id+`');
			sel.value = '`+val+`';
			sel.dispatchEvent(new Event('change', {bubbles: true}));
		})()`)); err != nil {
			t.Fatalf("changing %s: %v", id, err)
		}
	}
	set("mode", "custom")
	if !pollTrue(ctx, `!document.querySelectorAll('[data-hui-when]')[0].hidden && !document.querySelectorAll('[data-hui-when]')[1].hidden`) {
		t.Fatal("showing the outer region did not let the inner one obey its own held condition")
	}
	probe()
	if state.Detail {
		t.Fatal("the inner region's control stayed disabled once both conditions held")
	}

	// The inner one hides on its own condition while the outer shows.
	set("level", "basic")
	if !pollTrue(ctx, `document.querySelectorAll('[data-hui-when]')[1].hidden`) {
		t.Fatal("the inner region never hid on its own failed condition")
	}
	probe()
	if !state.Inner || !state.Detail {
		t.Fatalf("inner hidden=%v detail.disabled=%v, want the inner region hidden and its control disabled", state.Inner, state.Detail)
	}
	if state.Outer {
		t.Fatal("the inner condition reached up and hid the outer region")
	}
}

// A control inserted alone inside a hidden region — no region of its
// own in the inserted subtree — is disabled by the arrival pass, the
// way the siblings it joined already were.
func TestE2E_AControlInsertedIntoAHiddenRegionIsDisabled(t *testing.T) {
	sel := Select(SelectProps{Name: "mode", ID: "mode2", Options: []Option{
		{Value: "auto", Label: "Auto"}, {Value: "custom", Label: "Custom"},
	}, Selected: "auto"}, nil)
	region := ConditionalField(ConditionalFieldProps{When: "mode", Value: "custom", ID: "hideout"}, nil)
	b := startBehaviorServer(t, string(Form(FormProps{Action: "/x"}, nil, sel, region)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `document.getElementById('hideout').hidden`) {
		t.Fatal("the region was never hidden for the unwatched value")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('hideout')
		.insertAdjacentHTML('beforeend', '<input name="late" id="late-in-hidden">')`)); err != nil {
		t.Fatalf("inserting into the hidden region: %v", err)
	}
	const disabled = `document.getElementById('late-in-hidden').disabled`
	if !pollTrue(ctx, disabled) {
		t.Fatal("a control inserted into a hidden region stayed enabled: its value would submit from a region the condition had closed")
	}
}

// withoutSSE serves a stand-in for the sse module the offline banner
// idle-loads. The tests below drive the mirror sse.js owns by hand,
// and the real module would replace it on load (a fresh, not-lost
// status) and then emit its own retries against a server with no
// stream: under load that landed between a write and the assertion
// and hid the banner.
func withoutSSE(mux *http.ServeMux) {
	mux.HandleFunc("/__gofastr/runtime/sse.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		io.WriteString(w, `window.__gofastr.loadedModules.sse = true;`)
	})
}

// The dismissed set never applies to the offline banner: it is the
// runtime's, shown when the connection is lost and hidden on
// reconnect, and a dismissal remembered for the session would hide
// the next outage. The store is seeded before the module evaluates
// (a reload), the connection is already lost when the banner is
// re-rendered by an island swap, and the banner must still show.
func TestE2E_OfflineBannerIgnoresTheDismissedSet(t *testing.T) {
	no := false
	banner := SystemBanner(SystemBannerProps{
		ID: "sys-off2", Tone: "warning", Offline: true, Dismiss: &no, Title: "Connection lost",
	}, nil)
	b := startBehaviorServer(t, `<div id="host">`+string(banner)+`</div>`, withoutSSE)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		sessionStorage.setItem('hui.system.dismissed', '["sys-off2"]');
		window.__gofastr.sseStatus = {connected: false, lastEventAt: 1, retryCount: 2};
		// A sentinel the reload wipes. Polling for the module alone
		// races the navigation: the first poll can answer on the OLD
		// document, where the module is still loaded, and the evaluate
		// after it then lands on the fresh one before the kernel has
		// booted — window.__gofastr undefined, under CI load only.
		window.__preReload = true;
		location.reload();
	})()`)); err != nil {
		t.Fatalf("seeding the dismissed set and reloading: %v", err)
	}
	if !pollTrue(ctx, `!window.__preReload && `+moduleLoadedExpr) {
		t.Fatal("the module never loaded after the reload")
	}
	// The reload made a fresh document, so the mirror sse.js owns is
	// set again here, exactly as sse.js would have it mid-outage. The
	// connection is lost with a retry scheduled: the event shows the
	// banner, and an island swap that renders it again — even shown,
	// which a hostile render could ship — must not let the stale
	// dismissal hide it.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		window.__gofastr.sseStatus = {connected: false, lastEventAt: 1, retryCount: 2};
		document.dispatchEvent(new CustomEvent('gofastr:sse-status',
			{detail: window.__gofastr.sseStatus}));
	})()`)); err != nil {
		t.Fatalf("driving the connection: %v", err)
	}
	if !pollTrue(ctx, `!document.querySelector('[data-hui-system-offline]').hidden`) {
		t.Fatal("the offline banner never showed for a lost connection")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const host = document.getElementById('host');
		host.innerHTML = host.innerHTML.replace(' hidden=""', '');
	})()`)); err != nil {
		t.Fatalf("re-rendering the banner shown: %v", err)
	}
	if !pollTrue(ctx, `!document.querySelector('[data-hui-system-offline]').hidden`) {
		t.Fatal("a dismissed id in the session store hid the runtime's own banner")
	}
}

// A banner that arrives after the connection was already lost reads
// the state sse.js mirrors onto window.__gofastr.sseStatus instead of
// waiting for the next event: an island swap during an outage must
// show the banner at once, not at the next blip.
func TestE2E_OfflineBannerReadsTheConnectionItMissed(t *testing.T) {
	no := false
	banner := SystemBanner(SystemBannerProps{
		ID: "sys-off3", Tone: "warning", Offline: true, Dismiss: &no, Title: "Connection lost",
	}, nil)
	b := startBehaviorServer(t, `<div id="host">`+string(banner)+`</div>`, withoutSSE)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		window.__gofastr.sseStatus = {connected: false, lastEventAt: 1, retryCount: 1};
		const host = document.getElementById('host');
		host.innerHTML = host.innerHTML;
	})()`)); err != nil {
		t.Fatalf("losing the link and re-rendering the banner: %v", err)
	}
	if !pollTrue(ctx, `!document.querySelector('[data-hui-system-offline]').hidden`) {
		t.Fatal("a banner that arrived during an outage waited for the next event instead of reading the mirrored state")
	}
	// The mirrored state is re-read on every arrival: a swap while
	// reconnected keeps it hidden.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		window.__gofastr.sseStatus.connected = true;
		const host = document.getElementById('host');
		host.innerHTML = host.innerHTML;
	})()`)); err != nil {
		t.Fatalf("reconnecting and re-rendering: %v", err)
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-system-offline]').hidden`) {
		t.Fatal("a banner that arrived while reconnected showed anyway")
	}
}

// The once-mark is spent only when a summary was found: a form whose
// Errors is not a summary keeps its mark, so the summary that arrives
// on a later render of the same form element still takes focus. The
// old code marked the form on the first pass and the failed submit
// stayed unannounced forever.
func TestE2E_FormErrorsFocusWhenTheSummaryArrivesLater(t *testing.T) {
	form := Form(FormProps{Action: "/x", Errors: render.HTML(`<p id="plain">Check the fields.</p>`)}, nil,
		Input(InputProps{Name: "name", ID: "later-name"}, nil))
	b := startBehaviorServer(t, `<div id="host">`+string(form)+`</div>`)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	const focused = `document.activeElement === document.querySelector('#host [role="alert"][tabindex="-1"]')`
	var moved bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(focused, &moved)); err != nil {
		t.Fatalf("reading focus: %v", err)
	}
	if moved {
		t.Fatal("a form with no summary moved focus to something")
	}
	summary := ValidationSummary(ValidationSummaryProps{
		ID: "later-errors", Errors: []FieldError{{For: "later-name", Message: "Name is required."}},
	}, nil)
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('plain')
		.outerHTML = `+"`"+string(summary)+"`")); err != nil {
		t.Fatalf("swapping the plain message for a summary: %v", err)
	}
	// The kernel's post-navigation pass hands the whole document to
	// the scanner; the swap itself may carry no form element at all.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners.headless(document)`)); err != nil {
		t.Fatalf("rescanning: %v", err)
	}
	if !pollTrue(ctx, focused) {
		t.Fatal("the summary that arrived after a plain Errors node never received focus — the once-mark was spent on nothing")
	}
}

// The drop zone resolves its input on every event, so a swap that
// replaced the input while the zone survived still lands the drop on
// the control the form submits. The old capture-at-arm-time left the
// listeners writing to a detached element.
func TestE2E_DropFollowsAReplacedInput(t *testing.T) {
	b := startBehaviorServer(t, string(FileUpload(FileUploadProps{
		Name: "backup2", ID: "backup2", Multiple: true,
		Label: "Drag archives here, or ", CTA: "choose files",
	}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const old = document.getElementById('backup2');
		const fresh = old.cloneNode(false);
		old.replaceWith(fresh);
	})()`)); err != nil {
		t.Fatalf("replacing the input: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const dt = new DataTransfer();
		dt.items.add(new File(['x'], 'after-swap.md', {type: 'text/markdown'}));
		document.querySelector('[data-hui-drop]')
			.dispatchEvent(new DragEvent('drop', {bubbles: true, dataTransfer: dt}));
	})()`)); err != nil {
		t.Fatalf("dropping after the swap: %v", err)
	}
	var state struct {
		Count int    `json:"count"`
		First string `json:"first"`
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const root = document.querySelector('[data-hui-drop]');
		return {
			count: document.getElementById('backup2').files.length,
			first: root.querySelector('[data-hui-drop-list] li').textContent,
		};
	})()`, &state)); err != nil {
		t.Fatalf("reading the drop zone: %v", err)
	}
	if state.Count != 1 || state.First != "after-swap.md" {
		t.Fatalf("after the swap the input holds %d files and the list says %q, want one after-swap.md on the control the form submits", state.Count, state.First)
	}
}

// A filename is attacker-controlled — the uploader controls the name
// of the file they pick — so the list and the sentence must carry it
// as TEXT, never as markup. showFiles builds the list items with
// textContent and writes the sentence with textContent; this is the
// pin that a future switch to an HTML sink cannot silently survive.
// The payload is a full element with an onerror handler and a quote
// breakout prefix; if either path ever parses it, src=x 404s and the
// canary fires. The text assertions also pin that the raw name is
// DISPLAYED, so a fix cannot pass by dropping the name.
func TestE2E_HostileFilenameLandsAsText(t *testing.T) {
	b := startBehaviorServer(t, string(FileUpload(FileUploadProps{
		Name: "evil", ID: "evil", Multiple: true,
		Label: "Drag anything here, or ", CTA: "browse",
	}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	payload := `<img src=x onerror="window.__huiXSS=1">.txt`
	var state struct {
		Items  []string `json:"items"`
		Status string   `json:"status"`
		Els    int      `json:"els"`
		Canary string   `json:"canary"`
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`(() => {
			const dt = new DataTransfer();
			dt.items.add(new File(['x'], `+string(mustJSON(payload))+`, {type: 'text/plain'}));
			const input = document.getElementById('evil');
			input.files = dt.files;
			input.dispatchEvent(new Event('change', {bubbles: true}));
		})()`),
		chromedptest.EvalInto(`(() => {
			const root = document.querySelector('[data-hui-drop]');
			return {
				items: [...root.querySelectorAll('[data-hui-drop-list] li')].map((li) => li.textContent),
				status: root.querySelector('[data-hui-drop-status]').textContent,
				els: root.querySelectorAll('[data-hui-drop-list] img, [data-hui-drop-list] script, [data-hui-drop-list] iframe, [data-hui-drop-status] img').length,
				canary: String(window.__huiXSS || 'clean'),
			};
		})()`, &state),
	); err != nil {
		t.Fatal(err)
	}
	if len(state.Items) != 1 || state.Items[0] != payload {
		t.Fatalf("the hostile filename was not displayed as literal text: %v", state.Items)
	}
	if !strings.Contains(state.Status, payload) {
		t.Fatalf("the sentence must carry the raw filename, got %q", state.Status)
	}
	if state.Els != 0 {
		t.Fatalf("the filename path parsed %d element(s) out of the name — HTML sink", state.Els)
	}
	if state.Canary != "clean" {
		t.Fatal("onerror executed from a filename")
	}
}

// A zone that arrives after load (an island swap, an RPC innerHTML
// replacement) is armed by the kernel's insertion scan handing the
// inserted subtree to the module — including the subtree whose root
// IS the zone, which querySelectorAll alone would miss. This retires
// the core runtime's own upload-insertion test with the module.
func TestE2E_AZoneInsertedAfterLoadIsArmed(t *testing.T) {
	b := startBehaviorServer(t, string(Badge(BadgeProps{Label: "running"}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, bootSettledExpr) {
		t.Fatal("the page never finished booting")
	}
	late, err := json.Marshal(string(FileUpload(FileUploadProps{
		Name: "late-files", ID: "late-files",
		Label: "Drag files here, or ", CTA: "browse",
	}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('main')
		.insertAdjacentHTML('beforeend', '<div id="latezone">'+`+string(late)+`+'</div>')`)); err != nil {
		t.Fatalf("inserting a zone late: %v", err)
	}
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the late marker never loaded the module through the insertion scan")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const dt = new DataTransfer();
		dt.items.add(new File(['x'], 'injected.txt', {type: 'text/plain'}));
		const root = document.getElementById('latezone').querySelector('[data-hui-drop]');
		root.dispatchEvent(new DragEvent('drop', {bubbles: true, dataTransfer: dt}));
	})()`)); err != nil {
		t.Fatalf("dropping on the late zone: %v", err)
	}
	var state struct {
		Count int    `json:"count"`
		First string `json:"first"`
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const root = document.getElementById('latezone').querySelector('[data-hui-drop]');
		return {
			count: document.getElementById('late-files').files.length,
			first: (root.querySelector('[data-hui-drop-list] li') || {}).textContent || '',
		};
	})()`, &state)); err != nil {
		t.Fatal(err)
	}
	if state.Count != 1 || state.First != "injected.txt" {
		t.Fatalf("the inserted zone is dead: %d files, list says %q — the insertion scan never armed it", state.Count, state.First)
	}
}

// mustJSON renders a Go string as a JSON string literal, which is a
// valid JS string literal — the payload contains both quote styles.
func mustJSON(s string) []byte {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return b
}

// The island form's error convention, end to end: a failed validation
// is answered 200 with the region's HTML — the errors ARE the answer
// — the runtime swaps the region, and the arrival pass focuses the
// summary. A non-2xx would land in the signal as {ok:false, status,
// text} and render nothing, which is why the convention is 200.
func TestE2E_IslandFormFailureFocusesTheSummary(t *testing.T) {
	failed := Form(FormProps{
		Action: "/x", Island: Island{Endpoint: "/__hui/form", Signal: "acct"},
		Errors: ValidationSummary(ValidationSummaryProps{
			ID: "acct-errors", Errors: []FieldError{{For: "acct-name", Message: "Name is required."}},
		}, nil),
	}, nil, Input(InputProps{Name: "name", ID: "acct-name"}, nil),
		Button(ButtonProps{Label: "Save", Type: "submit", Variant: "primary"}, nil))
	b := startBehaviorServer(t,
		`<div id="isle" data-cui-signal="acct" data-cui-signal-mode="html">`+string(failed)+`</div>`,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/form", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, string(failed))
			})
		})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#isle button[type="submit"]`)),
	); err != nil {
		t.Fatalf("clicking submit: %v", err)
	}
	const focused = `document.activeElement === document.querySelector('#isle [role="alert"][tabindex="-1"]')`
	if !pollTrue(ctx, focused) {
		t.Fatal("the summary in the island's answer never received focus — a failed validation answered 200 must announce itself")
	}
}

// Markup that arrives after load is bound: the kernel's insertion scan
// loads the module for a late marker, and the behaviours work on it
// with nothing re-armed by hand.
func TestE2E_LateMarkupIsBound(t *testing.T) {
	b := startBehaviorServer(t, string(Badge(BadgeProps{Label: "running"}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, bootSettledExpr) {
		t.Fatal("the page never finished booting")
	}
	if n := b.hits.Load(); n != 0 {
		t.Fatalf("a badge-only page fetched headless.js %d times before any insertion", n)
	}

	late, err := json.Marshal(string(Password(PasswordProps{Name: "late", ID: "late"}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('main')
		.insertAdjacentHTML('beforeend', '<div id="late">'+`+string(late)+`+'</div>')`)); err != nil {
		t.Fatalf("inserting a password late: %v", err)
	}
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the late marker never loaded the module through the insertion scan")
	}
	if n := b.hits.Load(); n != 1 {
		t.Fatalf("headless.js fetched %d times for the late marker, want 1", n)
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`#late [data-hui-reveal]`))); err != nil {
		t.Fatalf("clicking the late reveal: %v", err)
	}
	if !pollTrue(ctx, `document.querySelector('#late [data-hui-affix-input]').type === 'text'`) {
		t.Fatal("the late reveal button did nothing: the inserted markup was never bound")
	}
}

// A swap inside a region can be what restores the region's gating
// value: an island re-renders the radios the region watches, with the
// showing value selected, together with a nested region whose own
// condition holds. The arrival pass must sync the enclosing region
// BEFORE the regions inside the swap, or the inner one reads the
// enclosing region's stale hidden state and stays buried, with its
// controls disabled, until the user touches some other control.
func TestE2E_ASwapThatRestoresTheGatingValueUnburiesTheInnerRegion(t *testing.T) {
	inner := `<div data-hui-when="tier" data-hui-when-value="pro" id="inner">` +
		`<input type="checkbox" name="tier" value="pro" id="tier" checked>` +
		`<input name="seat" id="seat"></div>`
	radios := func(mode string) string {
		checked := map[string]string{"auto": "", "custom": ""}
		checked[mode] = " checked"
		return `<div id="swap"><input type="radio" name="mode" value="auto" id="m-auto"` + checked["auto"] + `>` +
			`<input type="radio" name="mode" value="custom" id="m-custom"` + checked["custom"] + `>` + inner + `</div>`
	}
	outer := `<div data-hui-when="mode" data-hui-when-value="custom" id="outer">` + radios("auto") + `</div>`
	b := startBehaviorServer(t, string(Form(FormProps{Action: "/x"}, nil, render.HTML(outer))))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `document.getElementById('outer').hidden && document.getElementById('inner').hidden`) {
		t.Fatal("the regions were never buried for the hiding value")
	}
	// The swap: the radios come back with custom selected, and the inner
	// region with them. No input or change event fires, as none does
	// for an island swap; only the arrival pass sees it.
	js := `document.getElementById('swap').outerHTML = ` + "`" + radios("custom") + "`"
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](js)); err != nil {
		t.Fatalf("swapping the radios: %v", err)
	}
	if !pollTrue(ctx, `!document.getElementById('outer').hidden`) {
		t.Fatal("the enclosing region stayed hidden after the swap restored its gating value")
	}
	if !pollTrue(ctx, `!document.getElementById('inner').hidden && !document.getElementById('seat').disabled`) {
		t.Fatal("the inner region stayed buried: the arrival pass read the enclosing region's stale hidden state")
	}
}

// A region outside every form prefers a control no form owns over a
// same-named control inside a form: the loose one is the page-level
// switch a region outside the forms belongs to, and the form's control
// of that name is that form's business.
func TestE2E_WhenOutsideTheFormsPrefersTheLooseControl(t *testing.T) {
	// The form's select comes FIRST in document order, so a lookup
	// that merely takes the first match follows it; only the
	// preference for controls no form owns reaches the radios below.
	page := `<form action="/x"><select name="plan" id="form-plan"><option value="basic">Basic</option>` +
		`<option value="pro" selected>Pro</option></select></form>` +
		`<input type="radio" name="plan" value="basic" id="loose-basic" checked>` +
		`<input type="radio" name="plan" value="pro" id="loose-pro">` +
		`<div data-hui-when="plan" data-hui-when-value="pro" id="pro-only"><input name="seats" id="seats"></div>`
	b := startBehaviorServer(t, page)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-when'])`) {
		t.Fatal("the module never loaded")
	}
	// The form's select says pro; the loose radios say basic. The
	// region follows the radios.
	if !pollTrue(ctx, `document.getElementById('pro-only').hidden`) {
		t.Fatal("the region followed the form's select instead of the loose radios")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(`loose-pro`))); err != nil {
		t.Fatalf("clicking the loose radio: %v", err)
	}
	if !pollTrue(ctx, `!document.getElementById('pro-only').hidden`) {
		t.Fatal("the region never followed the loose radio")
	}
}

// A form's controls are the ones it owns, not the ones inside it: a
// select outside the form element with form="id" belongs to the form,
// and a region inside that form watching it must follow it, ahead of
// a same-named loose control that stands earlier in the document.
func TestE2E_WhenFollowsAFormAssociatedControlOutsideTheFormElement(t *testing.T) {
	page := `<input type="radio" name="mode" value="custom" id="decoy" checked>` +
		string(Form(FormProps{Action: "/x", ID: "owner"}, nil,
			render.HTML(`<div data-hui-when="mode" data-hui-when-value="custom" id="owned"><input name="seat" id="seat2"></div>`))) +
		`<select name="mode" id="assoc" form="owner"><option value="auto" selected>Auto</option><option value="custom">Custom</option></select>`
	b := startBehaviorServer(t, page)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-when'])`) {
		t.Fatal("the module never loaded")
	}
	// The decoy says custom and stands first; the form's own control,
	// attached by form=, says auto. The region follows the form's.
	if !pollTrue(ctx, `document.getElementById('owned').hidden`) {
		t.Fatal("the region followed the loose decoy instead of the control the form owns through form=")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => { const s = document.getElementById('assoc'); s.value = 'custom'; s.dispatchEvent(new Event('change', {bubbles: true})); })()`)); err != nil {
		t.Fatalf("changing the associated select: %v", err)
	}
	if !pollTrue(ctx, `!document.getElementById('owned').hidden`) {
		t.Fatal("the region never followed the form-associated control")
	}
}

// The route every swap-driven behaviour is built on, proved on its own
// before the table behaviour is built on it: an island update is an
// innerHTML write into a data-cui-signal region, which the kernel's
// MutationObserver sees as an insertion and hands to every loaded
// module's scanner. A module that could not rely on this would need an
// observer of its own, which arms everything a second time on top of
// the kernel's pass. The arm visible here without any table code is
// the form-errors focus: a click on an anchor carrying the island
// contract, a real endpoint answering 200 with the region's HTML, and
// focus landing on a summary inside the swapped-in markup.
func TestE2E_TheKernelArmsTheModuleOnASwappedSignalRegion(t *testing.T) {
	arrived := Form(FormProps{
		Action: "/x", Island: Island{Endpoint: "/__hui/swap", Signal: "probe"},
		Errors: ValidationSummary(ValidationSummaryProps{
			ID: "probe-errors", Errors: []FieldError{{For: "probe-name", Message: "Name is required."}},
		}, nil),
	}, nil, Input(InputProps{Name: "name", ID: "probe-name"}, nil))
	// A boot marker beside the region: the module must be loaded
	// BEFORE the click — the way a table page loads it for
	// data-hui-table — so the proof is the scanner handed the inserted
	// subtree, not the module loading on the marker the swap brought.
	b := startBehaviorServer(t,
		string(Password(PasswordProps{Name: "token", ID: "token"}, nil))+
			`<div id="isle" data-cui-signal="probe" data-cui-signal-mode="html"><p id="before">before</p></div>`+
			`<a id="sorter" href="?sort=name" data-cui-rpc="/__hui/swap?sort=name" data-cui-rpc-method="GET" data-cui-rpc-signal="probe" data-cui-push-state="?sort=name">Sort</a>`,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/swap", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, string(arrived))
			})
		})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(`sorter`))); err != nil {
		t.Fatalf("clicking the island anchor: %v", err)
	}
	const focused = `document.activeElement === document.querySelector('#isle [role="alert"][tabindex="-1"]')`
	if !pollTrue(ctx, focused) {
		t.Fatal("the arm never ran on the swapped-in markup: the innerHTML insertion was not handed to the loaded module's scanner")
	}
	var swapped struct {
		Gone   bool   `json:"gone"`
		Search string `json:"search"`
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => ({
		gone: !document.getElementById('before'),
		search: location.search,
	}))()`, &swapped)); err != nil {
		t.Fatal(err)
	}
	if !swapped.Gone {
		t.Fatal("the region was never swapped: the endpoint's answer did not replace it")
	}
	if swapped.Search != "?sort=name" {
		t.Fatalf("the island's push-state never wrote the URL, got %q", swapped.Search)
	}
}

// tableFixture renders one island table against the given sort state,
// the way the island's handler answers a sort click. Cells are built
// for the columns given, so a narrower answer renders too.
func tableFixture(t *testing.T, sortBy string, dir SortDir, cols []Column, summary string) render.HTML {
	t.Helper()
	text := map[string]string{"name": "blog", "env": "production"}
	cells := map[string]render.HTML{}
	for _, col := range cols {
		cells[col.Key] = render.Text(text[col.Key])
	}
	return Table(TableProps{
		Path:    "/",
		Columns: cols,
		SortBy:  sortBy, SortDir: dir,
		Island:  Island{Endpoint: "/__hui/table", Signal: "apps"},
		Rows:    []Row{{ID: "app-1", Cells: cells}},
		Summary: summary,
	}, nil)
}

var tableCols = []Column{
	{Key: "name", Header: "Name", Sortable: true},
	{Key: "env", Header: "Environment", Sortable: true},
}

// The island sort, end to end. A click on the old sort anchor sends
// the island request, the runtime swaps the region's HTML, and the
// module — armed by the kernel on the inserted subtree — returns focus
// to the SAME column's anchor in the NEW table (the element found
// after the swap, not the detached one, not <body>) and copies the
// sentence the endpoint rendered into the status. The URL is the one
// the island pushed.
func TestE2E_IslandSortRestoresFocusAndAnnounces(t *testing.T) {
	b := startBehaviorServer(t,
		`<div id="isle" data-cui-signal="apps" data-cui-signal-mode="html">`+
			string(tableFixture(t, "name", SortAsc, tableCols, ""))+`</div>`,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/table", func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				dir := SortDir(q.Get("dir"))
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, string(tableFixture(t, q.Get("sort"), dir, tableCols, "SENTINEL window")))
			})
		})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#isle [data-hui-table-sort="name"]`)),
	); err != nil {
		t.Fatalf("clicking the sort anchor: %v", err)
	}
	// The swap settles FIRST: the focus identity is meaningless until
	// the region's HTML has been replaced — before it, the clicked
	// anchor is still the focused element, and an assertion that only
	// asks "is the name anchor focused" passes on the pre-swap DOM.
	// The answer carries the SENTINEL Summary the initial render does
	// not, so its presence in the announcement is the swap-settled
	// predicate.
	if !pollTrue(ctx, `(document.querySelector('#isle [data-hui-table]') || {getAttribute: () => null}).getAttribute('data-hui-table-announcement') === 'Sorted by Name, descending SENTINEL window'`) {
		t.Fatal("the region was never swapped for the endpoint's answer")
	}
	// The focused element must be the NEW table's anchor for the same
	// key — the element found after the swap, connected, not <body>
	// and not whatever the click left focused.
	const focused = `(() => {
		const el = document.querySelector('#isle [data-hui-table-sort="name"]');
		return !!el && document.activeElement === el && el.isConnected;
	})()`
	if !pollTrue(ctx, focused) {
		t.Fatal("focus did not return to the clicked column's anchor in the swapped-in table")
	}
	if !pollTrue(ctx, `document.querySelector('#isle [data-hui-table-status]').textContent === 'Sorted by Name, descending SENTINEL window'`) {
		var status string
		chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('#isle [data-hui-table-status]').textContent`, &status))
		t.Fatalf("the status does not carry the endpoint's sentence, got %q", status)
	}
	var search string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`location.search`, &search)); err != nil {
		t.Fatal(err)
	}
	if search != "?dir=desc&sort=name" {
		t.Fatalf("the sort did not push the anchor's URL, got %q", search)
	}
}

// The answer may drop the clicked column — a narrower result, a
// different view. Focus then falls to the scroll region, the table's
// own focusable surface, so it stays inside the table the reader is
// reading instead of falling to <body>.
func TestE2E_IslandSortFallsBackToTheScrollRegion(t *testing.T) {
	narrow := []Column{{Key: "env", Header: "Environment", Sortable: true}}
	b := startBehaviorServer(t,
		`<div id="isle" data-cui-signal="apps" data-cui-signal-mode="html">`+
			string(tableFixture(t, "name", SortAsc, tableCols, ""))+`</div>`,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/table", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, string(tableFixture(t, "env", SortAsc, narrow, "")))
			})
		})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#isle [data-hui-table-sort="name"]`)),
	); err != nil {
		t.Fatalf("clicking the sort anchor: %v", err)
	}
	// Swap settles first (the answer is the narrow table), then the
	// focus identity: the NEW region's scroll element, found after
	// the swap.
	if !pollTrue(ctx, `!document.querySelector('#isle [data-hui-table-sort="name"]') && !!document.querySelector('#isle [data-hui-table-sort="env"]')`) {
		t.Fatal("the region was never swapped for the narrower answer")
	}
	const focused = `(() => {
		const el = document.querySelector('#isle [data-hui-table-scroll]');
		return !!el && document.activeElement === el;
	})()`
	if !pollTrue(ctx, focused) {
		t.Fatal("focus did not fall to the scroll region when the answer dropped the clicked column")
	}
}

// pagerFixture renders one island table with a real pager in its
// footer slot, the way a list screen's island answers a page turn.
// The pager shares the table's island, so the page anchors carry the
// RPC contract beside their hrefs.
func pagerFixture(t *testing.T, page, pages int, summary string) render.HTML {
	t.Helper()
	return Table(TableProps{
		Path:    "/",
		Columns: tableCols,
		SortBy:  "name", SortDir: SortAsc,
		Island:  Island{Endpoint: "/__hui/table", Signal: "apps"},
		Rows:    []Row{{ID: "app-1", Cells: map[string]render.HTML{"name": render.Text("blog"), "env": render.Text("production")}}},
		Summary: summary,
		Footer: Pagination(PaginationProps{Page: page, Pages: pages,
			AriaLabel: "Applications", Island: Island{Endpoint: "/__hui/table", Signal: "apps"}}, nil),
	}, nil)
}

// The island page turn, end to end. A click on the old pager's page-2
// anchor sends the island request, the runtime swaps the region's
// HTML, and the module — armed by the kernel on the inserted subtree —
// returns focus to the page-2 anchor in the NEW pager (the element
// found after the swap, connected, not the detached one, not <body>)
// and the status carries the endpoint's sentence. The URL is the one
// the island pushed.
func TestE2E_IslandPageTurnRestoresFocusOnThePageAnchor(t *testing.T) {
	b := startBehaviorServer(t,
		`<div id="isle" data-cui-signal="apps" data-cui-signal-mode="html">`+
			string(pagerFixture(t, 1, 3, ""))+`</div>`,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/table", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, string(pagerFixture(t, 2, 3, "PAGE TWO SENTINEL")))
			})
		})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#isle [data-hui-page="2"]`)),
	); err != nil {
		t.Fatalf("clicking the page-2 anchor: %v", err)
	}
	// The swap settles FIRST: the answer's pager marks page 2 current
	// and carries the SENTINEL summary the initial render does not.
	if !pollTrue(ctx, `(() => {
		const a = document.querySelector('#isle [data-hui-page="2"]');
		return !!a && a.getAttribute('aria-current') === 'page' &&
			document.querySelector('#isle [data-hui-table]').getAttribute('data-hui-table-announcement').includes('PAGE TWO SENTINEL');
	})()`) {
		t.Fatal("the region was never swapped for the endpoint's answer")
	}
	const focused = `(() => {
		const el = document.querySelector('#isle [data-hui-page="2"]');
		return !!el && document.activeElement === el && el.isConnected;
	})()`
	if !pollTrue(ctx, focused) {
		t.Fatal("focus did not return to the page-2 anchor in the swapped-in pager")
	}
	if !pollTrue(ctx, `document.querySelector('#isle [data-hui-table-status]').textContent.includes('PAGE TWO SENTINEL')`) {
		var status string
		chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('#isle [data-hui-table-status]').textContent`, &status))
		t.Fatalf("the status does not carry the endpoint's sentence, got %q", status)
	}
	var search string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`location.search`, &search)); err != nil {
		t.Fatal(err)
	}
	if search != "?p=2" {
		t.Fatalf("the page turn did not push the anchor's URL, got %q", search)
	}
}

// The answer may have fewer pages than the pager the reader clicked
// (rows were deleted, a filter narrowed the result). The clicked page
// is gone, so focus lands on the current page's anchor — the pager's
// own marked position — rather than falling to <body>.
func TestE2E_IslandPageTurnFallsBackToTheCurrentPage(t *testing.T) {
	b := startBehaviorServer(t,
		`<div id="isle" data-cui-signal="apps" data-cui-signal-mode="html">`+
			string(pagerFixture(t, 1, 3, ""))+`</div>`,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/table", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, string(pagerFixture(t, 1, 2, "SHORT ANSWER")))
			})
		})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#isle [data-hui-page="3"]`)),
	); err != nil {
		t.Fatalf("clicking the page-3 anchor: %v", err)
	}
	// The swap settles first: the answer is a two-page pager, so the
	// page-3 anchor is gone.
	if !pollTrue(ctx, `!document.querySelector('#isle [data-hui-page="3"]') && !!document.querySelector('#isle [data-hui-page="2"]')`) {
		t.Fatal("the region was never swapped for the shorter answer")
	}
	const focused = `(() => {
		const el = document.querySelector('#isle [aria-current="page"]');
		return !!el && document.activeElement === el;
	})()`
	if !pollTrue(ctx, focused) {
		t.Fatal("focus did not fall to the current page's anchor when the answer dropped the clicked page")
	}
}

// A plain table's sort is a page navigation the client router owns:
// the module records nothing (no signal hook to record against) and
// intercepts nothing, and the URL changes the way a navigation's does.
func TestE2E_PlainTableSortIsTheRouters(t *testing.T) {
	plain := Table(TableProps{
		Path:    "/plain-destination",
		Columns: tableCols,
		SortBy:  "name", SortDir: SortAsc,
		Rows: []Row{
			{ID: "app-1", Cells: map[string]render.HTML{"name": render.Text("blog"), "env": render.Text("production")}},
		},
	}, nil)
	var requests atomic.Int32
	b := startBehaviorServer(t, string(plain), func(mux *http.ServeMux) {
		mux.HandleFunc("/plain-destination", func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!doctype html><html><head><title>destination</title></head><body>`+
				`<main role="main"><span id="plain-server-sentinel">server destination</span></main>`+
				`</body></html>`)
		})
	})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded — a plain table's data-hui-table marker must load it")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`[data-hui-table] th a`)),
	); err != nil {
		t.Fatalf("clicking the plain sort anchor: %v", err)
	}
	if !pollTrue(ctx, `!!document.getElementById('plain-server-sentinel')`) {
		t.Fatal("the router did not render the server's destination response")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("the router fetched the plain destination %d times, want exactly once", got)
	}
	if !pollTrue(ctx, `location.search === '?dir=desc&sort=name'`) {
		var search string
		chromedp.Do(ctx, chromedptest.EvalInto(`location.search`, &search))
		t.Fatalf("the navigation never happened, got %q", search)
	}
	if !pollTrue(ctx, `!window.__gofastr || !window.__gofastr._huiTableSwap`) {
		t.Fatal("the module recorded a sort on a plain table: a navigation is the router's, not the module's")
	}
}

// Two tables may share a signal, but each signal-bound wrapper is its own
// replacement region. A sort in the second wrapper must not focus the first
// table when both wrappers receive the same response.
func TestE2E_IslandSortSameSignalRestoresClickedRegion(t *testing.T) {
	b := startBehaviorServer(t,
		`<div id="first" data-cui-signal="apps" data-cui-signal-mode="html">`+
			string(tableFixture(t, "name", SortAsc, tableCols, ""))+`</div>`+
			`<div id="second" data-cui-signal="apps" data-cui-signal-mode="html">`+
			string(tableFixture(t, "name", SortAsc, tableCols, ""))+`</div>`,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/table", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, string(tableFixture(t, "name", SortDesc, tableCols, "SAME SIGNAL")))
			})
		})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#second [data-hui-table-sort="name"]`)),
	); err != nil {
		t.Fatalf("clicking the second table's sort anchor: %v", err)
	}
	if !pollTrue(ctx, `document.querySelector('#second [data-hui-table]').getAttribute('data-hui-table-announcement').includes('SAME SIGNAL')`) {
		t.Fatal("the shared-signal tables did not receive the endpoint's answer")
	}
	if !pollTrue(ctx, `document.activeElement === document.querySelector('#second [data-hui-table-sort="name"]')`) {
		t.Fatal("focus landed outside the table whose sort was clicked")
	}
}

// A failed sort leaves its record pending until the reader acts again. A
// non-sort RPC in the same replacement region is that next act, so its
// answer must not restore the old sort's focus or announcement.
func TestE2E_FailedSortThenRefreshDoesNotRestoreFocus(t *testing.T) {
	initial := `<div id="isle" data-cui-signal="apps" data-cui-signal-mode="html">` +
		string(tableFixture(t, "name", SortAsc, tableCols, "")) +
		`<button id="refresh" type="button" data-cui-rpc="/__hui/refresh" data-cui-rpc-method="GET" data-cui-rpc-signal="apps">Refresh</button></div>`
	b := startBehaviorServer(t, initial,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/table", func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "sort failed", http.StatusInternalServerError)
			})
			mux.HandleFunc("/__hui/refresh", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, string(tableFixture(t, "env", SortAsc, tableCols, "REFRESH ANSWER")))
			})
		})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#isle [data-hui-table-sort="name"]`)),
	); err != nil {
		t.Fatalf("clicking the sort anchor: %v", err)
	}
	if !pollTrue(ctx, `!!window.__gofastr._huiTableSwap`) {
		t.Fatal("the failed sort did not leave the pending record for the next-act test")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`refresh`)),
	); err != nil {
		t.Fatalf("clicking the refresh RPC: %v", err)
	}
	if !pollTrue(ctx, `document.querySelector('#isle [data-hui-table-announcement]').getAttribute('data-hui-table-announcement').includes('REFRESH ANSWER')`) {
		t.Fatal("the refresh RPC did not replace the signal region")
	}
	if err := chromedp.Do(ctx, chromedp.Sleep(100*time.Millisecond)); err != nil {
		t.Fatalf("waiting for the refresh answer to settle: %v", err)
	}
	var state struct {
		Status      string `json:"status"`
		NameFocused bool   `json:"nameFocused"`
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const root = document.querySelector('#isle');
		const name = root.querySelector('[data-hui-table-sort="name"]');
		return {
			status: root.querySelector('[data-hui-table-status]').textContent,
			nameFocused: document.activeElement === name,
		};
	})()`, &state)); err != nil {
		t.Fatalf("reading the refresh outcome: %v", err)
	}
	if state.Status != "" || state.NameFocused {
		t.Fatalf("a failed sort moved focus or status during the later refresh: status=%q nameFocused=%v", state.Status, state.NameFocused)
	}
}

// A record old enough to outlive the generous cold-load/slow-response window
// cannot claim a later passive signal swap.
func TestE2E_ExpiredTableSortDoesNotRestoreFocus(t *testing.T) {
	b := startBehaviorServer(t,
		`<div id="isle" data-cui-signal="apps" data-cui-signal-mode="html">`+
			string(tableFixture(t, "name", SortAsc, tableCols, ""))+`</div>`,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/age", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, string(tableFixture(t, "name", SortDesc, tableCols, "EXPIRED ANSWER")))
			})
		})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const table = document.querySelector('#isle [data-hui-table]');
		window.__gofastr._huiTableSwap = [
			'data-hui-table-sort',
			'name',
			table.parentNode,
			performance.now() - 30001,
		];
		void fetch('/__hui/age').then(r => r.text()).then(html => window.__gofastr.setSignal('apps', html));
	})()`)); err != nil {
		t.Fatalf("starting the aged signal swap: %v", err)
	}
	if !pollTrue(ctx, `document.querySelector('#isle [data-hui-table-announcement]').getAttribute('data-hui-table-announcement').includes('EXPIRED ANSWER')`) {
		t.Fatal("the aged signal swap did not arrive")
	}
	if err := chromedp.Do(ctx, chromedp.Sleep(100*time.Millisecond)); err != nil {
		t.Fatalf("waiting for the aged answer to settle: %v", err)
	}
	var state struct {
		Status      string `json:"status"`
		NameFocused bool   `json:"nameFocused"`
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const root = document.querySelector('#isle');
		const name = root.querySelector('[data-hui-table-sort="name"]');
		return {
			status: root.querySelector('[data-hui-table-status]').textContent,
			nameFocused: document.activeElement === name,
		};
	})()`, &state)); err != nil {
		t.Fatalf("reading the aged-swap outcome: %v", err)
	}
	if state.Status != "" || state.NameFocused {
		t.Fatalf("an expired sort moved focus or status: status=%q nameFocused=%v", state.Status, state.NameFocused)
	}
}

// A signal swap that brings in a toast hands the module only the
// swapped node. The arm pass built its set of present rows from that
// node and cancelled every timer outside it, so a toast already in the
// stack never dismissed (2026-10-27 bug bash U35).
func TestE2E_SwappedToastKeepsStackTimers(t *testing.T) {
	stack := ToastStack(ToastStackProps{Label: "Notifications", Toasts: []render.HTML{
		Toast(ToastProps{ID: "toast-a", Title: "Saved", TTLMS: 2500}, nil),
	}}, nil)
	arrived := Toast(ToastProps{ID: "toast-b", Title: "Synced", TTLMS: 60000}, nil)
	b := startBehaviorServer(t,
		string(stack)+
			`<div id="isle" data-cui-signal="probe" data-cui-signal-mode="html"><p>before</p></div>`+
			`<a id="swapper" href="?s=1" data-cui-rpc="/__hui/swap" data-cui-rpc-method="GET" data-cui-rpc-signal="probe">Swap</a>`,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/swap", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, string(arrived))
			})
		})
	ctx := behaviorPage(t, b)
	const armed = `!!(window.__gofastr && window.__gofastr._toastTimers && window.__gofastr._toastTimers.size === 1)`
	if !pollTrue(ctx, armed) {
		t.Fatal("the stack's toast never armed its timer")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(`swapper`))); err != nil {
		t.Fatalf("clicking the swap anchor: %v", err)
	}
	const swappedWhileAlive = `!!document.querySelector('#isle #toast-b[data-hui-toast-id]') &&
		!!document.getElementById('toast-a') && !document.getElementById('toast-a').hasAttribute('data-hui-toast-leaving')`
	if !pollTrue(ctx, swappedWhileAlive) {
		t.Fatal("the swapped toast was never armed while the stack's toast was still showing")
	}
	const dismissed = `!document.getElementById('toast-a') || document.getElementById('toast-a').hasAttribute('data-hui-toast-leaving')`
	if !pollTrue(ctx, dismissed) {
		t.Fatal("the stack's toast outlived its 2.5 s lifetime: the swap's arm pass cancelled its timer")
	}
}

// A swap that replaces a stack row with a new node under the same id
// must arm the new node: the record kept for the row that left would
// otherwise read as "already armed" and the new toast never dismisses.
func TestE2E_ReswappedToastArmsAfresh(t *testing.T) {
	var swaps atomic.Int32
	// The stack's own long-lived row is the marker that loads the module.
	stack := ToastStack(ToastStackProps{Label: "Notifications", Toasts: []render.HTML{
		Toast(ToastProps{ID: "toast-a", Title: "Saved", TTLMS: 60000}, nil),
	}}, nil)
	b := startBehaviorServer(t,
		string(stack)+
			`<div id="isle" data-cui-signal="probe" data-cui-signal-mode="html"><p>before</p></div>`+
			`<a id="swapper" href="?s=1" data-cui-rpc="/__hui/swap" data-cui-rpc-method="GET" data-cui-rpc-signal="probe">Swap</a>`,
		func(mux *http.ServeMux) {
			mux.HandleFunc("/__hui/swap", func(w http.ResponseWriter, r *http.Request) {
				ttl, title := 60000, "First"
				if swaps.Add(1) > 1 {
					ttl, title = 1500, "Second"
				}
				// The module stamps a server row's registry id onto it, so
				// HTML serialized from the live page carries that id: both
				// responses name the same one.
				row := string(Toast(ToastProps{ID: "toast-b", Title: title, TTLMS: ttl}, nil))
				row = strings.Replace(row, "<div ", `<div data-hui-toast-id="s-kept" `, 1)
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, row)
			})
		})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr._toastTimers && window.__gofastr._toastTimers.size === 1)`) {
		t.Fatal("the stack's toast never armed its timer")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(`swapper`))); err != nil {
		t.Fatalf("first swap: %v", err)
	}
	const armedB = `window.__gofastr._toastTimers.has('s-kept')`
	if !pollTrue(ctx, armedB) {
		t.Fatal("the first swapped toast never armed")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(`swapper`))); err != nil {
		t.Fatalf("second swap: %v", err)
	}
	const second = `!!document.getElementById('toast-b') && document.getElementById('toast-b').textContent.includes('Second')`
	if !pollTrue(ctx, second) {
		t.Fatal("the second swap never landed")
	}
	const gone = `!document.getElementById('toast-b') || document.getElementById('toast-b').hasAttribute('data-hui-toast-leaving')`
	if !pollTrue(ctx, gone) {
		t.Fatal("the replacement toast outlived its 1.5 s lifetime: the departed row's record kept it from arming")
	}
}

func lazyHydrationServer(t *testing.T, body string, hits *sync.Map) *httptest.Server {
	t.Helper()
	base := widget.HydrationHandler()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__gofastr/", func(w http.ResponseWriter, r *http.Request) {
		v, _ := hits.LoadOrStore(r.URL.Path, new(atomic.Int32))
		v.(*atomic.Int32).Add(1)
		base.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /spacer.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		fmt.Fprint(w, `.spacer{height:2600px;}`)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>lazy</title><link rel="stylesheet" href="/spacer.css"></head><body>`+body+`</body></html>`)
	})
	srv := httptest.NewServer(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(mux))
	t.Cleanup(srv.Close)
	return srv
}

func hitCount(hits *sync.Map, path string) int32 {
	if v, ok := hits.Load(path); ok {
		return v.(*atomic.Int32).Load()
	}
	return 0
}

func TestE2E_LazyHydration(t *testing.T) {
	t.Run("interaction click and keydown replay under strict CSP and Trusted Types", checkLazyInteractionReplay)
	t.Run("visible loads below-the-fold scoped root on scroll", func(t *testing.T) {
		checkLazyDeferredTrigger(t, "below", "visible", `<div class="spacer">Spacer</div>`, `document.getElementById('below').scrollIntoView()`)
	})
	t.Run("hover warms scoped root without click", func(t *testing.T) {
		checkLazyDeferredTrigger(t, "harea", "hover", "", `document.querySelector('#harea-tab-0').dispatchEvent(new PointerEvent('pointerover', {bubbles:true}))`)
	})
	t.Run("idle loads document hydration automatically", checkLazyIdleLoad)
	t.Run("fill-input click, JSON form submit, and multi-input sequence replay", checkLazyControlsAndInputReplay)
	t.Run("tree keyboard, slider input, and native Space/Enter preservation", checkLazyTreeSliderAndKeys)
	t.Run("disclosure summary, RPC checkbox, confirm submitter, and submit replay order", checkLazyDisclosureConfirmAndSubmitOrder)
	t.Run("input during a wait joins the queue, and questions can be answered", checkLazyQueueWhileWaiting)
	t.Run("keys and clicks the live control ignores stay the browser's", checkLazyLeavesBrowserInput)
	t.Run("a loaded module does not see events queued behind a slow one", func(t *testing.T) {
		checkLazyHoldsTagInput(t, "/__gofastr/runtime/headless-tabs.js", func(tags string) string {
			return `<form method="post" action="/save" enctype="application/json">` + tags + `<button id="save">Save</button></form>` + string(tabsStrip("held", "One", "Two")) + widget.HydrationTagLazy("interaction")
		})
		checkLazyHoldsTagInput(t, "/__gofastr/hydration-root.js", func(tags string) string {
			return `<script defer src="/__gofastr/runtime/headless-collections.js"></script><main id="area">` + tags + `</main>` + widget.HydrationTagForLazy("area", "interaction")
		})
	})
	t.Run("duplicate root skips startup and foreign scripts are refused", checkLazyFailClosedGuards)
	t.Run("registered keys start a standalone page and input helpers are captured", checkLazyRegisteredKeyAndInputHelpers)
}

func checkLazyInteractionReplay(t *testing.T) {
	var hits sync.Map
	body := `<button id="outside" data-cui-signal-inc="n">Out</button>` +
		`<main id="area"><a id="plain" href="#plain">Plain</a>` +
		string(tabsStrip("area", "One", "Two")) +
		`<button id="inc" data-cui-signal-inc="n">Inc</button><output id="count" data-cui-signal="n">0</output></main>` +
		widget.HydrationTagForLazy("area", "interaction")
	srv := lazyHydrationServer(t, body, &hits)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, `document.readyState === 'complete'`, "page never loaded")
	time.Sleep(150 * time.Millisecond)

	if hitCount(&hits, "/__gofastr/hydration-root.js") != 0 || hitCount(&hits, "/__gofastr/runtime/headless-tabs.js") != 0 {
		t.Fatalf("lazy interaction loaded runtime eagerly: root=%d tabs=%d",
			hitCount(&hits, "/__gofastr/hydration-root.js"), hitCount(&hits, "/__gofastr/runtime/headless-tabs.js"))
	}
	// Outside click and plain <a href> stay unblocked and do not trigger loading.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("outside")), chromedp.Click(chromedp.ID("plain")))
	time.Sleep(100 * time.Millisecond)
	if !evalBool(t, ctx, `location.hash === '#plain'`) {
		t.Fatal("plain link inside lazy root did not navigate natively")
	}
	if hitCount(&hits, "/__gofastr/hydration-root.js") != 0 {
		t.Fatal("outside button or plain link triggered lazy root load")
	}
	// First click on tab-1 loads hydration-root.js + headless-tabs.js and replays the click.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("area-tab-1")))
	mustPoll(t, ctx, `document.querySelector('#area-tab-1').getAttribute('aria-selected') === 'true' && !document.querySelector('#area-panel-1').hasAttribute('hidden')`,
		"first click on lazy tab was not replayed")
	if hitCount(&hits, "/__gofastr/hydration-root.js") != 1 || hitCount(&hits, "/__gofastr/runtime/headless-tabs.js") != 1 {
		t.Fatalf("unexpected script counts: root=%d tabs=%d",
			hitCount(&hits, "/__gofastr/hydration-root.js"), hitCount(&hits, "/__gofastr/runtime/headless-tabs.js"))
	}
	// Subsequent signal click increments exactly once (proving listener teardown + shared Trusted Types policy).
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("inc")))
	mustPoll(t, ctx, `document.querySelector('#count').textContent === '1'`, "signal click after lazy boot failed")

	// Keyboard ArrowRight replay on a fresh lazy root.
	var keyHits sync.Map
	keySrv := lazyHydrationServer(t, `<main id="karea">`+string(tabsStrip("karea", "A", "B"))+`</main>`+widget.HydrationTagForLazy("karea", "interaction"), &keyHits)
	kctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, kctx, chromedp.Navigate(keySrv.URL))
	mustPoll(t, kctx, `document.readyState === 'complete'`, "key page never loaded")
	mustFocus(t, kctx, "#karea-tab-0")
	dispatchKey(t, kctx, "", "ArrowRight")
	mustPoll(t, kctx, `document.querySelector('#karea-tab-1').getAttribute('aria-selected') === 'true' && !document.querySelector('#karea-panel-1').hasAttribute('hidden')`,
		"ArrowRight on lazy tab was not replayed")
}

func checkLazyDeferredTrigger(t *testing.T, id, mode, prefix, triggerExpr string) {
	t.Helper()
	var hits sync.Map
	body := prefix + `<button id="off-root">Out</button><main id="` + id + `">` + string(tabsStrip(id, "One", "Two")) + `</main>` +
		widget.HydrationTagForLazy(id, mode)
	srv := lazyHydrationServer(t, body, &hits)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, `document.readyState === 'complete'`, mode+" page never loaded")
	mustEval(t, ctx, `for (const e of [new PointerEvent('pointerover', {bubbles:true}), new FocusEvent('focusin', {bubbles:true})]) document.getElementById('off-root').dispatchEvent(e)`)
	time.Sleep(150 * time.Millisecond)
	if hitCount(&hits, "/__gofastr/hydration-root.js") != 0 {
		t.Fatalf("%s root loaded before trigger", mode)
	}
	mustEval(t, ctx, triggerExpr)
	mustPoll(t, ctx, modLoadedExpr(TabsBehaviorName), mode+" root never loaded after trigger")
}

func checkLazyIdleLoad(t *testing.T) {
	var hits sync.Map
	body := `<main>` + string(tabsStrip("idle", "One", "Two")) + `</main>` + widget.HydrationTagLazy("idle")
	srv := lazyHydrationServer(t, body, &hits)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, modLoadedExpr(TabsBehaviorName), "idle hydration tag never loaded")
	if hitCount(&hits, "/__gofastr/hydration.js") != 1 {
		t.Fatalf("idle hydration.js hits = %d, want 1", hitCount(&hits, "/__gofastr/hydration.js"))
	}
}

func checkLazyControlsAndInputReplay(t *testing.T) {
	var hits sync.Map
	var jsonCT atomic.Value
	base := widget.HydrationHandler()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__gofastr/", func(w http.ResponseWriter, r *http.Request) {
		v, _ := hits.LoadOrStore(r.URL.Path, new(atomic.Int32))
		v.(*atomic.Int32).Add(1)
		base.ServeHTTP(w, r)
	})
	mux.HandleFunc("POST /json-save", func(w http.ResponseWriter, r *http.Request) {
		jsonCT.Store(r.Header.Get("Content-Type"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	})
	body := `<input id="target-in" type="text"><button id="fill-btn" type="button" data-cui-fill-input="#target-in" data-cui-fill-text="hello">Fill</button>` +
		`<form id="jform" method="post" action="/json-save" enctype="application/json"><input name="x" type="email" multiple value="a@b.test"><button id="jsub" type="submit">Send</button></form>` +
		widget.HydrationTagLazy("interaction")
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>lazy-controls</title></head><body>`+body+`</body></html>`)
	})
	srv := httptest.NewServer(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(mux))
	t.Cleanup(srv.Close)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, `document.readyState === 'complete'`, "controls page never loaded")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("fill-btn")))
	mustPoll(t, ctx, `document.getElementById('target-in').value === 'hello'`, "fill-input click was not captured and replayed")

	// Fresh page for JSON form submission capture.
	jctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, jctx, chromedp.Navigate(srv.URL))
	mustPoll(t, jctx, `document.readyState === 'complete'`, "json form page never loaded")
	chromedptest.MustDo(t, jctx, chromedp.Click(chromedp.ID("jsub")))
	mustPoll(t, jctx, `window.__gofastr?.loadedModules?.rpc === true`, "JSON form submit did not load runtime and rpc")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && jsonCT.Load() == nil {
		time.Sleep(25 * time.Millisecond)
	}
	if ct, _ := jsonCT.Load().(string); !strings.Contains(ct, "application/json") {
		t.Fatalf("JSON form POST Content-Type = %q, want application/json", ct)
	}
	checkLazyInputSequenceReplay(t)
}

func checkLazyInputSequenceReplay(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	releaseJS := sync.OnceFunc(func() { close(release) })
	base := widget.HydrationHandler()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__gofastr/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/hydration.js" {
			started <- struct{}{}
			<-release
		}
		base.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		fmt.Fprint(w, `window.__seen=[];window.__fileSeen=0;window.__msSeen=[];document.addEventListener('input',e=>{if(window.__gofastr&&e.target.id==='seq')window.__seen.push(e.target.value);});document.addEventListener('change',e=>{if(!window.__gofastr)return;if(e.target.id==='up')window.__fileSeen++;if(e.target.id==='ms')window.__msSeen=[...e.target.selectedOptions].map(o=>o.value);});`)
	})
	body := `<div data-component="probe"><input id="seq" data-bind="q" data-action-input="type"></div>` +
		`<div data-hui-field><input id="up" type="file"><select id="ms" multiple><option value="a">A</option><option value="b">B</option></select></div>` +
		`<button id="after-file" data-cui-signal-inc="n">+</button><output id="n-out" data-cui-signal="n">0</output>` +
		`<script defer src="/app.js"></script>` + widget.HydrationTagLazy("interaction")
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>lazy-seq</title></head><body>`+body+`</body></html>`)
	})
	srv := httptest.NewServer(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(mux))
	t.Cleanup(srv.Close)
	t.Cleanup(releaseJS)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, `Array.isArray(window.__seen) && document.readyState === 'complete'`, "seq page never loaded")
	mustEval(t, ctx, `(() => {
		const el = document.getElementById('seq');
		el.value = 'a end'; el.dispatchEvent(new Event('input', {bubbles:true}));
		el.value = 'ab end'; el.focus(); el.setSelectionRange(2, 2); el.dispatchEvent(new Event('input', {bubbles:true}));
		const ms = document.getElementById('ms');
		ms.options[0].selected = true; ms.options[1].selected = true;
		ms.dispatchEvent(new Event('change', {bubbles:true}));
		const up = document.getElementById('up'), dt = new DataTransfer();
		dt.items.add(new File(['hi'], 'note.txt', {type:'text/plain'}));
		up.files = dt.files;
		up.dispatchEvent(new Event('change', {bubbles:true}));
		document.getElementById('after-file').click();
		el.focus(); el.setSelectionRange(2, 2);
	})()`)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("hydration.js was never requested on input")
	}
	releaseJS()
	mustPoll(t, ctx, `window.__seen.join(',') === 'a end,ab end' && document.getElementById('seq').value === 'ab end' && document.getElementById('seq').selectionStart === 2 && document.getElementById('seq').selectionEnd === 2 && window.__msSeen.join(',') === 'a,b' && [...document.getElementById('ms').selectedOptions].map(o=>o.value).join(',') === 'a,b' && window.__fileSeen === 1 && document.getElementById('n-out').textContent === '1'`, "queued input/caret/multiselect/file/click sequence did not replay cleanly")
	checkLazyMountActionFiresOnce(t)
}

func checkLazyMountActionFiresOnce(t *testing.T) {
	base := widget.HydrationHandler()
	mux := http.NewServeMux()
	mux.Handle("GET /__gofastr/", base)
	mux.HandleFunc("GET /__gofastr/widget/mountprobe.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		fmt.Fprint(w, `window.__mounted=[];window.__gofastr.register('mountprobe',{init(p){window.__mounted.push(p.tag);}});`)
	})
	mux.HandleFunc("GET /__gofastr/widget/missing.js", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "blocked", http.StatusNotFound)
	})
	scripts := `/__gofastr/hydration.js /__gofastr/widget/mountprobe.js /__gofastr/widget/missing.js`
	body := `<div data-component="mountprobe"><div data-action-mount="init" data-param-tag="ok"></div><button id="go" data-cui-signal-inc="n">Go</button><output id="go-out" data-cui-signal="n">0</output></div>` +
		`<script defer src="/__gofastr/lazy.js?v=` + widget.LazyHash() + `" data-cui-lazy="interaction" data-cui-lazy-scripts="` + scripts + `"></script>`
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>lazy-mount</title></head><body>`+body+`</body></html>`)
	})
	srv := httptest.NewServer(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(mux))
	t.Cleanup(srv.Close)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, `document.readyState === 'complete'`, "mount page never loaded")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("go")))
	mustPoll(t, ctx, `Array.isArray(window.__mounted) && window.__mounted.length === 1 && window.__mounted[0] === 'ok' && document.getElementById('go-out').textContent === '1'`, "deferred data-action-mount or initial click did not run with partial script failure")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("go")))
	mustPoll(t, ctx, `document.getElementById('go-out').textContent === '2'`, "capture listeners stayed stuck after one lazy script failed")
}

func checkLazyTreeSliderAndKeys(t *testing.T) {
	// 1. Cold headless.Tree keyboard expansion (ArrowRight), printable typeahead, and sequential ArrowDown x2 on [role="treeitem"].
	treeHTML := string(Tree(TreeProps{ID: "t", Label: "Files", Nodes: []TreeNode{
		{ID: "dir", Label: "src", Children: []TreeNode{{ID: "f1", Label: "main.go"}}},
		{ID: "mid", Label: "middle"},
		{ID: "z", Label: "zebra"},
	}}, nil))
	var treeHits sync.Map
	treeSrv := lazyHydrationServer(t, `<main>`+treeHTML+`</main>`+widget.HydrationTagLazy("interaction"), &treeHits)
	tctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, tctx, chromedp.Navigate(treeSrv.URL))
	mustPoll(t, tctx, `document.readyState === 'complete'`, "tree page never loaded")
	mustFocus(t, tctx, `[role="treeitem"]`)
	dispatchKey(t, tctx, "", "ArrowRight")
	mustPoll(t, tctx, `document.querySelector('[role="treeitem"]').getAttribute('aria-expanded') === 'true'`, "cold Tree ArrowRight did not hydrate and expand")

	taCtx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, taCtx, chromedp.Navigate(treeSrv.URL))
	mustPoll(t, taCtx, `document.readyState === 'complete'`, "tree typeahead page never loaded")
	mustFocus(t, taCtx, `[role="treeitem"]`)
	dispatchKey(t, taCtx, "", "z")
	mustPoll(t, taCtx, `document.activeElement?.textContent?.trim() === 'zebra'`, "cold Tree printable typeahead did not hydrate and move focus")

	seqCtx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, seqCtx, chromedp.Navigate(treeSrv.URL))
	mustPoll(t, seqCtx, `document.readyState === 'complete'`, "tree sequential nav page never loaded")
	mustEval(t, seqCtx, `(() => {
		const el = document.querySelector('[role="treeitem"]');
		el.focus();
		el.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowDown', bubbles:true, cancelable:true}));
		el.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowDown', bubbles:true, cancelable:true}));
	})()`)
	mustPoll(t, seqCtx, `document.activeElement?.textContent?.trim() === 'zebra'`, "sequential ArrowDown x2 on cold Tree did not retarget to updated focus")

	// 2. Cold headless.Slider input triggers hydration and updates sibling output.
	sliderHTML := string(Slider(SliderProps{ID: "vol", Name: "vol", Label: "Volume", Min: 0, Max: 100, Value: 40, ShowValue: true}, nil))
	var sHits sync.Map
	sSrv := lazyHydrationServer(t, `<main id="sroot">`+sliderHTML+`</main>`+widget.HydrationTagForLazy("sroot", "interaction"), &sHits)
	sctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, sctx, chromedp.Navigate(sSrv.URL))
	mustPoll(t, sctx, `document.readyState === 'complete'`, "slider page never loaded")
	mustEval(t, sctx, `const el = document.getElementById('vol'); el.value = '75'; el.dispatchEvent(new Event('input', {bubbles:true}));`)
	mustPoll(t, sctx, `document.querySelector('[data-hui-slider-output]')?.textContent === '75'`, "cold Slider input did not hydrate and sync output")

	// 3. Cold headless.Resizable separator Home key and pointerdown both hydrate.
	rzHTML := string(Resizable(ResizableProps{ID: "rz", Axis: "vertical", Label: "Pane", Min: 200, Max: 600, Initial: 300, Step: 24}, nil, render.Raw("<p>Body</p>")))
	var rHits sync.Map
	rSrv := lazyHydrationServer(t, `<main>`+rzHTML+`</main>`+widget.HydrationTagLazy("interaction"), &rHits)
	rctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, rctx, chromedp.Navigate(rSrv.URL))
	mustPoll(t, rctx, `document.readyState === 'complete'`, "resizable page never loaded")
	mustFocus(t, rctx, `[role="separator"]`)
	dispatchKey(t, rctx, "", "Home")
	mustPoll(t, rctx, `document.querySelector('[data-hui-resizable-pane]')?.style.getPropertyValue('--hui-resizable-size') === '200px'`, "cold Resizable separator Home did not hydrate and resize")

	pctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, pctx, chromedp.Navigate(rSrv.URL))
	mustPoll(t, pctx, `document.readyState === 'complete'`, "resizable pointer page never loaded")
	mustEval(t, pctx, `document.querySelector('[role="separator"]').dispatchEvent(new PointerEvent('pointerdown', {bubbles:true}));`)
	mustPoll(t, pctx, `window.__gofastr?.loadedModules?.['headless-resizable'] === true`, "cold Resizable separator pointerdown did not hydrate")

	// 4. Document-wide global shortcut (data-hui-shortcut-focus="/") hydrates and focuses target from body.
	var scHits sync.Map
	scSrv := lazyHydrationServer(t, `<main><input id="gsearch" type="search" data-hui-shortcut-focus="/"></main>`+widget.HydrationTagLazy("interaction"), &scHits)
	scCtx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, scCtx, chromedp.Navigate(scSrv.URL))
	mustPoll(t, scCtx, `document.readyState === 'complete'`, "shortcut page never loaded")
	mustEval(t, scCtx, `document.body.dispatchEvent(new KeyboardEvent('keydown', {key:'/', bubbles:true, cancelable:true}));`)
	mustPoll(t, scCtx, `document.activeElement?.id === 'gsearch'`, "global shortcut '/' on cold page did not hydrate and focus target")

	// 5. Cold headless.TagInput Enter, paste, IME composition, and blur commit without submitting enclosing form.
	tagHTML := string(TagInput(TagInputProps{ID: "tags", Name: "tags", Label: "Tags"}, nil))
	var tagHits sync.Map
	tagSrv := lazyHydrationServer(t, `<main><form id="tform" action="/never-submit">`+tagHTML+`<button id="after-tag" type="button">Next</button></form></main>`+widget.HydrationTagLazy("interaction"), &tagHits)
	tagCtx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, tagCtx, chromedp.Navigate(tagSrv.URL))
	mustPoll(t, tagCtx, `document.readyState === 'complete'`, "taginput page never loaded")
	mustFocus(t, tagCtx, `[data-hui-tag-input-field]`)
	chromedptest.MustDo(t, tagCtx, chromedp.SendKeys(`[data-hui-tag-input-field]`, "alpha\r"))
	mustPoll(t, tagCtx, `document.querySelector('input[type="hidden"][name="tags"][value="alpha"]') !== null && location.pathname === '/'`, "cold TagInput Enter did not commit chip or submitted form")
	chromedptest.MustDo(t, tagCtx, chromedp.Navigate(tagSrv.URL))
	mustPoll(t, tagCtx, `document.readyState === 'complete' && window.__gofastr === undefined`, "taginput reload did not reset lazy state")
	mustEval(t, tagCtx, `(() => { const f = document.querySelector('[data-hui-tag-input-field]'); f.value = 'beta,gamma'; f.dispatchEvent(new InputEvent('input', {bubbles:true, inputType:'insertFromPaste', data:'beta,gamma'})); })()`)
	mustPoll(t, tagCtx, `document.querySelector('input[type="hidden"][name="tags"][value="beta"]') !== null && document.querySelector('input[type="hidden"][name="tags"][value="gamma"]') !== null && document.querySelector('[data-hui-tag-input-field]').value === ''`, "cold TagInput paste did not preserve inputType to commit all pasted tags")
	chromedptest.MustDo(t, tagCtx, chromedp.Navigate(tagSrv.URL))
	mustPoll(t, tagCtx, `document.readyState === 'complete' && window.__gofastr === undefined`, "taginput second reload did not reset lazy state")
	mustEval(t, tagCtx, `(() => { const f = document.querySelector('[data-hui-tag-input-field]'); f.value = 'ime,'; f.dispatchEvent(new InputEvent('input', {bubbles:true, inputType:'insertCompositionText', data:'ime,', isComposing:true})); })()`)
	mustPoll(t, tagCtx, `window.__gofastr !== undefined && document.querySelector('input[type="hidden"][name="tags"]') === null && document.querySelector('[data-hui-tag-input-field]').value === 'ime,'`, "cold TagInput composing input bypassed isComposing guard")
	chromedptest.MustDo(t, tagCtx, chromedp.Navigate(tagSrv.URL))
	mustPoll(t, tagCtx, `document.readyState === 'complete' && window.__gofastr === undefined`, "taginput third reload did not reset lazy state")
	chromedptest.MustDo(t, tagCtx, chromedp.Click(chromedp.CSS(`[data-hui-tag-input-field]`)))
	if !evalBool(t, tagCtx, `window.__gofastr === undefined && document.activeElement?.matches('[data-hui-tag-input-field]')`) {
		t.Fatal("clicking TagInput field should focus it without booting lazy runtime")
	}
	mustEval(t, tagCtx, `(() => { const f = document.querySelector('[data-hui-tag-input-field]'); f.value = 'tabbed'; f.dispatchEvent(new InputEvent('input', {bubbles:true, inputType:'insertText', data:'tabbed'})); document.getElementById('after-tag').focus(); })()`)
	mustPoll(t, tagCtx, `document.activeElement?.id === 'after-tag' && document.querySelector('input[type="hidden"][name="tags"][value="tabbed"]') !== null && document.querySelector('[data-hui-tag-input-field]').value === ''`, "cold TagInput blur did not commit draft or blocked focus movement")

	// 5b. Cold headless.DatePicker PageDown and Shift+PageUp navigate month/year instead of scrolling.
	dpHTML := string(DatePicker(DatePickerProps{ID: "dp", Label: "Date", Name: "d", Month: "2026-11", Island: Island{Endpoint: "/island/cal", Signal: "dp-cal"}}, nil))
	var dpHits sync.Map
	dpSrv := lazyHydrationServer(t, `<main>`+dpHTML+`</main>`+widget.HydrationTagLazy("interaction"), &dpHits)
	dpCtx := behaviorBrowserCtx(t)
	dpSpy := `window.__dpNav=[];document.addEventListener('click',e=>{const a=e.target.closest&&e.target.closest('[data-hui-datepicker-nav]');if(a){e.preventDefault();e.stopImmediatePropagation();window.__dpNav.push(a.dataset.huiDatepickerNav);}},true);`
	chromedptest.MustDo(t, dpCtx, chromedp.Navigate(dpSrv.URL))
	mustPoll(t, dpCtx, `document.readyState === 'complete' && window.__gofastr === undefined`, "datepicker page never loaded")
	mustEval(t, dpCtx, dpSpy)
	if evalBool(t, dpCtx, `(() => { const d = document.querySelector('[data-hui-date]'); d.focus(); return d.dispatchEvent(new KeyboardEvent('keydown', {key:'PageDown', bubbles:true, cancelable:true})); })()`) {
		t.Fatal("cold DatePicker PageDown was not prevented by lazy keydown capture")
	}
	mustPoll(t, dpCtx, `window.__dpNav.includes('next-month')`, "cold DatePicker PageDown did not trigger next-month navigation")
	chromedptest.MustDo(t, dpCtx, chromedp.Navigate(dpSrv.URL))
	mustPoll(t, dpCtx, `document.readyState === 'complete' && window.__gofastr === undefined`, "datepicker reload did not reset lazy state")
	mustEval(t, dpCtx, dpSpy)
	if evalBool(t, dpCtx, `(() => { const d = document.querySelector('[data-hui-date]'); d.focus(); return d.dispatchEvent(new KeyboardEvent('keydown', {key:'PageUp', shiftKey:true, bubbles:true, cancelable:true})); })()`) {
		t.Fatal("cold DatePicker Shift+PageUp was not prevented by lazy keydown capture")
	}
	mustPoll(t, dpCtx, `window.__dpNav.includes('prev-year')`, "cold DatePicker Shift+PageUp did not trigger prev-year navigation")
	chromedptest.MustDo(t, dpCtx, chromedp.Navigate(dpSrv.URL))
	mustPoll(t, dpCtx, `document.readyState === 'complete' && window.__gofastr === undefined`, "datepicker third reload did not reset lazy state")
	mustEval(t, dpCtx, `(() => { const d = document.querySelector('[data-hui-date="2026-11-10"]'); d.focus(); d.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowRight', bubbles:true, cancelable:true})); d.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowRight', bubbles:true, cancelable:true})); })()`)
	mustPoll(t, dpCtx, `document.activeElement?.dataset?.huiDate === '2026-11-12'`, "cold DatePicker double ArrowRight did not retarget focus to 2026-11-12")

	// 6. IME composition, ArrowLeft caret movement, Space in cold combobox, and Enter in textarea[data-cui-clear-on-esc].
	var cHits sync.Map
	cSrv := lazyHydrationServer(t, `<main><div data-hui-combobox><input id="cb" role="combobox" data-hui-combobox-input value="abc"></div><textarea id="cl-ta" data-cui-clear-on-esc>hi</textarea></main>`+widget.HydrationTagLazy("interaction"), &cHits)
	cctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, cctx, chromedp.Navigate(cSrv.URL))
	mustPoll(t, cctx, `document.readyState === 'complete'`, "combobox page never loaded")
	if !evalBool(t, cctx, `(() => { const ta = document.getElementById('cl-ta'); ta.focus(); return ta.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true})); })()`) {
		t.Fatal("Enter in textarea[data-cui-clear-on-esc] was cancelled by lazy keydown capture")
	}
	if !evalBool(t, cctx, `(() => { const cb = document.getElementById('cb'); cb.focus(); return cb.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', isComposing:true, bubbles:true, cancelable:true})); })()`) {
		t.Fatal("IME composing keydown was cancelled by lazy keydown capture")
	}
	mustEval(t, cctx, `document.getElementById('cb').setSelectionRange(3, 3);`)
	chromedptest.MustDo(t, cctx, chromedp.KeyEvent("\u0302"))
	chromedptest.MustDo(t, cctx, chromedp.SendKeys(chromedp.ID("cb"), " "))
	mustPoll(t, cctx, `document.getElementById('cb').value === 'ab c' && window.__gofastr !== undefined`, "ArrowLeft caret movement or Space in cold combobox input was swallowed")
}

func waitAtomicContains(t *testing.T, v *atomic.Value, wants []string, label string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if s, ok := v.Load().(string); ok {
			for _, w := range wants {
				if strings.Contains(s, w) {
					return
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	got, _ := v.Load().(string)
	t.Fatalf("%s: got %q, want one of %v", label, got, wants)
}

// lazyPage is one cold document whose server records what it is sent and can
// hold back the script of the module named by slow.
type lazyPage struct {
	ctx                           context.Context
	url                           string
	checked, saved, slow, missing atomic.Value
	gate                          sync.RWMutex
	log                           atomic.Value // every save since the last start
	logMu                         sync.Mutex
}

func newLazyPage(t *testing.T) *lazyPage {
	t.Helper()
	p := &lazyPage{ctx: behaviorBrowserCtx(t)}
	p.log.Store("")
	rtJS, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	tagHTML := string(TagInput(TagInputProps{ID: "tags", Name: "tags", Label: "Tags"}, nil))
	mux := http.NewServeMux()
	base := widget.HydrationHandler()
	mux.HandleFunc("GET /__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write([]byte(rtJS))
	})
	mux.HandleFunc("GET /__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		if name == p.slow.Load() {
			time.Sleep(300 * time.Millisecond)
			p.gate.RLock()
			defer p.gate.RUnlock()
		}
		if name == p.missing.Load() {
			http.NotFound(w, r)
			return
		}
		if src, ok := runtime.Module(name); ok {
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			_, _ = w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("GET /__gofastr/", base.ServeHTTP)
	mux.HandleFunc("POST /rpc/toggle", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p.checked.Store(string(body))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	})
	saveTags := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p.saved.Store(string(body))
		p.logMu.Lock()
		p.log.Store(p.log.Load().(string) + string(body))
		p.logMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}
	mux.HandleFunc("POST /save-tags", saveTags)
	mux.HandleFunc("POST /kiln/tool/save", saveTags)
	page7 := `<!doctype html><html><body><main>` +
		`<details id="disc" data-hui-disclosure><summary id="dsum">More</summary><p>Body</p></details>` +
		`<form id="rcbf"><input id="rcb" type="checkbox" name="flag" value="1" data-cui-rpc="/rpc/toggle" data-cui-rpc-method="POST"></form>` +
		`<form id="cf" method="post" action="/save-tags" enctype="application/json"><button id="csub" type="submit" data-cui-confirm="Sure?">Delete</button></form>` +
		`<template data-cui-confirm-dialog><dialog><p data-cui-confirm-part="message"></p><button type="button" data-cui-confirm-part="cancel">No</button><button type="button" data-cui-confirm-part="accept">Yes</button><button type="button" data-cui-confirm-part="accept-danger">Yes</button></dialog></template>` +
		`<details id="rmenu" open data-hui-menu><summary>Sort</summary><div role="menu"><button id="mr1" type="button" role="menuitemradio" aria-checked="true" tabindex="0">Alpha</button><button id="mr2" type="button" role="menuitemradio" aria-checked="false" tabindex="-1">Beta</button></div></details>` +
		`<form id="tsave" method="post" action="/save-tags" enctype="application/json">` + tagHTML + `<input id="tsave-note" name="note" value="BEFORE"><button id="tsave-btn" type="submit">Save</button></form>` +
		`<button id="warm-sig" type="button" data-cui-signal-inc="w">Warm</button>` +
		`<button id="fill-after" type="button" data-cui-fill-input="#tsave-note" data-cui-fill-text="AFTER">Fill</button>` +
		`</main>` + strings.Replace(widget.HydrationTagLazy("interaction"), "/__gofastr/hydration.js", "/__gofastr/runtime.js", 1) + `</body></html>`
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page7)
	})
	s7 := httptest.NewServer(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(mux))
	t.Cleanup(s7.Close)
	p.url = s7.URL
	return p
}

func (p *lazyPage) reload(t *testing.T, label string) {
	t.Helper()
	chromedptest.MustDo(t, p.ctx, chromedp.Navigate(p.url))
	mustPoll(t, p.ctx, `document.readyState === 'complete' && window.__gofastr === undefined`, label)
}

// start reloads the page and runs js on it in one task, so all of it is queued.
func (p *lazyPage) start(t *testing.T, label, js string) {
	t.Helper()
	p.saved.Store("")
	p.reload(t, label)
	p.log.Store("")
	mustEval(t, p.ctx, `(() => {
		window.type = (id, v) => { const c = document.getElementById(id); c.value = v; c.dispatchEvent(new InputEvent('input', {bubbles:true})); };
		window.press = (id) => document.getElementById(id).click();
		`+js+`
	})()`)
}

func checkLazyDisclosureConfirmAndSubmitOrder(t *testing.T) {
	p := newLazyPage(t)
	ctx7 := p.ctx
	reload := func(label string) { t.Helper(); p.reload(t, label) }

	// 7a. Cold disclosure summary opens natively and loads headless-disclosure.
	reload("page7 never loaded")
	chromedptest.MustDo(t, ctx7, chromedp.Click(chromedp.ID("dsum")))
	mustPoll(t, ctx7, `document.getElementById('disc').open === true && document.getElementById('dsum').getAttribute('aria-expanded') === 'true'`, "cold disclosure summary did not open or load headless-disclosure")

	// 7b. Cold RPC checkbox toggles checked state once on replay and dispatches RPC with new state.
	reload("page7 reload b failed")
	chromedptest.MustDo(t, ctx7, chromedp.Click(chromedp.ID("rcb")))
	mustPoll(t, ctx7, `document.getElementById('rcb').checked === true && window.__gofastr?.loadedModules?.rpc === true`, "cold RPC checkbox did not toggle or load rpc")
	waitAtomicContains(t, &p.checked, []string{"flag=1", `"flag":"1"`}, "cold RPC checkbox")

	// 7c. Cold confirm submitter opens confirm dialog and submits on accept.
	reload("page7 reload c failed")
	chromedptest.MustDo(t, ctx7, chromedp.Click(chromedp.ID("csub")))
	mustPoll(t, ctx7, `document.querySelector('body > dialog[open] [data-cui-confirm-part="accept"]') !== null`, "cold confirm submitter did not open confirm dialog")

	// 7d. Cold menuitemradio ArrowDown captures and moves focus to second radio item.
	reload("page7 reload d failed")
	if evalBool(t, ctx7, `(() => { const r = document.getElementById('mr1'); r.focus(); return r.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowDown', bubbles:true, cancelable:true})); })()`) {
		t.Fatal("cold menuitemradio ArrowDown was not prevented by lazy keydown capture")
	}
	mustPoll(t, ctx7, `document.activeElement?.id === 'mr2'`, "cold menuitemradio ArrowDown did not move focus to mr2")

	// 7e. Cold TagInput blur commit is preserved even if user edits again before hydration finishes.
	reload("page7 reload e failed")
	chromedptest.MustDo(t, ctx7, chromedp.Click(chromedp.CSS(`[data-hui-tag-input-field]`)))
	mustEval(t, ctx7, `(() => { const f = document.querySelector('[data-hui-tag-input-field]'); f.value = 'first'; f.dispatchEvent(new InputEvent('input', {bubbles:true, inputType:'insertText', data:'first'})); document.getElementById('tsave-btn').focus(); f.focus(); f.value = 'second'; f.dispatchEvent(new InputEvent('input', {bubbles:true, inputType:'insertText', data:'second'})); })()`)
	mustPoll(t, ctx7, `document.querySelector('input[type="hidden"][name="tags"][value="first"]') !== null && document.querySelector('[data-hui-tag-input-field]').value === 'second'`, "queued TagInput blur commit was dropped before later edit")

	// 7f. Cold TagInput Enter followed by Save submit replays submit on a fresh task past suppressSubmit.
	reload("page7 reload f failed")
	mustEval(t, ctx7, `(() => { const f = document.querySelector('[data-hui-tag-input-field]'); f.value = 'saved'; f.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true})); document.getElementById('tsave-btn').click(); })()`)
	waitAtomicContains(t, &p.saved, []string{"saved"}, "cold TagInput Enter + Save submit")

	// 7g. Synchronous submit replay sends BEFORE and runs a later queued fill-input click afterwards.
	p.saved.Store("")
	reload("page7 reload g failed")
	mustEval(t, ctx7, `(() => { document.getElementById('warm-sig').click(); document.getElementById('tsave-btn').click(); document.getElementById('fill-after').click(); })()`)
	waitAtomicContains(t, &p.saved, []string{"BEFORE"}, "submit must send BEFORE, not post-submit AFTER")
	mustPoll(t, ctx7, `document.getElementById('tsave-note').value === 'AFTER'`, "post-submit fill-input click did not run after submit")

	// 7h. Live edit scheduled after submit must not leak into Save while remaining in the field.
	p.saved.Store("")
	reload("live edit")
	mustEval(t, ctx7, `(() => {
		const warm = document.getElementById('warm-sig');
		const note = document.getElementById('tsave-note');
		note.setAttribute('data-bind', 'note');
		warm.addEventListener('click', () => setTimeout(() => {
			note.value = 'LIVE';
			note.dispatchEvent(new InputEvent('input', {bubbles:true}));
		}, 0), {once:true});
		warm.click();
		document.getElementById('tsave-btn').click();
	})()`)
	waitAtomicContains(t, &p.saved, []string{"BEFORE"}, "save must exclude edits made after submit")
	mustPoll(t, ctx7, `document.getElementById('tsave-note').value === 'LIVE'`, "post-submit live edit did not stay in field")

	// 7i. Native edit made after clicking Save while scripts load still submits BEFORE and keeps LATER in field.
	p.saved.Store("")
	reload("post-submit cold edit")
	mustEval(t, ctx7, `(() => {
		const note = document.getElementById('tsave-note');
		document.getElementById('tsave-btn').click();
		note.value = 'LATER';
		note.dispatchEvent(new InputEvent('input', {bubbles:true}));
	})()`)
	waitAtomicContains(t, &p.saved, []string{"BEFORE"}, "post-submit cold edit must not drop or alter Save")
	mustPoll(t, ctx7, `document.getElementById('tsave-note').value === 'LATER'`, "post-submit cold edit did not remain in field")

	checkLazySaveFollowsUserOrder(t, p)
}

// checkLazySaveFollowsUserOrder holds replay to the order the user acted in:
// a Save sends the form as it stood at Save, earlier queued actions included
// and later edits left out, and the later edits stay on the page.
func checkLazySaveFollowsUserOrder(t *testing.T, p *lazyPage) {
	t.Helper()
	ctx, saved := p.ctx, &p.saved
	start := func(label, js string) { t.Helper(); p.start(t, label, js) }

	start("radio edit after Save", `
		const form = document.getElementById('tsave');
		for (const value of ['first', 'second']) {
			const radio = document.createElement('input');
			Object.assign(radio, {type: 'radio', name: 'choice', value});
			form.append(radio);
		}
		form.elements.choice[0].click();
		press('tsave-btn');
		form.elements.choice[1].click();`)
	waitAtomicContains(t, saved, []string{"first"}, "Save must send the radio chosen before it")
	mustPoll(t, ctx, `document.getElementById('tsave').elements.choice.value === 'second'`, "Save erased the later radio choice")

	start("queued action before Save", `press('fill-after'); press('tsave-btn'); type('tsave-note', 'LATER');`)
	waitAtomicContains(t, saved, []string{"AFTER"}, "Save must send what the earlier queued click filled in")
	mustPoll(t, ctx, `document.getElementById('tsave-note').value === 'LATER'`, "the edit after Save did not stay in the field")

	const confirmSave = `
		const note = document.createElement('input');
		Object.assign(note, {id: 'cf-note', name: 'note', value: 'BEFORE'});
		document.getElementById('cf').append(note);
		press('csub'); type('cf-note', 'LATER'); press('fill-after');`
	for _, answer := range []string{"accept", "cancel"} {
		start("edit after a confirmed Save, "+answer, confirmSave)
		mustPoll(t, ctx, `document.querySelector('body > dialog[open]') !== null`, "the confirm dialog did not open")
		if !evalBool(t, ctx, `document.getElementById('cf-note').value === 'BEFORE' && document.getElementById('tsave-note').value === 'BEFORE'`) {
			t.Fatal("events after the Save ran before its question was answered")
		}
		chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`body > dialog [data-cui-confirm-part="`+answer+`"]`)))
		mustPoll(t, ctx, `document.getElementById('cf-note').value === 'LATER' && document.getElementById('tsave-note').value === 'AFTER'`, "the edit or click after the Save was lost on "+answer)
		if answer == "accept" {
			waitAtomicContains(t, saved, []string{"BEFORE"}, "the confirmed Save must leave out the later edit")
		} else if got := saved.Load(); got != "" {
			t.Fatalf("a declined Save was sent: %v", got)
		}
	}

	checkLazyQuestionsHoldReplay(t, ctx, start, saved)
	checkLazyRPCReadsItsFormFirst(t, ctx, start, saved, &p.slow, &p.missing)

	for _, tc := range []struct{ name, control string }{
		{"Save", ``},
		{"RPC button", `const b = document.getElementById('csub'); b.type = 'button'; b.setAttribute('data-cui-rpc', '/save-tags'); b.setAttribute('data-cui-rpc-method', 'POST');`},
	} {
		start("a question that need not be asked, "+tc.name, `document.getElementById('csub').setAttribute('data-cui-confirm-if', '.nothing');`+tc.control+confirmSave)
		waitAtomicContains(t, saved, []string{"BEFORE"}, tc.name+" must leave out the later edit")
		mustPoll(t, ctx, `document.getElementById('cf-note').value === 'LATER' && document.getElementById('tsave-note').value === 'AFTER'`, "replay did not go on after an unasked question: "+tc.name)
	}

	start("edit while the question is open", confirmSave)
	mustPoll(t, ctx, `document.querySelector('body > dialog[open]') !== null`, "the confirm dialog did not open")
	mustEval(t, ctx, `type('cf-note', 'LIVE')`)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`body > dialog [data-cui-confirm-part="cancel"]`)))
	mustPoll(t, ctx, `document.getElementById('tsave-note').value === 'AFTER'`, "replay did not go on after the question")
	if !evalBool(t, ctx, `document.getElementById('cf-note').value === 'LIVE'`) {
		t.Fatal("replay overwrote an edit made while the question was open")
	}

	start("bound radios", `
		window.seen = [];
		for (const value of ['first', 'second']) {
			const radio = document.createElement('input');
			Object.assign(radio, {type: 'radio', name: 'bound', value});
			radio.setAttribute('data-bind', 'bound');
			radio.addEventListener('change', () => window.seen.push(value + ':' + radio.checked));
			document.querySelector('main').append(radio);
		}
		for (const radio of document.getElementsByName('bound')) radio.click();`)
	mustPoll(t, ctx, `window.seen.join() === 'first:true,second:true' && document.querySelector('[name="bound"]:checked').value === 'second'`, "a replayed radio change did not see its own radio checked")

	for _, tc := range []struct {
		name, replace string
		submits       int
	}{
		{"same file", "", 1},
		{"another file of the same name", `pick('two');`, 0},
	} {
		start("file input, "+tc.name, `
			window.submits = 0;
			document.addEventListener('submit', () => { window.submits++; });
			const file = document.createElement('input');
			file.type = 'file';
			document.getElementById('tsave').append(file);
			const pick = (text) => { const dt = new DataTransfer(); dt.items.add(new File([text], 'report.csv')); file.files = dt.files; };
			pick('one'); press('tsave-btn'); `+tc.replace+` press('fill-after');`)
		mustPoll(t, ctx, `document.getElementById('tsave-note').value === 'AFTER'`, "replay did not finish for "+tc.name)
		if got := evalInt(t, ctx, `window.submits`); got != tc.submits {
			t.Fatalf("%s: Save replayed %d times, want %d", tc.name, got, tc.submits)
		}
	}
}

type lazyQuestion struct{ name, html, act, sent string }

// checkLazyQuestionsHoldReplay checks that the next queued click waits
// for the answer to every kind of item that opens a question.
func checkLazyQuestionsHoldReplay(t *testing.T, ctx context.Context, start func(label, js string), saved *atomic.Value) {
	t.Helper()
	const post = `data-cui-rpc="/save-tags" data-cui-rpc-method="POST" `
	const sure = `data-cui-confirm="Sure?" `
	const note = `<input id="ask-note" name="note" value="BEFORE">`
	const routes = `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/away"}]</script>`
	const guarded = routes + `<form data-hui-leave-guard data-hui-leave-guard-message="Leave?"><input id="ask-guard" name="g"></form>`
	for _, tc := range []lazyQuestion{
		{"icon in a plain button", `<form>` + note + `<button type="button" ` + post + sure + `><b id="ask">x</b></button></form>`, `press('ask')`, "BEFORE"},
		{"plain button outside a form", note + `<button id="ask" type="button" ` + post + `data-cui-rpc-body='{"a":"BODY"}' ` + sure + `>x</button>`, `press('ask')`, "BODY"},
		{"checkbox", `<form>` + note + `<input id="ask" type="checkbox" name="flag" value="ON" ` + post + sure + `></form>`, `press('ask')`, "ON"},
		{"Enter in a submit-on-enter form", `<form ` + post + sure + `data-cui-submit-on-enter>` + note + `<textarea id="ask" name="t">TEXT</textarea></form>`, `key('ask', {key:'Enter'})`, "BEFORE"},
		{"shortcut", note + `<button type="button" data-hui-shortcut-click="mod+k" ` + post + `data-cui-rpc-body='{"a":"BODY"}' ` + sure + `>x</button>`, `key('warm-sig', {key:'k', ctrlKey:true})`, "BODY"},
		{"shortcut on a button in a form", `<form>` + note + `<button type="button" data-hui-shortcut-click="mod+k" ` + post + sure + `>x</button></form>`, `key('warm-sig', {key:'k', ctrlKey:true})`, "BEFORE"},
		{"row click past a leave guard", guarded + note + `<div data-hui-table data-hui-table-row-click><div data-hui-table-scroll><table><tbody><tr><td id="ask">x</td><td><a href="/away">y</a></td></tr></tbody></table></div></div>`, `type('ask-guard', 'DIRTY'); press('ask')`, ""},
		{"menu link past a leave guard", guarded + note + `<div data-hui-menu role="menu"><a id="ask" role="menuitem" href="/away">x</a></div>`, `type('ask-guard', 'DIRTY'); press('ask')`, ""},
		{"GET form past a leave guard", guarded + note + `<form method="get" action="/away" data-cui-spa><button id="ask">x</button></form>`, `type('ask-guard', 'DIRTY'); press('ask')`, ""},
	} {
		for _, answer := range []string{"accept", "cancel"} {
			start(tc.name+", "+answer, tc.script())
			tc.answer(t, ctx, answer, saved)
		}
	}
}

func (tc lazyQuestion) script() string {
	return `
		const key = (id, init) => document.getElementById(id).dispatchEvent(new KeyboardEvent('keydown', {bubbles:true, cancelable:true, ...init}));
		const box = document.createElement('div');
		box.innerHTML = window.__gofastr_tp.createHTML(` + strconv.Quote(tc.html) + `);
		document.querySelector('main').append(box);
		` + tc.act + `; type('ask-note', 'LATER'); press('fill-after');`
}

// checkLazyRPCReadsItsFormFirst checks that a later edit and click stay out
// of the request of a control that asks nothing, whether or not the rpc
// module is in when replay starts, and that replay goes on without it.
func checkLazyRPCReadsItsFormFirst(t *testing.T, ctx context.Context, start func(label, js string), saved, slow, missing *atomic.Value) {
	t.Helper()
	const post = `data-cui-rpc="/save-tags" data-cui-rpc-method="POST" `
	const note = `<input id="ask-note" name="note" value="BEFORE">`
	const chord = `key('warm-sig', {key:'k', ctrlKey:true})`
	plain := lazyQuestion{"plain button", `<form>` + note + `<button id="ask" type="button" ` + post + `>x</button></form>`, `press('ask')`, "BEFORE"}
	for _, tc := range []lazyQuestion{
		plain,
		{"icon in a plain button", `<form>` + note + `<button type="button" ` + post + `><b id="ask">x</b></button></form>`, `press('ask')`, "BEFORE"},
		{"checkbox", `<form>` + note + `<input id="ask" type="checkbox" name="flag" value="ON" ` + post + `></form>`, `press('ask')`, `"note":"BEFORE","flag":"ON"`},
		{"control around its fields", `<div ` + post + `>` + note + `<b id="ask">x</b></div>`, `press('ask')`, "BEFORE"},
		{"kiln button", `<form data-cui-trusted>` + note + `<button id="ask" type="button" data-kiln-tool="save">x</button></form>`, `press('ask')`, "BEFORE"},
		{"kiln form", `<form data-cui-trusted data-kiln-tool="save">` + note + `<button id="ask">x</button></form>`, `press('ask')`, "BEFORE"},
		{"RPC form", `<form ` + post + `>` + note + `<button id="ask">x</button></form>`, `press('ask')`, "BEFORE"},
		{"shortcut on a button", `<form>` + note + `<button type="button" data-hui-shortcut-click="mod+k" ` + post + `>x</button></form>`, chord, "BEFORE"},
		{"shortcut that names its button", `<form>` + note + `<button id="ask" type="button" ` + post + `>x</button></form><i data-hui-shortcut-click="mod+k" data-hui-shortcut-target="#ask"></i>`, chord, "BEFORE"},
		{"shortcut on a submit button", `<form method="post" action="/save-tags" enctype="application/json">` + note + `<button data-hui-shortcut-click="mod+k">x</button></form>`, chord, "BEFORE"},
		{"shortcut that focuses a field", `<form>` + note + `<input data-hui-shortcut-focus="mod+k"></form>`, chord, ""},
	} {
		for _, module := range []string{"rpc", "widgethelpers"} {
			slow.Store(module)
			label := tc.name + ", slow " + module
			start(label, tc.script())
			tc.settled(t, ctx, label, saved)
		}
	}
	slow.Store("")
	missing.Store("rpc")
	start("no rpc module", plain.script())
	plain.sent = ""
	plain.settled(t, ctx, "no rpc module", saved)
	missing.Store("")

	start("static export", `document.__fuiStaticDispatch = true;`+plain.script())
	plain.settled(t, ctx, "static export", saved)
	if evalBool(t, ctx, `performance.getEntriesByType('resource').some((r) => r.name.includes('/runtime/rpc.js'))`) {
		t.Fatal("replay asked a static export for the rpc module")
	}
}

func (tc lazyQuestion) settled(t *testing.T, ctx context.Context, label string, saved *atomic.Value) {
	t.Helper()
	mustPoll(t, ctx, `document.getElementById('ask-note').value === 'LATER' && document.getElementById('tsave-note').value === 'AFTER'`, "replay did not end on the latest values: "+label)
	if tc.sent != "" {
		waitAtomicContains(t, saved, []string{tc.sent}, label)
	}
	if got, _ := saved.Load().(string); strings.Contains(got, "LATER") {
		t.Fatalf("%s: sent %q", label, got)
	}
}

func (tc lazyQuestion) answer(t *testing.T, ctx context.Context, answer string, saved *atomic.Value) {
	t.Helper()
	label, part := tc.name+", "+answer, answer
	leaves := answer == "accept" && tc.sent == ""
	if leaves {
		part = "accept-danger"
	}
	mustPoll(t, ctx, `document.querySelector('body > dialog[open]') !== null`, "the question did not open: "+label)
	if !evalBool(t, ctx, `document.getElementById('tsave-note').value === 'BEFORE'`) {
		t.Fatalf("%s: the next click ran before the question was answered", label)
	}
	chromedptest.MustDo(t, ctx, leaveDialogClick(part))
	if leaves {
		mustPoll(t, ctx, `location.pathname === '/away'`, "the move did not go ahead: "+label)
		return
	}
	mustPoll(t, ctx, `document.getElementById('ask-note').value === 'LATER' && document.getElementById('tsave-note').value === 'AFTER'`, "replay did not go on after the question: "+label)
	if answer == "accept" {
		waitAtomicContains(t, saved, []string{tc.sent}, label)
	}
	if got, _ := saved.Load().(string); strings.Contains(got, "LATER") || answer == "cancel" && got != "" {
		t.Fatalf("%s: sent %q", label, got)
	}
	mustEval(t, ctx, `void document.getElementById('ask-guard')?.form.reset()`)
}

// wait sets up js on a fresh page with the rpc script held back, and returns
// once replay waits for it. The button #ask sends its form by RPC.
func (p *lazyPage) wait(t *testing.T, label, js string) (release func()) {
	t.Helper()
	p.slow.Store("rpc")
	p.gate.Lock()
	release = sync.OnceFunc(func() { p.slow.Store(""); p.gate.Unlock() })
	t.Cleanup(release)
	p.start(t, label, `
		const form = document.getElementById('tsave'), ask = form.appendChild(document.createElement('button'));
		Object.assign(ask, {id: 'ask', type: 'button'});
		ask.setAttribute('data-cui-rpc', '/save-tags');
		ask.setAttribute('data-cui-rpc-method', 'POST');
		const fill = document.getElementById('fill-after'), next = fill.cloneNode(true);
		next.id = 'fill-new';
		next.setAttribute('data-cui-fill-text', 'NEW');
		fill.after(next);
		window.seen = []; window.asked = 0;
		document.getElementById('tsave-note').addEventListener('input', (e) => window.seen.push(e.target.value));
		document.addEventListener('click', (e) => { window.asked += e.target.matches('#ask, #csub'); });
		`+js)
	mustPoll(t, p.ctx, `window.asked === 1`, "replay did not start: "+label)
	return release
}

// settled polls until the loader leaves the page's clicks alone and done holds.
func (p *lazyPage) settled(t *testing.T, label, done string) {
	t.Helper()
	mustPoll(t, p.ctx, `(() => { let live = false; document.addEventListener('click', () => { live = true; }, {once:true}); document.getElementById('warm-sig').click(); return live; })()`, "clicks are still captured: "+label)
	mustPoll(t, p.ctx, done, "replay did not end as it should: "+label)
}

// checkLazyQueueWhileWaiting checks input that arrives while replay waits for
// the rpc module or for an answer.
func checkLazyQueueWhileWaiting(t *testing.T) {
	p := newLazyPage(t)
	const note = `document.getElementById('tsave-note').value`
	for _, tc := range []struct{ label, queued, meanwhile, done, sent string }{
		{"a click", `press('ask'); press('fill-after')`, `fill-new`, note + ` === 'NEW' && window.seen.join() === 'AFTER,NEW'`, ""},
		{"a Save after an edit the page no longer shows", `press('ask'); type('tsave-note', 'LATER')`, `tsave-btn`, note + ` === 'LATER'`, "LATER"},
		{"an edit after a queued Save", `press('ask'); type('tsave-note', 'SENT'); press('tsave-btn'); type('tsave-note', 'LATER')`, ``, note + ` === 'LIVE'`, "SENT"},
	} {
		release := p.wait(t, tc.label, tc.queued)
		if tc.meanwhile == "" {
			mustEval(t, p.ctx, `type('tsave-note', 'LIVE')`)
		} else {
			chromedptest.MustDo(t, p.ctx, chromedp.Click(chromedp.ID(tc.meanwhile)))
		}
		if got := evalString(t, p.ctx, `window.seen.filter((v) => v !== 'LIVE' && v !== 'LATER' && v !== 'SENT').join()`); got != "" {
			t.Errorf("%s: %q ran before the items queued ahead of it", tc.label, got)
		}
		release()
		p.settled(t, tc.label, tc.done)
		if tc.sent != "" {
			waitAtomicContains(t, &p.log, []string{`"note":"` + tc.sent}, tc.label)
		}
	}
	for _, tc := range []struct{ queued, typed, want string }{
		{``, "xy", "xyz"},
		{`; type('tsave-note', 'LATER'); document.activeElement.setSelectionRange(2, 2)`, "", "LAzTER"},
	} {
		release := p.wait(t, "caret", `document.getElementById('tsave-note').focus(); press('ask')`+tc.queued)
		chromedptest.MustDo(t, p.ctx, chromedp.KeyEvent(tc.typed))
		release()
		p.settled(t, "caret", `document.activeElement.id === 'tsave-note'`)
		chromedptest.MustDo(t, p.ctx, chromedp.KeyEvent("z"))
		if got := evalString(t, p.ctx, note); !strings.Contains(got, tc.want) {
			t.Errorf("replay moved the caret of the field being edited: %q does not hold %q", got, tc.want)
		}
	}
	checkLazyQuestionWhileWaiting(t, p)

	// A module that cannot load is given up, and the page stays usable.
	for _, module := range []string{"rpc", "widgethelpers"} {
		p.missing.Store(module)
		done := `window.asked === 1 && window.__gofastr?.loadedModules?.widgethelpers === true && ` + note + ` === 'AFTER'`
		if module == "widgethelpers" {
			done = `window.asked === 1 && window.__gofastr?.loadedModules?.rpc === true`
		}
		p.wait(t, "no "+module, `press('ask'); press('fill-after')`)()
		p.settled(t, "no "+module, done)
	}
	p.missing.Store("")
}

// checkLazyQuestionWhileWaiting answers a confirm dialog with real input while
// the rpc script is still loading. Its buttons carry a hook lazy.js captures.
func checkLazyQuestionWhileWaiting(t *testing.T, p *lazyPage) {
	t.Helper()
	button := func(part string) chromedp.Action[chromedp.Void] {
		return chromedp.Click(chromedp.CSS(`body > dialog [data-cui-confirm-part="` + part + `"]`))
	}
	for _, tc := range []struct {
		label  string
		answer []chromedp.Action[chromedp.Void]
		sent   bool
	}{
		{"accept by mouse", []chromedp.Action[chromedp.Void]{button("accept")}, true},
		{"accept by keyboard", []chromedp.Action[chromedp.Void]{chromedp.KeyEvent("\t"), chromedptest.PressEnter()}, true},
		{"cancel by mouse", []chromedp.Action[chromedp.Void]{button("cancel")}, false},
		{"cancel by keyboard", []chromedp.Action[chromedp.Void]{chromedptest.PressEnter()}, false},
		{"cancel by Escape", []chromedp.Action[chromedp.Void]{chromedp.KeyEvent("\x1b")}, false},
	} {
		release := p.wait(t, tc.label, `
			for (const b of document.querySelector('template').content.querySelectorAll('button')) b.setAttribute('data-hui-action', '');
			document.getElementById('cf').insertAdjacentElement('beforeend', Object.assign(document.createElement('input'), {name: 'note', value: 'SENT'}));
			press('csub'); press('fill-after');`)
		mustPoll(t, p.ctx, `document.querySelector('body > dialog[open]')?.contains(document.activeElement)`, "the question did not open: "+tc.label)
		chromedptest.MustDo(t, p.ctx, tc.answer...)
		mustPoll(t, p.ctx, `document.querySelector('body > dialog') === null`, "the question did not close: "+tc.label)
		if evalString(t, p.ctx, `window.seen.join()`) != "" {
			t.Errorf("%s: the next click ran before the rpc module had read the form", tc.label)
		}
		release()
		p.settled(t, tc.label, `document.getElementById('tsave-note').value === 'AFTER' && document.querySelector('body > dialog') === null`)
		if tc.sent {
			waitAtomicContains(t, &p.saved, []string{`"note":"SENT"`}, tc.label)
		} else if got := p.saved.Load(); got != "" {
			t.Errorf("%s: sent %v", tc.label, got)
		}
	}
}

type lazyInput struct{ sel, event string }

// checkLazyLeavesBrowserInput checks that a cold page cancels a key or click
// only when the live control would act on it.
func checkLazyLeavesBrowserInput(t *testing.T) {
	body := `<main>` + string(tabsStrip("k", "One", "Two")) +
		string(DatePicker(DatePickerProps{ID: "dp", Label: "Date", Name: "d", Month: "2026-11", Island: Island{Endpoint: "/island/cal", Signal: "dp-cal"}}, nil)) +
		string(Carousel(CarouselProps{ID: "slides", Label: "Slides", Slides: []CarouselSlide{{Content: render.Text("One")}, {Content: render.Text("Two")}}}, nil)) +
		string(Tree(TreeProps{ID: "t", Label: "Files", Nodes: []TreeNode{{ID: "a", Label: "src"}, {ID: "z", Label: "zebra"}}}, nil)) +
		string(TagInput(TagInputProps{ID: "tags", Name: "tags", Label: "Tags"}, nil)) +
		`<div data-hui-combobox><input id="cb" role="combobox" data-hui-combobox-input value="abc"></div>` +
		`<div role="listbox" data-hui-combobox-listbox><a id="opt" role="option" href="#opt">Option</a></div>` +
		`<div role="menu" data-hui-menu><a id="item" role="menuitem" href="#item">Item</a></div>` +
		`<div data-hui-table data-hui-table-row-click><div data-hui-table-scroll><table><tbody><tr><td id="cell">x</td><td><a id="row" href="#row">y</a></td></tr></tbody></table></div></div>` +
		`<button id="sig" data-cui-signal-inc="n">+</button></main>` + widget.HydrationTagLazy("interaction")
	var hits sync.Map
	srv := lazyHydrationServer(t, body, &hits)
	ctx := behaviorBrowserCtx(t)
	reload := func() {
		chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
		mustPoll(t, ctx, `document.readyState === 'complete' && window.__gofastr === undefined`, "cold page never loaded")
	}
	// wrong lists the events that did not go the way asked, all in one task so the page stays cold.
	wrong := func(native bool, rows []lazyInput) string {
		js := `(() => { const bad = [], key = (k, m) => new KeyboardEvent('keydown', {key:k, bubbles:true, cancelable:true, ...m}), click = (m) => new MouseEvent('click', {bubbles:true, cancelable:true, ...m});
			const send = (name, sel, e) => { let native = false; const see = (x) => { native = !x.defaultPrevented; x.preventDefault(); };
				addEventListener(e.type, see); document.querySelector(sel).dispatchEvent(e); removeEventListener(e.type, see);
				if (native !== ` + strconv.FormatBool(native) + `) bad.push(name); };`
		for _, r := range rows {
			js += fmt.Sprintf("send(%q, %q, %s);\n", r.sel+" "+r.event, r.sel, r.event)
		}
		return evalString(t, ctx, js+`return bad.join('\n'); })()`)
	}
	const tab, day, slide, item, tag = `[role=tab]`, `[data-hui-date="2026-11-10"]`, `[data-hui-carousel-track]`, `[role=treeitem]`, `[data-hui-tag-input-field]`
	left := []lazyInput{
		{tab, `key('ArrowLeft', {altKey:true})`}, {tab, `key('Home', {ctrlKey:true})`}, {tab, `key('ArrowUp')`},
		{day, `key('ArrowLeft', {altKey:true})`}, {day, `key('ArrowRight', {metaKey:true})`}, {day, `key('PageDown', {ctrlKey:true})`},
		{slide, `key('ArrowLeft', {altKey:true})`}, {slide, `key('ArrowRight', {shiftKey:true})`}, {slide, `key('ArrowDown')`},
		{item, `key('ArrowLeft', {altKey:true})`}, {item, `key('c', {ctrlKey:true})`},
		{tag, `key('a', {ctrlKey:true})`}, {"#cb", `key('ArrowLeft', {altKey:true})`}, {"#item", `key('ArrowLeft', {altKey:true})`},
	}
	for _, link := range []string{"#opt", "#item", "#row"} {
		for _, mod := range []string{"ctrlKey", "metaKey", "shiftKey", "altKey"} {
			left = append(left, lazyInput{link, `click({` + mod + `:true})`})
		}
	}
	reload()
	if bad := wrong(true, left); bad != "" {
		t.Errorf("the cold page cancelled:\n%s", bad)
	}
	if n := hitCount(&hits, "/__gofastr/hydration.js"); n != 0 {
		t.Errorf("input left to the browser loaded the runtime %d times", n)
	}
	reload()
	if bad := wrong(false, []lazyInput{
		{tab, `key('ArrowLeft')`}, {tab, `key('Home')`}, {day, `key('ArrowLeft')`}, {day, `key('PageUp', {shiftKey:true})`},
		{slide, `key('ArrowRight')`}, {item, `key('ArrowLeft')`}, {item, `key('Enter', {ctrlKey:true})`}, {item, `key('c')`},
		{tag, `key('Enter', {ctrlKey:true})`}, {"#cb", `key('ArrowDown', {altKey:true})`}, {"#item", `key('ArrowDown')`},
		{"#opt", `click()`}, {"#item", `click()`}, {"#cell", `click()`}, {"#sig", `click({ctrlKey:true})`},
	}); bad != "" {
		t.Errorf("the cold page did not take:\n%s", bad)
	}
	reload()
	mustEval(t, ctx, `(() => { const f = document.querySelector('`+tag+`'); f.value = 'alpha'; f.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', ctrlKey:true, bubbles:true, cancelable:true})); })()`)
	mustPoll(t, ctx, `document.querySelector('input[type=hidden][name=tags]')?.value === 'alpha'`, "Ctrl+Enter in a cold TagInput did not commit the tag")
}

// checkLazyHoldsTagInput queues a tag, holds one script back, and checks that
// the collections module, already in, does not act on later events first.
func checkLazyHoldsTagInput(t *testing.T, held string, page func(tags string) string) {
	t.Helper()
	body := page(string(TagInput(TagInputProps{ID: "tags", Name: "tags", Label: "Tags"}, nil)))
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	var saved atomic.Value
	base := widget.HydrationHandler()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__gofastr/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == held {
			<-gate
		}
		base.ServeHTTP(w, r)
	})
	mux.HandleFunc("POST /save", func(w http.ResponseWriter, r *http.Request) {
		sent, _ := io.ReadAll(r.Body)
		saved.Store(string(sent))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>held</title></head><body>`+body+`</body></html>`)
	})
	srv := httptest.NewServer(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(mux))
	t.Cleanup(srv.Close)
	t.Cleanup(release)
	const tags = `[...document.querySelectorAll('input[type=hidden][name=tags]')].map((i) => i.value).join()`
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, `document.readyState === 'complete'`, "page never loaded: "+held)
	mustEval(t, ctx, `window.send = (value, e) => { const f = document.querySelector('[data-hui-tag-input-field]'); f.value = value; f.dispatchEvent(e); };
		send('first', new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true}));
		document.getElementById('save')?.click();
		document.querySelector('[role=tab]')?.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowRight', bubbles:true, cancelable:true}));`)
	mustPoll(t, ctx, modLoadedExpr(CollectionsBehaviorName), "collections never loaded while waiting for "+held)
	mustEval(t, ctx, `send('later', new FocusEvent('blur')); send('last,', new CompositionEvent('compositionend', {bubbles:true}));`)
	if got := evalString(t, ctx, tags); got != "" {
		t.Errorf("%s: tags %q were committed before replay", held, got)
	}
	release()
	mustPoll(t, ctx, tags+` === 'first,later,last'`, "replay did not commit the tags in order after "+held)
	if strings.Contains(body, `id="save"`) {
		waitAtomicContains(t, &saved, []string{"first"}, "Save before the later tags")
		if got, _ := saved.Load().(string); strings.Contains(got, "later") || strings.Contains(got, "last") {
			t.Errorf("Save sent a tag entered after it: %q", got)
		}
	}
}

func checkLazyFailClosedGuards(t *testing.T) {
	var hits sync.Map
	base := widget.HydrationHandler()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		v, _ := hits.LoadOrStore(r.URL.Path, new(atomic.Int32))
		v.(*atomic.Int32).Add(1)
		switch {
		case r.URL.Path == "/probe.js":
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			fmt.Fprint(w, `window.__added=[];new MutationObserver(ms=>{for(const m of ms)for(const n of m.addedNodes)if(n.tagName==='SCRIPT')window.__added.push(n.getAttribute('src')||'');}).observe(document.head,{childList:true});`)
		case r.URL.Path == "/__gofastr/widget/orders.v2.js":
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			fmt.Fprint(w, `window.__dottedLoaded=true;`)
		case strings.HasPrefix(r.URL.Path, "/__gofastr/"):
			base.ServeHTTP(w, r)
		case r.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			body := `<div id="dup"><button id="b1" data-cui-signal-inc="n">+</button></div>` +
				`<div id="dup"><button id="b2" data-cui-signal-inc="n">+</button></div>` +
				widget.HydrationTagForLazy("dup", "interaction") +
				`<script defer src="/__gofastr/lazy.js?v=` + widget.LazyHash() + `" data-cui-lazy="idle" data-cui-lazy-scripts="https://evil.example/__gofastr/runtime.js /__gofastr/../evil.js /evil.js /__gofastr/widget/orders.v2.js"></script>`
			fmt.Fprint(w, `<!doctype html><html><head><title>guards</title><script src="/probe.js"></script></head><body>`+body+`</body></html>`)
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(mux))
	t.Cleanup(srv.Close)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
	mustPoll(t, ctx, `window.__dottedLoaded === true`, "allowed dotted action script positive control never loaded")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("b1")))
	time.Sleep(150 * time.Millisecond)
	for _, bad := range []string{"/__gofastr/hydration-root.js", "/__gofastr/runtime.js", "/evil.js", "/__gofastr/../evil.js"} {
		if hitCount(&hits, bad) != 0 {
			t.Fatalf("rejected path %s was requested (%d times)", bad, hitCount(&hits, bad))
		}
	}
	if !evalBool(t, ctx, `window.__added.length === 1 && window.__added[0] === '/__gofastr/widget/orders.v2.js'`) {
		var got []string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`window.__added`, &got))
		t.Fatalf("unexpected inserted scripts = %v, want only [/__gofastr/widget/orders.v2.js]", got)
	}
}

func checkLazyRegisteredKeyAndInputHelpers(t *testing.T) {
	base := widget.HydrationHandler()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__gofastr/runtime/custom-ia.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		fmt.Fprint(w, `(() => { document.addEventListener('keydown', (e) => { window.iaKeys = (window.iaKeys || '') + e.key; }); window.__gofastr.loadedModules['custom-ia'] = true; })();`)
	})
	mux.HandleFunc("GET /__gofastr/", base.ServeHTTP)
	tag := strings.Replace(widget.HydrationTagLazy("interaction"), `id="gofastr-behaviors">{`, `id="gofastr-behaviors">{"custom-ia":{"s":["[data-ia-scope]"],"x":[{"event":"keydown","keys":["Enter","k"],"scope":"[data-ia-scope]"}]},`, 1)
	page := `<!doctype html><html><head><title>lazy-helpers</title></head><body><main>` +
		`<div data-ia-scope><span id="ia-target" tabindex="0">Scope</span></div>` +
		`<a id="link" href="#went">Go</a><button id="btn" type="button" popovertarget="pop">Open</button><div id="pop" popover>P</div>` +
		`<form id="ask" action="#sent" method="get"><input id="field" name="q"></form>` +
		`<textarea id="draft" data-cui-persist-storage="lazy-draft"></textarea>` +
		`<textarea id="grow" data-cui-autogrow></textarea>` +
		`<div id="dd-open" data-cui-dropdown-wrap data-cui-dropdown-open><button id="dd-open-btn" type="button" data-cui-dropdown aria-expanded="true">Open</button><div id="dd-open-panel" data-cui-dropdown-panel>Menu</div></div>` +
		`<div id="dd-closed" data-cui-dropdown-wrap><button id="dd-closed-btn" type="button" data-cui-dropdown aria-expanded="false">Closed</button><div id="dd-closed-panel" data-cui-dropdown-panel hidden>Menu</div></div>` +
		`</main>` + tag + `</body></html>`
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	})
	srv := httptest.NewServer(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(mux))
	t.Cleanup(srv.Close)
	ctx := behaviorBrowserCtx(t)
	reload := func(label string) {
		chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL))
		mustPoll(t, ctx, `document.readyState === 'complete' && window.__gofastr === undefined`, label)
	}

	// The first press of a registered key starts the page and stays the browser's,
	// wherever it lands. The next press reaches the module.
	pressK := chromedptest.Send(input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: "keyDown", Key: "k", Code: "KeyK", Text: "k", WindowsVirtualKeyCode: 75})
	for _, tc := range []struct {
		focus, did string
		key        chromedp.Action[chromedp.Void]
	}{
		{"ia-target", `true`, chromedptest.PressEnter()},
		{"link", `location.hash === '#went'`, chromedptest.PressEnter()},
		{"btn", `document.getElementById('pop').matches(':popover-open')`, chromedptest.PressEnter()},
		{"field", `location.search === '?q='`, chromedptest.PressEnter()},
		{"field", `document.getElementById('field').value === 'k'`, pressK},
	} {
		reload("registered key page never loaded")
		chromedptest.MustDo(t, ctx, chromedp.Focus("#"+tc.focus), tc.key)
		mustPoll(t, ctx, tc.did, "a registered key did not do what the browser does on #"+tc.focus)
		if tc.did == `location.search === '?q='` {
			continue // a new document
		}
		mustPoll(t, ctx, `window.__gofastr?.loadedModules?.['custom-ia'] === true`, "a registered key did not start the page from #"+tc.focus)
		if got := evalString(t, ctx, `window.iaKeys || ''`); got != "" {
			t.Errorf("#%s: the press that started the page was replayed as %q", tc.focus, got)
		}
		chromedptest.MustDo(t, ctx, chromedp.Focus("#ia-target"), pressK)
		mustPoll(t, ctx, `window.iaKeys === 'k'`, "the next registered key did not reach its module")
	}

	reload("persist-storage page never loaded")
	mustEval(t, ctx, `(() => { localStorage.clear(); const d = document.getElementById('draft'); d.value = 'saved draft'; d.dispatchEvent(new InputEvent('input', {bubbles:true, data:'saved draft', inputType:'insertText'})); })()`)
	mustPoll(t, ctx, `window.__gofastr?.loadedModules?.widgethelpers === true && localStorage.getItem('gofastr.persist.lazy-draft') === 'saved draft'`, "standalone data-cui-persist-storage textarea did not hydrate widgethelpers and persist draft")

	reload("autogrow page never loaded")
	mustEval(t, ctx, `(() => { const g = document.getElementById('grow'); g.value = 'line1\nline2\nline3'; g.dispatchEvent(new InputEvent('input', {bubbles:true})); })()`)
	mustPoll(t, ctx, `window.__gofastr?.loadedModules?.textarea === true`, "standalone data-cui-autogrow textarea did not hydrate textarea module")

	reload("open dropdown page never loaded")
	mustEval(t, ctx, `document.body.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape', bubbles:true, cancelable:true}))`)
	mustPoll(t, ctx, `window.__gofastr?.loadedModules?.dropdown === true && !document.getElementById('dd-open').hasAttribute('data-cui-dropdown-open') && document.getElementById('dd-open-panel').hidden === true`, "Escape on cold page did not hydrate dropdown and close initially open dropdown")

	reload("queued dropdown page never loaded")
	mustEval(t, ctx, `(() => { document.getElementById('dd-open').removeAttribute('data-cui-dropdown-open'); const c = document.getElementById('dd-closed'); window.__ddStates = []; new MutationObserver((recs) => recs.forEach((r) => window.__ddStates.push(r.oldValue === null))).observe(c, {attributes:true, attributeOldValue:true, attributeFilter:['data-cui-dropdown-open']}); document.getElementById('dd-closed-btn').click(); document.body.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape', bubbles:true, cancelable:true})); })()`)
	mustPoll(t, ctx, `window.__gofastr?.loadedModules?.dropdown === true && JSON.stringify(window.__ddStates) === '[true,false]' && !document.getElementById('dd-closed').hasAttribute('data-cui-dropdown-open') && document.getElementById('dd-closed-panel').hidden === true`, "queued dropdown click followed by Escape did not open and dismiss dropdown")
}
