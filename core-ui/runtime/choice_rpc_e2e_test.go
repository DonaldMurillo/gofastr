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

// choiceRPCRegion is a control inside the region its answer redraws.
const choiceRPCRegion = `<form data-cui-signal="%[1]s" data-cui-signal-mode="html">` + choiceRPCRadios + `</form>`

const choiceRPCRadios = `<input type="radio" id="%[1]s-low" name="level" value="low" checked data-cui-rpc="/%[1]s" data-cui-rpc-method="POST" data-cui-rpc-signal="%[1]s">
<input type="radio" id="%[1]s-high" name="level" value="high" data-cui-rpc="/%[1]s" data-cui-rpc-method="POST" data-cui-rpc-signal="%[1]s">`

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

// openChoiceRPC opens the page with the modules named in missing absent.
func openChoiceRPC(t *testing.T, missing ...string) *choiceRPC {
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
	for _, name := range missing {
		mux.HandleFunc("/__gofastr/runtime/"+name+".js", http.NotFound)
	}
	mux.HandleFunc("/__gofastr/runtime.js", serve("application/javascript", "%s", js))
	mux.HandleFunc("/__gofastr/widgets", serve("application/json",
		`[{"hidden":true,"cfg":{"name":"dlg","chromePath":"/chrome/dlg","backdrop":true,"closeOnEscape":true}}]`))
	mux.HandleFunc("/chrome/dlg", serve("text/html",
		`<div class="cui-widget" data-cui-widget="dlg" role="dialog" aria-label="dlg">`+choiceRPCForm+`</div>`, "dlg"))
	mux.HandleFunc("/act", c.act)
	mux.HandleFunc("/redrawn", serve("text/html", choiceRPCRadios, "redrawn"))
	mux.HandleFunc("/refused", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"not on this plan"}`, http.StatusUnprocessableEntity)
	})
	mux.HandleFunc("/", serve("text/html", `<!doctype html><html><head><title>choice rpc</title></head><body><main>`+choiceRPCForm+fmt.Sprintf(choiceRPCRegion, "redrawn")+fmt.Sprintf(choiceRPCRegion, "refused")+`</main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`, "page"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c.ctx = chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	c.do(chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	return c
}

func (c *choiceRPC) poll(js string) {
	c.t.Helper()
	c.do(chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(10*time.Second)))
}

func (c *choiceRPC) openDialog() {
	c.t.Helper()
	c.eval(`window.__gofastr.openWidget('dlg')`)
	c.poll(`!!document.querySelector('[data-cui-widget="dlg"]')?.__fuiW`)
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
	c.openDialog()
	c.keeps("dlg")

	// A tab opened before a deploy can pair an older boot, which has no
	// _rpcClick, with this widgets module. Its clicks behave the same.
	c.eval(`delete window.__gofastr._rpcClick; document.getElementById('dlg-form').reset()`)
	c.keeps("dlg")
}

// The runtime does not put a refused choice back: the message shows and
// the choice stays. A server that answers 200 with the control as it
// saved it does put it back.
func TestChoiceRPCRefusal(t *testing.T) {
	c := openChoiceRPC(t)
	c.do(chromedp.Click(chromedp.ID("refused-high")))
	c.poll(`document.body.innerText.includes('not on this plan')`)
	var kept bool
	c.do(chromedptest.EvalInto(`document.getElementById('refused-high').checked`, &kept))
	if !kept {
		t.Error("a refused radio went back to the old choice; docs/optimistic-ui.md says it stays")
	}

	c.eval(`window.before = document.getElementById('redrawn-low')`)
	c.do(chromedp.Click(chromedp.ID("redrawn-high")))
	c.poll(`!window.before.isConnected && document.getElementById('redrawn-low').checked`)
}

// A module that cannot load is reported, for a widget's form and for its
// clicks in a tab whose older boot has no _rpcClick.
func TestWidgetReportsMissingRPCModule(t *testing.T) {
	c := openChoiceRPC(t, "rpc")
	c.openDialog()
	c.eval(`window.warned = 0; console.warn = (m) => { window.warned += /RPC module unavailable/.test(m); };
		const f = document.getElementById('dlg-form'); f.setAttribute('data-cui-rpc', '/act'); f.requestSubmit()`)
	c.poll(`window.warned === 1`)

	c.eval(`delete window.__gofastr._rpcClick; window.__gofastr._rpcUnavailable = () => { window.warned++; };
		document.getElementById('dlg-year').click()`)
	c.poll(`window.warned === 2`)
}
