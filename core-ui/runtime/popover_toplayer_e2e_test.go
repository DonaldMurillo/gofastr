package runtime

// The anchored popover on the top layer (#706): an open popover widget is
// a manual popover, so it shows above whatever is already in the top
// layer, still placed by the module beside its trigger; closing takes it
// out of the top layer so the next open raises it afresh, and a move that
// takes an open one out of it raises it again.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// until waits for a JS expression to be true, failing with msg when it
// never is.
func until(expr string) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](expr, chromedp.WithPollingTimeout(10*time.Second))
}

const (
	notesRoot   = `document.querySelector('[data-cui-widget="notes"]')`
	notesRaised = `!!` + notesRoot + ` && !` + notesRoot + `.hasAttribute('hidden') && ` + notesRoot + `.matches(':popover-open') && ` + notesRoot + `.hasAttribute('data-cui-popover-side')`
	// coverPage opens a manual popover over the whole page: a menu, a
	// toast stack or a tooltip already in the top layer.
	coverPage = `(() => { const c = document.createElement('div'); c.id = 'cover'; c.popover = 'manual';
		c.style.cssText = 'position: fixed; inset: 0; width: auto; height: auto; margin: 0; background: #ccc';
		document.body.append(c); c.showPopover(); })()`
	// onTop answers what the centre of the note hits.
	onTop = `(() => {
		const r = document.getElementById('note-body').getBoundingClientRect();
		const el = document.elementFromPoint((r.left + r.right) / 2, (r.top + r.bottom) / 2);
		return el && el.id === 'note-body' ? 'on top' : 'covered by ' + (el ? el.id || el.tagName : 'nothing');
	})()`
	runtimeReady = `!!window.__gofastr && typeof window.__gofastr.openWidget === 'function'`
)

func TestAnchoredPopoverOpensAboveTheTopLayer(t *testing.T) {
	chromedptest.Parallel(t)
	var fetches atomic.Int32
	srv := openAnchorServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var first, second string
	var gap float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Evaluate[chromedp.Void](coverPage),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`),
		until(notesRaised),
		chromedptest.EvalInto(onTop, &first),
		chromedptest.EvalInto(notesRoot+`.getBoundingClientRect().top - document.getElementById('bell').getBoundingClientRect().bottom`, &gap),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('notes')`),
		until(`!`+notesRoot+` || !`+notesRoot+`.matches(':popover-open')`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`),
		until(notesRaised),
		chromedptest.EvalInto(onTop, &second),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if first != "on top" {
		t.Fatalf("the open popover over a top-layer cover is %s, want it on top", first)
	}
	if gap < 8 || gap > 12 {
		t.Fatalf("the raised popover sits %vpx under its trigger, want the module's 10px", gap)
	}
	if second != "on top" {
		t.Fatalf("the reopened popover is %s, want it on top again", second)
	}
}

// A popover root that leaves the page while open (a swap's re-attach)
// comes back out of the top layer and rises again.
func TestReattachedPopoverRisesAgain(t *testing.T) {
	chromedptest.Parallel(t)
	var fetches atomic.Int32
	srv := openAnchorServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`),
		until(notesRaised),
		chromedp.Evaluate[chromedp.Void](`(() => { `+notesRoot+`.remove(); window.__gofastr._reattachWidgets(); })()`),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if err := chromedp.Do(ctx, until(notesRaised)); err != nil {
		t.Fatal("after a re-attach the popover did not rise again")
	}
}

