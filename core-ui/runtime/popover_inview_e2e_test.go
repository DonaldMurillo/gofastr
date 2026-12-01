package runtime

// An anchored popover goes with its trigger's place on screen (#949): it
// is hidden while the trigger is scrolled out of view or clipped by a box
// that scrolls, shown again when the trigger comes back, and closed as
// soon as the trigger leaves the page, without waiting for a scroll.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func inViewServer(t *testing.T) *httptest.Server {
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
		fmt.Fprint(w, `[{"cfg":{"name":"notes","hidden":true,"closeOnEscape":true,"closeOnClickOutside":true},"hidden":true}]`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>in view</title></head><body style="margin: 0">
  <button id="bell-page" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Page bell</button>
  <div id="box" style="height: 80px; overflow: auto; margin-top: 40px">
    <div style="height: 20px"></div>
    <button id="bell-box" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Box bell</button>
    <div style="height: 400px"></div>
  </div>
  <div style="height: 3000px"></div>
  <div class="cui-widget" data-cui-widget="notes" role="dialog" aria-label="Notifications" hidden><p id="note-body">a note</p><button id="note-btn" type="button">Act</button></div>
  <button id="outside" type="button" style="position: fixed; top: 0; right: 0">Outside</button>
  <span id="ready" style="position: fixed; bottom: 0">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// frames waits until the page has drawn two frames and run a task after
// them: by then any observer report a change queued, the placement it
// scheduled and a deferred focus check have all landed.
func frames() chromedp.Action {
	return chromedp.Evaluate(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 0))))`, nil,
		func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams { return p.WithAwaitPromise(true) })
}

const notesDrawn = notesRaised + ` && getComputedStyle(` + notesRoot + `).visibility === 'visible'`
const notesHidden = notesRaised + ` && getComputedStyle(` + notesRoot + `).visibility === 'hidden'`

// A trigger clipped by a box that scrolls hides its popover, which stays
// open, and scrolling the trigger back shows it again.
func TestPopoverHidesWhileItsTriggerIsClippedOut(t *testing.T) {
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Click(`#bell-box`, chromedp.ByID),
		until(notesDrawn),
		chromedp.Evaluate(`document.getElementById('box').scrollTop = 300`, nil),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if err := chromedp.Run(ctx, until(notesHidden)); err != nil {
		t.Fatalf("the popover is still drawn after its trigger scrolled out of its box (%v)", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`document.getElementById('box').scrollTop = 0`, nil),
		until(notesDrawn),
	); err != nil {
		t.Fatalf("the popover did not show again when its trigger scrolled back into its box (%v)", err)
	}
}

// The same for a trigger the page scrolls out of the viewport.
func TestPopoverHidesWhileItsTriggerIsScrolledOffThePage(t *testing.T) {
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Click(`#bell-page`, chromedp.ByID),
		until(notesDrawn),
		chromedp.Evaluate(`window.scrollTo(0, 1500)`, nil),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if err := chromedp.Run(ctx, until(notesHidden)); err != nil {
		t.Fatalf("the popover is still drawn after the page scrolled its trigger away (%v)", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`window.scrollTo(0, 0)`, nil),
		until(notesDrawn),
	); err != nil {
		t.Fatalf("the popover did not show again when its trigger scrolled back onto the page (%v)", err)
	}
}

// A trigger taken off the page without a navigation or a scroll (an
// island swap, a poll replacing its region) closes its popover at once.
func TestPopoverClosesWhenItsTriggerIsRemoved(t *testing.T) {
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Click(`#bell-box`, chromedp.ByID),
		until(notesDrawn),
		chromedp.Evaluate(`document.getElementById('bell-box').remove()`, nil),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if err := chromedp.Run(ctx, until(notesRoot+`.hasAttribute('hidden') && !`+notesRoot+`.matches(':popover-open')`)); err != nil {
		t.Fatalf("the popover stayed open after its trigger was removed with no scroll (%v)", err)
	}
}

// A popover closed while its trigger was out of view opens drawn the
// next time.
func TestPopoverClosedWhileHiddenOpensDrawn(t *testing.T) {
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Click(`#bell-box`, chromedp.ByID),
		until(notesDrawn),
		chromedp.Evaluate(`document.getElementById('box').scrollTop = 300`, nil),
		until(notesHidden),
		chromedp.Evaluate(`window.__gofastr.closeWidget('notes')`, nil),
		until(notesRoot+`.hasAttribute('hidden')`),
		chromedp.Evaluate(`document.getElementById('box').scrollTop = 0`, nil),
		chromedp.Click(`#bell-page`, chromedp.ByID),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if err := chromedp.Run(ctx, until(notesDrawn)); err != nil {
		t.Fatalf("a popover closed while hidden opened hidden from a trigger in view (%v)", err)
	}
}

