package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// A data-cui-rpc carrier that is not a form serializes its named,
// enabled controls "exactly like a form's". A form never submits a
// button input it was not submitted with, but the carrier's own walk
// took every input[name]: type=button, submit, reset and image inputs
// rode each request with their label as the value.
func TestNonFormCarrierLeavesButtonInputsOut(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	var bodies []map[string]any
	js := MustRuntimeJS()
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, js)
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		bodies = append(bodies, m)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><html><body>
<div id="carrier" data-cui-rpc="/rpc" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="50">
  <input id="q" name="q">
  <input type="hidden" name="kept" value="h">
  <input type="button" name="btn" value="B">
  <input type="submit" name="sub" value="S">
  <input type="reset" name="rst" value="R">
  <input type="image" name="img" alt="I">
  <select name="some" multiple><option selected>one</option><option>two</option><option selected>three</option></select>
  <select name="one"><option>a</option><option selected>b</option></select>
  <input type="checkbox" name="on" value="yes" checked>
  <input type="checkbox" name="off" value="yes">
  <input name="shut" value="x" disabled>
</div>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedp.WaitReady(chromedp.CSS(`#q`)),
		chromedp.SendKeys(chromedp.CSS(`#q`), "abc"),
		chromedp.Sleep(600*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) == 0 {
		t.Fatal("the carrier sent nothing")
	}
	last := bodies[len(bodies)-1]
	if last["q"] != "abc" || last["kept"] != "h" {
		t.Fatalf("the carrier's own fields are missing: %v", last)
	}
	if got := fmt.Sprintf("%v %v %v %v %v", last["some"], last["one"], last["on"], last["off"], last["shut"]); got != "[one three] b yes <nil> <nil>" {
		t.Errorf("the selects, the boxes and the disabled field send %s, want what a form sends", got)
	}
	for _, name := range []string{"btn", "sub", "rst", "img"} {
		if _, ok := last[name]; ok {
			t.Errorf("button input %q rode the body (%v): a form never submits one it was not submitted with", name, last)
		}
	}
}

// Clicking inside a non-form data-cui-rpc-trigger="input" carrier must
// not dispatch the RPC: only input events trigger it.
func TestInputTriggeredCarrierIgnoresClicks(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	js := MustRuntimeJS()
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, js)
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><html><body>
<div id="carrier" data-cui-rpc="/rpc" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="20">
  <input id="q" name="q">
</div>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedp.WaitReady(chromedp.CSS(`#q`)),
		chromedp.Click(chromedp.CSS(`#q`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("clicking the input inside an input-triggered carrier fired %d RPCs, want 0", n)
	}
	if err := chromedp.Do(ctx,
		chromedp.SendKeys(chromedp.CSS(`#q`), "x"),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if hits.Load() == 0 {
		t.Fatal("typing into the input-triggered carrier did not fire the RPC")
	}
}

// An input-triggered carrier nested inside an outer non-form click
// carrier must stop click dispatch instead of falling through to the
// outer carrier, on both the document bridge and the widget bridge;
// an explicit click button nested inside still dispatches its own RPC.
func TestNestedInputCarrierBlocksOuterRPCInDocumentAndWidget(t *testing.T) {
	chromedptest.Parallel(t)
	var outerHits, innerHits, btnHits atomic.Int32
	js := MustRuntimeJS()
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, js)
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/outer", func(w http.ResponseWriter, _ *http.Request) { outerHits.Add(1); w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/inner", func(w http.ResponseWriter, _ *http.Request) { innerHits.Add(1); w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/btn", func(w http.ResponseWriter, _ *http.Request) { btnHits.Add(1); w.WriteHeader(http.StatusNoContent) })
	nested := func(prefix string) string {
		return `<div data-cui-rpc="/outer">
  <div data-cui-rpc="/inner" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="20">
    <input id="` + prefix + `-q" name="q">
    <button id="` + prefix + `-btn" type="button" data-cui-rpc="/btn">Go</button>
  </div>
</div>`
	}
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"hidden":true,"cfg":{"name":"panel","chromePath":"/widget/panel/chrome"}}]`)
	})
	mux.HandleFunc("/widget/panel/chrome", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<div class="cui-widget" data-cui-widget="panel">`+nested("w")+`</div>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><html><body>
`+nested("doc")+`
<button id="open-panel" type="button" data-cui-open="panel">Open</button>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedp.WaitReady(chromedp.CSS(`#doc-q`)),
		chromedp.Click(chromedp.CSS(`#doc-q`)),
		chromedp.Click(chromedp.CSS(`#open-panel`)),
		chromedp.WaitVisible(chromedp.CSS(`#w-q`)),
		chromedp.Click(chromedp.CSS(`#w-q`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if o, i := outerHits.Load(), innerHits.Load(); o != 0 || i != 0 {
		t.Fatalf("clicking nested input fired outer=%d inner=%d, want 0/0", o, i)
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#doc-btn`)),
		chromedp.Click(chromedp.CSS(`#w-btn`)),
		chromedp.Sleep(250*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if b, o := btnHits.Load(), outerHits.Load(); b != 2 || o != 0 {
		t.Fatalf("nested click buttons fired btn=%d outer=%d, want 2/0", b, o)
	}
}