// A popover opened from inside a modal dialog widget mounts inside the
// dialog, its trigger with it. When the dialog closes, its teardown hands
// its panels back to <body>, out of the top layer; the next placement
// finds the trigger gone and closes the popover, rather than leaving it
// open and undrawn.
func TestPopoverInAClosingDialogClosesWithIt(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetAnchorServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var inside bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg')`),
		until(`!!document.querySelector('dialog[data-cui-widget="dlg"]')?.open`),
		chromedp.Click(chromedp.ID(`bell-dlg`)),
		until(notesRaised),
		chromedptest.EvalInto(`document.querySelector('dialog[data-cui-widget="dlg"]').contains(`+notesRoot+`)`, &inside),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('dlg')`),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !inside {
		t.Fatal("the popover did not mount inside the open dialog; the test needs it there")
	}
	if err := chromedp.Do(ctx, until(`!Object.prototype.hasOwnProperty.call(window.__gofastr._widgets, 'notes') && `+notesRoot+`.hasAttribute('hidden')`)); err != nil {
		t.Fatal("after its dialog closed the popover stayed open, out of the top layer and undrawn")
	}
}

// inlineAnchorServer serves a page whose popover root is SSR-inlined and
// hidden, so the runtime hydrates it on open and only re-hides it on
// close.
func inlineAnchorServer(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"cfg":{"name":"notes","closeOnEscape":true,"closeOnClick":true,"stylePath":"/style/notes.css"},"hidden":true}]`)
	})
	mux.HandleFunc("/style/notes.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		fmt.Fprint(w, `.cui-widget { position: fixed; } .cui-widget[data-cui-popover-side] { max-inline-size: 360px; background: #fff; }`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>inline</title></head><body>
  <button id="bell" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Notifications</button>
  <div class="cui-widget" data-cui-widget="notes" role="dialog" aria-label="Notifications" hidden><p id="note-body">a note</p></div>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A hydrated popover, only re-hidden on close, leaves the top layer then,
// so when it reopens it rises above a popover opened while it was closed.
func TestHydratedPopoverReopensAboveALaterPopover(t *testing.T) {
	chromedptest.Parallel(t)
	srv := inlineAnchorServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var first, second string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`),
		until(notesRaised),
		chromedptest.EvalInto(onTop, &first),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('notes')`),
		until(notesRoot+`.hasAttribute('hidden')`),
		chromedp.Evaluate[chromedp.Void](coverPage),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`),
		until(`!`+notesRoot+`.hasAttribute('hidden') && `+notesRoot+`.hasAttribute('data-cui-popover-side')`),
		chromedptest.EvalInto(onTop, &second),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if first != "on top" {
		t.Fatalf("the hydrated popover opened %s, want it on top", first)
	}
	if second != "on top" {
		t.Fatalf("the reopened hydrated popover is %s, want it above the popover opened while it was closed", second)
	}
}

// openStubbed opens the notes popover after stub has replaced part of the
// browser's API, waits for the module to place it, and answers probe.
func openStubbed(t *testing.T, stub, probe string) string {
	t.Helper()
	var fetches atomic.Int32
	srv := openAnchorServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var out string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Evaluate[chromedp.Void](stub),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`),
		until(`!!`+notesRoot+` && `+notesRoot+`.hasAttribute('data-cui-popover-side')`),
		chromedptest.EvalInto(probe, &out),
	); err != nil {
		t.Fatalf("chromedp: %v (placement did not run)", err)
	}
	return out
}

// A popover the browser refuses to raise (showPopover throws) drops the
// popover attribute, so it still draws in place instead of being hidden
// by the browser's rule for a [popover] out of the top layer.
func TestPopoverTheBrowserWillNotRaiseStillDraws(t *testing.T) {
	chromedptest.Parallel(t)
	shown := openStubbed(t,
		`HTMLElement.prototype.showPopover = function () { throw new DOMException('refused', 'InvalidStateError'); }`,
		`(() => { const w = `+notesRoot+`; return w.hasAttribute('popover') ? 'kept the popover attribute' : getComputedStyle(w).display === 'none' ? 'not drawn' : 'drawn'; })()`)
	if shown != "drawn" {
		t.Fatalf("a popover whose showPopover threw is %s, want it drawn in place", shown)
	}
}

// A browser without the Popover API (no showPopover, and :popover-open an
// invalid selector) still gets the popover placed beside its trigger, as
// before the top layer: placement never asks it about :popover-open.
func TestPopoverWithoutThePopoverAPIIsStillPlaced(t *testing.T) {
	chromedptest.Parallel(t)
	state := openStubbed(t, `(() => {
			delete HTMLElement.prototype.showPopover;
			const m = Element.prototype.matches;
			Element.prototype.matches = function (sel) {
				if (String(sel).includes(':popover-open')) throw new DOMException('not a valid selector', 'SyntaxError');
				return m.call(this, sel);
			};
		})()`,
		`(() => { const w = `+notesRoot+`; return [w.style.position, w.hasAttribute('popover') ? 'popover' : 'no popover'].join(' '); })()`)
	if state != "fixed no popover" {
		t.Fatalf("without the Popover API the popover is %q, want it placed (fixed) with no popover attribute", state)
	}
}

