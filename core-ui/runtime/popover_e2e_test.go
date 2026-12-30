package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// TestPopoverClosedDuringStyleLoadLeavesTriggerIdle: anchoring waits for the widget's stylesheet before it measures.
func TestPopoverClosedDuringStyleLoadLeavesTriggerIdle(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `[{"cfg":{"name":"notes","closeOnEscape":true,
			"closeOnClick":true,"chromePath":"/chrome/notes","stylePath":"/style/notes.css"},
			"hidden":true}]`)
	})
	mux.HandleFunc("/chrome/notes", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<div class="cui-widget cui-pos-top-right" data-cui-widget="notes" role="dialog" aria-label="Notifications"><p id="note-body">a note</p></div>`)
	})
	mux.HandleFunc("/style/notes.css", func(w http.ResponseWriter, _ *http.Request) {
		// A slow sheet: the anchoring's await spans the close below.
		time.Sleep(1500 * time.Millisecond)
		writeCSS(w, `.cui-widget { position: fixed; }`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, openAnchorPage())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var state string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`bell`)), chromedp.Sleep(400*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('notes'); true`), chromedp.Sleep(2500*time.Millisecond), chromedptest.EvalInto(`(() => {
			const b = document.getElementById('bell');
			return JSON.stringify({
				active: b.classList.contains('is-popover-trigger-active'),
				attr: b.getAttribute('data-cui-popover-trigger'),
				widgets: Object.keys(window.__gofastr._widgets || {}),
			});
		})()`, &state))
	want := `{"active":false,"attr":null,"widgets":[]}`
	if state != want {
		t.Fatalf("after a close during the style wait: %s, want %s", state, want)
	}
}

func inViewServer(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, `[{"cfg":{"name":"notes","closeOnEscape":true,"closeOnClick":true},"hidden":true}]`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>in view</title></head><body style="margin: 0">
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

// frames waits until the page has drawn two frames and run a task after them: by then any observer report a change.
func frames() chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 0))))`,
		chromedp.EvalAwaitPromise)
}

const notesDrawn = notesRaised + ` && getComputedStyle(` + notesRoot + `).visibility === 'visible'`
const notesHidden = notesRaised + ` && getComputedStyle(` + notesRoot + `).visibility === 'hidden'`

// openNotes loads the in-view page, opens notes from trigger and waits
// until the popover is drawn.
func openNotes(t *testing.T, trigger string) context.Context {
	t.Helper()
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		until(runtimeReady),
		chromedp.Click(chromedp.CSS(trigger)),
		until(notesDrawn),
	); err != nil {
		t.Fatalf("opening notes from %s: %v", trigger, err)
	}
	return ctx
}

// hidesWhileAway opens notes from trigger, runs away and wants the open
// popover hidden, then runs back and wants it drawn again.
func hidesWhileAway(t *testing.T, trigger, away, back, where string) {
	t.Helper()
	ctx := openNotes(t, trigger)
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](away), until(notesHidden)); err != nil {
		t.Fatalf("the popover is still drawn after its trigger scrolled %s (%v)", where, err)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](back), until(notesDrawn)); err != nil {
		t.Fatalf("the popover did not show again when its trigger scrolled back from %s (%v)", where, err)
	}
}

// A trigger clipped by a box that scrolls hides its popover, which stays
// open, and scrolling the trigger back shows it again.
func TestPopoverHidesWhileItsTriggerIsClippedOut(t *testing.T) {
	chromedptest.Parallel(t)
	hidesWhileAway(t, `#bell-box`, `document.getElementById('box').scrollTop = 300`, `document.getElementById('box').scrollTop = 0`, "out of its box")
}

// The same for a trigger the page scrolls out of the viewport.
func TestPopoverHidesWhileItsTriggerIsScrolledOffThePage(t *testing.T) {
	chromedptest.Parallel(t)
	hidesWhileAway(t, `#bell-page`, `window.scrollTo(0, 1500)`, `window.scrollTo(0, 0)`, "off the page")
}

// A trigger taken off the page without a navigation or a scroll (an
// island swap, a poll replacing its region) closes its popover at once.
func TestPopoverClosesWhenItsTriggerIsRemoved(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := openNotes(t, `#bell-box`)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`document.getElementById('bell-box').remove()`))
	chromedptest.MustDof(t, ctx, "the popover stayed open after its trigger was removed with no scroll (%v)", until(notesRoot+`.hasAttribute('hidden') && !`+notesRoot+`.matches(':popover-open')`))
}

// A popover closed while its trigger was out of view opens drawn the
// next time.
func TestPopoverClosedWhileHiddenOpensDrawn(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := openNotes(t, `#bell-box`)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`document.getElementById('box').scrollTop = 300`), until(notesHidden), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('notes')`), until(notesRoot+`.hasAttribute('hidden')`), chromedp.Evaluate[chromedp.Void](`document.getElementById('box').scrollTop = 0`), chromedp.Click(chromedp.ID(`bell-page`)))
	chromedptest.MustDof(t, ctx, "a popover closed while hidden opened hidden from a trigger in view (%v)", until(notesDrawn))
}

// An observer that delivers several changes at once (the trigger left and came back before the callback ran) is read.
func TestPopoverReadsTheLatestTriggerChange(t *testing.T) {
	chromedptest.Parallel(t)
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
func drawnAfterBoxScroll(t *testing.T, steps ...chromedp.Action[chromedp.Void]) bool {
	t.Helper()
	ctx := openNotes(t, `#bell-box`)
	var drawn bool
	acts := append([]chromedp.Action[chromedp.Void]{}, steps...)
	acts = append(acts,
		// Focus outside, so the popover's focus rule does not keep it drawn.
		chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus()`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('box').scrollTop = 300`),
		frames(),
		chromedptest.EvalInto(notesDrawn, &drawn),
	)
	chromedptest.MustDof(t, ctx, "chromedp", acts...)
	return drawn
}

// Closing a popover stops watching its trigger: the trigger scrolling away afterwards does not hide the closed root,.
func TestPopoverClosedStopsWatchingItsTrigger(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := openNotes(t, `#bell-box`)
	var vis string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('notes')`), until(notesRoot+`.hasAttribute('hidden')`), chromedp.Evaluate[chromedp.Void](`document.getElementById('box').scrollTop = 300`), frames(), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('notes')`), until(`!`+notesRoot+`.hasAttribute('hidden')`), chromedptest.EvalInto(`getComputedStyle(`+notesRoot+`).visibility`, &vis))
	if vis != "visible" {
		t.Fatalf("a closed popover's old trigger scrolling away left it %s when opened again, want visible", vis)
	}
}

