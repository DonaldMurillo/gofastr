package runtime

import (
	"context"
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

const choiceRPCForm = `<form id="%[1]s-form">
<label for="%[1]s-month">Monthly</label><input type="radio" id="%[1]s-month" name="plan" value="monthly" checked data-cui-rpc="/act" data-cui-rpc-method="POST">
<label id="%[1]s-pick" for="%[1]s-year">Annual</label><input type="radio" id="%[1]s-year" name="plan" value="annual" data-cui-rpc="/act" data-cui-rpc-method="POST">
<input type="checkbox" id="%[1]s-tax" name="tax" value="yes" data-cui-rpc="/act" data-cui-rpc-method="POST">
</form>`

// choiceRPC is a page and a widget holding the same form, and the
// "plan/tax" body of every POST either one sent.
type choiceRPC struct {
	t      *testing.T
	ctx    context.Context
	mu     sync.Mutex
	bodies []string
}

func (c *choiceRPC) act(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bodies = append(c.bodies, fmt.Sprintf("%v/%v", m["plan"], m["tax"]))
	w.WriteHeader(http.StatusNoContent)
}

func (c *choiceRPC) do(actions ...chromedp.Action[chromedp.Void]) {
	c.t.Helper()
	if err := chromedp.Do(c.ctx, actions...); err != nil {
		c.t.Fatal(err)
	}
}

func (c *choiceRPC) eval(js string) {
	c.t.Helper()
	c.do(chromedp.Evaluate[chromedp.Void](js, chromedp.EvalAsValue))
}

func (c *choiceRPC) wait(n int) {
	c.t.Helper()
	waitFor(c.t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.bodies) >= n })
}

// wantSent waits for as many POSTs as want has, compares them and
// starts over.
func (c *choiceRPC) wantSent(what string, want ...string) {
	c.t.Helper()
	c.wait(len(want))
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.bodies, want) {
		c.t.Errorf("%s: posted %v, want %v", what, c.bodies, want)
	}
	c.bodies = nil
}

// keeps clicks the second radio and the checkbox of one scope: both stay
// checked, and each request carries the new state.
func (c *choiceRPC) keeps(scope string) {
	c.t.Helper()
	c.do(chromedp.Click(chromedp.ID(scope + "-pick")))
	c.wait(1)
	c.do(chromedp.Click(chromedp.ID(scope + "-tax")))
	c.wantSent(scope, "annual/<nil>", "annual/yes")
	var year, tax bool
	c.do(
		chromedptest.EvalInto(`document.getElementById('`+scope+`-year').checked`, &year),
		chromedptest.EvalInto(`document.getElementById('`+scope+`-tax').checked`, &tax),
	)
	if !year || !tax {
		c.t.Errorf("%s: after the clicks annual checked=%v, tax checked=%v; want both", scope, year, tax)
	}
}

func openChoiceRPC(t *testing.T) *choiceRPC {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	c := &choiceRPC{t: t}
	serve := func(contentType, format string, args ...any) http.HandlerFunc {
		body := fmt.Sprintf(format, args...)
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			_, _ = io.WriteString(w, body)
		}
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", serve("application/javascript", "%s", js))
	mux.HandleFunc("/__gofastr/widgets", serve("application/json",
		`[{"hidden":true,"cfg":{"name":"dlg","chromePath":"/chrome/dlg","backdrop":true,"closeOnEscape":true}}]`))
	mux.HandleFunc("/chrome/dlg", serve("text/html",
		`<div class="cui-widget" data-cui-widget="dlg" role="dialog" aria-label="dlg">`+choiceRPCForm+`</div>`, "dlg"))
	mux.HandleFunc("/act", c.act)
	mux.HandleFunc("/", serve("text/html", `<!doctype html><html><head><title>choice rpc</title></head><body><main>`+choiceRPCForm+`</main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`, "page"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c.ctx = chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	c.do(chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	return c
}

// A radio or checkbox that carries data-cui-rpc is both the trigger and
// the value. Both click listeners cancelled the click, which makes the
// browser put the old choice back, so a segmented control never moved
// and every later POST carried the value it started with.
func TestChoiceRPCKeepsItsSelection(t *testing.T) {
	c := openChoiceRPC(t)

	// Two radios clicked before the RPC module is in: only the one still
	// checked is sent, so no request carries another radio's value.
	c.eval(`['page-year', 'page-month', 'page-tax'].forEach((id) => document.getElementById(id).click())`)
	c.wait(2)
	c.do(chromedp.Click(chromedp.ID("page-tax")))
	c.wantSent("cold clicks on two radios and a checkbox, then the checkbox", "monthly/yes", "monthly/yes", "monthly/<nil>")

	c.keeps("page")
	c.eval(`window.__gofastr.openWidget('dlg')`)
	c.do(chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="dlg"]')?.__fuiW`, chromedp.WithPollingTimeout(10*time.Second)))
	c.keeps("dlg")

	// A tab opened before a deploy can pair an older boot, which has no
	// _rpcClick, with this widgets module. Its clicks behave the same.
	c.eval(`delete window.__gofastr._rpcClick; document.getElementById('dlg-form').reset()`)
	c.keeps("dlg")
}
