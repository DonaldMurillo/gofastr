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
	"github.com/chromedp/chromedp"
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
  <div class="cui-widget" data-cui-widget="notes" role="dialog" aria-label="Notifications" hidden><p id="note-body">a note</p></div>
  <span id="ready" style="position: fixed; bottom: 0">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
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
			observe(target) { this.cb([{ target, isIntersecting: false }, { target, isIntersecting: true }], this); }
			disconnect() {}
		}`,
		`getComputedStyle(`+notesRoot+`).visibility`)
	if shown != "visible" {
		t.Fatalf("after an out-then-back batch the popover is %s, want visible", shown)
	}
}