// Anchoring a popover to another trigger stops watching the first one.
func TestPopoverReanchoredStopsWatchingTheOldTrigger(t *testing.T) {
	chromedptest.Parallel(t)
	if !drawnAfterBoxScroll(t,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._anchorPopover('notes', document.getElementById('bell-page'), 'bottom')`),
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
	chromedptest.Parallel(t)
	ctx := openNotes(t, `#bell-page`)
	var state string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`document.getElementById('note-btn').focus()`), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 1500)`), frames(), chromedptest.EvalInto(`[document.activeElement.id, getComputedStyle(`+notesRoot+`).visibility].join('|')`, &state))
	if state != "note-btn|visible" {
		t.Fatalf("with focus inside, after its trigger scrolled away the popover is (focus|visibility) %s, want note-btn|visible", state)
	}
	// A focusout that leaves focus where it was (a window switch) and a
	// click on the popover's own text keep it drawn and open.
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`document.getElementById('note-btn').dispatchEvent(new FocusEvent('focusout', {bubbles: true, relatedTarget: null}))`), frames(), chromedp.Click(chromedp.ID(`note-body`)), frames(), chromedptest.EvalInto(`[`+notesRaised+`, getComputedStyle(`+notesRoot+`).visibility].join('|')`, &state))
	if state != "true|visible" {
		t.Fatalf("after a focusout that kept focus and a click on its text the popover is (open|visibility) %s, want true|visible", state)
	}
	chromedptest.MustDof(t, ctx, "the popover did not hide once focus left it with its trigger out of view, or did not show again on return (%v)", chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus()`), until(notesHidden), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 0)`), until(notesDrawn))
}

// A popover closed while hidden does not stay hidden: opened again with
// no trigger to anchor to, it is drawn.
func TestPopoverClosedWhileHiddenOpensDrawnUnanchored(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := openNotes(t, `#bell-box`)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`document.getElementById('box').scrollTop = 300`), until(notesHidden), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('notes')`), until(notesRoot+`.hasAttribute('hidden')`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('notes')`), until(`!`+notesRoot+`.hasAttribute('hidden')`))
	var vis string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`getComputedStyle(`+notesRoot+`).visibility`, &vis))
	if vis != "visible" {
		t.Fatalf("a popover closed while hidden, opened again with no anchor, is %s, want visible", vis)
	}
}

// Escape with focus inside a popover kept drawn while its trigger is out of view returns focus to the trigger.
func TestPopoverEscapedWithFocusInsideOpensDrawn(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := openNotes(t, `#bell-box`)
	var vis string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`document.getElementById('note-btn').focus()`), chromedp.Evaluate[chromedp.Void](`document.getElementById('box').scrollTop = 300`), frames(), chromedp.KeyEvent(kb.Escape), until(notesRoot+`.hasAttribute('hidden')`), frames(), chromedp.Evaluate[chromedp.Void](`document.getElementById('box').scrollTop = 0`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('notes')`), until(`!`+notesRoot+`.hasAttribute('hidden')`), chromedptest.EvalInto(`getComputedStyle(`+notesRoot+`).visibility`, &vis))
	if vis != "visible" {
		t.Fatalf("a popover closed by Escape with focus inside, opened again with no anchor, is %s, want visible", vis)
	}
}

// A trigger removed while already out of view, so its in-view state does not change, still closes its popover at once.
func TestPopoverClosesWhenItsHiddenTriggerIsRemoved(t *testing.T) {
	chromedptest.Parallel(t)
	for name, prep := range map[string]string{
		"text":  ``,
		"empty": `(() => { const b = document.getElementById('bell-box'); b.textContent = ''; b.style.padding = '10px'; })()`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := inViewServer(t)
			ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
			acts := []chromedp.Action[chromedp.Void]{
				chromedp.Navigate(srv.URL + "/"),
				chromedp.WaitVisible(chromedp.ID(`ready`)),
				until(runtimeReady),
			}
			if prep != "" {
				acts = append(acts, chromedp.Evaluate[chromedp.Void](prep))
			}
			acts = append(acts,
				chromedp.Click(chromedp.ID(`bell-box`)),
				until(notesDrawn),
				chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus()`),
				chromedp.Evaluate[chromedp.Void](`document.getElementById('box').scrollTop = 300`),
				until(notesHidden),
				frames(),
				chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('box').style.overflowAnchor = 'none'; window.__scrolled = 0; window.addEventListener('scroll', () => window.__scrolled++, true);
					const b = document.getElementById('bell-box'), r = b.getBoundingClientRect(), s = document.createElement('div');
					s.style.cssText = 'display: inline-block; vertical-align: top; width: ' + r.width + 'px; height: ' + r.height + 'px'; b.replaceWith(s); })()`),
			)
			chromedptest.MustDof(t, ctx, "chromedp", acts...)
			chromedptest.MustDof(t, ctx, "the popover stayed open after its out-of-view trigger was swapped out with no scroll (%v)", until(notesRoot+`.hasAttribute('hidden') && !`+notesRoot+`.matches(':popover-open')`))
			var scrolled int
			if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__scrolled`, &scrolled)); err != nil || scrolled != 0 {
				t.Fatalf("the swap scrolled %d times (%v); the test needs a removal nothing scrolls after", scrolled, err)
			}
		})
	}
}

