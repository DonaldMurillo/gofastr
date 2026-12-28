//gofastr:test-reads /framework/headless/leaveguard.js
package runtime

import (
	"context"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// coldEnvelopePage is one page's swapped content: its name, links to
// the three pages and, on /a, a leave-guarded form.
func coldEnvelopePage(path string) string {
	s := `<h1 id="page">` + path + `</h1><a id="to-a" href="/a">a</a> <a id="to-b" href="/b">b</a> <a id="to-c" href="/c">c</a>`
	if path == "/a" {
		s += `<form id="guarded" data-hui-leave-guard><input id="edit" name="note" aria-label="note"></form>`
	}
	return s
}

// coldEnvelopeSite serves /a, /b and /c in one layout, with the real leave guard and a drawer outside the swapped content.
func coldEnvelopeSite(t *testing.T, outlet bool) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	guard, err := os.ReadFile("../../framework/headless/leaveguard.js")
	if err != nil {
		t.Fatal(err)
	}
	side := ""
	if outlet {
		side = `<div data-cui-outlet="l:site#side" id="side">SIDE</div>`
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	serveJS := func(body []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write(body)
		}
	}
	mux.HandleFunc("/__gofastr/runtime.js", serveJS([]byte(js)))
	mux.HandleFunc("/guard.js", serveJS(guard))
	for _, p := range []string{"/a", "/b", "/c"} {
		mux.HandleFunc(p, coldEnvelopeHandler(p, side))
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func coldEnvelopeHandler(path, side string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", path)
			w.Header().Set("X-Gofastr-Swap", "l:site")
			if r.Header.Get("X-Gofastr-Fills") != "" {
				w.Header().Set("X-Gofastr-Envelope", "2")
				fmt.Fprint(w, `<template data-cui-fill="l:site">`+coldEnvelopePage(path)+`</template><template data-cui-fill="l:site#side">SIDE</template>`)
				return
			}
			fmt.Fprint(w, coldEnvelopePage(path))
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>`+path+`</title>`+
			`<script type="application/json" id="gofastr-routes">`+
			`[{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]},{"path":"/c","layouts":["l:site"]}]</script>`+
			// Registered before the runtime, so it runs ahead of every
			// gofastr:navigate listener the runtime and its modules add.
			`<script>addEventListener('gofastr:navigate', () => { if (window.__drawerOnNav) window.__marks = window.__drawerOnNav(); });</script>`+
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">`+side+
			`<div id="drawer"><nav aria-label="Drawer"><a id="d-a" href="/a">a</a> <a id="d-b" href="/b">b</a> <a id="d-c" href="/c">c</a></nav></div>`+
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">`+coldEnvelopePage(path)+`</main></div>`+
			`<script src="/__gofastr/runtime.js"></script><script src="/guard.js"></script></body></html>`)
	}
}

const onPage = `document.getElementById('page')?.textContent === `

// TestDeclinedLeaveDropsColdEnvelopeNav: a click to /b waits on the envelope module; the reader edits /a's guarded.
func TestDeclinedLeaveDropsColdEnvelopeNav(t *testing.T) {
	chromedptest.Parallel(t)
	srv := coldEnvelopeSite(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var path, page, edit string
	var soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](`typeof __gofastr._leaveGuard?.ok === 'function'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__soft = 1; window.confirm = () => false; `+holdModule("envelope")), chromedp.Click(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.SendKeys(chromedp.ID(`edit`), "unsaved"), chromedp.Click(chromedp.ID(`to-c`)), chromedp.Poll[chromedp.Void](`location.pathname === '/a'`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`), chromedp.Poll[chromedp.Void](`!!window.__gofastr._navHooks?.envelope`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`document.getElementById('page').textContent`, &page), chromedptest.EvalInto(`document.getElementById('edit')?.value ?? '(gone)'`, &edit), chromedptest.EvalInto(`window.__soft === 1`, &soft))
	if !soft {
		t.Fatal("fixture: a navigation reloaded the document")
	}
	if path != "/a" || page != "/a" || edit != "unsaved" {
		t.Errorf("after declining to leave: URL %s, page %s, edit %q; want /a, /a, \"unsaved\"", path, page, edit)
	}
}

// TestSecondClickWinsColdEnvelopeNav: a second click while the envelope module loads supersedes the first: the reader ends on /c.
func TestSecondClickWinsColdEnvelopeNav(t *testing.T) {
	chromedptest.Parallel(t)
	srv := coldEnvelopeSite(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var path, page string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`to-b`)), chromedp.Evaluate[chromedp.Void](holdModule("envelope")), chromedp.Click(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`to-c`)), chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`), chromedp.Poll[chromedp.Void](onPage+`'/c'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`document.getElementById('page').textContent`, &page))
	if path != "/c" || page != "/c" {
		t.Errorf("after two clicks: URL %s, page %s; want /c, /c", path, page)
	}
}

// openDrawer dispatches fui:widget-open over #drawer and returns the
// drawer links' marks (a/b/c, "-" for none) as activelink left them.
const openDrawer = `(() => {
  document.dispatchEvent(new CustomEvent('fui:widget-open', { detail: { root: document.getElementById('drawer') } }));
  return ['d-a', 'd-b', 'd-c'].map((id) => document.getElementById(id).getAttribute('aria-current') || '-').join(' ');
})()`

// TestDrawerOpenedOnNavigateMarksTheDestination: a drawer that a gofastr:navigate listener opens marks the page the.
func TestDrawerOpenedOnNavigateMarksTheDestination(t *testing.T) {
	chromedptest.Parallel(t)
	srv := coldEnvelopeSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var marks string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.activelink`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__drawerOnNav = () => `+openDrawer), chromedp.Click(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](`typeof window.__marks === 'string'`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`window.__marks`, &marks))
	if marks != "- page -" {
		t.Errorf("drawer marks when opened on navigate = %q, want \"- page -\" (/b, the destination)", marks)
	}
}

// TestDrawerDuringColdEnvelopeNavMarksTheShownPage: after a soft navigation to /b, the page gains an outlet, so a.
func TestDrawerDuringColdEnvelopeNavMarksTheShownPage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := coldEnvelopeSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var marks string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.activelink`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](onPage+`'/b' && !document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-layout]').insertAdjacentHTML('afterbegin', '<div data-cui-outlet="l:site#side" id="side">SIDE</div>'); `+holdModule("envelope")), chromedp.Click(chromedp.ID(`to-c`)), chromedp.Poll[chromedp.Void](`window.__holds.length > 0 && location.pathname === '/c'`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(openDrawer, &marks), chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`), chromedp.Poll[chromedp.Void](onPage+`'/c'`, chromedp.WithPollingTimeout(10*time.Second)))
	if marks != "- page -" {
		t.Errorf("drawer marks during the cold load = %q, want \"- page -\" (/b, the page shown)", marks)
	}
}

// TestForwardSupersedesColdEnvelopeBack: a Back that waits on the envelope module is pending like a click.
func TestForwardSupersedesColdEnvelopeBack(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, setup string }{
		// A click to /b waits on the module; Back and Forward follow.
		{"click then back", `document.getElementById('to-b').click()`},
		// The router's own push puts /b on the history (as a pane deep
		// link does); Back to /a is the first load.
		{"back from a pushed entry", `window.__gofastr._pushURL('/b')`},
	} {
		t.Run(tc.name, func(t *testing.T) { forwardSupersedesColdBack(t, tc.setup) })
	}
}

func forwardSupersedesColdBack(t *testing.T, setup string) {
	srv := coldEnvelopeSite(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var path, page string
	var soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`to-b`)), chromedp.Evaluate[chromedp.Void](`window.__soft = 1; `+holdModule("envelope")+`; `+setup), chromedp.Poll[chromedp.Void](`location.pathname === '/b'`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.pathname === '/a' && window.__holds.length > 0`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.Poll[chromedp.Void](`location.pathname === '/b'`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`), chromedp.Poll[chromedp.Void](`!!window.__gofastr._navHooks?.envelope && !document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`document.getElementById('page').textContent`, &page), chromedptest.EvalInto(`window.__soft === 1`, &soft))
	if !soft {
		t.Fatal("fixture: a navigation reloaded the document")
	}
	if path != "/b" || page != "/b" {
		t.Errorf("after Back then Forward while the module loads: URL %s, page %s; want /b, /b", path, page)
	}
}

// TestColdEnvelopeLandsOnTheLatestBack: history /rail-a, /rail-a?pane=1 (a stateful pane param), /rail-b, on a page.
func TestColdEnvelopeLandsOnTheLatestBack(t *testing.T) {
	chromedptest.Parallel(t)
	srv := railSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	const pane = `document.body.insertAdjacentHTML('beforeend', '<div data-hui-pane-deeplink="pane" hidden></div>')`
	// An outlet makes the next navigation the envelope module's; it was
	// not on the page at boot, so the module is still cold.
	const outlet = `document.querySelector('[data-cui-layout]').insertAdjacentHTML('afterbegin', '<div data-cui-outlet="l:site#side" id="side">SIDE</div>');
window.__navs = []; addEventListener('gofastr:navigate', (e) => window.__navs.push(e.detail.path))`
	var url, current, navs string
	var cold, soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/rail-a"), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Evaluate[chromedp.Void](`window.__soft = 1; `+pane), chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL('/rail-a?pane=1')`), chromedp.Click(chromedp.ID(`to-other`)), chromedp.WaitVisible(chromedp.ID(`rail-b`)), chromedptest.EvalInto(`!window.__gofastr.loadedModules?.envelope`, &cold), chromedp.Evaluate[chromedp.Void](outlet+`; `+holdModule("envelope")), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.search === '?pane=1' && window.__holds.length > 0`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`location.pathname === '/rail-a' && location.search === ''`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`), chromedp.WaitVisible(chromedp.ID(`rail-a`)), chromedp.Poll[chromedp.Void](`!document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`location.pathname + location.search`, &url), chromedptest.EvalInto(`window.__gofastr.currentPath`, &current), chromedptest.EvalInto(`JSON.stringify(window.__navs)`, &navs), chromedptest.EvalInto(`window.__soft === 1`, &soft))
	if !cold || !soft {
		t.Fatalf("fixture: envelope cold before the Backs %v, client navigation %v", cold, soft)
	}
	if url != "/rail-a" || current != "/rail-a" || navs != `["/rail-a"]` {
		t.Errorf("after the module landed: URL %s, currentPath %s, navigate events %s; want /rail-a, /rail-a, [\"/rail-a\"]", url, current, navs)
	}
}

// TestEnvelopeLeaveSkipsAnInvalidatedPage: on a page with an outlet, a save on /a answers 200 after a newer save.
func TestEnvelopeLeaveSkipsAnInvalidatedPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, warm string }{
		{"module loaded before the save", `window.__gofastr.loadModule('envelope')`},
		{"module loaded by the navigation", `0`},
	} {
		t.Run(tc.name, func(t *testing.T) { leaveSkipsInvalidated(t, tc.warm) })
	}
}