// An observer that delivers several changes at once (the trigger left and
// came back before the callback ran) is read by its latest entry: the
// popover is drawn, not left hidden behind a trigger in view.
func TestPopoverReadsTheLatestTriggerChange(t *testing.T) {
	shown := openStubbed(t, `window.IntersectionObserver = class {
			constructor(cb) { this.cb = cb; }
			observe(target) { this.cb([{ target, isIntersecting: false, intersectionRatio: 0 }, { target, isIntersecting: true, intersectionRatio: 1 }], this); }
			disconnect() {}
		}`,
		`getComputedStyle(`+notesRoot+`).visibility`)
	if shown != "visible" {
		t.Fatalf("after an out-then-back batch the popover is %s, want visible", shown)
	}
}

// drawnAfterBoxScroll opens notes from the box bell, runs steps, scrolls the box
// bell out of view and reports whether the popover is still drawn.
func drawnAfterBoxScroll(t *testing.T, steps ...chromedp.Action) bool {
	t.Helper()
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var drawn bool
	acts := []chromedp.Action{
		chromedp.Navigate(srv.URL + "/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Click(`#bell-box`, chromedp.ByID),
		until(notesDrawn),
	}
	acts = append(acts, steps...)
	acts = append(acts,
		// Focus outside, so the popover's focus rule does not keep it drawn.
		chromedp.Evaluate(`document.getElementById('outside').focus()`, nil),
		chromedp.Evaluate(`document.getElementById('box').scrollTop = 300`, nil),
		frames(),
		chromedp.Evaluate(notesDrawn, &drawn),
	)
	if err := chromedp.Run(ctx, acts...); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	return drawn
}

// Closing a popover stops watching its trigger: the trigger scrolling
// away afterwards does not hide the closed root, so opening it again
// with no trigger to anchor to draws it.
func TestPopoverClosedStopsWatchingItsTrigger(t *testing.T) {
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var vis string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Click(`#bell-box`, chromedp.ByID),
		until(notesDrawn),
		chromedp.Evaluate(`window.__gofastr.closeWidget('notes')`, nil),
		until(notesRoot+`.hasAttribute('hidden')`),
		chromedp.Evaluate(`document.getElementById('box').scrollTop = 300`, nil),
		frames(),
		chromedp.Evaluate(`window.__gofastr.openWidget('notes')`, nil),
		until(`!`+notesRoot+`.hasAttribute('hidden')`),
		chromedp.Evaluate(`getComputedStyle(`+notesRoot+`).visibility`, &vis),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if vis != "visible" {
		t.Fatalf("a closed popover's old trigger scrolling away left it %s when opened again, want visible", vis)
	}
}

// Anchoring a popover to another trigger stops watching the first one.
func TestPopoverReanchoredStopsWatchingTheOldTrigger(t *testing.T) {
	if !drawnAfterBoxScroll(t,
		chromedp.Evaluate(`window.__gofastr._anchorPopover('notes', document.getElementById('bell-page'), 'bottom')`, nil),
		until(`window.__gofastr._widgets.notes.anchorTrigger === document.getElementById('bell-page') && `+notesDrawn),
		// Let the new observer's first report land before the old trigger
		// scrolls, or that report can redraw a popover the leak hid.
		frames(),
	) {
		t.Fatal("a popover anchored to a trigger in view was hidden when the trigger it left scrolled away")
	}
}

// A popover holding focus stays drawn while its trigger is out of view,
// so focus is not dropped to <body>; it hides once focus leaves it.
func TestPopoverHoldingFocusStaysDrawn(t *testing.T) {
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var state string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Click(`#bell-page`, chromedp.ByID),
		until(notesDrawn),
		chromedp.Evaluate(`document.getElementById('note-btn').focus()`, nil),
		chromedp.Evaluate(`window.scrollTo(0, 1500)`, nil),
		frames(),
		chromedp.Evaluate(`[document.activeElement.id, getComputedStyle(`+notesRoot+`).visibility].join('|')`, &state),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if state != "note-btn|visible" {
		t.Fatalf("with focus inside, after its trigger scrolled away the popover is (focus|visibility) %s, want note-btn|visible", state)
	}
	// A focusout that leaves focus where it was (a window switch) and a
	// click on the popover's own text keep it drawn and open.
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`document.getElementById('note-btn').dispatchEvent(new FocusEvent('focusout', {bubbles: true, relatedTarget: null}))`, nil),
		frames(),
		chromedp.Click(`#note-body`, chromedp.ByID),
		frames(),
		chromedp.Evaluate(`[`+notesRaised+`, getComputedStyle(`+notesRoot+`).visibility].join('|')`, &state),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if state != "true|visible" {
		t.Fatalf("after a focusout that kept focus and a click on its text the popover is (open|visibility) %s, want true|visible", state)
	}
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`document.getElementById('outside').focus()`, nil),
		until(notesHidden),
		chromedp.Evaluate(`window.scrollTo(0, 0)`, nil),
		until(notesDrawn),
	); err != nil {
		t.Fatalf("the popover did not hide once focus left it with its trigger out of view, or did not show again on return (%v)", err)
	}
}

