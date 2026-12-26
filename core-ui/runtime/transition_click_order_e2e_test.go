package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// Two quick clicks during a view transition end on the page clicked last.
func TestHeldClickNeverLandsAfterALaterClick(t *testing.T) {
	srv := heldClickServer(t)

	cases := []struct {
		name, between, wantPath, wantText string
	}{
		// With no later click the held one is delivered: the fix must
		// not simply drop held clicks.
		{"held click alone is delivered", ``, "/a", "PAGE-A"},
		{"later click wins", `document.querySelector('#goB').dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, detail: 1}));`, "/b", "PAGE-B"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { heldClickOrder(t, srv, tc.between, tc.wantPath, tc.wantText) })
	}
}

// heldClickScript starts a view transition whose update the test
// releases, and sends a click to <html> at #goA's centre while it runs:
// the click the module holds for #goA.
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

// heldClickServer serves /, /a and /b on one layer, with a view
// transition cell in main.
func heldClickServer(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	routes := `<script type="application/json" id="gofastr-routes">[` +
		`{"path":"/","layouts":["l:site"]},{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}` +
		`]</script>`
	doc := func(inner string) string {
		return `<!doctype html><html lang="en">` +
			`<head><title>order</title>` + routes + `</head><body>` +
			`<div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goA" href="/a">A</a> <a id="goB" href="/b">B</a></nav>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main" data-cui-vt="main">` + inner + `</main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	page := func(path, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", body)
				w.Header().Set("X-Gofastr-Swap", "l:site")
				fmt.Fprintf(w, `<span id="page">%s</span>`, body)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, doc(`<span id="page">`+body+`</span>`))
		})
	}
	page("/a", "PAGE-A")
	page("/b", "PAGE-B")
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, doc(`HOME`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// heldClickOrder holds a click for #goA behind a view transition, runs
// between, releases the transition and checks the page lands on
// wantPath showing wantText.
func heldClickOrder(t *testing.T, srv *httptest.Server, between, wantPath, wantText string) {
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"))
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.transition)`) {
		t.Fatal("the transition module never loaded on a page with a [data-cui-vt] cell")
	}
	var armed bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(heldClickScript, &armed))
	if !armed {
		t.Skip("this browser has no view transitions with document.activeViewTransition")
	}
	if !pollTrue(ctx, `typeof window.__release === 'function'`) {
		t.Fatal("the held transition's update never ran, so no click was held behind it")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](between+` 1`),
		chromedp.Evaluate[chromedp.Void](`window.__release(); 1`),
	)
	waitTextContent(t, ctx, `#main`, wantText)
	// A held click delivered late would navigate again after the
	// page settled; give it the time to.
	var path, text string
	chromedptest.MustDo(t, ctx,
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`window.__gofastr.currentPath`, &path),
		chromedptest.EvalInto(`document.querySelector('#main').textContent`, &text),
	)
	if path != wantPath || text != wantText {
		t.Fatalf("landed on %s showing %q, want %s showing %q", path, text, wantPath, wantText)
	}
}

// A held click keeps its pointer modality when the transition module
// delivers it: the page it lands on focuses its fresh cell without the
// focus ring. The click is real mouse input sent through CDP while a view
// transition runs, because Chrome honors focus({focusVisible: true}) only
// after real user input, so a script-dispatched click could not show the
// difference. Enter on the same link paints the ring, which shows the
// probe can see one.
func TestHeldClickKeepsPointerModality(t *testing.T) {
	srv := heldClickServer(t)

	t.Run("held pointer click lands without a ring", func(t *testing.T) {
		ctx := chromedptest.Context(t)
		chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"))
		if !pollTrue(ctx, `!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.transition)`) {
			t.Fatal("the transition module never loaded on a page with a [data-cui-vt] cell")
		}
		var at struct {
			Armed bool    `json:"armed"`
			X     float64 `json:"x"`
			Y     float64 `json:"y"`
		}
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
			if (!document.startViewTransition || !('activeViewTransition' in document)) return {armed: false};
			document.startViewTransition({ update: () => new Promise((r) => { window.__release = r; }) });
			const b = document.querySelector('#goA').getBoundingClientRect();
			return {armed: true, x: b.x + b.width / 2, y: b.y + b.height / 2};
		})()`, &at))
		if !at.Armed {
			t.Skip("this browser has no view transitions with document.activeViewTransition")
		}
		if !pollTrue(ctx, `typeof window.__release === 'function'`) {
			t.Fatal("the held transition's update never ran, so no click was held behind it")
		}
		for _, typ := range []input.DispatchMouseEventType{input.DispatchMouseEventTypeMousePressed, input.DispatchMouseEventTypeMouseReleased} {
			chromedptest.MustDo(t, ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{
				Type: typ, X: at.X, Y: at.Y, Button: input.MouseButtonLeft, ClickCount: 1,
			}))
		}
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__release(); 1`))
		waitTextContent(t, ctx, `#main`, "PAGE-A")
		if ring := heldClickRing(t, ctx); ring {
			t.Error("the page a held pointer click landed on paints the focus ring; the delivered click lost its pointer modality")
		}
	})

	t.Run("Enter paints the ring", func(t *testing.T) {
		ctx := chromedptest.Context(t)
		chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"))
		if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.navigate)`) {
			t.Fatal("the runtime never booted")
		}
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`document.querySelector('#goA').focus(); 1`),
			chromedptest.PressEnter())
		waitTextContent(t, ctx, `#main`, "PAGE-A")
		if ring := heldClickRing(t, ctx); !ring {
			t.Error("Enter on a link landed without the focus ring, so this probe cannot tell the modalities apart")
		}
	})
}