// sheetAnchorServer serves a page whose SSR-inlined popover root has
// three triggers: one in an auto popover (a phone sheet), one outside
// it, and one in <main>, which a navigation to /inbox swaps away.
func sheetAnchorServer(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"cfg":{"name":"notes","closeOnEscape":true,"closeOnClick":true,"stylePath":"/style/notes.css"},"hidden":true},
			{"cfg":{"name":"dlg","backdrop":true,"closeOnEscape":true,"chromePath":"/chrome/dlg"},"hidden":true},
			{"cfg":{"name":"sheetdlg","backdrop":true,"closeOnEscape":true},"hidden":true}]`)
	})
	mux.HandleFunc("/style/notes.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		fmt.Fprint(w, `.cui-widget { position: fixed; } .cui-widget[data-cui-popover-side] { max-inline-size: 360px; background: #fff; }`)
	})
	mux.HandleFunc("/chrome/dlg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<dialog class="cui-widget" data-cui-widget="dlg" aria-label="Settings"><button id="bell-dlg" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Bell</button></dialog>`)
	})
	mux.HandleFunc("/", spaPartial(nil, "inbox", "", `<p id="inbox">inbox screen</p>`, `<!doctype html><html><head><title>sheet</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/inbox"}]</script>
</head><body>
  <header>
    <button id="bell-out" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Out</button>
    <div id="sheet" popover style="inset: 0 0 auto auto; margin: 0; width: 200px; height: 80px"><button id="bell-in" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">In</button>
      <dialog class="cui-widget" data-cui-widget="sheetdlg" aria-label="Sheet settings" hidden><button id="bell-sheetdlg" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Bell</button></dialog></div>
  </header>
  <main><button id="bell-main" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Main</button></main>
  <div class="cui-widget" data-cui-widget="notes" role="dialog" aria-label="Notifications" hidden><p id="note-body">a note</p></div>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

const sheetOpen = `document.getElementById('sheet').matches(':popover-open')`

// A popover opened from a trigger in an open auto popover (the phone
// sheet) lives inside it, so a click in the popover leaves the sheet open
// and keeps focus in the popover; it closes with the sheet and goes back
// to <body>, and opened later from outside the sheet it is raised on top.
func TestPopoverInsideASheetStaysWithTheSheet(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetAnchorServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var sheetAfterClick, focusInside bool
	var parent string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('sheet').showPopover()`),
		chromedp.Click(chromedp.ID(`bell-in`)),
		until(notesRaised),
		chromedp.Click(chromedp.ID(`note-body`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(sheetOpen+` && `+notesRaised, &sheetAfterClick),
		chromedptest.EvalInto(``+notesRoot+`.contains(document.activeElement)`, &focusInside),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !sheetAfterClick {
		t.Fatal("a click inside the popover closed the sheet that holds its trigger")
	}
	if !focusInside {
		t.Fatal("a click on the popover's text moved focus out of it, behind the sheet")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('sheet').hidePopover()`),
		until(notesRoot+`.hasAttribute('hidden')`),
	); err != nil {
		t.Fatalf("the popover stayed open after the sheet holding it closed (%v)", err)
	}
	var closedIn string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(notesRoot+`.parentElement.tagName`, &closedIn),
		chromedp.Click(chromedp.ID(`bell-out`)),
		until(notesRaised),
		chromedptest.EvalInto(notesRoot+`.parentElement.tagName`, &parent),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if closedIn != "BODY" {
		t.Fatalf("closed with the sheet the popover stays in %s, want <body> again", closedIn)
	}
	if parent != "BODY" {
		t.Fatalf("opened from outside the sheet the popover sits in %s, want <body>", parent)
	}
}

// A client navigation that swaps the trigger off the page closes the
// popover it anchored, rather than leaving it over the new page.
func TestNavigationAwayFromTheTriggerClosesThePopover(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetAnchorServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Click(chromedp.ID(`bell-main`)),
		until(notesRaised),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/inbox')`),
		until(`!!document.getElementById('inbox')`),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if err := chromedp.Do(ctx, until(`!`+notesRoot+` || `+notesRoot+`.hasAttribute('hidden')`)); err != nil {
		t.Fatal("the popover stayed open after a navigation took its trigger off the page")
	}
}

// A sheet closed while its popover was still loading takes the popover
// with it: the popover finds its trigger in a sheet that is on its way
// out, where the trigger still has a size, and closes instead of opening
// over the page.
func TestPopoverOpenedAsItsSheetClosesStaysClosed(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetAnchorServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var state string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Evaluate[chromedp.Void](`(() => { const s = document.createElement('style');
			s.textContent = '#sheet { transition: display 1s allow-discrete, overlay 1s allow-discrete; }';
			document.head.append(s); document.getElementById('sheet').showPopover(); })()`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('sheet').hidePopover(); document.getElementById('bell-in').click()`),
		chromedp.Sleep(1500*time.Millisecond),
		chromedptest.EvalInto(`(() => { const r = `+notesRoot+`; return !r ? 'gone' : (r.hasAttribute('hidden') ? 'hidden' : 'shown') + '|' + (r.matches(':popover-open') ? 'raised' : 'down'); })()`, &state),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if state != "gone" && state != "hidden|down" {
		t.Fatalf("a popover opened as its sheet closed is %s, want it closed with the sheet", state)
	}
	// Above its swap width the closed sheet is page flow (display:
	// contents), and a trigger in it opens the popover as usual.
	var wide bool
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { const s = document.createElement('style');
			s.textContent = '#sheet:not(:popover-open) { display: contents; }';
			document.head.append(s); })()`),
		chromedp.Click(chromedp.ID(`bell-in`)),
		chromedptest.PollInto(notesRaised, &wide, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil || !wide {
		t.Fatalf("a trigger in a closed sheet laid out as page flow did not open its popover (err %v)", err)
	}
}

// A widget dialog open inside the sheet keeps a popover opened from it:
// the widget runtime mounts the popover inside the modal dialog, the only
// live part of the page, and the move into the sheet must not take it out
// to where the dialog makes it inert.
func TestPopoverInADialogInsideASheetStaysLive(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetAnchorServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var inDialog bool
	var hit string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('sheet').showPopover()`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('sheetdlg')`),
		until(`!!document.querySelector('dialog[data-cui-widget="sheetdlg"]').open`),
		chromedp.Click(chromedp.ID(`bell-sheetdlg`)),
		until(notesRaised),
		chromedptest.EvalInto(`document.querySelector('dialog[data-cui-widget="sheetdlg"]').contains(`+notesRoot+`)`, &inDialog),
		chromedptest.EvalInto(onTop, &hit),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !inDialog || hit != "on top" {
		t.Fatalf("the popover opened from a dialog in the sheet is inside the dialog=%v and %s; want it in the dialog and live", inDialog, hit)
	}
}

// sheetCacheServer serves a layout page whose cached slot (<main>) holds
// a sheet with a bell and a link to /a; an envelope navigation captures
// the leaving slot for Back, as the app's navigator does.
func sheetCacheServer(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	home := `<div id="msheet" popover style="inset: auto 0 0 auto; margin: 0; width: 200px; height: 80px">` +
		`<button id="bell-msheet" type="button" data-cui-open="notes" data-cui-popover-anchor="top">Bell</button> <a id="goA" href="/a">A</a></div>` +
		`<button id="open-mdl" type="button" data-cui-open="mdl">Settings</button>` +
		`<button id="open-pnl" type="button" data-cui-open="pnl">Panel</button>`
	page := func(inner string) string {
		return `<!doctype html><html lang="en"><head><title>cache</title>` +
			`<script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:site"]},{"path":"/a","layouts":["l:site"]}]</script>` +
			`</head><body><header><button id="bell-hdr" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Bell</button></header>` +
			`<div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<div data-cui-outlet="l:site#side" id="side">SIDE</div>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main></div>` +
			`<div class="cui-widget" data-cui-widget="notes" role="dialog" aria-label="Notifications" hidden><p id="note-body">a note</p><a id="note-go" href="/a">A</a></div>` +
			`<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"cfg":{"name":"notes","closeOnEscape":true,"closeOnClick":true},"hidden":true},
			{"cfg":{"name":"mdl","backdrop":true,"closeOnEscape":true,"chromePath":"/chrome/mdl"},"hidden":true},
			{"cfg":{"name":"pnl","chromePath":"/chrome/pnl"},"hidden":true}]`)
	})
	mux.HandleFunc("/chrome/mdl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<dialog class="cui-widget" data-cui-widget="mdl" aria-label="Settings"><a id="mdl-go" href="/a">A</a></dialog>`)
	})
	mux.HandleFunc("/chrome/pnl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="cui-widget" data-cui-widget="pnl" role="region" aria-label="Panel">panel</div>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if req.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			w.Header().Set("X-Gofastr-Envelope", "2")
			if req.URL.Path == "/a" {
				fmt.Fprint(w, `<template data-cui-fill="l:site"><p id="screen-a">A</p><a id="goHome" href="/">Home</a></template>`)
			} else {
				fmt.Fprint(w, `<template data-cui-fill="l:site">`+home+`</template>`)
			}
			return
		}
		if req.URL.Path == "/a" {
			fmt.Fprint(w, page(`<p id="screen-a">A</p><a id="goHome" href="/">Home</a>`))
			return
		}
		fmt.Fprint(w, page(home))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A popover moved into a sheet inside the cached slot is not saved with