// A popover closed while hidden does not stay hidden: opened again with
// no trigger to anchor to, it is drawn.
func TestPopoverClosedWhileHiddenOpensDrawnUnanchored(t *testing.T) {
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Click(`#bell-box`, chromedp.ByID),
		until(notesDrawn),
		chromedp.Evaluate(`document.getElementById('box').scrollTop = 300`, nil),
		until(notesHidden),
		chromedp.Evaluate(`window.__gofastr.closeWidget('notes')`, nil),
		until(notesRoot+`.hasAttribute('hidden')`),
		chromedp.Evaluate(`window.__gofastr.openWidget('notes')`, nil),
		until(`!`+notesRoot+`.hasAttribute('hidden')`),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var vis string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`getComputedStyle(`+notesRoot+`).visibility`, &vis)); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if vis != "visible" {
		t.Fatalf("a popover closed while hidden, opened again with no anchor, is %s, want visible", vis)
	}
}

// Escape with focus inside a popover kept drawn while its trigger is out
// of view returns focus to the trigger without hiding the closed root
// again: opened later with no anchor, it is drawn.
func TestPopoverEscapedWithFocusInsideOpensDrawn(t *testing.T) {
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var vis string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Click(`#bell-box`, chromedp.ByID),
		until(notesDrawn),
		chromedp.Evaluate(`document.getElementById('note-btn').focus()`, nil),
		chromedp.Evaluate(`document.getElementById('box').scrollTop = 300`, nil),
		frames(),
		chromedp.KeyEvent(kb.Escape),
		until(notesRoot+`.hasAttribute('hidden')`),
		frames(),
		chromedp.Evaluate(`document.getElementById('box').scrollTop = 0`, nil),
		chromedp.Evaluate(`window.__gofastr.openWidget('notes')`, nil),
		until(`!`+notesRoot+`.hasAttribute('hidden')`),
		chromedp.Evaluate(`getComputedStyle(`+notesRoot+`).visibility`, &vis),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if vis != "visible" {
		t.Fatalf("a popover closed by Escape with focus inside, opened again with no anchor, is %s, want visible", vis)
	}
}

// A trigger removed while already out of view, so its in-view state does
// not change, still closes its popover at once. A swap puts content of the
// same size in its place, so nothing scrolls to run a placement. An
// icon-only trigger, padded with no content, has an empty content box.
func TestPopoverClosesWhenItsHiddenTriggerIsRemoved(t *testing.T) {
	for name, prep := range map[string]string{
		"text":  ``,
		"empty": `(() => { const b = document.getElementById('bell-box'); b.textContent = ''; b.style.padding = '10px'; })()`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := inViewServer(t)
			ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
			acts := []chromedp.Action{
				chromedp.Navigate(srv.URL + "/"),
				chromedp.WaitVisible(`#ready`, chromedp.ByID),
				until(runtimeReady),
			}
			if prep != "" {
				acts = append(acts, chromedp.Evaluate(prep, nil))
			}
			acts = append(acts,
				chromedp.Click(`#bell-box`, chromedp.ByID),
				until(notesDrawn),
				chromedp.Evaluate(`document.getElementById('outside').focus()`, nil),
				chromedp.Evaluate(`document.getElementById('box').scrollTop = 300`, nil),
				until(notesHidden),
				frames(),
				chromedp.Evaluate(`(() => { document.getElementById('box').style.overflowAnchor = 'none'; window.__scrolled = 0; window.addEventListener('scroll', () => window.__scrolled++, true);
					const b = document.getElementById('bell-box'), r = b.getBoundingClientRect(), s = document.createElement('div');
					s.style.cssText = 'display: inline-block; vertical-align: top; width: ' + r.width + 'px; height: ' + r.height + 'px'; b.replaceWith(s); })()`, nil),
			)
			if err := chromedp.Run(ctx, acts...); err != nil {
				t.Fatalf("chromedp: %v", err)
			}
			if err := chromedp.Run(ctx, until(notesRoot+`.hasAttribute('hidden') && !`+notesRoot+`.matches(':popover-open')`)); err != nil {
				t.Fatalf("the popover stayed open after its out-of-view trigger was swapped out with no scroll (%v)", err)
			}
			var scrolled int
			if err := chromedp.Run(ctx, chromedp.Evaluate(`window.__scrolled`, &scrolled)); err != nil || scrolled != 0 {
				t.Fatalf("the swap scrolled %d times (%v); the test needs a removal nothing scrolls after", scrolled, err)
			}
		})
	}
}

