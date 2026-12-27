package runtime

import (
	"fmt"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// This file pins fix #5: computed + animate tear down their signal
// listeners when their node is detached by a NON-navigate swap
// (island/poll/signal innerHTML). Both modules used to tear down only on
// gofastr:navigate, so a swap that removed a [data-cui-computed] /
// [data-cui-animate-signal] node leaked its recompute/apply closure into
// G._signals[dep].listeners forever (along with the detached DOM node
// it closed over).

func detachPage(body string) string {
	return fmt.Sprintf(`<!doctype html><html><head></head><body>
%s
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`, body)
}

// TestAnimate_TearsDownOnNonNavigateDetach: removing an animate node
// without navigating MUST splice its listener out of the signal slot.
func TestAnimate_TearsDownOnNonNavigateDetach(t *testing.T) {
	chromedptest.Parallel(t)
	body := `<div id="host"><div id="t" data-cui-animate-signal="a" data-cui-animate-class="on">x</div></div>`
	base := startPollServer(t, detachPage(body), nil)

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var before, after float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`(window.__gofastr?._signals?.["a"]?.listeners?.length ?? -1) >= 1`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
		chromedptest.EvalInto(`window.__gofastr._signals["a"].listeners.length`, &before),
		// Detach via innerHTML swap on the parent, the island/poll/signal
		// swap path. NO gofastr:navigate fires.
		chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML='<span>swapped</span>'`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`window.__gofastr._signals["a"].listeners.length`, &after),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if before < 1 {
		t.Fatalf("test is vacuous: animate node never wired (listeners=%v)", before)
	}
	if after != before-1 {
		t.Errorf("non-navigate detach leaked the animate listener: listeners %v → %v, want %v (the apply closure must be spliced out when its node leaves the DOM without a navigate)", before, after, before-1)
	}
}

// TestComputed_TearsDownOnNonNavigateDetach: same shape for a computed
// node, its recompute closure must leave the dependency signal's
// listeners when the node is swapped away without a navigate.
func TestComputed_TearsDownOnNonNavigateDetach(t *testing.T) {
	chromedptest.Parallel(t)
	body := `<div id="host"><div id="c" data-cui-computed="echo" data-cui-computed-deps="a" data-cui-signal="total">0</div></div>`
	base := startPollServer(t, detachPage(body), nil)

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var before, after float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		// Register the reducer the computed node names, then ensure the
		// module is loaded so the node wires (the marker scanner also
		// idle-loads it; this is belt-and-suspenders).
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._reducers={echo:function(v){return v.a}}; window.__gofastr.loadModule && window.__gofastr.loadModule('computed');`),
		chromedp.Poll[chromedp.Void](`(window.__gofastr?._signals?.["a"]?.listeners?.length ?? -1) >= 1`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
		chromedptest.EvalInto(`window.__gofastr._signals["a"].listeners.length`, &before),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML='<span>swapped</span>'`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`window.__gofastr._signals["a"].listeners.length`, &after),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if before < 1 {
		t.Fatalf("test is vacuous: computed node never wired (listeners=%v)", before)
	}
	if after != before-1 {
		t.Errorf("non-navigate detach leaked the computed recompute closure: listeners %v → %v, want %v", before, after, before-1)
	}
}