func leaveSkipsInvalidated(t *testing.T, warm string) {
	srv := commitSite(t, commitForm("rpc"), false, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	// The first save answers 200; the queued one is refused.
	const answer = `window.__bodies.length === 1 ? new Response('"ok"', { status: 200, headers: { 'Content-Type': 'application/json' } }) : new Response('{"error":"no","fields":{"email":["is taken"]}}', { status: 422, headers: { 'Content-Type': 'application/json' } })`
	// __pages counts the page fetches of /a.
	const countA = `(() => { const t = window.__gofastr_transport; window.__pages = 0; window.__gofastr_transport = (input, init) => { if (String((input && input.url) || input).endsWith('/a')) window.__pages++; return t(input, init); }; })()`
	var pages int
	var envelopeRan bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](warm), chromedp.Sleep(300*time.Millisecond), chromedp.Evaluate[chromedp.Void](holdSaves(answer)), setEmail("one"), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), setEmail("two"), chromedp.Click(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[1]()`), chromedp.Poll[chromedp.Void](`document.getElementById('email').getAttribute('aria-invalid') === 'true'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](countA), chromedp.Click(chromedp.ID(`to-b`)), waitOnB, chromedp.Poll[chromedp.Void](`!document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/a'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`window.__pages`, &pages), chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan))
	if !envelopeRan {
		t.Fatal("fixture: the envelope navigator did not run")
	}
	if pages != 1 {
		t.Errorf("fetches of /a on Back = %d, want 1 (its invalidated live DOM is not cached on leave)", pages)
	}
}

func TestEnvelopeRouteMatchesNav(t *testing.T) {
	chromedptest.Parallel(t)
	base := widgetHelpersServer(t, `<script type="application/json" id="gofastr-routes">[
{"path":"/orders/:id:int"},{"path":"/orders/:slug"},
{"path":"/letters/:id:alpha"},{"path":"/letters/:slug"},
{"path":"/keys/:id:uuid"},{"path":"/keys/:slug"},
{"path":"/codes/:id:alnum"},{"path":"/codes/:slug"},
{"path":"/café"},{"path":"/files/:name"},{"path":"/tree/:rest*"}]</script>`)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base), chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadModule`), chromedp.Evaluate[chromedp.Void](`__gofastr.loadModule('envelope')`), chromedp.Poll[chromedp.Void](`!!__gofastr._navHooks.envelope`))
	for _, example := range []struct{ path, pattern, param string }{
		{"/orders/help", "/orders/:slug", "help"},
		{"/orders/%31", "/orders/:id:int", "1"},
		{"/letters/42", "/letters/:slug", "42"},
		{"/keys/no", "/keys/:slug", "no"},
		{"/codes/a-b", "/codes/:slug", "a-b"},
		{"/caf%C3%A9", "/café", ""},
		{"/files/%2F", "/files/:name", "/"},
		{"/files/%25", "/files/:name", "%"},
		{"/files/%252F", "/files/:name", "%2F"},
		{"/files/%E0%A4", "/files/:name", "%E0%A4"},
		{"/tree/a%2Fb/%25", "/tree/:rest*", "a/b/%"},
	} {
		t.Run(example.path, func(t *testing.T) {
			var result struct {
				Pattern string `json:"pattern"`
				Param   string `json:"param"`
			}
			expression := `(()=>{const found=__gofastr._navHooks.envelope.manifest(` + strconv.Quote(example.path) + `);return {pattern:found?.entry.path,param:Object.values(found?.params||{})[0]||''}})()`
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(expression, &result))
			if result.Pattern != example.pattern || result.Param != example.param {
				t.Fatalf("lookup = %+v, want %s / %s", result, example.pattern, example.param)
			}
		})
	}
}

// TestSupersededLoadingWaitClearsItsMarks: the envelope navigator marks the regions it may change (aria-busy) and,.
func TestSupersededLoadingWaitClearsItsMarks(t *testing.T) {
	chromedptest.Parallel(t)

	page := func(inner string) string {
		return `<!doctype html><html><head><title>t</title>` +
			`<script type="application/json" id="gofastr-routes">[` +
			`{"path":"/x","layouts":["l:site","l:inner"]},{"path":"/y","layouts":["l:site","l:inner"]},` +
			`{"path":"/z","layouts":["l:site"]}]</script>` +
			`</head><body><template data-cui-loading="l:site#side"><p>loading</p></template>` +
			`<div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goY" href="/y">Y</a><a id="goZ" href="/z">Z</a></nav>` +
			`<div data-cui-outlet="l:site#side" id="side">SIDE</div>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` +
			`<div data-cui-layout="inner" data-cui-layout-key="l:inner">` +
			`<section tabindex="-1" data-cui-layout-slot="l:inner" id="inner">` + inner + `</section></div>` +
			`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		if name == "loading" {
			time.Sleep(1500 * time.Millisecond)
		}
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/z" && r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, "boom")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		inner := `<p>` + strings.ToUpper(strings.TrimPrefix(r.URL.Path, "/")) + `</p>`
		if r.Header.Get("X-Gofastr-Navigate") != "1" {
			fmt.Fprint(w, page(inner))
			return
		}
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", "t")
		w.Header().Set("X-Gofastr-Swap", "l:inner")
		w.Header().Set("X-Gofastr-Envelope", "2")
		fmt.Fprint(w, `<template data-cui-fill="l:inner">`+inner+`</template><template data-cui-fill="l:site#side">SIDE</template>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var busy []string
	var loaded bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/x"), chromedp.WaitVisible(chromedp.ID(`goY`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('envelope')`), chromedptest.PollInto(`!!window.__gofastr._navHooks.envelope`, new(bool), chromedp.WithPollingTimeout(5*time.Second)), chromedp.Click(chromedp.ID(`goY`)), chromedptest.PollInto(`document.getElementById('inner').getAttribute('aria-busy') === 'true'`, new(bool), chromedp.WithPollingTimeout(5*time.Second)), chromedp.Click(chromedp.ID(`goZ`)), chromedp.Sleep(2500*time.Millisecond), chromedptest.EvalInto(`!!window.__gofastr._navHooks.loading`, &loaded), chromedptest.EvalInto(`[...document.querySelectorAll('[aria-busy="true"]')].map((e) => e.id || e.tagName)`, &busy))
	if !loaded {
		t.Fatal("the loading module never loaded: the scenario is vacuous")
	}
	if len(busy) != 0 {
		t.Errorf("regions still aria-busy after both navigations settled: %v", busy)
	}
}

// chainSite builds a two-chain test app entirely from hand-rolled HTML:
type chainReq struct {
	Path    string
	From    string
	Partial bool
}

type chainSite struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []chainReq
}

func (c *chainSite) record(r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs = append(c.reqs, chainReq{
		Path:    r.URL.Path,
		From:    r.Header.Get("X-Gofastr-From"),
		Partial: r.Header.Get("X-Gofastr-Navigate") == "1",
	})
}

func (c *chainSite) requests() []chainReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]chainReq(nil), c.reqs...)
}

const chainRoutes = `<script type="application/json" id="gofastr-routes">[` +
	`{"path":"/docs/a","layouts":["l:site","g:/docs/:docs"]},` +
	`{"path":"/docs/b","layouts":["l:site","g:/docs/:docs"]},` +
	`{"path":"/account","layouts":["l:site"]},` +
	`{"path":"/items/:id","layouts":["l:site"]},` +
	`{"path":"/app","layouts":["l:app"]},` +
	`{"path":"/legal","layouts":[]}` +
	`]</script>`

// docsLayer renders the docs group layer (sidebar + slot) around content.
func docsLayer(content string) string {
	return `<div class="cui-screen-group" data-cui-screen-group="/docs/">` +
		`<div data-cui-layout="docs" data-cui-layout-key="g:/docs/:docs" class="layout-docs">` +
		`<nav id="docs-sidebar" aria-label="Sidebar"><a id="to-a" href="/docs/a">A</a><a id="to-b" href="/docs/b">B</a></nav>` +
		`<div class="layout-content" tabindex="-1" data-cui-layout-slot="g:/docs/:docs">` + content + `</div>` +
		`</div></div>`
}

// sitePage renders the full document: site shell (layer 0) around inner.
func sitePage(inner string) string {
	return `<!doctype html><html><head><title>t</title>` + chainRoutes + `</head><body>` +
		`<div data-cui-layout="site" data-cui-layout-key="l:site" class="layout-site">` +
		`<header id="site-header"><a id="to-account" href="/account">Account</a>` +
		`<a id="to-item" href="/items/42">Item</a><a id="to-app" href="/app">App</a>` +
		`<a id="to-legal" href="/legal">Legal</a></header>` +
		`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` + inner + `</main>` +
		`</div><script src="/__gofastr/runtime.js"></script></body></html>`
}

func appPage() string {
	return `<!doctype html><html><head><title>app</title>` + chainRoutes + `</head><body>` +
		`<div data-cui-layout="app" data-cui-layout-key="l:app" class="layout-app">` +
		`<main role="main" tabindex="-1" data-cui-layout-slot="l:app"><h1 id="app-screen">App</h1></main>` +
		`</div><script src="/__gofastr/runtime.js"></script></body></html>`
}

// newChainSite wires the fixture server.
func (s *chainSite) openDocsA() chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Navigate(s.srv.URL+"/docs/a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
	)
}

func writeChainPartial(w http.ResponseWriter, swap, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Gofastr-Partial", "true")
	w.Header().Set("X-Gofastr-Title", title)
	if swap != "" {
		w.Header().Set("X-Gofastr-Swap", swap)
	}
	fmt.Fprint(w, body)
}

func (c *chainSite) docsHandler(id, label string) http.HandlerFunc {
	screen := `<h1 id="` + id + `">` + label + `</h1>`
	return func(w http.ResponseWriter, r *http.Request) {
		c.record(r)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			from := r.Header.Get("X-Gofastr-From")
			switch {
			case from == "/docs/a" || from == "/docs/b":
				writeChainPartial(w, "g:/docs/:docs", label, screen)
			case from != "":
				writeChainPartial(w, "l:site", label, docsLayer(screen))
			default:
				writeChainPartial(w, "", label, screen)
			}
			return
		}
		writeHTML(w, sitePage(docsLayer(screen)))
	}
}