// Closing a popover or anchoring it elsewhere stops watching the old
// trigger's size: no ResizeObserver is left on it.
func TestPopoverLeavesNoSizeWatchOnItsOldTrigger(t *testing.T) {
	chromedptest.Parallel(t)
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	const watching = `window.__ro.filter((o) => o.t.has(document.getElementById('bell-box'))).length`
	var afterReanchor, afterClose int
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`(() => { const R = window.ResizeObserver; window.__ro = [];
			window.ResizeObserver = class extends R {
				constructor(cb) { super(cb); this.t = new Set(); window.__ro.push(this); }
				observe(el, o) { this.t.add(el); super.observe(el, o); }
				disconnect() { this.t.clear(); super.disconnect(); }
			}; })()`), chromedp.Click(chromedp.ID(`bell-box`)), until(notesDrawn), until(watching+` === 1`), chromedp.Evaluate[chromedp.Void](`window.__gofastr._anchorPopover('notes', document.getElementById('bell-page'), 'bottom')`), until(`window.__gofastr._widgets.notes.anchorTrigger === document.getElementById('bell-page')`), chromedptest.EvalInto(watching, &afterReanchor), chromedp.Evaluate[chromedp.Void](`window.__gofastr._anchorPopover('notes', document.getElementById('bell-box'), 'bottom')`), until(`window.__gofastr._widgets.notes.anchorTrigger === document.getElementById('bell-box')`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('notes')`), until(notesRoot+`.hasAttribute('hidden')`), chromedptest.EvalInto(watching, &afterClose))
	if afterReanchor != 0 || afterClose != 0 {
		t.Fatalf("size watches left on the old trigger: %d after re-anchoring, %d after closing; want 0 and 0", afterReanchor, afterClose)
	}
}

// A clipping box with no height shows none of a trigger straddling it: the browser counts the trigger as touching.
func TestPopoverHidesInAnEmptyClippingBox(t *testing.T) {
	chromedptest.Parallel(t)
	srv := inViewServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`(() => { const e = document.createElement('div');
			e.style.cssText = 'overflow: hidden; height: 0; width: 300px; margin-top: 60px';
			e.innerHTML = '<div style="transform: translateY(-10px)"><button id="bell-empty" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Empty</button></div>';
			document.body.prepend(e); })()`), chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus(); document.getElementById('bell-empty').click()`), until(notesRaised), frames(), chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus()`), frames())
	chromedptest.MustDof(t, ctx, "the popover is drawn though its trigger's clipping box shows none of it (%v)", until(notesHidden))
	// The box growing to show the trigger counts as in view again, though
	// the browser never stopped counting it as touching.
	chromedptest.MustDof(t, ctx, "the popover stayed hidden after its trigger's box grew to show it (%v)", chromedp.Evaluate[chromedp.Void](`document.getElementById('bell-empty').closest('div[style*="height: 0"]').style.height = '60px'`), until(notesDrawn))
}

func TestPopoverClosesWithoutTrigger(t *testing.T) {
	chromedptest.Parallel(t)
	for _, phase := range []string{"anchor", "scroll"} {
		for _, change := range []string{"remove", "hide"} {
			t.Run(phase+"/"+change, func(t *testing.T) { popoverClosesWithoutTrigger(t, phase, change) })
		}
	}
}

// popoverClosesWithoutTrigger removes or hides (change) an open row popover's trigger, then anchors or scrolls.
func popoverClosesWithoutTrigger(t *testing.T, phase, change string) {
	url := ctxSwitchServer(t, "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(url),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Click(chromedp.ID(`a`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets?.row`),
		chromedp.Evaluate[chromedp.Void](`window.__trigger = document.getElementById('a'); window.__gofastr.loadModule('popover')`, chromedp.EvalAsValue),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr._anchorPopover === 'function'`),
	)
	anchor := `window.__gofastr._anchorPopover('row', window.__trigger, 'bottom')`
	if phase == "scroll" {
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](anchor, chromedp.EvalAsValue),
			chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.row.anchorTrigger`),
		)
	}
	mutation := `window.__trigger.remove();`
	if change == "hide" {
		mutation = `window.__trigger.hidden = true;`
	}
	if phase == "anchor" {
		mutation += anchor
	} else {
		mutation += `window.dispatchEvent(new Event('scroll'));`
	}
	var state string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](mutation, chromedp.EvalAsValue),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify({open: !!window.__gofastr._widgets.row, active: window.__trigger.classList.contains('is-popover-trigger-active'), mark: window.__trigger.hasAttribute('data-cui-popover-trigger')})`, &state),
	)
	want := `{"open":false,"active":false,"mark":false}`
	if state != want {
		t.Fatalf("lost trigger: %s, want %s", state, want)
	}
}

func TestPopoverIgnoresStalePlacement(t *testing.T) {
	chromedptest.Parallel(t)
	for _, action := range []string{"reopen", "reanchor"} {
		t.Run(action, func(t *testing.T) {
			url := ctxSwitchServer(t, "")
			ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx,
				chromedp.Navigate(url),
				chromedp.WaitVisible(chromedp.ID(`ready`)),
				chromedp.Click(chromedp.ID(`a`)),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets?.row`),
				chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('popover')`, chromedp.EvalAsValue),
				chromedp.Poll[chromedp.Void](`typeof window.__gofastr._anchorPopover === 'function'`),
				chromedp.Evaluate[chromedp.Void](`window.__oldTrigger = document.getElementById('a'); window.__gofastr._anchorPopover('row', window.__oldTrigger, 'bottom')`, chromedp.EvalAsValue),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.row.anchorTrigger`),
				chromedp.Evaluate[chromedp.Void](`window.__capturePlacement = () => {
  const raf = window.requestAnimationFrame;
  let queued;
  window.requestAnimationFrame = callback => { queued = callback; return 1 };
  window.__gofastr._widgets.row.anchorPlace();
  window.requestAnimationFrame = raf;
  if (queued) window.__place = queued;
  return !!queued;
}`),
				chromedp.Poll[chromedp.Void](`window.__capturePlacement()`),
			)
			if action == "reopen" {
				chromedptest.MustDo(t, ctx,
					chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('row')`),
					chromedp.Click(chromedp.ID(`b`)),
					chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets?.row`),
				)
			}
			var open bool
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](`window.__gofastr._anchorPopover('row', document.getElementById('b'), 'bottom')`, chromedp.EvalAsValue),
				chromedp.Poll[chromedp.Void](`window.__gofastr._widgets?.row?.anchorTrigger?.id === 'b'`),
				chromedptest.EvalInto(`window.__oldTrigger.remove(); window.__place(); !!window.__gofastr._widgets.row`, &open),
			)
			if !open {
				t.Fatal("stale placement closed the current popover")
			}
		})
	}
}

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
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](coverPage), chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`), until(notesRaised), chromedptest.EvalInto(onTop, &first), chromedptest.EvalInto(notesRoot+`.getBoundingClientRect().top - document.getElementById('bell').getBoundingClientRect().bottom`, &gap), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('notes')`), until(`!`+notesRoot+` || !`+notesRoot+`.matches(':popover-open')`), chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`), until(notesRaised), chromedptest.EvalInto(onTop, &second))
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
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`), until(notesRaised), chromedp.Evaluate[chromedp.Void](`(() => { `+notesRoot+`.remove(); window.__gofastr._reattachWidgets(); })()`))
	if err := chromedp.Do(ctx, until(notesRaised)); err != nil {
		t.Fatal("after a re-attach the popover did not rise again")
	}
}

// A popover opened from inside a modal dialog widget mounts inside the dialog, its trigger with it.
func TestPopoverInAClosingDialogClosesWithIt(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetAnchorServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var inside bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg')`), until(`!!document.querySelector('dialog[data-cui-widget="dlg"]')?.open`), chromedp.Click(chromedp.ID(`bell-dlg`)), until(notesRaised), chromedptest.EvalInto(`document.querySelector('dialog[data-cui-widget="dlg"]').contains(`+notesRoot+`)`, &inside), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('dlg')`))
	if !inside {
		t.Fatal("the popover did not mount inside the open dialog; the test needs it there")
	}
	if err := chromedp.Do(ctx, until(`!Object.prototype.hasOwnProperty.call(window.__gofastr._widgets, 'notes') && `+notesRoot+`.hasAttribute('hidden')`)); err != nil {
		t.Fatal("after its dialog closed the popover stayed open, out of the top layer and undrawn")
	}
}