// the page: following a link while it is open caches the slot, and Back
// must not bring back a stale, unmanaged copy of the open popover. The one
// root goes back to <body> when the popover closes.
func TestPopoverMovedIntoASheetIsNotCachedWithThePage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetCacheServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var state string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('msheet').showPopover()`),
		chromedp.Click(chromedp.ID(`bell-msheet`)),
		until(notesRaised+` && document.getElementById('msheet').contains(`+notesRoot+`)`),
		chromedp.Click(chromedp.ID(`goA`)),
		until(`!!document.getElementById('screen-a')`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		until(`!!document.getElementById('bell-msheet')`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => { const all = document.querySelectorAll('[data-cui-widget="notes"]'); const m = document.querySelector('main'); return [all.length, [...all].filter((n) => m.contains(n)).length, [...all].filter((n) => n.hasAttribute('popover')).length].join('|'); })()`, &state),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if state != "1|0|0" {
		t.Fatalf("after Back the notes roots are (count|in <main>|still a popover) %s, want 1|0|0: one closed root, not a cached copy", state)
	}
	var marks string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => { const b = document.getElementById('bell-msheet');
		return [b.classList.contains('is-popover-trigger-active'), b.hasAttribute('data-cui-popover-trigger'), b.getAttribute('aria-expanded')].join('|'); })()`, &marks)); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if marks != "false|false|false" {
		t.Fatalf("after Back the bell keeps its open marks (active class|popover-trigger|aria-expanded) %s, want false|false|false: the popover is closed", marks)
	}
}

// A navigation closes an open modal after the page it leaves is cached,
// so the cached trigger still says expanded; Back to that page must not
// announce a closed modal as open. A panel stays open across the
// navigation, and its trigger still says so.
func TestModalTriggerIsNotExpandedAfterBack(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetCacheServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var state string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Click(chromedp.ID(`open-pnl`)),
		until(`document.getElementById('open-pnl').getAttribute('aria-expanded') === 'true'`),
		chromedp.Click(chromedp.ID(`open-mdl`)),
		until(`!!document.querySelector('dialog[data-cui-widget="mdl"]')?.open && document.getElementById('open-mdl').getAttribute('aria-expanded') === 'true'`),
		chromedp.Click(chromedp.ID(`mdl-go`)),
		until(`!!document.getElementById('screen-a')`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		until(`!!document.getElementById('open-mdl')`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => { const d = document.querySelector('dialog[data-cui-widget="mdl"]');
			const p = document.querySelector('[data-cui-widget="pnl"]');
			return [d && d.open ? 'open' : 'closed', document.getElementById('open-mdl').getAttribute('aria-expanded'),
				p && !p.hidden ? 'open' : 'closed', document.getElementById('open-pnl').getAttribute('aria-expanded')].join('|'); })()`, &state),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if state != "closed|false|open|true" {
		t.Fatalf("after Back the widgets and their triggers are (modal|its aria-expanded|panel|its aria-expanded) %s, want closed|false|open|true", state)
	}
}

