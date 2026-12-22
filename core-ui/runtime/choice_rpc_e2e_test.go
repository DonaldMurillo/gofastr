package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// A radio or checkbox that carries data-cui-rpc is both the trigger and
// the value. Both click listeners cancelled the click, which makes the
// browser put the old choice back, so a segmented control never moved
// and every POST carried the value it started with.
func TestChoiceRPCKeepsItsSelection(t *testing.T) {
	const form = `<form id="%[1]s-form">
<label for="%[1]s-month">Monthly</label><input type="radio" id="%[1]s-month" name="plan" value="monthly" checked data-cui-rpc="/act" data-cui-rpc-method="POST">
<label id="%[1]s-pick" for="%[1]s-year">Annual</label><input type="radio" id="%[1]s-year" name="plan" value="annual" data-cui-rpc="/act" data-cui-rpc-method="POST">
<input type="checkbox" id="%[1]s-tax" name="tax" value="yes" data-cui-rpc="/act" data-cui-rpc-method="POST">
</form>`
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var bodies []string
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"hidden":true,"cfg":{"name":"dlg","chromePath":"/chrome/dlg","backdrop":true,"closeOnEscape":true}}]`)
	})
	mux.HandleFunc("/chrome/dlg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<div class="cui-widget" data-cui-widget="dlg" role="dialog" aria-label="dlg">`+form+`</div>`, "dlg")
	})
	mux.HandleFunc("/act", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		bodies = append(bodies, fmt.Sprintf("%v/%v", m["plan"], m["tax"]))
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>choice rpc</title></head><body><main>`+form+`</main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`, "page")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	); err != nil {
		t.Fatal(err)
	}
	check := func(scope string) {
		t.Helper()
		mu.Lock()
		bodies = nil
		mu.Unlock()
		sent := func(n int) func() bool {
			return func() bool { mu.Lock(); defer mu.Unlock(); return len(bodies) >= n }
		}
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(scope+"-pick"))); err != nil {
			t.Fatal(err)
		}
		waitFor(t, sent(1))
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(scope+"-tax"))); err != nil {
			t.Fatal(err)
		}
		waitFor(t, sent(2))
		var year, tax bool
		if err := chromedp.Do(ctx,
			chromedptest.EvalInto(`document.getElementById('`+scope+`-year').checked`, &year),
			chromedptest.EvalInto(`document.getElementById('`+scope+`-tax').checked`, &tax),
		); err != nil {
			t.Fatal(err)
		}
		if !year || !tax {
			t.Errorf("%s: after the clicks annual checked=%v, tax checked=%v; want both", scope, year, tax)
		}
		mu.Lock()
		defer mu.Unlock()
		if want := []string{"annual/<nil>", "annual/yes"}; !slices.Equal(bodies, want) {
			t.Errorf("%s: posted %v, want %v", scope, bodies, want)
		}
	}
	check("page")
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg')`, chromedp.EvalAsValue),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="dlg"]')?.__fuiW`, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatal(err)
	}
	check("dlg")
}