// inlineAnchorServer serves a page whose popover root is SSR-inlined and hidden, so the runtime hydrates it on open.
func inlineAnchorServer(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, `[{"cfg":{"name":"notes","closeOnEscape":true,"closeOnClick":true,"stylePath":"/style/notes.css"},"hidden":true}]`)
	})
	mux.HandleFunc("/style/notes.css", func(w http.ResponseWriter, r *http.Request) {
		writeCSS(w, `.cui-widget { position: fixed; } .cui-widget[data-cui-popover-side] { max-inline-size: 360px; background: #fff; }`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>inline</title></head><body>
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
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`), until(notesRaised), chromedptest.EvalInto(onTop, &first), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('notes')`), until(notesRoot+`.hasAttribute('hidden')`), chromedp.Evaluate[chromedp.Void](coverPage), chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`), until(`!`+notesRoot+`.hasAttribute('hidden') && `+notesRoot+`.hasAttribute('data-cui-popover-side')`), chromedptest.EvalInto(onTop, &second))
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
	chromedptest.MustDof(t, ctx, "chromedp: %v (placement did not run)", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](stub), chromedp.Evaluate[chromedp.Void](`document.getElementById('bell').click()`), until(`!!`+notesRoot+` && `+notesRoot+`.hasAttribute('data-cui-popover-side')`), chromedptest.EvalInto(probe, &out))
	return out
}

// A popover the browser refuses to raise (showPopover throws) drops the popover attribute, so it still draws in.
func TestPopoverTheBrowserWillNotRaiseStillDraws(t *testing.T) {
	chromedptest.Parallel(t)
	shown := openStubbed(t,
		`HTMLElement.prototype.showPopover = function () { throw new DOMException('refused', 'InvalidStateError'); }`,
		`(() => { const w = `+notesRoot+`; return w.hasAttribute('popover') ? 'kept the popover attribute' : getComputedStyle(w).display === 'none' ? 'not drawn' : 'drawn'; })()`)
	if shown != "drawn" {
		t.Fatalf("a popover whose showPopover threw is %s, want it drawn in place", shown)
	}
}

// A browser without the Popover API (no showPopover, and :popover-open an invalid selector) still gets the popover.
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

// sheetAnchorServer serves a page whose SSR-inlined popover root has three triggers: one in an auto popover (a phone.
func sheetAnchorServer(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, `[{"cfg":{"name":"notes","closeOnEscape":true,"closeOnClick":true,"stylePath":"/style/notes.css"},"hidden":true},
			{"cfg":{"name":"dlg","backdrop":true,"closeOnEscape":true,"chromePath":"/chrome/dlg"},"hidden":true},
			{"cfg":{"name":"sheetdlg","backdrop":true,"closeOnEscape":true},"hidden":true}]`)
	})
	mux.HandleFunc("/style/notes.css", func(w http.ResponseWriter, r *http.Request) {
		writeCSS(w, `.cui-widget { position: fixed; } .cui-widget[data-cui-popover-side] { max-inline-size: 360px; background: #fff; }`)
	})
	mux.HandleFunc("/chrome/dlg", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<dialog class="cui-widget" data-cui-widget="dlg" aria-label="Settings"><button id="bell-dlg" type="button" data-cui-open="notes" data-cui-popover-anchor="bottom">Bell</button></dialog>`)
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

// A popover opened from a trigger in an open auto popover (the phone sheet) lives inside it, so a click in the.
func TestPopoverInsideASheetStaysWithTheSheet(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetAnchorServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var sheetAfterClick, focusInside bool
	var parent string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`document.getElementById('sheet').showPopover()`), chromedp.Click(chromedp.ID(`bell-in`)), until(notesRaised), chromedp.Click(chromedp.ID(`note-body`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(sheetOpen+` && `+notesRaised, &sheetAfterClick), chromedptest.EvalInto(``+notesRoot+`.contains(document.activeElement)`, &focusInside))
	if !sheetAfterClick {
		t.Fatal("a click inside the popover closed the sheet that holds its trigger")
	}
	if !focusInside {
		t.Fatal("a click on the popover's text moved focus out of it, behind the sheet")
	}
	chromedptest.MustDof(t, ctx, "the popover stayed open after the sheet holding it closed (%v)", chromedp.Evaluate[chromedp.Void](`document.getElementById('sheet').hidePopover()`), until(notesRoot+`.hasAttribute('hidden')`))
	var closedIn string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(notesRoot+`.parentElement.tagName`, &closedIn), chromedp.Click(chromedp.ID(`bell-out`)), until(notesRaised), chromedptest.EvalInto(notesRoot+`.parentElement.tagName`, &parent))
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
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Click(chromedp.ID(`bell-main`)), until(notesRaised), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/inbox')`), until(`!!document.getElementById('inbox')`))
	if err := chromedp.Do(ctx, until(`!`+notesRoot+` || `+notesRoot+`.hasAttribute('hidden')`)); err != nil {
		t.Fatal("the popover stayed open after a navigation took its trigger off the page")
	}
}

// A sheet closed while its popover was still loading takes the popover with it: the popover finds its trigger in a.
func TestPopoverOpenedAsItsSheetClosesStaysClosed(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetAnchorServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var state string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`(() => { const s = document.createElement('style');
			s.textContent = '#sheet { transition: display 1s allow-discrete, overlay 1s allow-discrete; }';
			document.head.append(s); document.getElementById('sheet').showPopover(); })()`), chromedp.Evaluate[chromedp.Void](`document.getElementById('sheet').hidePopover(); document.getElementById('bell-in').click()`), chromedp.Sleep(1500*time.Millisecond), chromedptest.EvalInto(`(() => { const r = `+notesRoot+`; return !r ? 'gone' : (r.hasAttribute('hidden') ? 'hidden' : 'shown') + '|' + (r.matches(':popover-open') ? 'raised' : 'down'); })()`, &state))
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