func newChainSite(t *testing.T) *chainSite {
	t.Helper()
	c := &chainSite{}
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/docs/a", c.docsHandler("screen-a", "A"))
	mux.HandleFunc("/docs/b", c.docsHandler("screen-b", "B"))
	mux.HandleFunc("/account", func(w http.ResponseWriter, r *http.Request) {
		c.record(r)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			swap := ""
			if r.Header.Get("X-Gofastr-From") != "" {
				swap = "l:site"
			}
			writeChainPartial(w, swap, "Account", `<h1 id="account-screen">Account</h1>`)
			return
		}
		writeHTML(w, sitePage(`<h1 id="account-screen">Account</h1>`))
	})
	mux.HandleFunc("/items/42", func(w http.ResponseWriter, r *http.Request) {
		c.record(r)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			writeChainPartial(w, "l:site", "Item", `<h1 id="item-screen">Item 42</h1>`)
			return
		}
		writeHTML(w, sitePage(`<h1 id="item-screen">Item 42</h1>`))
	})
	mux.HandleFunc("/app", func(w http.ResponseWriter, r *http.Request) {
		c.record(r)
		writeHTML(w, appPage())
	})
	mux.HandleFunc("/legal", func(w http.ResponseWriter, r *http.Request) {
		c.record(r)
		writeHTML(w, `<!doctype html><html><head><title>legal</title>`+chainRoutes+`</head><body>`+
			`<main role="main" tabindex="-1"><h1 id="legal-screen">Legal</h1></main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	c.srv = httptest.NewServer(mux)
	t.Cleanup(c.srv.Close)
	return c
}

// Sibling nav inside the docs group must swap only the innermost slot: site header AND docs sidebar keep DOM.
func TestSiblingNavSwapsInnermostLayer(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var headerKept, sidebarKept bool
	chromedptest.MustDof(t, ctx, "chromedp", site.openDocsA(), chromedp.Evaluate[chromedp.Void](`document.getElementById('site-header').dataset.stamp = 'kept';
			document.getElementById('docs-sidebar').dataset.stamp = 'kept'`), chromedp.Click(chromedp.ID(`to-b`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedptest.EvalInto(`document.getElementById('site-header').dataset.stamp === 'kept'`, &headerKept), chromedptest.EvalInto(`document.getElementById('docs-sidebar').dataset.stamp === 'kept'`, &sidebarKept))
	if !headerKept || !sidebarKept {
		t.Errorf("shared layers rebuilt on sibling nav (header kept=%v sidebar kept=%v)", headerKept, sidebarKept)
	}
	for _, rq := range site.requests() {
		if rq.Path == "/docs/b" && rq.Partial && rq.From != "/docs/a" {
			t.Errorf("partial to /docs/b carried From=%q, want /docs/a", rq.From)
		}
	}
}

// Navigating from a docs page to /account (shares only the site root)
// must keep the site header, drop the docs layer, and swap at l:site.
func TestMidChainNavRendersDelta(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var headerKept bool
	var sidebarCount int
	chromedptest.MustDof(t, ctx, "chromedp", site.openDocsA(), chromedp.Evaluate[chromedp.Void](`document.getElementById('site-header').dataset.stamp = 'kept'`), chromedp.Click(chromedp.ID(`to-account`)), chromedp.WaitVisible(chromedp.ID(`account-screen`)), chromedptest.EvalInto(`document.getElementById('site-header').dataset.stamp === 'kept'`, &headerKept), chromedptest.EvalInto(`document.querySelectorAll('#docs-sidebar').length`, &sidebarCount))
	if !headerKept {
		t.Error("site header rebuilt although the root layer is shared")
	}
	if sidebarCount != 0 {
		t.Errorf("docs layer must be gone after leaving the group, found %d sidebars", sidebarCount)
	}
}

// Chains with no shared root swap the whole shell via a full fetch.
func TestCrossChainNavSwapsShell(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var appVisible bool
	var siteHeaderCount int
	chromedptest.MustDof(t, ctx, "chromedp", site.openDocsA(), chromedp.Click(chromedp.ID(`to-app`)), chromedp.WaitVisible(chromedp.ID(`app-screen`)), chromedptest.EvalInto(`!!document.getElementById('app-screen')`, &appVisible), chromedptest.EvalInto(`document.querySelectorAll('#site-header').length`, &siteHeaderCount))
	if !appVisible {
		t.Fatal("app screen did not render")
	}
	if siteHeaderCount != 0 {
		t.Errorf("old shell chrome survived a cross-chain swap (%d site headers)", siteHeaderCount)
	}
	// The nav to /app must have been a FULL fetch (no navigate header).
	for _, rq := range site.requests() {
		if rq.Path == "/app" && rq.Partial {
			t.Error("cross-chain nav used a partial fetch; must full-fetch the new shell")
		}
	}
}

// A concrete URL of a dynamic route must resolve to the route's chain, previously the literal-path manifest lookup.
func TestDynamicRouteResolvesChain(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var headerKept bool
	chromedptest.MustDof(t, ctx, "chromedp", site.openDocsA(), chromedp.Evaluate[chromedp.Void](`document.getElementById('site-header').dataset.stamp = 'kept'`), chromedp.Click(chromedp.ID(`to-item`)), chromedp.WaitVisible(chromedp.ID(`item-screen`)), chromedptest.EvalInto(`document.getElementById('site-header').dataset.stamp === 'kept'`, &headerKept))
	if !headerKept {
		t.Error("dynamic-route nav rebuilt the shared shell — chain lookup missed the pattern")
	}
	for _, rq := range site.requests() {
		if rq.Path == "/items/42" && !rq.Partial {
			t.Error("dynamic-route nav full-fetched; shared root should partial-swap")
		}
	}
}

// Back-nav replay: a cached sibling entry swaps at its recorded layer
// with no refetch and no duplicated chrome.
func TestCachedRevisitReplaysAtLayer(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var sidebarCount, mainCount int
	var aVisible bool
	chromedptest.MustDof(t, ctx, "chromedp", site.openDocsA(), chromedp.Click(chromedp.ID(`to-b`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Click(chromedp.ID(`to-a`)), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedptest.EvalInto(`!!document.getElementById('screen-a')`, &aVisible), chromedptest.EvalInto(`document.querySelectorAll('#docs-sidebar').length`, &sidebarCount), chromedptest.EvalInto(`document.querySelectorAll('main').length`, &mainCount))
	if !aVisible {
		t.Fatal("cached revisit did not render")
	}
	if sidebarCount != 1 || mainCount != 1 {
		t.Errorf("duplicated chrome after cached replay: %d sidebars, %d mains", sidebarCount, mainCount)
	}
	// /docs/a was boot-loaded once; the cached revisit must not refetch it.
	count := 0
	for _, rq := range site.requests() {
		if rq.Path == "/docs/a" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("cached revisit refetched /docs/a (%d requests, want 1)", count)
	}
}

// Leaving a layout chain for a layout-less page must drop the old shell, a partial swap into <main> would keep the.
func TestChainToPlainPageDropsShell(t *testing.T) {
	chromedptest.Parallel(t)
	site := newChainSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var headerCount, keyCount int
	chromedptest.MustDof(t, ctx, "chromedp", site.openDocsA(), chromedp.Click(chromedp.ID(`to-legal`)), chromedp.WaitVisible(chromedp.ID(`legal-screen`)), chromedptest.EvalInto(`document.querySelectorAll('#site-header').length`, &headerCount), chromedptest.EvalInto(`document.querySelectorAll('[data-cui-layout-key]').length`, &keyCount))
	if headerCount != 0 || keyCount != 0 {
		t.Errorf("old shell survived nav to a layout-less page (%d headers, %d layer keys)", headerCount, keyCount)
	}
	for _, rq := range site.requests() {
		if rq.Path == "/legal" && rq.Partial {
			t.Error("chain→plain nav used a partial fetch; must full-fetch and replace the shell")
		}
	}
}

// A server echoing a swap boundary the DOM does not have (deploy skew)
// must trigger a full-page recovery, never a wrong-cell swap.
func TestSwapEchoMismatchRecovers(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	page := func(inner string) string {
		return `<!doctype html><html><head><title>t</title>` +
			`<script type="application/json" id="gofastr-routes">` +
			`[{"path":"/x","layouts":["l:site"]},{"path":"/y","layouts":["l:site"]}]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` + inner + `</main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux.HandleFunc("/x", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page(`<h1 id="x-screen">X</h1><a id="to-y" href="/y">Y</a>`))
	})
	fullYs := 0
	mux.HandleFunc("/y", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			// Echo a boundary that does not exist client-side.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:renamed-in-new-deploy")
			fmt.Fprint(w, `<h1 id="y-screen">Y</h1>`)
			return
		}
		fullYs++
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page(`<h1 id="y-screen">Y</h1>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/x"), chromedp.WaitVisible(chromedp.ID(`x-screen`)), chromedp.Click(chromedp.ID(`to-y`)), chromedp.WaitVisible(chromedp.ID(`y-screen`)))
	if fullYs == 0 {
		t.Error("mismatched swap echo did not trigger the full-page recovery")
	}
}

// resolveSite is a minimal hand-rolled rig: a shell layer whose document declares a keyed-transition vocabulary,.
type resolveSite struct {
	srv    *httptest.Server
	pickOf map[string]string // path → X-Gofastr-Transition value
}

func (s *resolveSite) pageHandler(path, inner, outlet string, doc func(string) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "Page")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			if pick := s.pickOf[path]; pick != "" {
				w.Header().Set("X-Gofastr-Transition", pick)
			}
			if outlet != "" {
				w.Header().Set("X-Gofastr-Envelope", "2")
				fmt.Fprintf(w, `<template data-cui-fill="l:site">%s</template><template data-cui-fill="l:site#aside">Inline aside</template>`, inner)
				return
			}
			fmt.Fprint(w, inner)
			return
		}
		writeHTML(w, doc(inner))
	}
}

func newResolveSite(t *testing.T, withOutlet ...bool) *resolveSite {
	t.Helper()
	s := &resolveSite{pickOf: map[string]string{}}
	outlet := ""
	if len(withOutlet) > 0 && withOutlet[0] {
		outlet = `<aside data-cui-outlet="l:site#aside">Inline aside</aside>`
	}
	routes := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]</script>`
	doc := func(inner string) string {
		return `<!doctype html><html lang="en" data-cui-vt-kinds="fade slide"><head><title>resolve</title>` + routes + `</head><body>` +
			`<div data-cui-layout="site" data-cui-layout-key="l:site"><nav><a id="goA" href="/a">A</a> <a id="goB" href="/b">B</a></nav>` +
			outlet + `<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main></div>` +
			`<script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/a", s.pageHandler("/a", `<span id="page-a">A</span>`, outlet, doc))
	mux.HandleFunc("/b", s.pageHandler("/b", `<span id="page-b">B</span>`, outlet, doc))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "Home")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			writeHTML(w, `HOME`)
			return
		}
		writeHTML(w, doc(`HOME`))
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// captureTypes installs a gofastr:transition listener that records
// every event's detail.types, and returns a reader for the log.
func captureTypes(ctx context.Context) func() [][]string {
	chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
    window.__vtTypes = [];
    document.addEventListener('gofastr:transition', (e) => {
      window.__vtTypes.push(e.detail.types.slice());
    });
  })()`))
	read := func() [][]string {
		var out [][]string
		chromedp.Do(ctx, chromedptest.EvalInto(`window.__vtTypes || []`, &out))
		return out
	}
	return read
}