// heldClickRing waits for the navigation's focus to settle on the main
// cell and reports whether it paints the focus ring.
func heldClickRing(t *testing.T, ctx context.Context) bool {
	t.Helper()
	if !pollTrue(ctx, `document.activeElement && document.activeElement.id === 'main'`) {
		var active string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.activeElement ? document.activeElement.outerHTML.slice(0, 80) : 'none'`, &active))
		t.Fatalf("the navigation never focused #main; focus is on %s", active)
	}
	var ring bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.activeElement.matches(':focus-visible')`, &ring))
	return ring
}

// A press that lands on <html> while a view transition runs still clicks
// the link under it when the button comes up after the transition has
// ended. A press on one link released over another clicks neither, as
// without a transition.
func TestPressDuringATransitionStillClicksAfterIt(t *testing.T) {
	srv := heldClickServer(t)
	for _, tc := range []struct {
		name, releaseOn, wantPath, wantText string
	}{
		{"released on the link it pressed", "goA", "/a", "PAGE-A"},
		{"released on another link", "goB", "/", "HOME"},
	} {
		t.Run(tc.name, func(t *testing.T) { pressAcrossTransition(t, srv, tc.releaseOn, tc.wantPath, tc.wantText) })
	}
}

func pressAcrossTransition(t *testing.T, srv *httptest.Server, releaseOn, wantPath, wantText string) {
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"))
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.transition)`) {
		t.Fatal("the transition module never loaded on a page with a [data-cui-vt] cell")
	}
	type point struct{ X, Y float64 }
	var at struct {
		Armed      bool
		Down, Over point
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		if (!document.startViewTransition || !('activeViewTransition' in document)) return {Armed: false};
		const mid = (id) => { const b = document.getElementById(id).getBoundingClientRect(); return {X: b.x + b.width / 2, Y: b.y + b.height / 2}; };
		window.addEventListener('mousedown', (e) => { window.__pressedOn = e.target.nodeName + (document.activeViewTransition ? ' during' : ' after'); }, true);
		document.startViewTransition({ update: () => new Promise((r) => { window.__release = r; }) });
		return {Armed: true, Down: mid('goA'), Over: mid('`+releaseOn+`')};
	})()`, &at))
	if !at.Armed {
		t.Skip("this browser has no view transitions with document.activeViewTransition")
	}
	if !pollTrue(ctx, `typeof window.__release === 'function'`) {
		t.Fatal("the held transition's update never ran, so no press can land during it")
	}
	mouse := func(typ input.DispatchMouseEventType, p point) {
		chromedptest.MustDo(t, ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{
			Type: typ, X: p.X, Y: p.Y, Button: input.MouseButtonLeft, ClickCount: 1,
		}))
	}
	mouse(input.DispatchMouseEventTypeMousePressed, at.Down)
	var pressed string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`window.__pressedOn || ''`, &pressed),
		chromedp.Evaluate[chromedp.Void](`window.__release(); 1`))
	if pressed != "HTML during" {
		t.Fatalf("the press landed on %q, want <html> during the transition, so the test proves nothing", pressed)
	}
	if !pollTrue(ctx, `!document.activeViewTransition`) {
		t.Fatal("the transition never ended")
	}
	mouse(input.DispatchMouseEventTypeMouseReleased, at.Over)
	if wantPath != "/" {
		waitTextContent(t, ctx, `#main`, wantText)
	}
	// A click delivered twice, or to the wrong link, navigates after the
	// page settled; give it the time to.
	var path, text string
	chromedptest.MustDo(t, ctx,
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`window.__gofastr.currentPath`, &path),
		chromedptest.EvalInto(`document.querySelector('#main').textContent`, &text),
	)
	if path != wantPath || text != wantText {
		t.Fatalf("landed on %s showing %q, want %s showing %q", path, text, wantPath, wantText)
	}
}