// A widget dialog open inside the sheet keeps a popover opened from it: the widget runtime mounts the popover inside.
func TestPopoverInADialogInsideASheetStaysLive(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetAnchorServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var inDialog bool
	var hit string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`document.getElementById('sheet').showPopover()`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('sheetdlg')`), until(`!!document.querySelector('dialog[data-cui-widget="sheetdlg"]').open`), chromedp.Click(chromedp.ID(`bell-sheetdlg`)), until(notesRaised), chromedptest.EvalInto(`document.querySelector('dialog[data-cui-widget="sheetdlg"]').contains(`+notesRoot+`)`, &inDialog), chromedptest.EvalInto(onTop, &hit))
	if !inDialog || hit != "on top" {
		t.Fatalf("the popover opened from a dialog in the sheet is inside the dialog=%v and %s; want it in the dialog and live", inDialog, hit)
	}
}

// sheetCacheServer serves a layout page whose cached slot (<main>) holds a sheet with a bell and a link to /a; an.
func sheetCacheServer(t *testing.T) *httptest.Server {
	t.Helper()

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
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, `[{"cfg":{"name":"notes","closeOnEscape":true,"closeOnClick":true},"hidden":true},
			{"cfg":{"name":"mdl","backdrop":true,"closeOnEscape":true,"chromePath":"/chrome/mdl"},"hidden":true},
			{"cfg":{"name":"pnl","chromePath":"/chrome/pnl"},"hidden":true}]`)
	})
	mux.HandleFunc("/chrome/mdl", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<dialog class="cui-widget" data-cui-widget="mdl" aria-label="Settings"><a id="mdl-go" href="/a">A</a></dialog>`)
	})
	mux.HandleFunc("/chrome/pnl", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<div class="cui-widget" data-cui-widget="pnl" role="region" aria-label="Panel">panel</div>`)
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

// A popover moved into a sheet inside the cached slot is not saved with the page: following a link while it is open.
func TestPopoverMovedIntoASheetIsNotCachedWithThePage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetCacheServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var state string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`document.getElementById('msheet').showPopover()`), chromedp.Click(chromedp.ID(`bell-msheet`)), until(notesRaised+` && document.getElementById('msheet').contains(`+notesRoot+`)`), chromedp.Click(chromedp.ID(`goA`)), until(`!!document.getElementById('screen-a')`), chromedp.Evaluate[chromedp.Void](`history.back()`), until(`!!document.getElementById('bell-msheet')`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`(() => { const all = document.querySelectorAll('[data-cui-widget="notes"]'); const m = document.querySelector('main'); return [all.length, [...all].filter((n) => m.contains(n)).length, [...all].filter((n) => n.hasAttribute('popover')).length].join('|'); })()`, &state))
	if state != "1|0|0" {
		t.Fatalf("after Back the notes roots are (count|in <main>|still a popover) %s, want 1|0|0: one closed root, not a cached copy", state)
	}
	var marks string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`(() => { const b = document.getElementById('bell-msheet');
		return [b.classList.contains('is-popover-trigger-active'), b.hasAttribute('data-cui-popover-trigger'), b.getAttribute('aria-expanded')].join('|'); })()`, &marks))
	if marks != "false|false|false" {
		t.Fatalf("after Back the bell keeps its open marks (active class|popover-trigger|aria-expanded) %s, want false|false|false: the popover is closed", marks)
	}
}

// A navigation closes an open modal after the page it leaves is cached, so the cached trigger still says expanded;.
func TestModalTriggerIsNotExpandedAfterBack(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetCacheServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var state string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Click(chromedp.ID(`open-pnl`)), until(`document.getElementById('open-pnl').getAttribute('aria-expanded') === 'true'`), chromedp.Click(chromedp.ID(`open-mdl`)), until(`!!document.querySelector('dialog[data-cui-widget="mdl"]')?.open && document.getElementById('open-mdl').getAttribute('aria-expanded') === 'true'`), chromedp.Click(chromedp.ID(`mdl-go`)), until(`!!document.getElementById('screen-a')`), chromedp.Evaluate[chromedp.Void](`history.back()`), until(`!!document.getElementById('open-mdl')`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`(() => { const d = document.querySelector('dialog[data-cui-widget="mdl"]');
			const p = document.querySelector('[data-cui-widget="pnl"]');
			return [d && d.open ? 'open' : 'closed', document.getElementById('open-mdl').getAttribute('aria-expanded'),
				p && !p.hidden ? 'open' : 'closed', document.getElementById('open-pnl').getAttribute('aria-expanded')].join('|'); })()`, &state))
	if state != "closed|false|open|true" {
		t.Fatalf("after Back the widgets and their triggers are (modal|its aria-expanded|panel|its aria-expanded) %s, want closed|false|open|true", state)
	}
}

// A navigation that keeps the trigger on the page (shared chrome outside the swapped slot) keeps its popover open,.
func TestPopoverWithItsTriggerInSharedChromeKeepsItsMarks(t *testing.T) {
	chromedptest.Parallel(t)
	srv := sheetCacheServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var marks string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Click(chromedp.ID(`bell-hdr`)), until(notesRaised), chromedp.Click(chromedp.ID(`note-go`)), until(`!!document.getElementById('screen-a')`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`(() => { const b = document.getElementById('bell-hdr');
			return [`+notesRaised+`, b.classList.contains('is-popover-trigger-active'), b.hasAttribute('data-cui-popover-trigger'), b.getAttribute('aria-expanded')].join('|'); })()`, &marks))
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
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('pnl')`), until(`!!document.querySelector('[data-cui-widget="pnl"]') && !document.querySelector('[data-cui-widget="pnl"]').hidden`), chromedp.Click(chromedp.ID(`goHome`)), until(`!!document.getElementById('open-pnl')`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`(() => { const p = document.querySelector('[data-cui-widget="pnl"]');
			return (p && !p.hidden ? 'open' : 'closed') + '|' + document.getElementById('open-pnl').getAttribute('aria-expanded'); })()`, &state))
	if state != "open|true" {
		t.Fatalf("after a navigation that fetched its trigger the panel and trigger are (panel|aria-expanded) %s, want open|true", state)
	}
}

type preloadReq struct {
	Path     string
	Prefetch bool
}

func preloadDoc(routesJSON, key, side, inner string) string {
	return htmlDoc(
		`<title>t</title><script type="application/json" id="gofastr-routes">`+routesJSON+`</script>`,
		`<div data-cui-layout="site" data-cui-layout-key="`+key+`">`+side+
			`<main role="main" tabindex="-1" data-cui-layout-slot="`+key+`">`+inner+`</main></div>`,
	)
}

func newPreloadURL(t *testing.T) (string, func() []preloadReq) {
	t.Helper()
	var mu sync.Mutex
	var reqs []preloadReq
	record := func(r *http.Request) {
		mu.Lock()
		reqs = append(reqs, preloadReq{Path: r.URL.Path, Prefetch: r.Header.Get("X-Gofastr-Prefetch") == "1"})
		mu.Unlock()
	}
	requests := func() []preloadReq {
		mu.Lock()
		defer mu.Unlock()
		return append([]preloadReq(nil), reqs...)
	}
	const routesJSON = `[{"path":"/hub","layouts":["l:site"]},{"path":"/detail","layouts":["l:site"],"preload":"hover"},{"path":"/moved","layouts":["l:site"],"preload":"hover"},{"path":"/eager","layouts":["l:site"],"preload":"eager"},{"path":"/pop","layouts":["l:site"],"preload":"hover","intercept":{"from":"/hub","as":"drawer"}}]`
	const hubInner = `<h1 id="hub-screen">Hub</h1><a id="to-detail" href="/detail">Detail</a><a id="to-pop" href="/pop">Pop</a><a id="to-moved" href="/moved">Moved</a>`
	serve := func(title, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			record(r)
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", title)
				w.Header().Set("X-Gofastr-Swap", "l:site")
				writeHTML(w, body)
				return
			}
			writeHTML(w, preloadDoc(routesJSON, "l:site", "", body))
		}
	}
	base := newRuntimeSite(t,
		route("/hub", serve("Hub", hubInner)),
		route("/detail", serve("Detail", `<h1 id="detail-screen">Detail</h1>`)),
		route("/eager", serve("Eager", `<h1 id="eager-screen">Eager</h1>`)),
		route("/moved", func(w http.ResponseWriter, r *http.Request) {
			record(r)
			http.Redirect(w, r, "/detail", http.StatusSeeOther)
		}),
		route("/pop", func(w http.ResponseWriter, r *http.Request) {
			record(r)
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "Pop")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			writeHTML(w, `<div id="pop-overlay">Pop</div>`)
		}),
	)
	return base, requests
}

func countReqs(reqs []preloadReq, path string) (total, prefetch int) {
	for _, r := range reqs {
		if r.Path == path {
			total++
			if r.Prefetch {
				prefetch++
			}
		}
	}
	return
}

func hoverEl(tab *e2eTab, id string) {
	tab.t.Helper()
	tab.eval(fmt.Sprintf(`document.getElementById(%q).dispatchEvent(new PointerEvent('pointerover', {bubbles: true}))`, id))
}

func TestHoverPrefetchServesClick(t *testing.T) {
	chromedptest.Parallel(t)
	base, requests := newPreloadURL(t)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(500 * time.Millisecond)
	hoverEl(tab, "to-detail")
	time.Sleep(400 * time.Millisecond)
	tab.click("#to-detail")
	tab.waitVisible("#detail-screen")
	time.Sleep(200 * time.Millisecond)

	reqs := requests()
	if total, pf := countReqs(reqs, "/detail"); pf != 1 || total != 1 {
		t.Errorf("/detail total=%d prefetch=%d, want 1 and 1", total, pf)
	}
	if et, ep := countReqs(reqs, "/eager"); et == 0 || ep != et {
		t.Errorf("/eager total=%d prefetch=%d, want >0 all prefetch", et, ep)
	}
}