func waitTextContent(t *testing.T, ctx context.Context, sel, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var txt string
		if err := chromedp.Do(ctx, chromedptest.EvalInto(
			`(() => { const el = document.querySelector('`+sel+`'); return el ? el.textContent.trim() : '!missing'; })()`, &txt)); err == nil && strings.Contains(txt, want) {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting %s ~ %q", sel, want)
}

// waitTextExact is waitTextContent with an equality predicate.
func waitTextExact(t *testing.T, ctx context.Context, sel, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var txt string
		if err := chromedp.Do(ctx, chromedptest.EvalInto(
			`(() => { const el = document.querySelector('`+sel+`'); return el ? el.textContent.trim() : '!missing'; })()`, &txt)); err == nil && txt == want {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting %s == %q", sel, want)
}

// TestTransitionPickedByDestination: the pick follows the DESTINATION on a click, the entry being LEFT on Back (the.
func TestTransitionPickedByDestination(t *testing.T) {
	chromedptest.Parallel(t)
	s := newResolveSite(t)
	s.pickOf["/a"] = "slide"
	s.pickOf["/b"] = "fade"

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/"))
	read := captureTypes(ctx)

	click := func(sel string) {
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(sel))); err != nil {
			t.Fatalf("click %s: %v", sel, err)
		}
	}
	// A → B: the click to /a carries /a's pick.
	click(`#goA`)
	waitTextContent(t, ctx, `#main`, "A")
	// B: another forward click, /b's pick.
	click(`#goB`)
	waitTextContent(t, ctx, `#main`, "B")
	// Back to /a: the EDGE mirrors — the pick recorded on the entry
	// being LEFT (/b, fade) with type back.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back(); true`))
	waitTextContent(t, ctx, `#main`, "A")
	// Forward to /b: the destination entry's pick (fade).
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.forward(); true`))
	waitTextContent(t, ctx, `#main`, "B")

	// Home (Back, Back): the HOME entry was reached as a whole
	// document — the default, no pick beside the direction.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back(); true`))
	waitTextContent(t, ctx, `#main`, "A")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back(); true`))
	waitTextContent(t, ctx, `#main`, "HOME")

	types := read()
	want := [][]string{
		{"forward", "slide"}, // / → /a
		{"forward", "fade"},  // /a → /b
		{"back", "fade"},     // /b → /a (the edge being left)
		{"forward", "fade"},  // /a → /b (the destination's record)
		{"back", "fade"},     // /b → /a
		{"back", "fade"},     // /a → / (the entry being left carries the mirrored edge's pick)
	}
	if len(types) != len(want) {
		t.Fatalf("captured %d transitions, want %d: %v", len(types), len(want), types)
	}
	for i, w := range want {
		if strings.Join(types[i], ",") != strings.Join(w, ",") {
			t.Errorf("transition %d types = %v, want %v", i, types[i], w)
		}
	}

	// An unknown pick is ignored: the vocabulary gate drops it, the
	// navigation keeps the direction only.
	s.pickOf["/a"] = "spin"
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/"))
	waitTextContent(t, ctx, `#main`, "HOME")
	read2 := captureTypes(ctx)
	click(`#goA`)
	waitTextContent(t, ctx, `#main`, "A")
	got := read2()
	if len(got) == 0 || strings.Join(got[len(got)-1], ",") != "forward" {
		t.Fatalf("a pick outside data-cui-vt-kinds must be ignored, got %v", got)
	}
}

// paramSite is the param-key rig: ONE group pattern /projects/:project whose manifest layouts carry the TEMPLATE.
type paramSite struct {
	srv *httptest.Server
}

func newParamSite(t *testing.T) *paramSite {
	t.Helper()

	s := &paramSite{}
	routes := `<script type="application/json" id="gofastr-routes">[` +
		`{"path":"/"},` +
		`{"path":"/projects/:project","layouts":["l:site","g:/projects/{project}/:site"]},` +
		`{"path":"/projects/:project/issues/:n","layouts":["l:site","g:/projects/{project}/:site"]}` +
		`]</script>`
	// shell renders the project layer with the RESOLVED key and a
	// typed filter input whose value proves the layer is KEPT.
	page := func(svc, inner string) string {
		key := "g:/projects/" + svc + "/:site"
		return `<!doctype html><html lang="en"><head><title>param</title>` + routes + `</head><body>` +
			`<div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="toBilling" href="/projects/billing">Billing</a> <a id="toSearch" href="/projects/search">Search</a></nav>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` +
			`<div data-cui-screen-group="/projects/` + svc + `/">` +
			`<div data-cui-layout="site" data-cui-layout-key="` + key + `">` +
			`<input id="proj-filter" value="` + svc + `-typed">` +
			`<div data-cui-layout-slot="` + key + `" id="slot">` + inner + `</div>` +
			`</div></div></main></div>` +
			`<script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		svc := ""
		if segs := strings.Split(strings.Trim(path, "/"), "/"); len(segs) >= 2 {
			svc = segs[1]
		}
		if r.Header.Get("X-Gofastr-Navigate") == "1" && svc != "" {
			key := "g:/projects/" + svc + "/:site"
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", svc)
			w.Header().Set("X-Gofastr-Swap", key)
			//gofastr:allow(emitident) an httptest fake reflects its own request path into test HTML; nothing here is emitted code
			fmt.Fprintf(w, `<div data-cui-screen-group="/projects/%s/"><div data-cui-layout="site" data-cui-layout-key="%s"><div data-cui-layout-slot="%s" id="slot"><span id="page">%s</span></div></div></div>`, svc, key, key, path)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		switch path {
		case "/":
			fmt.Fprint(w, `<<!DOCTYPE html><html lang="en"><head><title>param</title>`+routes+`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site"><nav><a id="toBilling" href="/projects/billing">Billing</a> <a id="toSearch" href="/projects/search">Search</a></nav><main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">HOME</main></div><script src="/__gofastr/runtime.js"></script></body></html>`)
		default:
			fmt.Fprint(w, page(svc, `<span id="page">`+path+`</span>`))
		}
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// TestParamGroupLayerKeyedByResolvedValue (the browser half): the client substitutes its matched path segments into.
func TestParamGroupLayerKeyedByResolvedValue(t *testing.T) {
	chromedptest.Parallel(t)
	s := newParamSite(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/projects/billing"))
	waitTextContent(t, ctx, `#page`, "/projects/billing")

	// Type into the project layer's filter: the layer's DOM must
	// survive the navigations below.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](
		`document.querySelector('#proj-filter').value = 'BIL-keep'`))

	// A deeper page of the SAME project: the layer is kept — no request under X-Gofastr-From was needed to know it,.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](
		`document.querySelector('nav').insertAdjacentHTML('beforeend', ' <a id="deep" href="/projects/billing/issues/42">i42</a>')`))
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#deep`)))
	waitTextContent(t, ctx, `#page`, "/projects/billing/issues/42")
	var filterVal string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('#proj-filter').value`, &filterVal))
	if filterVal != "BIL-keep" {
		t.Fatalf("the same project's layer must be KEPT (filter value lost: %q)", filterVal)
	}

	// Back WITHIN the project.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back(); true`))
	waitTextExact(t, ctx, `#page`, "/projects/billing")
	var afterBack string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('#proj-filter').value`, &afterBack))
	if afterBack != "billing-typed" {
		t.Fatalf("the plain navigator's Back must replay the boot capture at layer 0 (filter value %q, want the captured %q)", afterBack, "billing-typed")
	}
	// Forward again, then leave for ANOTHER project.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.forward(); true`))
	waitTextContent(t, ctx, `#page`, "/projects/billing/issues/42")

	// ANOTHER project: the layer re-renders — the new key replaces the
	// old, the filter is the new project's.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#toSearch`)))
	waitTextContent(t, ctx, `#page`, "/projects/search")
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
      const el = document.querySelector('[data-cui-layout-key^="g:/projects/"]');
      return el ? el.getAttribute('data-cui-layout-key') : '!missing';
    })()`, &filterVal))
	if filterVal != "g:/projects/search/:site" {
		t.Fatalf("another project re-renders the layer under its own key, got %q", filterVal)
	}

	// Back across the project edge: the Billing layer is RE-RENDERED (the Search navigation replaced it), the fresh.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back(); true`))
	waitTextContent(t, ctx, `#page`, "/projects/billing/issues/42")
	var reKey string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
      const el = document.querySelector('[data-cui-layout-key^="g:/projects/"]');
      return el ? el.getAttribute('data-cui-layout-key') : '!missing';
    })()`, &reKey))
	if reKey != "g:/projects/billing/:site" {
		t.Fatalf("Back re-renders the Billing layer under its key, got %q", reKey)
	}
}

// TestTransitionVocabularyCopyIsModuleOwned pins the vocabulary copy's home (the transition module's.
func TestTransitionVocabularyCopyIsModuleOwned(t *testing.T) {
	chromedptest.Parallel(t)
	s := newResolveSite(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/"), chromedptest.PollInto(`window.__gofastr && window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["transition"]`, new(bool), chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`(() => {
			document.documentElement.setAttribute('data-cui-vt-kinds', 'fade');
			const root = document.createElement('div');
			root.setAttribute('data-cui-vt-kinds', 'fade slide');
			window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { path: '/x', prevPath: '/', cached: false, root } }));
			return true;
		})()`), chromedptest.EvalInto(`document.documentElement.getAttribute('data-cui-vt-kinds')`, new(string)))
	var kinds string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.documentElement.getAttribute('data-cui-vt-kinds')`, &kinds))
	if !strings.Contains(kinds, "slide") {
		t.Errorf("documentElement vocabulary = %q after a swap whose payload declared the full set; the module-side copy (gofastr:navigate listener, direct setAttribute) did not run", kinds)
	}
}

// Screen-cache invalidation contract: X-Gofastr-Invalidate on an RPC response evicts the named screens from the.

