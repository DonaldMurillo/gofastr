package runtime

// A navigation that waits on the envelope module (the first one on a
// page with an outlet) is pending like any other: a leave guard that
// declines a later click drops it, a second click supersedes it, and a
// drawer opened meanwhile marks the page still shown.

//gofastr:test-reads /framework/headless/leaveguard.js

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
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

// coldEnvelopeSite serves /a, /b and /c in one layout, with the real
// leave guard and a drawer outside the swapped content. With outlet set
// the layout holds an outlet, so a navigation loads the envelope module
// first. A navigation request that asks for fills gets an envelope; any
// other gets the plain partial.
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

// TestDeclinedLeaveDropsColdEnvelopeNav: a click to /b waits on the
// envelope module; the reader edits /a's guarded form, clicks /c and
// declines to leave. The URL rolls back to /a, and when the module
// lands the /b navigation is dropped: /a and its edit stay. Before the
// fix the load took no epoch, so the module's arrival swapped /b in
// over the page the reader chose to keep.
func TestDeclinedLeaveDropsColdEnvelopeNav(t *testing.T) {
	chromedptest.Parallel(t)
	srv := coldEnvelopeSite(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var path, page, edit string
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`typeof __gofastr._leaveGuard?.ok === 'function'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1; window.confirm = () => false; `+holdModule("envelope")),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.SendKeys(chromedp.ID(`edit`), "unsaved"),
		chromedp.Click(chromedp.ID(`to-c`)),
		chromedp.Poll[chromedp.Void](`location.pathname === '/a'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._navHooks?.envelope`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`document.getElementById('page').textContent`, &page),
		chromedptest.EvalInto(`document.getElementById('edit')?.value ?? '(gone)'`, &edit),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("fixture: a navigation reloaded the document")
	}
	if path != "/a" || page != "/a" || edit != "unsaved" {
		t.Errorf("after declining to leave: URL %s, page %s, edit %q; want /a, /a, \"unsaved\"", path, page, edit)
	}
}

// TestSecondClickWinsColdEnvelopeNav: a second click while the envelope
// module loads supersedes the first: the reader ends on /c. A guard on
// the design (the first load's late arrival must not land /b), not a
// fix: it passes before and after.
func TestSecondClickWinsColdEnvelopeNav(t *testing.T) {
	chromedptest.Parallel(t)
	srv := coldEnvelopeSite(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var path, page string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`to-b`)),
		chromedp.Evaluate[chromedp.Void](holdModule("envelope")),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-c`)),
		chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`),
		chromedp.Poll[chromedp.Void](onPage+`'/c'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`document.getElementById('page').textContent`, &page),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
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

// TestDrawerOpenedOnNavigateMarksTheDestination: a drawer that a
// gofastr:navigate listener opens marks the page the navigation
// committed, though the listener runs ahead of activelink's own. Before
// the fix the page still shown (_navBase) was cleared only after the
// event, and activelink told a committed navigation from a pending one
// by an epoch its own listener had not recorded yet, so the drawer
// marked the page left.
func TestDrawerOpenedOnNavigateMarksTheDestination(t *testing.T) {
	chromedptest.Parallel(t)
	srv := coldEnvelopeSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var marks string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.activelink`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__drawerOnNav = () => `+openDrawer),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`typeof window.__marks === 'string'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__marks`, &marks),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if marks != "- page -" {
		t.Errorf("drawer marks when opened on navigate = %q, want \"- page -\" (/b, the destination)", marks)
	}
}

// TestDrawerDuringColdEnvelopeNavMarksTheShownPage: after a soft
// navigation to /b, the page gains an outlet, so a click to /c waits on
// the envelope module. A drawer opened meanwhile marks /b, the page
// still shown, not /c, which the URL already names.
func TestDrawerDuringColdEnvelopeNavMarksTheShownPage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := coldEnvelopeSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var marks string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.activelink`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](onPage+`'/b' && !document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-layout]').insertAdjacentHTML('afterbegin', '<div data-cui-outlet="l:site#side" id="side">SIDE</div>'); `+holdModule("envelope")),
		chromedp.Click(chromedp.ID(`to-c`)),
		chromedp.Poll[chromedp.Void](`window.__holds.length > 0 && location.pathname === '/c'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(openDrawer, &marks),
		chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`),
		chromedp.Poll[chromedp.Void](onPage+`'/c'`, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if marks != "- page -" {
		t.Errorf("drawer marks during the cold load = %q, want \"- page -\" (/b, the page shown)", marks)
	}
}