func TestPrefetchedRedirectNotCached(t *testing.T) {
	chromedptest.Parallel(t)
	base, requests := newPreloadURL(t)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	hoverEl(tab, "to-moved")
	time.Sleep(400 * time.Millisecond)
	tab.click("#to-moved")
	tab.waitVisible("#detail-screen")
	if _, pf := countReqs(requests(), "/moved"); pf != 1 {
		t.Fatalf("/moved prefetch = %d, want 1", pf)
	}
	if p := tab.evalStr(`location.pathname`); p != "/detail" {
		t.Errorf("redirected click left path %q, want /detail", p)
	}
}

func TestInterceptedRouteNeverPrefetched(t *testing.T) {
	chromedptest.Parallel(t)
	base, requests := newPreloadURL(t)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	hoverEl(tab, "to-pop")
	time.Sleep(400 * time.Millisecond)
	if _, pf := countReqs(requests(), "/pop"); pf != 0 {
		t.Errorf("intercepting route prefetched %d times, want 0", pf)
	}
}

func TestPrefetchTTLExpiryRefetches(t *testing.T) {
	chromedptest.Parallel(t)
	base, requests := newPreloadURL(t)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	tab.eval(`__gofastr._preloadTTLms = 50`)
	hoverEl(tab, "to-detail")
	time.Sleep(500 * time.Millisecond)
	tab.click("#to-detail")
	tab.waitVisible("#detail-screen")
	if total, pf := countReqs(requests(), "/detail"); pf != 1 || total != 2 {
		t.Errorf("/detail total=%d prefetch=%d, want 2 and 1", total, pf)
	}
}

func TestInvalidateEvictsPrefetched(t *testing.T) {
	chromedptest.Parallel(t)
	base, requests := newPreloadURL(t)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	hoverEl(tab, "to-detail")
	time.Sleep(400 * time.Millisecond)
	tab.eval(`__gofastr.invalidate('/detail')`)
	tab.click("#to-detail")
	tab.waitVisible("#detail-screen")
	if total, pf := countReqs(requests(), "/detail"); pf != 1 || total != 2 {
		t.Errorf("/detail total=%d prefetch=%d, want 2 and 1", total, pf)
	}
}

type prefetchPriorities struct {
	mu   sync.Mutex
	prio map[string]string
}

func listenPrefetchPriorities(ctx context.Context) *prefetchPriorities {
	p := &prefetchPriorities{prio: map[string]string{}}
	chromedp.Listen(ctx, func(ev any) {
		e, ok := ev.(*network.EventRequestWillBeSent)
		if !ok {
			return
		}
		if v, _ := e.Request.Headers["X-Gofastr-Prefetch"].(string); v != "1" {
			return
		}
		if u, err := url.Parse(e.Request.URL); err == nil {
			p.mu.Lock()
			p.prio[u.Path] = string(e.Request.InitialPriority)
			p.mu.Unlock()
		}
	})
	return p
}

func (p *prefetchPriorities) get(path string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.prio[path]
	return v, ok
}

func (p *prefetchPriorities) seen(path string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		for {
			if _, ok := p.get(path); ok {
				return nil
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("no prefetch of %s: %w", path, ctx.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
	})
}

func TestPrefetchPriorityFollowsIntent(t *testing.T) {
	chromedptest.Parallel(t)
	base, _ := newPreloadURL(t)
	tab := openTab(t, "", chromedptest.Timeout(90*time.Second))
	prio := listenPrefetchPriorities(tab.ctx)
	tab.do(
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/hub"),
		chromedp.WaitVisible(chromedp.ID(`hub-screen`)),
		prio.seen("/eager"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.preload`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-detail').dispatchEvent(new PointerEvent('pointerover', {bubbles: true}))`),
		prio.seen("/detail"),
	)
	eager, _ := prio.get("/eager")
	hover, _ := prio.get("/detail")
	if !strings.Contains(eager, "Low") {
		t.Errorf("eager prefetch priority = %q, want Low or VeryLow", eager)
	}
	if strings.Contains(hover, "Low") {
		t.Errorf("hover prefetch priority = %q, must not yield", hover)
	}
}

func TestPollFetchIsLowPriority(t *testing.T) {
	chromedptest.Parallel(t)
	base := newRuntimeSite(t,
		pageRoute("/", `<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>`),
		htmlRoute("/fresh", `<span>fresh</span>`),
	)
	tab := openTab(t, "")
	var mu sync.Mutex
	var got string
	chromedp.Listen(tab.ctx, func(ev any) {
		if e, ok := ev.(*network.EventRequestWillBeSent); ok && strings.HasSuffix(e.Request.URL, "/fresh") {
			mu.Lock()
			got = string(e.Request.InitialPriority)
			mu.Unlock()
		}
	})
	tab.do(
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`document.getElementById('region').textContent === 'fresh'`, chromedp.WithPollingInterval(200*time.Millisecond)),
	)
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got, "Low") {
		t.Errorf("poll fetch priority = %q, want Low or VeryLow", got)
	}
}

type stateRequests struct {
	mu    sync.Mutex
	prios []string
}

func listenStateRequests(ctx context.Context) *stateRequests {
	s := &stateRequests{}
	chromedp.Listen(ctx, func(ev any) {
		if e, ok := ev.(*network.EventRequestWillBeSent); ok && strings.HasSuffix(e.Request.URL, "/poller/state") {
			s.mu.Lock()
			s.prios = append(s.prios, string(e.Request.InitialPriority))
			s.mu.Unlock()
		}
	})
	return s
}

func (s *stateRequests) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prios...)
}

func (s *stateRequests) await(want int, every time.Duration, fail func(int, error) error) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		for {
			if n := len(s.snapshot()); n >= want {
				return nil
			}
			select {
			case <-ctx.Done():
				return fail(len(s.snapshot()), ctx.Err())
			case <-time.After(every):
			}
		}
	})
}

