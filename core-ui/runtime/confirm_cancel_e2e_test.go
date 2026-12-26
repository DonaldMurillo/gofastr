package runtime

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

// TestDispatchRPC_ConfirmCancelDoesNotAbortInFlight pins fix #7: the
// pre-flight confirm MUST run before the per-signal AbortController
// setup. Previously the in-flight abort happened BEFORE the confirm, so
// a cancel still aborted the previous in-flight request for that signal
// and left a stale AbortController in _ctls (the early return
// preceded the try/finally that owns the slot).
//
// Observable shape: a slow signal-bound RPC (click 1, confirm=true) is
// in flight; a second click with confirm overridden to false cancels.
// With the bug, the cancel aborts click 1's fetch (AbortError → the
// signal never receives the value). With the fix, click 1 completes and
// the signal lands.
func TestDispatchRPC_ConfirmCancelDoesNotAbortInFlight(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	var completed atomic.Int32
	mux.HandleFunc("/rpc/slow", func(w http.ResponseWriter, r *http.Request) {
		// Slow enough that click 2's cancel lands while click 1 is in flight.
		time.Sleep(600 * time.Millisecond)
		completed.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"v":1}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>cc</title></head><body>
<button id="b" data-cui-rpc="/rpc/slow" data-cui-rpc-signal="sig" data-cui-confirm="Sure?">Go</button>
<span id="out" data-cui-signal="sig"></span>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var sigVal any
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`b`)),
		// Click 1: confirm=true → slow RPC enters flight. The ask is
		// async (the confirm module loads first), so wait until click 1
		// has asked before swapping the answer.
		chromedp.Evaluate[chromedp.Void](`window.confirm=function(){window.__asked=1;return true;};`),
		chromedp.Click(chromedp.ID(`b`)),
		chromedp.Poll[chromedp.Void](`window.__asked === 1`),
		// Click 2 while click 1 is still in flight: confirm=false → cancel.
		chromedp.Evaluate[chromedp.Void](`window.confirm=function(){return false;};`),
		chromedp.Click(chromedp.ID(`b`)),
		// Let the slow /rpc/slow finish.
		chromedp.Sleep(1500*time.Millisecond),
		chromedptest.EvalInto(`window.__gofastr?._signals?.["sig"]?.value`, &sigVal),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	m, _ := sigVal.(map[string]any)
	if m == nil || m["v"] != float64(1) {
		t.Errorf("confirm-cancel aborted the in-flight RPC: signal sig = %#v, want {v:1} — the cancel must not touch _ctls (confirm must run before the abort setup)", sigVal)
	}
}