// invalidationSrv serves a home page (links + mutation buttons), three item screens (partial renders with per-URI.
func invalidationSrv(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	// toggleaction left the embedded modules for the behaviour seam: framework/ui registers it beside the Go that.
	registry.IsolateForTest(t)
	// The retired framework/ui/toggleaction adapter is gone; the action lifecycle is the headless module's now.
	headlessJS, err := os.ReadFile("../../framework/headless/behavior.js")
	if err != nil {
		t.Fatalf("reading framework/headless/behavior.js: %v", err)
	}
	registry.RegisterBehavior("headless", string(headlessJS),
		registry.Markers("[data-hui-reveal]", "[data-hui-color]",
			"[data-hui-form-errors]", "[data-hui-action]", "[data-hui-drop]",
			"[data-hui-system]", "[data-hui-table]"), registry.Requires("action"))
	behaviorsBlock := string(BehaviorsJSON())

	var mu sync.Mutex
	counts := map[string]int{}
	bump := func(uri string) int {
		mu.Lock()
		defer mu.Unlock()
		counts[uri]++
		return counts[uri]
	}

	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/items"},{"path":"/items/42"},{"path":"/entry"},{"path":"/redir"}]</script>`

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		writeJS(w, js)
	})
	// Demand modules (the toggle step loads toggleaction).
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	partial := func(w http.ResponseWriter, name string, n int) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		fmt.Fprintf(w, `<h1 id="v">%s %d</h1><a id="home" href="/">home</a>`, name, n)
	}
	mux.HandleFunc("/items", func(w http.ResponseWriter, r *http.Request) {
		partial(w, "items-"+r.URL.Query().Get("view"), bump(r.URL.RequestURI()))
	})
	mux.HandleFunc("/items/42", func(w http.ResponseWriter, r *http.Request) {
		partial(w, "detail", bump(r.URL.RequestURI()))
	})
	mux.HandleFunc("/entry", func(w http.ResponseWriter, r *http.Request) {
		n := bump(r.URL.RequestURI())
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			partial(w, "entry", n)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>entry</title>%s</head><body>
  <main role="main" tabindex="-1"><h1 id="v">entry %d</h1><a id="home" href="/">home</a></main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, routesJSON, n)
	})
	// Mutation endpoints, one per header shape under test.
	mut := func(header, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if header != "" {
				w.Header().Set("X-Gofastr-Invalidate", header)
			}
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte(body))
		}
	}
	mux.HandleFunc("/mut-items", mut(`["/items"]`, "did-items"))
	mux.HandleFunc("/mut-exact", mut(`["/items?view=open"]`, "did-exact"))
	mux.HandleFunc("/mut-all", mut(`["*"]`, "did-all"))
	mux.HandleFunc("/mut-bad", mut(`not-json`, "did-bad"))
	// Failed mutation: the header on a non-2xx must be ignored.
	mux.HandleFunc("/mut-fail", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gofastr-Invalidate", `["*"]`)
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	// Policy redirect that also invalidates: eviction must be applied BEFORE the X-Gofastr-Location chase so the.
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gofastr-Invalidate", `["/items"]`)
		w.Header().Set("X-Gofastr-Location", "/items?view=open")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>inval</title>%s<script type="application/json" id="gofastr-behaviors">%s</script></head><body>
  <main role="main" tabindex="-1">
    <a id="open" href="/items?view=open">open</a>
    <a id="closed" href="/items?view=closed">closed</a>
    <a id="detail" href="/items/42">detail</a>
    <a id="toentry" href="/entry?x=1">entry</a>
    <a id="redir" href="/redir">redir</a>
    <button id="mut-items" data-cui-rpc="/mut-items" data-cui-rpc-method="POST" data-cui-rpc-signal="mut">a</button>
    <button id="mut-fail" data-cui-rpc="/mut-fail" data-cui-rpc-method="POST" data-cui-rpc-signal="mut">e</button>
    <button id="tog" data-hui-action="" data-hui-action-endpoint="/mut-items" data-state="idle">
      <span data-hui-action-idle>t</span><span data-hui-action-done hidden>c</span>
    </button>
    <button id="mut-exact" data-cui-rpc="/mut-exact" data-cui-rpc-method="POST" data-cui-rpc-signal="mut">b</button>
    <button id="mut-all" data-cui-rpc="/mut-all" data-cui-rpc-method="POST" data-cui-rpc-signal="mut">c</button>
    <button id="mut-bad" data-cui-rpc="/mut-bad" data-cui-rpc-method="POST" data-cui-rpc-signal="mut">d</button>
    <span id="mutsig" data-cui-signal="mut"></span>
  </main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, routesJSON, behaviorsBlock)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// waitText polls until sel's textContent equals want, tolerating
// swap latency without fixed sleeps.
func waitText(sel, want string) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](
		fmt.Sprintf(`document.querySelector(%q)?.textContent === %q`, sel, want), chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
}

// visit clicks the home-page link `id` and asserts the screen shows
// `want`, then returns home.
func visit(id, want string) []chromedp.Action[chromedp.Void] {
	return []chromedp.Action[chromedp.Void]{
		chromedp.Click(chromedp.ID("#" + id)),
		waitText("#v", want),
		chromedp.Click(chromedp.ID("home")),
		chromedp.WaitVisible(chromedp.ID("mut-items")),
	}
}

func TestInvalidateHeaderEviction(t *testing.T) {
	srv := invalidationSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	// mutate clicks a mutation button and waits for the response body to land in the signal-bound #mutsig span.
	mutate := func(id, marker string) []chromedp.Action[chromedp.Void] {
		return []chromedp.Action[chromedp.Void]{
			chromedp.Click(chromedp.ID("#" + id)),
			waitText("#mutsig", marker),
		}
	}

	steps := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srv.URL + "/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		// #ready proves the DOM, not the runtime, on a slow runner the first click can beat hydration and fall back to a.
		chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
	}
	// Seed the cache with three screens.
	steps = append(steps, visit("open", "items-open 1")...)
	steps = append(steps, visit("closed", "items-closed 1")...)
	steps = append(steps, visit("detail", "detail 1")...)
	// Malformed header: mutation succeeds, cache untouched.
	steps = append(steps, mutate("mut-bad", "did-bad")...)
	steps = append(steps, visit("open", "items-open 1")...)
	// Exact-query selector: only that variant re-fetches.
	steps = append(steps, mutate("mut-exact", "did-exact")...)
	steps = append(steps, visit("open", "items-open 2")...)
	steps = append(steps, visit("closed", "items-closed 1")...)
	// Queryless selector: every query variant re-fetches, the detail
	// page (different pathname) survives.
	steps = append(steps, mutate("mut-items", "did-items")...)
	steps = append(steps, visit("open", "items-open 3")...)
	steps = append(steps, visit("closed", "items-closed 2")...)
	steps = append(steps, visit("detail", "detail 1")...)
	// Wildcard clears everything.
	steps = append(steps, mutate("mut-all", "did-all")...)
	steps = append(steps, visit("detail", "detail 2")...)
	// Non-2xx: the header on a failed mutation is ignored, detail still serves from cache.
	steps = append(steps,
		chromedp.Click(chromedp.ID("mut-fail")),
		chromedp.Poll[chromedp.Void](`document.querySelector('#mutsig')?.textContent !== 'did-all'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
	)
	steps = append(steps, visit("detail", "detail 2")...)
	// Redirect + invalidate on one response: eviction happens before the X-Gofastr-Location chase, so the redirect.
	steps = append(steps,
		chromedp.Click(chromedp.ID("redir")),
		waitText("#v", "items-open 4"),
		chromedp.Click(chromedp.ID("home")),
		chromedp.WaitVisible(chromedp.ID("tog")),
	)
	// ToggleAction is a mutation surface too, its commit consumes the header before setState('committed'), so data-state.
	steps = append(steps,
		chromedp.Click(chromedp.ID("tog")),
		chromedp.Poll[chromedp.Void](`document.querySelector('#tog')?.getAttribute('data-state') === 'committed'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
	)
	steps = append(steps, visit("open", "items-open 5")...)

	chromedptest.MustDof(t, ctx, "chromedp", steps...)
}

func TestInvalidateJSAndRefresh(t *testing.T) {
	srv := invalidationSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var n int
	var search string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/entry?x=1"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)), waitText("#v", "entry 1"), chromedp.Click(chromedp.ID("home")), chromedp.WaitVisible(chromedp.ID("toentry")), chromedp.Click(chromedp.ID("toentry")), waitText("#v", "entry 1"), chromedp.Click(chromedp.ID("home")), chromedp.WaitVisible(chromedp.ID("toentry")), chromedptest.EvalInto(`(window.__gofastr.invalidate('/entry?x=1'), 1)`, &n), chromedp.Click(chromedp.ID("toentry")), waitText("#v", "entry 2"), chromedptest.EvalInto(`(location.hash = '#keep', window.__gofastr.refresh(), 1)`, &n), waitText("#v", "entry 3"), chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &search))
	if search != "/entry?x=1#keep" {
		t.Fatalf("URL after refresh = %q, want /entry?x=1#keep", search)
	}
}

// TestGroupSlashlessIndexNavPreservesShell covers the trailing-slash matching half of #89: a group index registered.
func TestGroupSlashlessIndexNavPreservesShell(t *testing.T) {
	chromedptest.Parallel(t)

	shell := func(content string) string {
		return `<!doctype html><html><head>` +
			`<script type="application/json" id="gofastr-routes">` +
			`[{"path":"/studio","layouts":["l:main","g:/studio/:studio"]},` +
			`{"path":"/studio/read","layouts":["l:main","g:/studio/:studio"]}]` +
			`</script></head><body>` +
			`<div data-cui-layout="main" data-cui-layout-key="l:main">` +
			`<header id="siteheader">site</header>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:main">` +
			`<div class="cui-screen-group" data-cui-screen-group="/studio/">` +
			`<div data-cui-layout="studio" data-cui-layout-key="g:/studio/:studio">` +
			`<nav id="grouptabs"><a id="tab-create" href="/studio">Create</a>` +
			`<a id="tab-read" href="/studio/read">Read</a></nav>` +
			`<div class="layout-content" tabindex="-1" data-cui-layout-slot="g:/studio/:studio">` + content + `</div>` +
			`</div></div></main></div>` +
			`<span id="ready">ready</span>` +
			`<script src="/__gofastr/runtime.js"></script></body></html>`
	}

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/studio", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, shell(`<h1 id="create-screen">Create</h1>`))
	})
	mux.HandleFunc("/studio/read", spaPartial(nil, "Read", "g:/studio/:studio", `<h1 id="read-screen">Read</h1>`, shell(`<h1 id="read-screen">Read</h1>`)))

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var tabsSurvived bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/studio"), chromedp.WaitVisible(chromedp.ID(`create-screen`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('grouptabs').dataset.stamp = 'kept'`), chromedp.Click(chromedp.ID(`tab-read`)), chromedp.WaitVisible(chromedp.ID(`read-screen`)), chromedptest.EvalInto(`document.getElementById('grouptabs').dataset.stamp === 'kept'`, &tabsSurvived))

	if !tabsSurvived {
		t.Error("slashless group index nav rebuilt the shell — trailing-slash route lookup failed")
	}
}