func TestWidgetPollFetchIsLowPriority(t *testing.T) {
	chromedptest.Parallel(t)
	const widgetHTML = `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="poller" role="status"><span data-cui-signal="count">0</span></div>`
	base := newRuntimeSite(t,
		pageRoute("/", widgetHTML),
		jsonRoute("/__gofastr/widgets", `[{"hidden":false,"cfg":{"name":"poller","position":"bottom-right","stylePath":"/core-ui/widget/poller/style.css","chromePath":"/core-ui/widget/poller/chrome","statePath":"/core-ui/widget/poller/state","pollMs":1000}}]`),
		jsonRoute("/core-ui/widget/poller/state", `{"count":1}`),
		htmlRoute("/core-ui/widget/poller/chrome", widgetHTML),
		cssRoute("/core-ui/widget/poller/style.css", ""),
	)
	tab := openTab(t, "")
	reqs := listenStateRequests(tab.ctx)
	tab.do(
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"),
		reqs.await(3, 100*time.Millisecond, func(n int, err error) error { return fmt.Errorf("saw %d state requests: %w", n, err) }),
	)
	ticks := reqs.snapshot()
	for i, p := range ticks[1:] {
		if !strings.Contains(p, "Low") {
			t.Errorf("scheduled state poll %d priority = %q, want Low or VeryLow (%v)", i+1, p, ticks)
		}
	}
	tab.do(
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._widgets.poller.pollNow()`),
		reqs.await(len(ticks)+1, 20*time.Millisecond, func(_ int, err error) error { return fmt.Errorf("pollNow sent no state request: %w", err) }),
	)
	if p := reqs.snapshot()[len(ticks)]; strings.Contains(p, "Low") {
		t.Errorf("pollNow priority = %q; must not yield", p)
	}
}

func TestPrefetchRetriesAfterFailedFetch(t *testing.T) {
	chromedptest.Parallel(t)
	mod, ok := Module("widgetfocus")
	if !ok {
		t.Fatal("widgetfocus module not embedded")
	}
	var hits atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/runtime/widgetfocus.js", func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				http.NotFound(w, r)
				return
			}
			writeJS(w, mod)
		}),
		pageRoute("/", `<div id="wrap" data-cui-prefetch="widgetfocus">strip</div>`),
	)
	tab := openTab(t, base+"/")
	tab.waitVisible("#wrap")
	tab.eval(`window.addEventListener('error', (e) => { if (e.target.src?.includes('/widgetfocus.js')) window.prefetchFailed = true; }, true)`)
	hoverEl(tab, "wrap")
	tab.waitJS(`window.prefetchFailed === true`, chromedp.WithPollingInterval(50*time.Millisecond))
	if tab.evalBool(`!!window.__gofastr.loadedModules?.widgetfocus`) || hits.Load() != 1 {
		t.Fatalf("first fetch must fail without loading module (hits=%d)", hits.Load())
	}
	hoverEl(tab, "wrap")
	tab.waitJS(`!!window.__gofastr.loadedModules?.widgetfocus`, chromedp.WithPollingInterval(50*time.Millisecond))
	if hits.Load() < 2 {
		t.Fatalf("widgetfocus.js requests = %d, want >= 2", hits.Load())
	}
}

func TestPrefetchDecodesEncodedSwapKey(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		name, side string
		outlet     bool
	}{
		{"plain", "", false},
		{"envelope", `<div data-cui-outlet="l:café#side" id="side">SIDE</div>`, true},
	} {
		t.Run(tc.name, func(t *testing.T) { prefetchEncodedSwapKeyCase(t, tc.side, tc.outlet) })
	}
}

func prefetchEncodedSwapKeyCase(t *testing.T, side string, outlet bool) {
	const key, encoded = "l:café", "l:caf%C3%A9"
	const routesJSON = `[{"path":"/hub","layouts":["` + key + `"]},{"path":"/detail","layouts":["` + key + `"],"preload":"hover"}]`
	var mu sync.Mutex
	hits := map[string]int{}
	serve := func(inner string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") != "1" {
				writeHTML(w, preloadDoc(routesJSON, key, side, inner))
				return
			}
			mu.Lock()
			hits[r.URL.Path]++
			mu.Unlock()
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "t")
			w.Header().Set("X-Gofastr-Swap", encoded)
			if outlet && r.Header.Get("X-Gofastr-Fills") == "2" {
				w.Header().Set("X-Gofastr-Envelope", "2")
				writeHTML(w, `<template data-cui-fill="`+key+`">`+inner+`</template><template data-cui-fill="`+key+`#side">SIDE</template>`)
				return
			}
			writeHTML(w, inner)
		}
	}
	base := newRuntimeSite(t,
		route("/hub", serve(`<h1 id="hub">hub</h1><a id="to-detail" href="/detail">detail</a>`)),
		route("/detail", serve(`<h1 id="detail">detail</h1>`)),
	)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#hub")
	tab.eval(`window.__stamp = 'alive'`)
	tab.waitJS(`!!window.__gofastr.loadedModules?.preload`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__gofastr._navHooks.envelope || (document.querySelector('[data-cui-outlet]') && window.__gofastr.loadModule('envelope'))`)
	time.Sleep(300 * time.Millisecond)
	hoverEl(tab, "to-detail")
	time.Sleep(500 * time.Millisecond)
	tab.click("#to-detail")
	tab.waitVisible("#detail")
	time.Sleep(200 * time.Millisecond)
	if tab.evalStr(`window.__stamp || 'gone'`) != "alive" {
		t.Fatal("click left the document")
	}
	mu.Lock()
	n := hits["/detail"]
	mu.Unlock()
	if n != 1 {
		t.Errorf("/detail navigate requests = %d, want 1", n)
	}
}

func TestInflightPrefetchInvalidated(t *testing.T) {
	chromedptest.Parallel(t)
	var version atomic.Int64
	version.Store(1)
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	const routesJSON = `[{"path":"/hub","layouts":["l:site"]},{"path":"/orders","layouts":["l:site"],"preload":"hover"}]`
	base := newRuntimeSite(t,
		htmlRoute("/hub", preloadDoc(routesJSON, "l:site", "", `<h1 id="hub-screen">Hub</h1><a id="to-orders" href="/orders">Orders</a>`)),
		route("/orders", func(w http.ResponseWriter, r *http.Request) {
			body := fmt.Sprintf(`<h1 id="orders-screen">orders v%d</h1>`, version.Load())
			if r.Header.Get("X-Gofastr-Prefetch") == "1" {
				select {
				case arrived <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "Orders")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			writeHTML(w, body)
		}),
		route("/mutate", func(w http.ResponseWriter, _ *http.Request) {
			version.Store(2)
			w.Header().Set("X-Gofastr-Invalidate", `["/orders"]`)
			w.WriteHeader(http.StatusNoContent)
		}),
	)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	hoverEl(tab, "to-orders")
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for prefetch")
	}
	tab.do(chromedp.Evaluate[chromedp.Void](`fetch('/mutate', {method: 'POST'}).then((r) => { __gofastr._inval(r); return 1; })`, chromedp.EvalAwaitPromise))
	close(release)
	time.Sleep(400 * time.Millisecond)
	tab.click("#to-orders")
	tab.waitVisible("#orders-screen")
	if got := tab.text("#orders-screen"); got != "orders v2" {
		t.Errorf("click painted %q, want orders v2", got)
	}
}

func TestHoverPrefetchKeepsQuery(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	var detail []string
	const routesJSON = `[{"path":"/hub","layouts":["l:site"]},{"path":"/detail","layouts":["l:site"],"preload":"hover"}]`
	base := newRuntimeSite(t,
		htmlRoute("/hub", preloadDoc(routesJSON, "l:site", "", `<h1 id="hub">Hub</h1><a id="to-detail" href="/detail?page=2">Page 2</a>`)),
		route("/detail", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			detail = append(detail, fmt.Sprintf("%s prefetch=%v", r.URL.RequestURI(), r.Header.Get("X-Gofastr-Prefetch") == "1"))
			mu.Unlock()
			body := `<h1 id="detail">page ` + r.URL.Query().Get("page") + `</h1>`
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Swap", "l:site")
				writeHTML(w, body)
				return
			}
			writeHTML(w, preloadDoc(routesJSON, "l:site", "", body))
		}),
	)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#hub")
	hoverEl(tab, "to-detail")
	time.Sleep(600 * time.Millisecond)
	tab.click("#to-detail")
	tab.waitVisible("#detail")
	shown := tab.text("#detail")
	mu.Lock()
	defer mu.Unlock()
	if shown != "page 2" || len(detail) != 1 || detail[0] != "/detail?page=2 prefetch=true" {
		t.Fatalf("shown %q, /detail requests %q", shown, detail)
	}
}