// Closing a popover or anchoring it elsewhere stops watching the old
// trigger's size: no ResizeObserver is left on it.
func TestPopoverLeavesNoSizeWatchOnItsOldTrigger(t *testing.T) {
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	const watching = `window.__ro.filter((o) => o.t.has(document.getElementById('bell-box'))).length`
	var afterReanchor, afterClose int
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Evaluate(`(() => { const R = window.ResizeObserver; window.__ro = [];
			window.ResizeObserver = class extends R {
				constructor(cb) { super(cb); this.t = new Set(); window.__ro.push(this); }
				observe(el, o) { this.t.add(el); super.observe(el, o); }
				disconnect() { this.t.clear(); super.disconnect(); }
			}; })()`, nil),
		chromedp.Click(`#bell-box`, chromedp.ByID),
		until(notesDrawn),
		until(watching+` === 1`),
		chromedp.Evaluate(`window.__gofastr._anchorPopover('notes', document.getElementById('bell-page'), 'bottom')`, nil),
		until(`window.__gofastr._widgets.notes.anchorTrigger === document.getElementById('bell-page')`),
		chromedp.Evaluate(watching, &afterReanchor),
		chromedp.Evaluate(`window.__gofastr._anchorPopover('notes', document.getElementById('bell-box'), 'bottom')`, nil),
		until(`window.__gofastr._widgets.notes.anchorTrigger === document.getElementById('bell-box')`),
		chromedp.Evaluate(`window.__gofastr.closeWidget('notes')`, nil),
		until(notesRoot+`.hasAttribute('hidden')`),
		chromedp.Evaluate(watching, &afterClose),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if afterReanchor != 0 || afterClose != 0 {
		t.Fatalf("size watches left on the old trigger: %d after re-anchoring, %d after closing; want 0 and 0", afterReanchor, afterClose)
	}
}

// A clipping box with no height shows none of a trigger straddling it:
// the browser counts the trigger as touching the view, with nothing of it
// shown, and the popover is hidden.
func TestPopoverHidesInAnEmptyClippingBox(t *testing.T) {
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(`#ready`, chromedp.ByID),
		until(runtimeReady),
		chromedp.Evaluate(`(() => { const e = document.createElement('div');
			e.style.cssText = 'overflow: hidden; height: 0; width: 300px; margin-top: 60px';
			e.innerHTML = '<div style="transform: translateY(-10px)"><button id="bell-empty" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Empty</button></div>';
			document.body.prepend(e); })()`, nil),
		chromedp.Evaluate(`document.getElementById('outside').focus(); document.getElementById('bell-empty').click()`, nil),
		until(notesRaised),
		frames(),
		chromedp.Evaluate(`document.getElementById('outside').focus()`, nil),
		frames(),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if err := chromedp.Run(ctx, until(notesHidden)); err != nil {
		t.Fatalf("the popover is drawn though its trigger's clipping box shows none of it (%v)", err)
	}
	// The box growing to show the trigger counts as in view again, though
	// the browser never stopped counting it as touching.
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`document.getElementById('bell-empty').closest('div[style*="height: 0"]').style.height = '60px'`, nil),
		until(notesDrawn),
	); err != nil {
		t.Fatalf("the popover stayed hidden after its trigger's box grew to show it (%v)", err)
	}
}