// A navigation that keeps the trigger on the page (shared chrome outside
// the swapped slot) keeps its popover open, and the trigger keeps its
// open marks: only a trigger that is not an open popover's anchor loses
// them.
func TestPopoverWithItsTriggerInSharedChromeKeepsItsMarks(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetCacheServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var marks string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Click(chromedp.ID(`bell-hdr`)),
		until(notesRaised),
		chromedp.Click(chromedp.ID(`note-go`)),
		until(`!!document.getElementById('screen-a')`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => { const b = document.getElementById('bell-hdr');
			return [`+notesRaised+`, b.classList.contains('is-popover-trigger-active'), b.hasAttribute('data-cui-popover-trigger'), b.getAttribute('aria-expanded')].join('|'); })()`, &marks),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if marks != "true|true|true|true" {
		t.Fatalf("after a navigation that kept its trigger the popover and bell are (open|active class|popover-trigger|aria-expanded) %s, want true|true|true|true", marks)
	}
}

// A trigger the navigation fetched fresh arrives with no aria-expanded;
// for a panel still open from the page before, the navigation says so.
func TestFetchedTriggerOfAnOpenPanelSaysExpanded(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetCacheServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var state string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('pnl')`),
		until(`!!document.querySelector('[data-cui-widget="pnl"]') && !document.querySelector('[data-cui-widget="pnl"]').hidden`),
		chromedp.Click(chromedp.ID(`goHome`)),
		until(`!!document.getElementById('open-pnl')`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`(() => { const p = document.querySelector('[data-cui-widget="pnl"]');
			return (p && !p.hidden ? 'open' : 'closed') + '|' + document.getElementById('open-pnl').getAttribute('aria-expanded'); })()`, &state),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if state != "open|true" {
		t.Fatalf("after a navigation that fetched its trigger the panel and trigger are (panel|aria-expanded) %s, want open|true", state)
	}
}