func TestPrefetchDroppedAtSessionEnd(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		name, expiresIn string
		bodyDelay, wait time.Duration
		want            string
	}{
		{"session ends first", "1", 0, 1500 * time.Millisecond, "orders fetched"},
		{"ttl ends first", "600", 0, 1500 * time.Millisecond, "orders prefetched"},
		{"slow body", "1", 1500 * time.Millisecond, 200 * time.Millisecond, "orders fetched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := clickAfterPrefetch(t, tc.expiresIn, tc.bodyDelay, tc.wait); got != tc.want {
				t.Errorf("click painted %q, want %q", got, tc.want)
			}
		})
	}
}

func clickAfterPrefetch(t *testing.T, expiresIn string, bodyDelay, wait time.Duration) string {
	t.Helper()
	landed := make(chan struct{}, 1)
	const routesJSON = `[{"path":"/hub","layouts":["l:site"]},{"path":"/orders","layouts":["l:site"],"preload":"hover"}]`
	base := newRuntimeSite(t,
		htmlRoute("/hub", preloadDoc(routesJSON, "l:site", "", `<h1 id="hub-screen">Hub</h1><a id="to-orders" href="/orders">Orders</a>`)),
		route("/orders", func(w http.ResponseWriter, r *http.Request) {
			body := `<h1 id="orders-screen">orders fetched</h1>`
			isPF := r.Header.Get("X-Gofastr-Prefetch") == "1"
			if isPF {
				body = `<h1 id="orders-screen">orders prefetched</h1>`
				w.Header().Set("X-Gofastr-Session-Expires-In", expiresIn)
				defer func() {
					select {
					case landed <- struct{}{}:
					default:
					}
				}()
			}
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "Orders")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if tcDelay := bodyDelay; tcDelay > 0 && isPF {
				w.WriteHeader(http.StatusOK)
				_ = http.NewResponseController(w).Flush()
				time.Sleep(tcDelay)
			}
			fmt.Fprint(w, body)
		}),
	)
	tab := openTab(t, base+"/hub", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#hub-screen")
	time.Sleep(400 * time.Millisecond)
	hoverEl(tab, "to-orders")
	select {
	case <-landed:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for prefetch")
	}
	time.Sleep(wait)
	tab.click("#to-orders")
	tab.waitVisible("#orders-screen")
	return tab.text("#orders-screen")
}

func TestVisiblePreloadDropsDetachedLinks(t *testing.T) {
	t.Parallel()
	base, _ := newPreloadURL(t)
	tab := &e2eTab{t: t, ctx: chromedptest.Context(t)}
	tab.do(
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `
window.__observedLinks = new Set();
window.IntersectionObserver = class {
  observe(t) { window.__observedLinks.add(t); }
  unobserve(t) { window.__observedLinks.delete(t); }
  disconnect() { window.__observedLinks.clear(); }
};`})
			return err
		}),
		chromedp.Navigate(base+"/hub"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.preload`),
		chromedp.Evaluate[chromedp.Void](`(() => {
  window.__gofastr_routes.push({path:'/unseen', preload:'visible'});
  for (const name of ['first', 'second']) {
    const link = document.createElement('a');
    link.href = '/unseen'; link.id = name;
    document.querySelector('main').appendChild(link);
  }
  window.dispatchEvent(new CustomEvent('gofastr:navigate'));
})()`),
		chromedp.Poll[chromedp.Void](`window.__observedLinks.size === 2`),
		chromedp.Click(chromedp.ID(`to-detail`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('detail-screen') !== null`),
		chromedp.Poll[chromedp.Void](`window.__observedLinks.size === 0`, chromedp.WithPollingTimeout(time.Second)),
	)
}

// slowAnchorServer serves the bell page with a slow popover sheet, and without the popover module when broken.
func slowAnchorServer(t *testing.T, broken bool) *httptest.Server {
	t.Helper()
	var fetches atomic.Int32
	real := openAnchorServer(t, &fetches).Config.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/style/notes.css":
			time.Sleep(600 * time.Millisecond)
		case broken && r.URL.Path == "/__gofastr/runtime/popover.js":
			http.NotFound(w, r)
			return
		}
		real.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A popover is not drawn before it is placed: no frame shows it in its corner first.
func TestPopoverIsNotDrawnBeforeItIsPlaced(t *testing.T) {
	chromedptest.Parallel(t)
	srv := slowAnchorServer(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var seen struct{ Waiting, Early, Places int }
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Evaluate[chromedp.Void](`(() => {
			const s = window.__seen = { Waiting: 0, Early: 0, Places: 0 }, at = new Set();
			const look = () => {
				const w = `+notesRoot+`;
				if (w) {
					const drawn = getComputedStyle(w).visibility === 'visible', b = w.getBoundingClientRect();
					if (!drawn) s.Waiting++;
					else if (!w.hasAttribute('data-cui-popover-side')) s.Early++;
					if (drawn) { at.add(Math.round(b.x) + ',' + Math.round(b.y)); s.Places = at.size; }
				}
				requestAnimationFrame(look);
			};
			look(); })()`), chromedp.Click(chromedp.ID(`bell`)), until(notesDrawn), frames(), chromedptest.EvalInto(`window.__seen`, &seen))
	if seen.Waiting == 0 || seen.Early != 0 || seen.Places != 1 {
		t.Fatalf("frames waiting unseen %d (want some), drawn before placed %d (want 0), places drawn at %d (want 1)", seen.Waiting, seen.Early, seen.Places)
	}
}

// A popover whose placement module does not load still shows, in its corner.
func TestPopoverWithoutItsModuleIsStillDrawn(t *testing.T) {
	chromedptest.Parallel(t)
	srv := slowAnchorServer(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp: %v (the popover stayed unseen)", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), until(runtimeReady), chromedp.Click(chromedp.ID(`bell`)), until(`!!`+notesRoot+` && getComputedStyle(`+notesRoot+`).visibility === 'visible'`))
}

// The button a popover hangs from closes it, and opens it again; another button takes it over.
func TestPopoverTriggerClosesWhatItOpened(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := openNotes(t, `#bell-page`)
	const closed = notesRoot + `.hasAttribute('hidden') && !window.__gofastr._widgets.notes`
	var expanded string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Click(chromedp.ID(`bell-page`)), until(closed), frames(), until(closed),
		chromedptest.EvalInto(`document.getElementById('bell-page').getAttribute('aria-expanded')`, &expanded),
		chromedp.Click(chromedp.ID(`bell-page`)), until(notesDrawn),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bell-box').click()`), until(notesDrawn+` && window.__gofastr._widgets.notes.anchorTrigger.id === 'bell-box'`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bell-box').click()`), until(closed))
	if expanded != "false" {
		t.Fatalf("aria-expanded after closing by its button is %q, want false", expanded)
	}
}