// TestCrossLayoutNavCopiesSSEMeta pins the #112 rollover-recovery half that lives on the cross-chain branch: a.
func TestCrossLayoutNavCopiesSSEMeta(t *testing.T) {
	chromedptest.Parallel(t)

	routes := `<script type="application/json" id="gofastr-routes">` +
		`[{"path":"/","layouts":["l:marketing"]},{"path":"/app","layouts":["l:app"]}]` +
		`</script>`
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head>`+routes+
			`<meta name="gofastr-sse" content="/__gofastr/sse?session=sess-OLD">`+
			`</head><body><div data-cui-layout="marketing" data-cui-layout-key="l:marketing">`+
			`<main role="main" data-cui-layout-slot="l:marketing"><h1 id="home">Home</h1><a id="to-app" href="/app">App</a></main>`+
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	mux.HandleFunc("/app", func(w http.ResponseWriter, _ *http.Request) {
		// The full fetch's head carries the CURRENT (re-minted) session.
		writeHTML(w, `<!doctype html><html><head>`+routes+
			`<meta name="gofastr-sse" content="/__gofastr/sse?session=sess-NEW">`+
			`</head><body><div data-cui-layout="app" data-cui-layout-key="l:app">`+
			`<main role="main" data-cui-layout-slot="l:app"><h1 id="app-screen">App</h1></main>`+
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var meta string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`home`)), chromedp.Click(chromedp.ID(`to-app`)), chromedp.WaitVisible(chromedp.ID(`app-screen`)), chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]')?.getAttribute('content')`, &meta))
	if meta != "/__gofastr/sse?session=sess-NEW" {
		t.Errorf("live SSE meta = %q after cross-chain nav, want the fetched head's sess-NEW — rollover recovery lost on the full-fetch branch", meta)
	}
}

func TestNoCacheRouteAlwaysRefetches(t *testing.T) {
	chromedptest.Parallel(t)

	var hits7d, hits24h, hitsCached atomic.Int32
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/overview","noCache":true},{"path":"/static"}]</script>`

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/overview", func(w http.ResponseWriter, r *http.Request) {
		win := r.URL.Query().Get("window")
		var n int32
		if win == "7d" {
			n = hits7d.Add(1)
		} else {
			win = "24h"
			n = hits24h.Add(1)
		}
		body := fmt.Sprintf(`<h1 id="v">%s-%d</h1><a id="to7d" href="/overview?window=7d">7d</a><a id="to24h" href="/overview?window=24h">24h</a><a id="tostatic" href="/static">static</a>`, win, n)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>ov</title>%s</head><body><main role="main" tabindex="-1">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON, body)
	})
	mux.HandleFunc("/static", func(w http.ResponseWriter, r *http.Request) {
		n := hitsCached.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = fmt.Fprintf(w, `<h1 id="v">static-%d</h1><a id="to7d" href="/overview?window=7d">7d</a>`, n)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "noCache navigation", chromedp.Navigate(srv.URL+"/overview?window=24h"), chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), waitText("#v", "24h-1"), chromedp.Click(chromedp.ID("to7d")), waitText("#v", "7d-1"), chromedp.Click(chromedp.ID("to24h")), waitText("#v", "24h-2"), chromedp.Click(chromedp.ID("to7d")), waitText("#v", "7d-2"), chromedp.Click(chromedp.ID("tostatic")), waitText("#v", "static-1"), chromedp.Click(chromedp.ID("to7d")), waitText("#v", "7d-3"), chromedp.Click(chromedp.ID("tostatic")), waitText("#v", "static-1"))
}

func TestPollSwapEvictsScreenCache(t *testing.T) {
	chromedptest.Parallel(t)
	runPollSwapEvictionTest(t, "", "", `<script type="application/json" id="gofastr-routes">[{"path":"/live"},{"path":"/other"}]</script>`)
}

func TestPollSwapEvictsLocalizedScreenCache(t *testing.T) {
	chromedptest.Parallel(t)
	runPollSwapEvictionTest(t, "/es", ` lang="es"`, `<script type="application/json" id="gofastr-routes">[{"path":"/live"},{"path":"/other"}]</script><script type="application/json" id="gofastr-locales">{"default":"en","prefixes":["es"],"base":""}</script>`)
}

func runPollSwapEvictionTest(t *testing.T, prefix, htmlLang, routesJSON string) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	pollMod, ok := Module("poll")
	if !ok {
		t.Fatal("missing poll module")
	}
	var pageHits, pollHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		writeJS(w, js)
	})
	mux.HandleFunc("/__gofastr/runtime/poll.js", func(w http.ResponseWriter, r *http.Request) {
		writeJS(w, pollMod)
	})
	mux.HandleFunc(prefix+"/poll", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Poll") != "1" {
			http.Error(w, "missing X-Gofastr-Poll", http.StatusBadRequest)
			return
		}
		n := pollHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<span id="pv">polled-%d</span>`, n)
	})
	mux.HandleFunc(prefix+"/live", func(w http.ResponseWriter, r *http.Request) {
		n := pageHits.Add(1)
		body := fmt.Sprintf(`<h1 id="v">live-%d</h1><div data-cui-poll="100ms" data-cui-poll-src="/poll"><span id="pv">init</span></div><a id="other" href="%s/other">other</a>`, n, prefix)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html%s><head><title>live</title>%s</head><body><main role="main" tabindex="-1">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, htmlLang, routesJSON, body)
	})
	mux.HandleFunc(prefix+"/other", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = fmt.Fprintf(w, `<h1 id="v">other</h1><a id="back" href="%s/live">live</a>`, prefix)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+prefix+"/live"),
		waitText("#v", "live-1"),
		waitText("#pv", "polled-1"),
		chromedp.Click(chromedp.ID("other")),
		waitText("#v", "other"),
		// Returning to /live must re-fetch (live-2), not replay stale pre-poll live-1.
		chromedp.Click(chromedp.ID("back")),
		waitText("#v", "live-2"),
	); err != nil {
		t.Fatalf("poll swap cache eviction (%q): %v", prefix, err)
	}
}

func TestEnvelopeNoCacheRouteAlwaysRefetches(t *testing.T) {
	chromedptest.Parallel(t)

	envMod, ok := Module("envelope")
	if !ok {
		t.Fatal("missing envelope module")
	}
	var hits7d, hits24h atomic.Int32
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/overview","noCache":true,"layouts":["l:shell"]}]</script>`

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/envelope.js", func(w http.ResponseWriter, r *http.Request) {
		writeJS(w, envMod)
	})
	mux.HandleFunc("/overview", func(w http.ResponseWriter, r *http.Request) {
		win := r.URL.Query().Get("window")
		var n int32
		if win == "7d" {
			n = hits7d.Add(1)
		} else {
			win = "24h"
			n = hits24h.Add(1)
		}
		body := fmt.Sprintf(`<h1 id="v">%s-%d</h1><a id="to7d" href="/overview?window=7d">7d</a><a id="to24h" href="/overview?window=24h">24h</a>`, win, n)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:shell")
			if r.Header.Get("X-Gofastr-Fills") != "" {
				w.Header().Set("X-Gofastr-Envelope", "2")
				_, _ = fmt.Fprintf(w, `<template data-cui-fill="l:shell">%s</template><template data-cui-fill="l:shell#tabs">tabs</template>`, body)
				return
			}
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>ov</title>%s</head><body><main role="main" tabindex="-1" data-cui-layout-key="l:shell"><div data-cui-area="l:shell#tabs">tabs</div><div data-cui-layout-slot="l:shell">%s</div></main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "envelope noCache navigation", chromedp.Navigate(srv.URL+"/overview?window=24h"), chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), waitText("#v", "24h-1"), chromedp.Click(chromedp.ID("to7d")), waitText("#v", "7d-1"), chromedp.Poll[chromedp.Void](`!!window.__gofastr._navHooks?.envelope`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Click(chromedp.ID("to24h")), waitText("#v", "24h-2"), chromedp.Click(chromedp.ID("to7d")), waitText("#v", "7d-2"))
}

func TestPreloadSkipsNoCacheRoute(t *testing.T) {
	chromedptest.Parallel(t)

	preloadMod, ok := Module("preload")
	if !ok {
		t.Fatal("missing preload module")
	}
	var livePrefetches, cachedPrefetches atomic.Int32
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/live","preload":"hover","noCache":true},{"path":"/cached","preload":"hover"}]</script>`

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/preload.js", func(w http.ResponseWriter, r *http.Request) {
		writeJS(w, preloadMod)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>home</title>%s</head><body><main role="main" tabindex="-1"><a id="a-live" href="/live">live</a><a id="a-cached" href="/cached">cached</a></main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON)
	})
	mux.HandleFunc("/live", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Prefetch") == "1" {
			livePrefetches.Add(1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">live</h1>`))
	})
	mux.HandleFunc("/cached", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Prefetch") == "1" {
			cachedPrefetches.Add(1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">cached</h1>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "preload noCache test", chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.preload`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`document.getElementById('a-live').dispatchEvent(new PointerEvent('pointerover', {bubbles:true}));`), chromedp.Evaluate[chromedp.Void](`document.getElementById('a-cached').dispatchEvent(new PointerEvent('pointerover', {bubbles:true}));`), chromedp.Poll[chromedp.Void](`window.__gofastr._hasPreload ? window.__gofastr._hasPreload('/cached') : true`, chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)))
	deadline := time.Now().Add(3 * time.Second)
	for cachedPrefetches.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if cachedPrefetches.Load() == 0 {
		t.Fatal("control route /cached was not prefetched on hover")
	}
	if n := livePrefetches.Load(); n != 0 {
		t.Fatalf("noCache route /live was prefetched %d times, want 0", n)
	}
}

func TestLayoutOwnedPollEvictsActiveRoute(t *testing.T) {
	chromedptest.Parallel(t)

	pollMod, ok := Module("poll")
	if !ok {
		t.Fatal("missing poll module")
	}
	var hitsB, pollHits atomic.Int32
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/a","layouts":["l:shell"]},{"path":"/b","layouts":["l:shell"]},{"path":"/c","layouts":["l:shell"]}]</script>`

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/poll.js", func(w http.ResponseWriter, r *http.Request) {
		writeJS(w, pollMod)
	})
	mux.HandleFunc("/poll", func(w http.ResponseWriter, r *http.Request) {
		n := pollHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<span id="pv">tick-%d</span>`, n)
	})
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>a</title>%s</head><body><div data-cui-layout-key="l:shell"><aside data-cui-poll="5s" data-cui-poll-src="/poll"><span id="pv">init</span></aside><main role="main" tabindex="-1" data-cui-layout-slot="l:shell"><h1 id="v">a-1</h1><a id="tob" href="/b">b</a></main></div><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		n := hitsB.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:shell")
		_, _ = fmt.Fprintf(w, `<h1 id="v">b-%d</h1><a id="toc" href="/c">c</a>`, n)
	})
	mux.HandleFunc("/c", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:shell")
		_, _ = w.Write([]byte(`<h1 id="v">c-1</h1><a id="tob" href="/b">b</a>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "layout-owned poll cache eviction", chromedp.Navigate(srv.URL+"/a"), waitText("#v", "a-1"), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-poll]')?.__fuiPollWired`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Click(chromedp.ID("tob")), waitText("#v", "b-1"), waitText("#pv", "tick-1"), chromedp.Click(chromedp.ID("toc")), waitText("#v", "c-1"), chromedp.Click(chromedp.ID("tob")), waitText("#v", "b-2"))
}

func registerPollListMux(t *testing.T, mux *http.ServeMux, routesJSON, extraLinks string) {
	t.Helper()

	var listHits, pollHits atomic.Int32
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/poll", func(w http.ResponseWriter, r *http.Request) {
		n := pollHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<span id="pv">tick-%d</span>`, n)
	})
	mux.HandleFunc("/list", func(w http.ResponseWriter, r *http.Request) {
		n := listHits.Add(1)
		body := fmt.Sprintf(`<h1 id="v">list-%d</h1><div data-cui-poll="5s" data-cui-poll-src="/poll"><span id="pv">init</span></div>%s`, n, extraLinks)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>list</title>%s</head><body><main role="main" tabindex="-1">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON, body)
	})
}

func TestPollSwapEvictsUnderlyingPageWithOpenDrawer(t *testing.T) {
	chromedptest.Parallel(t)
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/list"},{"path":"/items/1","intercept":{"from":"/list","as":"drawer"}},{"path":"/other"}]</script>`
	mux := http.NewServeMux()
	registerPollListMux(t, mux, routesJSON, `<a id="open-drawer" href="/items/1">open</a><a id="to-other" href="/other">other</a>`)
	mux.HandleFunc("/items/1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Overlay", "drawer")
		_, _ = w.Write([]byte(`<div id="drawer-body">item-1</div><a id="drawer-other" href="/other">other</a>`))
	})
	mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">other</h1><a id="back-list" href="/list">list</a>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "poll swap eviction with open drawer", chromedp.Navigate(srv.URL+"/list"), waitText("#v", "list-1"), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-poll]')?.__fuiPollWired && typeof window.__gofastr?.navigate === 'function'`, chromedp.WithPollingTimeout(12*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Click(chromedp.ID("open-drawer")), chromedp.Poll[chromedp.Void](`location.pathname === '/items/1' && document.querySelector('#drawer-body')?.textContent === 'item-1'`, chromedp.WithPollingTimeout(12*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Poll[chromedp.Void](`document.querySelector('#pv')?.textContent === 'tick-1'`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Click(chromedp.ID("drawer-other")), waitText("#v", "other"), chromedp.Click(chromedp.ID("back-list")), waitText("#v", "list-2"))
}

func TestHeatmapForeignObjectAnchorNavigatesClientSide(t *testing.T) {
	chromedptest.Parallel(t)

	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/a"},{"path":"/b"}]</script>`
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		body := `<h1 id="v">a</h1><svg width="80" height="40"><rect width="80" height="40" fill="blue"/><foreignObject x="0" y="0" width="80" height="40"><a href="/b" id="hm-link" xmlns="http://www.w3.org/1999/xhtml" style="display:block;width:100%;height:100%" aria-label="cell"></a></foreignObject></svg>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>a</title>%s</head><body><main role="main" tabindex="-1">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON, body)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">b</h1><svg width="80" height="40"><rect width="80" height="40" fill="green"/><foreignObject x="0" y="0" width="80" height="40"><a href="/a" id="hm-link-back" xmlns="http://www.w3.org/1999/xhtml" style="display:block;width:100%;height:100%" aria-label="back"></a></foreignObject></svg>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	var stayed int
	chromedptest.MustDof(t, ctx, "heatmap foreignObject anchor navigation", chromedp.Navigate(srv.URL+"/a"), chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`window.__stay = 42;`), chromedp.Click(chromedp.ID("hm-link")), waitText("#v", "b"), chromedp.Focus(chromedp.ID("hm-link-back")), chromedptest.PressEnter(), waitText("#v", "a"), chromedptest.EvalInto(`window.__stay || 0`, &stayed))
	if stayed != 42 {
		t.Fatalf("heatmap foreignObject anchor triggered full page reload (window.__stay=%d, want 42)", stayed)
	}
}

func TestPollSwapEvictsNavBaseDuringInFlightNavigation(t *testing.T) {
	chromedptest.Parallel(t)
	slowStarted := make(chan struct{}, 1)
	releaseSlow := make(chan struct{})
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/list"},{"path":"/slow"}]</script>`

	mux := http.NewServeMux()
	registerPollListMux(t, mux, routesJSON, `<a id="to-slow" href="/slow">slow</a>`)
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case slowStarted <- struct{}{}:
		default:
		}
		<-releaseSlow
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">slow</h1><a id="back-list" href="/list">list</a>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		select {
		case <-releaseSlow:
		default:
			close(releaseSlow)
		}
		srv.Close()
	})

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "start nav to /slow", chromedp.Navigate(srv.URL+"/list"), waitText("#v", "list-1"), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-poll]')?.__fuiPollWired && typeof window.__gofastr?.navigate === 'function'`, chromedp.WithPollingTimeout(12*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Click(chromedp.ID("to-slow")))
	select {
	case <-slowStarted:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for /slow request: %v", ctx.Err())
	}
	// Wait for /list's poll to tick while /slow is still in flight; _navBase must evict /list.
	chromedptest.MustDof(t, ctx, "poll tick during in-flight nav", chromedp.Poll[chromedp.Void](`document.querySelector('#pv')?.textContent === 'tick-1'`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)))
	close(releaseSlow)
	chromedptest.MustDof(t, ctx, "poll swap eviction via _navBase during in-flight nav", waitText("#v", "slow"), chromedp.Click(chromedp.ID("back-list")), waitText("#v", "list-2"))
}

// gapRig is a gated multi-chain rig for the supersede rule's individually load-bearing call sites: every navigate.
type gapRig struct {
	srv *httptest.Server

	mu       sync.Mutex
	gates    map[string]chan struct{}
	partGate chan struct{}
	// noAside names chained paths whose envelope answer fills the slot
	// only, leaving the aside outlet alone. Set before the first request.
	noAside map[string]bool
}

func (r *gapRig) hold(path string) {
	r.mu.Lock()
	r.gates[path] = make(chan struct{})
	r.mu.Unlock()
}

func (r *gapRig) release(path string) {
	r.mu.Lock()
	g := r.gates[path]
	delete(r.gates, path)
	r.mu.Unlock()
	if g != nil {
		close(g)
	}
}

func (r *gapRig) holdParts() {
	r.mu.Lock()
	r.partGate = make(chan struct{})
	r.mu.Unlock()
}

func (r *gapRig) releaseParts() {
	r.mu.Lock()
	if r.partGate != nil {
		close(r.partGate)
		r.partGate = nil
	}
	r.mu.Unlock()
}

func isGapChained(p string) bool {
	return p == "/x" || p == "/x2" || p == "/x3" || p == "/d" || p == "/d2"
}

func (r *gapRig) serveNavigate(w http.ResponseWriter, req *http.Request, noAside bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Gofastr-Partial", "true")
	name := strings.ToUpper(strings.TrimPrefix(req.URL.Path, "/"))
	w.Header().Set("X-Gofastr-Title", name)
	if !isGapChained(req.URL.Path) {
		fmt.Fprint(w, `<p id="mk-y">MAIN-Y</p>`)
		return
	}
	w.Header().Set("X-Gofastr-Swap", "l:x")
	if req.Header.Get("X-Gofastr-Fills") != "2" {
		fmt.Fprint(w, `<p id="mk-`+strings.ToLower(name)+`">MAIN-`+name+`</p>`)
		return
	}
	w.Header().Set("X-Gofastr-Envelope", "2")
	body := fmt.Sprintf(`<template data-cui-fill="l:x">MAIN-%s</template>`, name)
	if !noAside {
		body += fmt.Sprintf(`<template data-cui-fill="l:x#aside">ASIDE-%s</template>`, name)
	}
	fmt.Fprint(w, body)
}

func newGapRig(t *testing.T, loadingTpl, deferredRoute string, failPath string) *gapRig {
	t.Helper()
	r := &gapRig{gates: map[string]chan struct{}{}}
	deferredField := ""
	if deferredRoute != "" {
		deferredField = `,"deferred":["l:x#aside"]`
	}
	routes := `<script type="application/json" id="gofastr-routes">[` +
		`{"path":"/"},{"path":"/y"},{"path":"/x","layouts":["l:x"]},` +
		`{"path":"/x2","layouts":["l:x"]},{"path":"/x3","layouts":["l:x"]},` +
		`{"path":"/d","layouts":["l:x"]` + deferredField + `},` +
		`{"path":"/d2","layouts":["l:x"]` + deferredField + `}]</script>`
	navLinks := `<nav><a id="goX" href="/x">X</a><a id="goY" href="/y">Y</a><a id="goX2" href="/x2">X2</a><a id="goX3" href="/x3">X3</a><a id="goD" href="/d">D</a><a id="goD2" href="/d2">D2</a></nav>`
	page := func(body string) string { return htmlDoc("<title>gap</title>"+routes, body) }
	chainedFull := func(main string) string {
		return `<div data-cui-layout="x" data-cui-layout-key="l:x">` + navLinks +
			`<div data-cui-outlet="l:x#aside" id="aside">BOOT-ASIDE</div>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:x" id="main">` + main + `</main></div>` + loadingTpl
	}
	plainFull := func(main string) string {
		return navLinks + `<main role="main" tabindex="-1" id="main">` + main + `</main>`
	}
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		g, held := r.gates[req.URL.Path]
		noAside := r.noAside[req.URL.Path]
		r.mu.Unlock()
		if held {
			<-g
		}
		if failPath == req.URL.Path {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(500)
			return
		}
		if req.Header.Get("X-Gofastr-Navigate") == "1" {
			r.serveNavigate(w, req, noAside)
			return
		}
		switch {
		case req.URL.Path == "/y":
			writeHTML(w, page(plainFull(`<p id="mk-y">MAIN-Y</p>`)))
		case isGapChained(req.URL.Path):
			writeHTML(w, page(chainedFull(`<p id="boot-x">BOOT-X</p>`)))
		default:
			writeHTML(w, page(plainFull(`<p id="boot">BOOT</p>`)))
		}
	})
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	return r
}

// warmModule boots a chained page and runs one SAME-CHAIN navigation: the handoff loads the envelope module beside.
func warmModule(t *testing.T, ctx context.Context, r *gapRig) {
	t.Helper()
	chromedptest.MustDof(t, ctx, "warm-up", chromedp.Navigate(r.srv.URL+"/x"), chromedp.WaitVisible(chromedp.ID(`boot-x`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/x2')`), chromedptest.PollInto(`window.__gofastr && window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["envelope"] && document.getElementById('main').textContent.includes('MAIN-X2')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
}

// TestDoubleClickCrossChainPlain pins the plain navigator's cross-chain resume pair: two layout-crossing.
func TestDoubleClickCrossChainPlain(t *testing.T) {
	chromedptest.Parallel(t)
	r := newGapRig(t, "", "", "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goX`)))
	r.hold("/x")
	chromedptest.MustDof(t, ctx, "winner (cross-chain to plain) never applied", chromedp.Click(chromedp.ID(`goX`)), chromedp.Click(chromedp.ID(`goY`)), chromedptest.PollInto(`document.getElementById('mk-y') !== null`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	r.release("/x")
	chromedptest.MustDo(t, ctx, chromedp.Sleep(500*time.Millisecond))
	var main string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('main').textContent`, &main))
	if !strings.Contains(main, "MAIN-Y") {
		t.Errorf("main = %q after the superseded cross-chain response landed last — the stale full-page answer swapped the shell back over the winner", main)
	}
}

// TestDoubleClickCrossChainEnvelope pins the envelope navigator's cross-chain resume pair on a marker page (the.
func TestDoubleClickCrossChainEnvelope(t *testing.T) {
	chromedptest.Parallel(t)
	r := newGapRig(t, "", "", "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	warmModule(t, ctx, r)
	// Only the LOSER is held (a FRESH page — an already-visited one replays from the cache and never fetches): the.
	r.hold("/x3")
	chromedptest.MustDof(t, ctx, "winner never applied", chromedp.Click(chromedp.ID(`goX3`)), chromedp.Sleep(100*time.Millisecond), chromedp.Click(chromedp.ID(`goY`)), chromedptest.PollInto(`document.getElementById('mk-y') !== null`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	r.release("/x3")
	chromedptest.MustDo(t, ctx, chromedp.Sleep(500*time.Millisecond))
	var main, title string
	_ = chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('main').textContent`, &main),
		chromedptest.EvalInto(`document.title`, &title),
	)
	if !strings.Contains(main, "MAIN-Y") {
		t.Errorf("main = %q after the superseded cross-chain response landed last — the stale full-page answer swapped the shell back over the winner", main)
	}
	if strings.Contains(strings.ToUpper(title), "X3") {
		t.Errorf("title = %q after the superseded response landed last — its pre-commit title write ran over the winner's", title)
	}
}

// TestSupersededNavKeepsBusy pins the finally busy-clear guards of BOTH navigators: a navigation that stands down.
func TestSupersededNavKeepsBusy(t *testing.T) {
	chromedptest.Parallel(t)
	r := newGapRig(t, "", "", "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goX`)))
	// Cold round: two PLAIN navigations from the layout-less origin (the module never loads — /x never applies), the.
	r.hold("/x")
	r.hold("/y")
	chromedptest.MustDof(t, ctx, "cold round clicks", chromedp.Click(chromedp.ID(`goX`)), chromedp.Sleep(100*time.Millisecond), chromedp.Click(chromedp.ID(`goY`)), chromedp.Sleep(100*time.Millisecond))
	r.release("/x")
	var busy string
	chromedptest.MustDo(t, ctx, chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`String(document.documentElement.getAttribute('aria-busy'))`, &busy))
	r.release("/y")
	_ = chromedp.Do(ctx, chromedptest.PollInto(`document.getElementById('mk-y') !== null`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	if busy != "true" {
		t.Errorf("cold round: html aria-busy = %q while the winner was still in flight — the superseded navigation's finally cleared the mark it no longer owned", busy)
	}
	// Warm round: enter the chain (the full document answers BOOT-X, a whole shell swap), then load the module through a.
	chromedptest.MustDof(t, ctx, "warm round entry", chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/x')`), chromedptest.PollInto(`document.getElementById('main').textContent.includes('BOOT-X')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/x2')`), chromedptest.PollInto(`window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["envelope"] && document.getElementById('main').textContent.includes('MAIN-X2')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	r.hold("/x3")
	r.hold("/y")
	chromedptest.MustDof(t, ctx, "warm round clicks", chromedp.Click(chromedp.ID(`goX3`)), chromedp.Sleep(100*time.Millisecond), chromedp.Click(chromedp.ID(`goY`)))
	r.release("/x3")
	busy = ""
	chromedptest.MustDo(t, ctx, chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`String(document.documentElement.getAttribute('aria-busy'))`, &busy))
	r.release("/y")
	_ = chromedp.Do(ctx, chromedptest.PollInto(`document.getElementById('mk-y') !== null`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	if busy != "true" {
		t.Errorf("warm round: html aria-busy = %q while the winner was still in flight — the superseded navigation's finally cleared the mark it no longer owned", busy)
	}
}

// TestDoubleClickDuringLoadingHold pins the envelope navigator's post-loading-wait resume: a navigation superseded.
func TestDoubleClickDuringLoadingHold(t *testing.T) {
	chromedptest.Parallel(t)
	tpl := `<template data-cui-loading="l:x" data-cui-after="0" data-cui-min="600"><span id="skeleton">SKELETON</span></template>`
	r := newGapRig(t, tpl, "", "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())
	warmModule(t, ctx, r)
	// The loser's answer arrives and its Min hold runs; the winner
	// supersedes DURING the hold.
	r.hold("/x3")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`goX3`)))
	chromedptest.MustDo(t, ctx, chromedptest.PollInto(`document.getElementById('skeleton') !== null`, new(bool), chromedp.WithPollingTimeout(5*time.Second)), chromedp.Click(chromedp.ID(`goX2`)))
	r.release("/x3")
	chromedptest.MustDof(t, ctx, "winner never applied", chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-X2')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(900*time.Millisecond))
	var main, aside string
	_ = chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('main').textContent`, &main),
		chromedptest.EvalInto(`document.getElementById('aside').textContent`, &aside),
	)
	if strings.Contains(main, "MAIN-X3") || !strings.Contains(main, "MAIN-X2") || aside == "ASIDE-X3" {
		t.Errorf("main=%q aside=%q after the loser's loading hold elapsed — the navigation superseded during its own Min hold applied over the winner", main, aside)
	}
}

// TestSupersededLoadingTimerSleeps pins the loading module's after-timer guard: a superseded navigation's pending.
func TestSupersededLoadingTimerSleeps(t *testing.T) {
	chromedptest.Parallel(t)
	tpl := `<template data-cui-loading="l:x" data-cui-after="500" data-cui-min="0"><span id="skeleton">SKELETON</span></template>`
	r := newGapRig(t, tpl, "", "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())
	warmModule(t, ctx, r)
	r.hold("/x3")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`goX3`)), chromedp.Sleep(150*time.Millisecond), chromedp.Click(chromedp.ID(`goY`)), chromedptest.PollInto(`document.getElementById('mk-y') !== null`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	// The loser's timer fires at ~500ms, well after the supersede; probe BEFORE releasing its response — once the.
	skeleton, err := loadingProbe(ctx, 800*time.Millisecond, "skeleton")
	if err != nil {
		t.Fatal(err)
	}
	r.release("/x3")
	if skeleton == "true" {
		t.Error("the superseded navigation's After timer parked its skeleton over the winner — the timer's epoch guard let a dead navigation show loading content")
	}
}

// TestSupersededPartDoesNotShowLoading pins the parts module's claimed-entry show guard: a part whose navigation was.
func TestSupersededPartDoesNotShowLoading(t *testing.T) {
	chromedptest.Parallel(t)
	r := newGapRig(t, `<template data-cui-loading="l:x#aside" data-cui-after="0" data-cui-min="0"><span id="sk-part">PART-SKELETON</span></template>`, "/d", "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())
	// Boot on the deferred page: its address is live in the document, so parts AND envelope boot-load and every.
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(r.srv.URL+"/d"), chromedp.WaitVisible(chromedp.ID(`boot-x`)), chromedptest.PollInto(`window.__gofastr && window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["envelope"] && !!window.__gofastr.loadedModules["parts"]`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	// Warm the chain, then a deferred navigation whose PART is held.
	chromedptest.MustDof(t, ctx, "warm navigation", chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/x')`), chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-X')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	r.holdParts()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/d2')`), chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-D2')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(200*time.Millisecond), chromedp.Click(chromedp.ID(`goY`)), chromedptest.PollInto(`document.getElementById('mk-y') !== null`, new(bool), chromedp.WithPollingTimeout(10*time.Second)))
	r.releaseParts()
	skeleton, err := loadingProbe(ctx, 400*time.Millisecond, "sk-part")
	if err != nil {
		t.Fatal(err)
	}
	if skeleton == "true" {
		t.Error("the superseded navigation's part showed its claimed loading content over the winner — the claimed-entry show's epoch guard let a dead part park a skeleton")
	}
}

// TestSupersededNavKeepsRegionBusy pins the region half of the busy rule: both navigations mark the same kept-layer.
func TestSupersededNavKeepsRegionBusy(t *testing.T) {
	chromedptest.Parallel(t)
	r := newGapRig(t, "", "", "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second), chromedptest.Reusable())
	warmModule(t, ctx, r)
	r.hold("/x3")
	r.hold("/d")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`goX3`)), chromedp.Sleep(100*time.Millisecond), chromedp.Click(chromedp.ID(`goD`)), chromedp.Sleep(100*time.Millisecond))
	r.release("/x3")
	var main, aside string
	chromedptest.MustDo(t, ctx, chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`String(document.getElementById('main').getAttribute('aria-busy'))`, &main), chromedptest.EvalInto(`String(document.getElementById('aside').getAttribute('aria-busy'))`, &aside))
	r.release("/d")
	var after, asideAfter string
	_ = chromedp.Do(ctx,
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-D')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`String(document.getElementById('main').getAttribute('aria-busy'))`, &after),
		chromedptest.EvalInto(`String(document.getElementById('aside').getAttribute('aria-busy'))`, &asideAfter),
	)
	if main != "true" || aside != "true" {
		t.Errorf("main aria-busy = %q, aside = %q while the winner was in flight — the superseded navigation cleared marks the winner set", main, aside)
	}
	if after == "true" || asideAfter == "true" {
		t.Errorf("main aria-busy = %q, aside = %q after the winner landed", after, asideAfter)
	}
}
