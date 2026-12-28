package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/mediatype"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const choiceRPCForm = `<form id="%[1]s-form">
<label for="%[1]s-month">Monthly</label><input type="radio" id="%[1]s-month" name="plan" value="monthly" checked data-cui-rpc="/act" data-cui-rpc-method="POST">
<label id="%[1]s-pick" for="%[1]s-year">Annual</label><input type="radio" id="%[1]s-year" name="plan" value="annual" data-cui-rpc="/act" data-cui-rpc-method="POST">
<input type="checkbox" id="%[1]s-tax" name="tax" value="yes" data-cui-rpc="/act" data-cui-rpc-method="POST">
</form>`

// choiceRPCRegion is a control inside the region its answer redraws.
const choiceRPCRegion = `<form data-cui-signal="redrawn" data-cui-signal-mode="html">` + choiceRPCRadios + `</form>`

const choiceRPCRadios = `<input type="radio" id="redrawn-low" name="level" value="low" checked data-cui-rpc="/redrawn" data-cui-rpc-method="POST" data-cui-rpc-signal="redrawn">
<input type="radio" id="redrawn-high" name="level" value="high" data-cui-rpc="/redrawn" data-cui-rpc-method="POST" data-cui-rpc-signal="redrawn">`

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
	mux.HandleFunc("/redrawn", serve("text/html", choiceRPCRadios))
	mux.HandleFunc("/", serve("text/html", `<!doctype html><html><head><title>choice rpc</title></head><body><main>`+choiceRPCForm+choiceRPCRegion+`</main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`, "page"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c.ctx = chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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

// A radio or checkbox that carries data-cui-rpc is both the trigger and the value.
func TestChoiceRPCKeepsItsSelection(t *testing.T) {
	chromedptest.Parallel(t)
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

// A server that answers 200 with the control as it saved it decides what
// the control shows.
func TestChoiceRPCAnswerRedrawsControl(t *testing.T) {
	chromedptest.Parallel(t)
	c := openChoiceRPC(t)
	c.eval(`window.before = document.getElementById('redrawn-low')`)
	c.do(chromedp.Click(chromedp.ID("redrawn-high")))
	c.poll(`!window.before.isConnected && document.getElementById('redrawn-low').checked`)
}

// A module that cannot load is reported, for a widget's form and for its
// clicks in a tab whose older boot has no _rpcClick.
func TestWidgetReportsMissingRPCModule(t *testing.T) {
	chromedptest.Parallel(t)
	c := openChoiceRPC(t, "rpc")
	c.openDialog()
	c.eval(`window.warned = 0; console.warn = (m) => { window.warned += /RPC module unavailable/.test(m); };
		const f = document.getElementById('dlg-form'); f.setAttribute('data-cui-rpc', '/act'); f.requestSubmit()`)
	c.poll(`window.warned === 1`)

	c.eval(`delete window.__gofastr._rpcClick; window.__gofastr._rpcUnavailable = () => { window.warned++; };
		document.getElementById('dlg-year').click()`)
	c.poll(`window.warned === 2`)
}

// TestDispatchRPC_FormFailureShowsFieldErrors: a form whose submission the server refuses with the validation.
func TestDispatchRPC_FormFailureShowsFieldErrors(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/rpc/save", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"validation failed","fields":{"estimate":["must be an integer"],"title":["required"],"active":["must be true"]},"success":false}`)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>errors</title></head><body>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">
  <div class="fui-field" data-hui-field="" data-cui-comp="ui-form-field">
    <label class="fui-field__label" for="f-estimate">Estimate</label>
    <input class="fui-input" id="f-estimate" name="estimate" value="" aria-describedby="f-estimate-error">
    <p class="fui-field__error" data-hui-field-error="" id="f-estimate-error"></p>
  </div>
  <div class="fui-field" data-hui-field="" data-cui-comp="ui-form-field">
    <label class="fui-field__label" for="f-title">Title</label>
    <input class="fui-input" id="f-title" name="title" value="">
  </div>
  <input type="hidden" name="active" value="false">
  <label class="fui-choice fui-choice--checkbox" data-hui-choice="" data-cui-comp="ui-toggle"><input class="fui-choice__input" id="f-active" name="active" type="checkbox" value="true"><span class="fui-choice__text">Active</span></label>
  <button type="submit" id="go">Save</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var reservedMsg, reservedState, invalid, describedBy string
	var reservedNodes int
	var liveMsg, liveID, liveDescribedBy, boxMsg string
	var boxAfterLabel bool
	var classedLive int
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`document.getElementById('f-estimate-error').getAttribute('data-hui-field-error') === 'filled'`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.Into(&reservedMsg, chromedp.Text(chromedp.ID(`f-estimate-error`))), chromedptest.EvalInto(`document.getElementById('f-estimate-error').getAttribute('data-hui-field-error')`, &reservedState), chromedptest.EvalInto(`document.getElementById('f-estimate').closest('[data-hui-field]').querySelectorAll('[data-hui-field-error]').length`, &reservedNodes), chromedptest.AttrInto(&invalid, chromedp.AttributeValue(chromedp.ID(`f-estimate`), "aria-invalid")), chromedptest.AttrInto(&describedBy, chromedp.AttributeValue(chromedp.ID(`f-estimate`), "aria-describedby")), chromedptest.EvalInto(`document.getElementById('f-title').closest('[data-hui-field]').lastElementChild.textContent`, &liveMsg), chromedptest.EvalInto(`document.getElementById('f-title').closest('[data-hui-field]').lastElementChild.id`, &liveID), chromedptest.AttrInto(&liveDescribedBy, chromedp.AttributeValue(chromedp.ID(`f-title`), "aria-describedby")), chromedptest.EvalInto(`document.querySelector('[data-hui-choice]').nextElementSibling.textContent`, &boxMsg), chromedptest.EvalInto(`document.querySelector('[data-hui-choice]').nextElementSibling.matches('p[data-hui-field-error="live"]:not([role])')`, &boxAfterLabel), chromedptest.EvalInto(`document.querySelectorAll('[data-hui-field-error="live"][class]').length`, &classedLive))
	if reservedMsg != "must be an integer" || reservedState != "filled" || reservedNodes != 1 || invalid != "true" || describedBy != "f-estimate-error" {
		t.Fatalf("reserved node after the refused submit: message=%q state=%q nodes=%d aria-invalid=%q describedby=%q", reservedMsg, reservedState, reservedNodes, invalid, describedBy)
	}
	if liveMsg != "required" || liveID != "f-title-error" || liveDescribedBy != "f-title-error" {
		t.Fatalf("live node: message=%q id=%q describedby=%q", liveMsg, liveID, liveDescribedBy)
	}
	if boxMsg != "must be true" || !boxAfterLabel {
		t.Fatalf("checkbox error: message=%q live node after its label=%v", boxMsg, boxAfterLabel)
	}
	if classedLive != 0 {
		t.Fatalf("%d live error nodes carry a class: the module names no kit class", classedLive)
	}

	// The next submission succeeds and the errors go away: live nodes
	// are removed, the reserved node is reserved again.
	var errCount int
	var reservedText string
	chromedptest.MustDof(t, ctx, "second submit", chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`document.querySelectorAll('[data-hui-field-error="live"], [data-hui-field-error="filled"]').length === 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`document.querySelectorAll('[aria-invalid="true"]').length`, &errCount), chromedptest.EvalInto(`document.getElementById('f-estimate-error').textContent + '|' + document.getElementById('f-estimate-error').getAttribute('data-hui-field-error')`, &reservedText))
	if errCount != 0 {
		t.Fatalf("aria-invalid controls after a successful submit = %d", errCount)
	}
	if reservedText != "|" {
		t.Fatalf("reserved node after a successful submit = %q, want empty and reserved", reservedText)
	}
}

// TestDispatchRPC_RetryKeepsErrorsUntilResponse: re-submitting a refused data-cui-rpc form must not clear.
func TestDispatchRPC_RetryKeepsErrorsUntilResponse(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/rpc/save", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		n := hits.Add(1)
		if n == 2 {
			time.Sleep(250 * time.Millisecond)
		}
		if n <= 2 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"error":"validation failed","fields":{"slug":["must match pattern"]},"success":false}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>retry</title></head><body>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" novalidate>
  <div class="fui-field" data-hui-field="">
    <label for="f-slug">Slug</label>
    <input id="f-slug" name="slug" value="Bad Slug!">
    <p data-hui-field-error="" id="f-slug-error"></p>
  </div>
  <button type="submit" id="go">Validate</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var inFlightState, afterSuccess string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`document.getElementById('f-slug-error').textContent === 'must match pattern'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`document.getElementById('f').getAttribute('aria-busy') === 'true'`, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.EvalInto(`JSON.stringify({
			inv: document.getElementById('f-slug').getAttribute('aria-invalid'),
			txt: document.getElementById('f-slug-error').textContent,
		})`, &inFlightState), chromedp.Poll[chromedp.Void](`!document.getElementById('f').hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`document.getElementById('f-slug').getAttribute('aria-invalid') === null`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`document.getElementById('f-slug-error').textContent + '|' + document.getElementById('f-slug-error').getAttribute('data-hui-field-error')`, &afterSuccess))
	if want := `{"inv":"true","txt":"must match pattern"}`; inFlightState != want {
		t.Fatalf("error state while retry was in flight = %s, want %s", inFlightState, want)
	}
	if afterSuccess != "|" {
		t.Fatalf("reserved error node after 2xx = %q, want empty and reserved", afterSuccess)
	}
}

// TestDispatchRPC_FormNetworkErrorIsNotSilent: a data-cui-rpc form whose fetch fails (offline, a dropped connection).
func TestDispatchRPC_FormNetworkErrorIsNotSilent(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, formAttrs, title string
	}{
		{name: "no opt-in", title: "Request failed"},
		{name: "opt-in title", formAttrs: ` data-cui-rpc-error-toast="Save failed"`, title: "Save failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
				writeJS(w, js)
			})
			mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
				src, ok := Module(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js"))
				if !ok {
					http.NotFound(w, r)
					return
				}
				writeJS(w, src)
			})
			other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			t.Cleanup(other.Close)
			// The network-error path (see staleStep.drop).
			mux.HandleFunc("/rpc/", func(w http.ResponseWriter, r *http.Request) {
				staleStep{drop: true}.serve(w, r, other.URL)
			})
			mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
				writeHTML(w, `<!doctype html><html><head><title>net</title></head><body>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"`+tc.formAttrs+`>
  <input id="title" name="title" value="x">
  <button type="submit">Save</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)

			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var got string
			chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`f`)), chromedp.Evaluate[chromedp.Void](`(() => {
  window.__toasts = [];
  window.__results = [];
  document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));
  window.__gofastr._toastOrFallback = (o) => window.__toasts.push(o);
  document.getElementById('f').requestSubmit();
})()`), chromedp.Sleep(1500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify({toasts: window.__toasts.map(o => [o.variant, o.title]), results: window.__results})`, &got))
			want := fmt.Sprintf(`{"toasts":[["error",%q]],"results":[false]}`, tc.title)
			if got != want {
				t.Errorf("after a failed fetch:\n got %s\nwant %s", got, want)
			}
		})
	}
}

// TestDispatchRPC_FormAnsweredSaveIsNotANetworkError: the network-error toast and the failed form result belong to a.
func TestDispatchRPC_FormAnsweredSaveIsNotANetworkError(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		src, ok := Module(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/rpc/save", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK) // saved; no body
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>net</title></head><body>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">
  <input id="title" name="title" value="x"><button type="submit">Save</button>
</form><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var got string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`f`)), chromedp.Evaluate[chromedp.Void](`(() => {
  window.__toasts = []; window.__results = [];
  document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));
  window.__gofastr._toastOrFallback = (o) => window.__toasts.push(o);
  document.getElementById('f').requestSubmit();
})()`), chromedp.Sleep(1500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify({toasts: window.__toasts.map(o => [o.variant, o.title, o.body]), results: window.__results})`, &got))
	if want := `{"toasts":[],"results":[true]}`; got != want {
		t.Errorf("after a 2xx save:\n got %s\nwant %s", got, want)
	}
}

// staleStep is how the server answers one request: wait, then either refuse (400 with a field error), succeed, or fail the fetch.
type staleStep struct {
	wait      time.Duration
	refuse    bool
	drop      bool
	headFirst bool
}

func (s staleStep) serve(w http.ResponseWriter, r *http.Request, crossOrigin string) {
	if s.drop {
		// A redirect to another origin that sends no CORS headers fails the fetch with a TypeError, the network-error path.
		time.Sleep(s.wait)
		http.Redirect(w, r, crossOrigin, http.StatusTemporaryRedirect)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	status, body := http.StatusOK, `{"ok":true}`
	if s.refuse {
		status, body = http.StatusBadRequest, `{"error":"validation failed","fields":{"title":["required"]},"success":false}`
	}
	if s.headFirst {
		w.WriteHeader(status)
		w.(http.Flusher).Flush()
		time.Sleep(s.wait)
	} else {
		time.Sleep(s.wait)
		w.WriteHeader(status)
	}
	fmt.Fprint(w, body)
}

// TestDispatchRPC_StaleFormResponseDropped: a form with no data-cui-rpc-signal has no abort controller, so two quick submits race.
func TestDispatchRPC_StaleFormResponseDropped(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	ms := time.Millisecond
	for _, tc := range []staleCase{
		{name: "late refusal", first: staleStep{wait: 700 * ms, refuse: true}, gap: 100 * ms, probeAt: 1500 * ms,
			probe: `document.getElementById('title').getAttribute('aria-invalid') !== 'true'`},
		{name: "late success", first: staleStep{wait: 700 * ms}, second: staleStep{refuse: true}, gap: 100 * ms, probeAt: 1500 * ms,
			probe: `document.getElementById('title').getAttribute('aria-invalid') === 'true'`},
		// Only the newer success may tell the leave guard how the form
		// stands: a stale {ok:false} would mark it unsaved again.
		{name: "late refusal body", first: staleStep{wait: 700 * ms, refuse: true, headFirst: true}, gap: 300 * ms, probeAt: 1500 * ms,
			probe: `document.getElementById('title').getAttribute('aria-invalid') !== 'true' && window.__results.join() === 'true'`},
		{name: "late success body", first: staleStep{wait: 700 * ms, headFirst: true}, second: staleStep{refuse: true}, gap: 300 * ms,
			formAttrs: ` data-cui-rpc-reset`, probeAt: 1500 * ms,
			probe: `document.getElementById('title').value === 'kept'`},
		{name: "slow errors module", first: staleStep{wait: 200 * ms, refuse: true}, gap: 400 * ms, slow: "formerrors", probeAt: 1500 * ms,
			probe: `document.getElementById('title').getAttribute('aria-invalid') !== 'true'`},
		{name: "late network error", first: staleStep{wait: 700 * ms, drop: true}, gap: 100 * ms,
			formAttrs: ` data-cui-rpc-error-toast="Failed"`, probeAt: 1500 * ms,
			probe: `window.__toasts.length === 0`},
		// A button inside the form sends the slow request; the form's own submit supersedes it.
		{name: "button then form", first: staleStep{wait: 700 * ms, refuse: true}, probeAt: 1500 * ms,
			inner:  `<button type="button" id="chk" data-cui-rpc="/rpc/check">Check</button>`,
			script: `document.getElementById('chk').click(); setTimeout(() => f.requestSubmit(), 100);`,
			probe:  `document.getElementById('title').getAttribute('aria-invalid') !== 'true' && !document.getElementById('chk').disabled && !document.getElementById('chk').hasAttribute('aria-busy')`},
		// A signal listener dispatches the form again, synchronously, as the first answer lands (a submit through the bridge.
		{name: "listener resubmits", second: staleStep{wait: 1000 * ms}, probeAt: 500 * ms,
			formAttrs: ` data-cui-rpc-signal="saved" data-cui-rpc-reset`,
			script: `let again = true;
  window.__gofastr._signals.saved = {value: undefined, listeners: [() => {
    if (!again) return;
    again = false;
    document.getElementById('title').value = 'kept';
    window.__gofastr.dispatchRPC(f, null, {confirmed: true});
  }]};
  f.requestSubmit();`,
			probe: `document.getElementById('title').value === 'kept'`},
		// The first save succeeds and queues its result dialog behind a
		// slow widgets module; a newer refusal lands before it loads.
		{name: "slow widgets module", first: staleStep{wait: 200 * ms}, second: staleStep{refuse: true}, slow: "widgets",
			formAttrs: ` data-cui-rpc-open="result"`, probeAt: 1500 * ms,
			script: `window.__opened = [];
  let ow;
  Object.defineProperty(window.__gofastr, 'openWidget', {configurable: true,
    get: () => ow, set: (fn) => { ow = (n, o) => { window.__opened.push(n); return fn(n, o); }; }});
  f.requestSubmit();
  setTimeout(() => f.requestSubmit(), 400);`,
			probe: `window.__opened.length === 0`},
		{name: "busy until newer", first: staleStep{wait: 300 * ms}, second: staleStep{wait: 1200 * ms}, gap: 100 * ms, probeAt: 700 * ms,
			probe: `document.getElementById('f').getAttribute('aria-busy') === 'true'`},
		// Toast rendering is awaited before navigation. A newer submit
		// during that await must also suppress the older navigation.
		{name: "superseded during toast", second: staleStep{refuse: true}, probeAt: 1500 * ms,
			formAttrs: ` data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/saved"`,
			script: `window.__navigations = [];
  window.__toastReleased = false;
  window.__gofastr.navigate = (path) => window.__navigations.push(path);
  window.__gofastr._toastOrFallback = () => window.__gofastr.dispatchRPC(f, null, {confirmed: true})
    .then(() => { window.__toastReleased = true; });
  f.requestSubmit();`,
			probe: `window.__toastReleased && window.__results.join() === 'true,false' && window.__navigations.length === 0`},
	} {
		t.Run(tc.name, func(t *testing.T) { runStaleCase(t, js, tc) })
	}
}

const staleSlowModule = 600 * time.Millisecond

type staleCase struct {
	name string
	// first and second answer the two requests; gap is how long after
	// the first the default script sends the second.
	first, second staleStep
	gap           time.Duration
	formAttrs     string
	inner         string        // extra markup inside the form
	script        string        // replaces the two-submit sequence
	slow          string        // runtime module served after staleSlowModule
	probeAt       time.Duration // when to read the page
	probe         string        // JS expression that must be true
}

// staleCaseServer serves the case's PATCH form, answering its first RPC
// with tc.first and every later one with tc.second.
func staleCaseServer(t *testing.T, js string, tc staleCase) *httptest.Server {
	t.Helper()
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if name == tc.slow {
			time.Sleep(staleSlowModule)
		}
		writeJS(w, src)
	})
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	t.Cleanup(other.Close)
	mux.HandleFunc("/rpc/", func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			tc.first.serve(w, r, other.URL)
			return
		}
		tc.second.serve(w, r, other.URL)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>stale</title></head><body>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="PATCH"`+tc.formAttrs+`>
  <div class="fui-field" data-hui-field="" data-cui-comp="ui-form-field">
    <label class="fui-field__label" for="title">Title</label>
    <input class="fui-input" id="title" name="title" value="">
  </div>`+tc.inner+`
  <button type="submit">Save</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func runStaleCase(t *testing.T, js string, tc staleCase) {
	srv := staleCaseServer(t, js, tc)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	script := tc.script
	if script == "" {
		script = fmt.Sprintf(`f.requestSubmit();
  setTimeout(() => { document.getElementById('title').value = 'kept'; f.requestSubmit(); }, %d);`, tc.gap.Milliseconds())
	}
	submit := fmt.Sprintf(`(() => {
  window.__toasts = [];
  window.__results = [];
  document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));
  window.__gofastr._toastOrFallback = (o) => window.__toasts.push(o);
  const f = document.getElementById('f');
  %s
})()`, script)
	var ok bool
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`f`)),
		chromedp.Evaluate[chromedp.Void](submit),
		chromedp.Sleep(tc.probeAt),
		chromedptest.EvalInto(tc.probe, &ok),
	)
	if !ok {
		t.Errorf("after %v: %s is false", tc.probeAt, tc.probe)
	}
}

// TestDispatchRPC_MultiValueFormKeys pins that a data-cui-rpc form with repeated field names (checkbox group,.
func TestDispatchRPC_MultiValueFormKeys(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	var got map[string]any
	hits := 0

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/rpc/save", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		hits++
		got = m
		mu.Unlock()
		writeJSON(w, `{"ok":true}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>mv</title></head><body>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">
  <input name="single" value="x">
  <input name="constructor" value="admin">
  <input type="checkbox" name="tag" value="a" checked>
  <input type="checkbox" name="tag" value="b" checked>
  <button type="submit" id="go">Go</button>
</form>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(700*time.Millisecond))
	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("form RPC hit %d time(s), want 1", hits)
	}
	if got["single"] != "x" {
		t.Errorf("single=%v, want \"x\" (a one-shot field must stay a scalar)", got["single"])
	}
	// A field named after an Object.prototype member must stay a scalar.
	if got["constructor"] != "admin" {
		t.Errorf("constructor=%v, want \"admin\" (a field named after a prototype member must stay a scalar)", got["constructor"])
	}
	tag, _ := got["tag"].([]any)
	if len(tag) != 2 || fmt.Sprint(tag[0]) != "a" || fmt.Sprint(tag[1]) != "b" {
		t.Errorf("tag=%v, want [a b] — a repeated field must serialize as an array preserving every value (last-wins dropped all but the last)", got["tag"])
	}
}

// choiceCase drives one page.
type choiceCase struct {
	name, page string
	// missing answers one runtime module with a 404, slow delays one.
	missing, slow string
	script        string
	// want is what see noted, and sent every body the server got.
	want, sent []string
}

const choiceHelpers = `
const $ = (id) => document.getElementById(id), seen = [];
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const until = async (f) => { for (let i = 0; i < 200 && !f(); i++) await wait(25); };
const sent = (n) => fetch('/sent?n=' + n);
const inOrder = () => {
  const send = window.fetch; let n = 0, last = Promise.resolve();
  window.fetch = (url, o) => {
    if (!String(url).includes('/act')) return send(url, o);
    const at = ++n, answered = last.then(() => send(url, o));
    last = last.then(() => sent(at));
    return answered;
  };
};
const answer = async (n, st) => { await fetch('/answer?n=' + n + '&st=' + st); await wait(250); };
const asked = () => until(() => document.querySelector('body > dialog[open]'));
const reply = async (part) => { document.querySelector('body > dialog [data-cui-confirm-part="' + part + '"]').click(); await wait(250); };
const see = () => seen.push([...document.querySelectorAll('input:checked')].map((c) => c.id).join('+'));
await until(() => window.__gofastr);`

const mostRequests = 8

// heldRequests keeps every POST to /act until the page says how to answer
// it, so a case picks the order.
type heldRequests struct {
	t       *testing.T
	turn    chan int
	bodies  chan string
	arrived [mostRequests + 1]chan struct{}
	answers [mostRequests + 1]chan int
}

func holdRequests(t *testing.T) *heldRequests {
	h := &heldRequests{t: t, turn: make(chan int, 1), bodies: make(chan string, mostRequests)}
	for i := range h.answers {
		h.arrived[i], h.answers[i] = make(chan struct{}), make(chan int, 1)
	}
	h.turn <- 1
	return h
}

func (h *heldRequests) act(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	n := <-h.turn
	h.turn <- n + 1
	if n >= mostRequests {
		panic(http.ErrAbortHandler)
	}
	h.bodies <- string(body)
	close(h.arrived[n])
	switch status := <-h.answers[n]; status {
	case 0:
		h.answers[n+1] <- 0 // the browser sends a dropped POST once more
		panic(http.ErrAbortHandler)
	case http.StatusFound:
		http.Redirect(w, r, "/elsewhere", status)
	default:
		w.WriteHeader(max(status, -status))
		if status < 0 {
			_ = http.NewResponseController(w).Flush()
			<-h.answers[n]
		}
	}
}

// param is the integer in r's query under key.
func (h *heldRequests) param(r *http.Request, key string) int {
	n, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil {
		h.t.Errorf("%s: %v", r.URL, err)
	}
	return n
}

func (h *heldRequests) sent(_ http.ResponseWriter, r *http.Request) {
	n := h.param(r, "n")
	select {
	case <-h.arrived[n]:
	case <-time.After(10 * time.Second):
		h.t.Errorf("the page never sent request %d", n)
	}
}

func (h *heldRequests) answer(_ http.ResponseWriter, r *http.Request) {
	h.answers[h.param(r, "n")] <- h.param(r, "st")
}

// release answers what a failed case left waiting, so the server closes.
func (h *heldRequests) release() {
	for _, a := range h.answers {
		select {
		case a <- http.StatusNoContent:
		default:
		}
	}
}

func (h *heldRequests) all() []string {
	got := []string{}
	for len(h.bodies) > 0 {
		got = append(got, <-h.bodies)
	}
	return got
}

func (c choiceCase) serve(t *testing.T) (*httptest.Server, *heldRequests) {
	h := holdRequests(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, MustRuntimeJS())
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/act", h.act)
	mux.HandleFunc("/act/", h.act)
	mux.HandleFunc("/sent", h.sent)
	mux.HandleFunc("/answer", h.answer)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><body>%s%s<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`, confirmTemplate, c.page)
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__gofastr/runtime/" + c.missing + ".js":
			http.NotFound(w, r)
			return
		case "/__gofastr/runtime/" + c.slow + ".js":
			time.Sleep(400 * time.Millisecond)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(h.release)
	return srv, h
}

func (c choiceCase) run(t *testing.T) {
	srv, h := c.serve(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var seen []string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedptest.EvalInto(`(async () => {`+choiceHelpers+c.script+`; return seen; })()`, &seen, chromedp.EvalAwaitPromise),
	)
	if !slices.Equal(seen, c.want) {
		t.Errorf("checked: %q, want %q", seen, c.want)
	}
	if sent := h.all(); c.sent != nil && !slices.Equal(sent, c.sent) {
		t.Errorf("sent %q, want %q", sent, c.sent)
	}
}

// choices are a radio group a (rendered checked), b and c, each carrying
// data-cui-rpc and attrs, b also carrying onB.
func choices(attrs, onB string) string {
	return `<input type="radio" id="a" name="p" value="a" checked data-cui-rpc="/act"` + attrs + `>
<input type="radio" id="b" name="p" value="b" data-cui-rpc="/act"` + attrs + onB + `>
<input type="radio" id="c" name="p" value="c" data-cui-rpc="/act"` + attrs + `>`
}

func inForm(controls string) string { return `<form id="f">` + controls + `</form>` }

// saved is a form whose Save posts all of controls.
func saved(controls, attrs string) string {
	return `<form id="f" data-cui-rpc="/act/save"` + attrs + `>` + controls + `<button id="save">Save</button></form>`
}

const (
	rpcBox   = `<input type="checkbox" id="x" name="x" data-cui-rpc="/act">`
	rpcBox2  = `<input type="checkbox" id="y" name="y" data-cui-rpc="/act">`
	plainD   = `<input type="radio" id="d" name="p" value="d">`
	plainE   = `<input type="radio" id="e" name="p" value="e">`
	reset    = ` data-cui-rpc-reset`
	askAttr  = ` data-cui-confirm="Sure?"`
	onSignal = ` data-cui-rpc-signal="s"`
	// unnamed boxes post on click, and no form sends them.
	unnamed  = `<input type="checkbox" id="v" data-cui-rpc="/act">`
	unnamed2 = `<input type="checkbox" id="w" data-cui-rpc="/act">`
	plainBox = `<input type="checkbox" id="n" name="n">`
	refresh  = `<button id="k" data-cui-rpc="/act/refresh"` + onSignal + `>Refresh</button>`
	onSaved  = `$('f').addEventListener('gofastr:formresult', (e) => seen.push('saved ' + e.detail.ok)); `
	onInput  = ` data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="10"`
	onGet    = ` data-cui-rpc-method="GET"`
)

// The click is not cancelled, so nothing but the answer says whether the
// server has the choice the page shows. One it did not take goes back.
func TestRefusedCheckableRPCGoesBack(t *testing.T) {
	chromedptest.Parallel(t)
	const island = `<div id="island">`
	swap := `$('island').innerHTML = $('island').innerHTML;`
	for _, tc := range []choiceCase{
		{name: "checkbox accepted", page: rpcBox, script: `$('x').click(); await answer(1, 200); see()`, want: []string{"x"}},
		{name: "checkbox refused", page: rpcBox, script: `$('x').click(); await answer(1, 403); see()`, want: []string{""}},
		{name: "checkbox refused in a form", page: inForm(rpcBox), script: `$('x').click(); await answer(1, 422); see()`, want: []string{""}},
		{name: "checkbox unanswered", page: rpcBox, script: `$('x').click(); await answer(1, 0); see()`, want: []string{""}},
		{name: "checkbox off refused after on", page: rpcBox,
			script: `$('x').click(); await answer(1, 200); $('x').click(); await answer(2, 500); see()`, want: []string{"x"}},
		{name: "checkbox refused twice", page: inForm(rpcBox),
			script: `$('x').click(); await sent(1); $('x').click(); await sent(2); $('f').addEventListener('change', () => seen.push('changed')); await answer(2, 429); see(); await answer(1, 422); see()`,
			want:   []string{"changed", "x", "changed", ""}},
		{name: "checkbox a script set before the first click", page: rpcBox,
			script: `$('x').checked = true; $('x').click(); await answer(1, 422); see()`, want: []string{"x"}},
		{name: "checkbox whose click an older boot cancelled", page: rpcBox,
			script: `$('x').addEventListener('click', (e) => { e.preventDefault(); e.stopPropagation(); window.__gofastr._rpc(e.target); });
$('x').click(); await answer(1, 422); see(); $('x').click(); await answer(2, 422); see()`, want: []string{"", ""}, sent: []string{"", ""}},
		{name: "checkbox off refused while on waits", page: inForm(rpcBox),
			script: `$('x').click(); await sent(1); $('x').click(); await sent(2); await answer(2, 429); see(); await answer(1, 200); see()`,
			want:   []string{"x", "x"}},
		{name: "checkbox a signal moved since", page: `<input type="checkbox" id="x" data-cui-rpc="/act" data-cui-signal="on" data-cui-signal-mode="attr" data-cui-signal-attr="checked">`,
			script: `$('x').click(); await answer(1, 200); window.__gofastr.setSignal('on', false); $('x').click(); await answer(2, 422); see()`,
			want:   []string{""}},
		{name: "radio refused", page: inForm(choices("", "")), script: `$('b').click(); await answer(1, 422); see()`, want: []string{"a"}},
		{name: "radio redirected", page: inForm(choices("", "")), script: `$('b').click(); await answer(1, 302); see()`, want: []string{"a"}},
		{name: "radio refused after another", page: choices("", ""),
			script: `$('b').click(); await answer(1, 200); $('c').click(); await answer(2, 500); see()`, want: []string{"b"}},
		{name: "radio refused after a newer choice", page: inForm(choices("", "")),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); await answer(1, 422); see(); await answer(2, 422); see()`,
			want:   []string{"c", "a"}},
		{name: "radio refused while an older one waits", page: inForm(choices("", "")),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); await answer(2, 422); see(); await answer(1, 200); see()`,
			want:   []string{"b", "b"}},
		{name: "radios accepted out of order", page: inForm(choices("", "")),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); await answer(2, 200); await answer(1, 200); $('a').click(); await answer(3, 422); see()`,
			want:   []string{"c"}},
		{name: "radio refused after a newer one was accepted", page: inForm(choices("", "")),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); await answer(2, 200); $('a').click(); await sent(3); await answer(3, 422); see()`,
			want:   []string{"c"}},
		{name: "radio refused beside another group", page: inForm(choices("", "") + `<input type="radio" id="q" name="q">`),
			script: `$('q').click(); $('b').click(); await answer(1, 422); see()`, want: []string{"a+q"}},
		{name: "radio refused beside a checkbox of the same name", page: inForm(choices("", "") + `<input type="checkbox" id="q" name="p">`),
			script: `$('q').click(); $('b').click(); await answer(1, 422); see()`, want: []string{"a+q"}},
		{name: "radio refused outside a form of the same name", page: choices("", "") + inForm(plainD),
			script: `$('d').click(); $('b').click(); await answer(1, 422); see()`, want: []string{"a+d"}},
		{name: "radio accepted outside a form of the same name",
			page:   choices("", "") + inForm(`<input type="radio" id="f1" name="p" checked><input type="radio" id="f2" name="p" data-cui-rpc="/act">`+plainD),
			script: `$('d').click(); $('b').click(); await answer(1, 200); $('f2').click(); await answer(2, 422); see()`, want: []string{"b+f1"}},
		{name: "radios of the same name in other forms",
			page: `<form id="g"><input type="radio" id="g1" name="p" checked><input type="radio" id="g2" name="p"></form>
<input type="radio" id="h1" name="p" checked><input type="radio" id="h2" name="p">` + inForm(choices("", "")),
			script: `$('g2').click(); $('h2').click(); $('b').click(); await answer(1, 422); see()`, want: []string{"g2+h2+a"}},
		{name: "radio refused after a choice that sends nothing", page: inForm(choices("", "") + plainD),
			script: `$('b').click(); await sent(1); $('d').click(); await answer(1, 422); see()`, want: []string{"d"}},
		{name: "island swapped before a refusal", page: island + choices("", "") + `</div>`,
			script: `$('b').click(); await sent(1); ` + swap + `$('c').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"c", "c"}},
		{name: "island swapped before rpc.js arrives", page: island + choices("", "") + `</div>`, slow: "rpc",
			script: `$('b').click(); ` + swap + `await answer(1, 200); $('c').click(); await answer(2, 422); see()`, want: []string{"a"}},
		{name: "island swapped before an answer", page: island + choices("", "") + `</div>`,
			script: `$('b').click(); await sent(1); ` + swap + `await answer(1, 200); see(); $('c').click(); await answer(2, 422); see()`,
			want:   []string{"a", "a"}},
		{name: "checkboxes sharing a signal", page: strings.ReplaceAll(inForm(rpcBox+rpcBox2), `="/act"`, `="/act" data-cui-rpc-signal="s"`),
			script: `$('x').click(); await sent(1); $('y').click(); await sent(2); await wait(250); see(); await answer(2, 500); see()`,
			want:   []string{"x+y", ""}},
		{name: "radios sharing a signal", page: inForm(choices(` data-cui-rpc-signal="s"`, "")),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); await answer(2, 422); see()`, want: []string{"b"}},
		{name: "another button on the signal", page: `<input type="checkbox" id="x" data-cui-rpc="/act" data-cui-rpc-signal="s"><button id="k" data-cui-rpc="/act/refresh" data-cui-rpc-signal="s">Refresh</button>`,
			script: `$('x').click(); await sent(1); $('k').click(); await sent(2); await answer(2, 500); see()`, want: []string{"x"}},
		{name: "radios without a name", page: strings.ReplaceAll(choices("", "")+plainD, ` name="p"`, ""),
			script: `$('d').click(); $('b').click(); await answer(1, 422); see()`, want: []string{"a+d"}},
		{name: "options swapped beside the refused one", page: inForm(`<input type="radio" id="a" name="p" checked data-cui-rpc="/act"><div id="island">` + plainD + `<input type="radio" id="c" name="p" data-cui-rpc="/act"></div>`),
			script: `$('c').click(); await answer(1, 200); $('island').innerHTML = '<input type="radio" id="c" name="p" checked data-cui-rpc="/act">'; $('a').click(); await answer(2, 422); see()`,
			want:   []string{"c"}},
		{name: "a newer choice beside swapped options", page: inForm(plainD + `<input type="radio" id="a" name="p" checked>` + island + `<input type="radio" id="b" name="p" data-cui-rpc="/act"></div>`),
			script: `$('b').click(); await sent(1); ` + swap + `$('d').click(); await answer(1, 422); see()`, want: []string{"d"}},
		{name: "refused before a newer one on its signal", page: inForm(choices(` data-cui-rpc-signal="s"`, "")),
			script: `$('b').click(); await answer(1, -422); $('c').click(); await answer(2, 422); see()`, want: []string{"a"}},
		{name: "input trigger keeps a refused choice", page: inForm(choices(onInput, "")),
			script: `$('b').click(); await sent(1); await answer(1, 422); see()`, want: []string{"b"}},
		{name: "a sibling posting the same form elsewhere", page: inForm(rpcBox + strings.Replace(rpcBox2, "/act", "/act/y", 1)),
			script: `$('x').click(); await sent(1); $('y').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"y", "y"}},
		{name: "a sibling posting the same form there", page: inForm(rpcBox + rpcBox2),
			script: `$('x').click(); await sent(1); $('y').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"x+y", "x+y"}},
		{name: "a sibling carrying a choice that sends nothing", page: inForm(choices("", "") + plainD + rpcBox),
			script: `$('d').click(); $('x').click(); await answer(1, 200); $('c').click(); await answer(2, 422); see()`, want: []string{"d+x"}},
		{name: "a sibling carrying a choice refused on its own", page: saved(choices("", "")+plainD+rpcBox, ""),
			script: `$('d').click(); $('save').click(); await answer(1, 200); $('c').click(); await sent(2); $('x').click(); await answer(2, 422); await answer(3, 200); $('b').click(); await answer(4, 422); see()`,
			want:   []string{"c+x"}},
		{name: "a sibling filtering by the same form", page: strings.ReplaceAll(inForm(rpcBox+rpcBox2), `="/act"`, `="/act"`+onGet),
			script: `$('x').click(); await sent(1); $('y').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"x+y", "x+y"}},
		{name: "a sibling sending a body of its own", page: inForm(rpcBox + strings.Replace(rpcBox2, `="/act"`, `="/act" data-cui-rpc-body='{"y":1}'`, 1)),
			script: `$('x').click(); await sent(1); $('y').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"y", "y"}},
		{name: "a save sent since, then another control", page: saved(rpcBox+rpcBox2, ""),
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); $('y').click(); await sent(3); await answer(3, 422); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"x", "x"}},
		{name: "a refused save", page: saved(choices("", ""), ""),
			script: `$('b').click(); await sent(1); $('save').click(); await sent(2); await answer(1, 422); see(); await answer(2, 422); see(); $('c').click(); await answer(3, 422); see()`,
			want:   []string{"b", "a", "a"}},
		{name: "two choices and the save that carried the last, all refused", page: saved(choices("", ""), ""),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); $('save').click(); await sent(3); await answer(2, 422); await answer(1, 422); see(); await answer(3, 422); see()`,
			want:   []string{"c", "a"}},
		{name: "a choice undone after the save that carried it, all refused", page: saved(rpcBox, ""),
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); $('x').click(); await answer(1, 422); await answer(3, 422); see(); await answer(2, 422); see()`,
			want:   []string{"x", ""}},
		{name: "a save without the refused control's name", page: saved(`<input type="checkbox" id="x" data-cui-rpc="/act" data-cui-rpc-signal="s">`, ""),
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200)`, want: []string{""}},
		{name: "a save without the refused control, disabled", page: saved(rpcBox, ""),
			script: `$('x').click(); await sent(1); $('x').disabled = true; $('save').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200)`,
			want:   []string{""}, sent: []string{`{"x":"on"}`, `{}`}},
		{name: "a plain form's save answered with a redirect", page: `<form id="f" data-cui-spa method="post" action="/act/save">` + rpcBox + `<input id="t" name="t"><button id="save">Save</button></form>`,
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); $('t').value = 'more'; await answer(1, 422); await answer(2, 302); see()`, want: []string{"x"}},
		{name: "a save sent before rpc.js arrives", page: saved(choices("", "")+plainD+plainE, ""), slow: "rpc",
			script: `$('d').click(); $('save').click(); $('e').click(); await answer(1, 200); $('c').click(); await answer(2, 422); see()`,
			want:   []string{"d"}, sent: []string{`{"p":"d"}`, `{"p":"c"}`}},
		{name: "a refused save leaves fields it alone sent", page: saved(`<input type="checkbox" id="x" name="x">`, ""),
			script: `$('x').click(); $('save').click(); await answer(1, 422); see()`, want: []string{"x"}},
		{name: "a refused save after one that carried the choice", page: saved(rpcBox, ""),
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); await answer(1, 422); await answer(2, 200); $('f').reset(); $('save').click(); await answer(3, 422); see()`,
			want:   []string{""}},
		{name: "a refused save after a choice that stayed", page: saved(rpcBox, ""),
			script: `$('f').addEventListener('change', (e) => e.isTrusted || seen.push('moved'));
$('x').click(); await sent(1); $('x').click(); await sent(2); await answer(1, 422); await answer(2, 422); see(); $('x').checked = true; $('save').click(); await answer(3, 422); see()`,
			want: []string{"", "x"}},
		{name: "a choice only a save sent", page: saved(choices("", "")+plainD, ""),
			script: `$('d').click(); $('save').click(); await answer(1, 200); $('c').click(); await answer(2, 422); see()`, want: []string{"d"}},
		{name: "a search sent since", page: `<form id="f" data-cui-rpc="/act/find"` + onGet + onInput + `>` + rpcBox + `</form>`,
			script: `$('x').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`, want: []string{"", ""}},
		{name: "a save sent since carries the choice", page: saved(rpcBox, ""),
			script: `$('f').addEventListener('gofastr:formresult', (e) => seen.push('saved ' + e.detail.ok));
$('x').click(); await sent(1); $('save').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want: []string{"x", "saved true", "x"}},
		{name: "a queued save carries the choice", page: saved(rpcBox, ""),
			script: `$('save').click(); await sent(1); $('x').click(); await sent(2); $('save').click(); await wait(100); await answer(2, 422); see(); await answer(1, 200); await sent(3); await answer(3, 200); see()`,
			want:   []string{"x", "x"}, sent: []string{`{}`, `{"x":"on"}`, `{"x":"on"}`}},
		{name: "a queued save with a body of its own", page: saved(rpcBox, ` data-cui-rpc-body='{"v":1}'`),
			script: `$('save').click(); await sent(1); $('x').click(); await sent(2); $('f').setAttribute('data-cui-rpc-body', '{"v":2}'); $('save').click(); await wait(100); await answer(2, 422); see(); await answer(1, 200); await answer(3, 200)`,
			want:   []string{""}, sent: []string{`{"v":1}`, `{"x":"on"}`, `{"v":2}`}},
		{name: "a queued save dropped since", page: saved(rpcBox, ""),
			script: `$('save').click(); await sent(1); $('x').click(); await sent(2); $('save').click(); await wait(100); await answer(2, 422); see(); $('x').click(); await sent(3); $('save').click(); await wait(100); await answer(3, 422); see(); await answer(1, 200)`,
			want:   []string{"x", ""}, sent: []string{`{}`, `{"x":"on"}`, `{}`}},
		{name: "a queued save dropped with its page", page: saved(rpcBox, ""),
			script: `$('save').click(); await sent(1); $('x').click(); await sent(2); $('save').click(); await wait(100); window.__gofastr._navShown++; await answer(1, 200); await answer(2, 422); see()`,
			want:   []string{""}, sent: []string{`{}`, `{"x":"on"}`}},
		{name: "a save that resets the form starts over", page: saved(choices("", ""), reset),
			script: `$('b').click(); await answer(1, 200); $('save').click(); await answer(2, 200); see(); $('c').click(); await answer(3, 422); see()`,
			want:   []string{"a", "a"}},
		{name: "a save that resets the form, then an older acceptance", page: saved(choices("", ""), reset),
			script: `$('b').click(); await sent(1); $('save').click(); await sent(2); await answer(2, 200); see(); await answer(1, 200); $('c').click(); await answer(3, 422); see()`,
			want:   []string{"a", "a"}},
		{name: "a refusal after a save that reset the form, an older request out", page: saved(choices("", ""), reset),
			script: `$('b').click(); await sent(1); $('save').click(); await sent(2); await answer(2, 200); $('c').click(); await answer(3, 422); see()`,
			want:   []string{"a"}},
		{name: "a save that resets the form, then an older refusal", page: saved(choices("", ""), reset),
			script: `$('b').click(); await sent(1); $('save').click(); await sent(2); await answer(2, 200); $('b').click(); await sent(3); await answer(1, 422); see(); await answer(3, 200); see()`,
			want:   []string{"b", "b"}},
		{name: "put back while a save that does not send it is out", page: saved(unnamed+unnamed2, reset),
			script: onSaved + `$('w').checked = true; $('v').click(); await sent(1); $('save').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"w", "saved true", ""}},
		{name: "put back while a button's request is out", page: inForm(rpcBox + `<button type="button" id="k" data-cui-rpc="/act/publish">Publish</button>`),
			script: onSaved + `$('x').click(); await sent(1); $('k').click(); await sent(2); await answer(1, 422); await answer(2, 200); see()`,
			want:   []string{"saved true", ""}},
		{name: "put back while a queued save waits", page: saved(unnamed+plainBox, reset),
			script: `$('save').click(); await sent(1); $('v').click(); await sent(2); $('n').click(); $('save').click(); await wait(100); await answer(2, 422); see(); await answer(1, 200); await sent(3); await answer(3, 200); see()`,
			want:   []string{"n", ""}, sent: []string{`{}`, `{}`, `{"n":"on"}`}},
		{name: "put back while a save's body arrives", page: saved(unnamed+unnamed2, reset),
			script: onSaved + `$('w').checked = true; $('v').click(); await sent(1); $('save').click(); await sent(2); await answer(2, -200); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"saved true", "w", ""}},
		{name: "a save replaced on its signal", page: saved(rpcBox, onSignal) + refresh,
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); $('k').click(); await sent(3); await answer(1, 422); see()`,
			want:   []string{"x"}},
		{name: "bound to its own signal", page: inForm(`<input type="checkbox" id="x" name="x" data-cui-rpc="/act"` + onSignal + ` data-cui-signal="s" data-cui-signal-mode="attr" data-cui-signal-attr="checked">`),
			script: `$('x').click(); await answer(1, 422); see(); $('x').click(); await answer(2, 302); see()`,
			want:   []string{"", ""}},
		{name: "radios clicked around a save before rpc.js", page: saved(choices("", ""), ""), slow: "rpc",
			script: `inOrder(); $('b').click(); $('save').click(); $('c').click(); await sent(2); await answer(2, 422); see(); await answer(1, 422); see()`,
			want:   []string{"b", "a"}, sent: []string{`{"p":"b"}`, `{"p":"c"}`}},
		{name: "a checkbox clicked around a save before rpc.js", page: saved(rpcBox, ""), slow: "rpc",
			script: `inOrder(); $('x').click(); $('save').click(); $('x').click(); await sent(3); await answer(1, 422); await answer(3, 422); see(); await answer(2, 422); see()`,
			want:   []string{"x", ""}, sent: []string{`{}`, `{"x":"on"}`, `{}`}},
		{name: "radio disabled before a save, then refused", page: saved(choices("", ""), ""),
			script: `$('b').click(); await sent(1); $('b').disabled = true; $('save').click(); await answer(1, 422); see(); await answer(2, 204); see()`,
			want:   []string{"a", "a"}, sent: []string{`{"p":"b"}`, `{}`}},
		{name: "radio disabled before a save, then accepted", page: saved(choices("", ""), ""),
			script: `$('b').click(); await sent(1); $('b').disabled = true; $('save').click(); await answer(2, 204); await answer(1, 204); $('c').click(); await answer(3, 422); see()`,
			want:   []string{"b"}},
		{name: "input and change events follow", page: inForm(choices("", "")),
			script: `$('b').click(); for (const t of ['input', 'change']) $('f').addEventListener(t, (e) => seen.push(t + ' ' + e.target.id)); await answer(1, 422)`,
			want:   []string{"input a", "change a"}},
		{name: "no rpc.js", missing: "rpc",
			page:   inForm(choices("", "")) + `<form><input type="radio" id="g1" name="p" checked><input type="radio" id="g2" name="p"></form><input type="checkbox" id="x" data-cui-rpc="/act">`,
			script: `document.body.addEventListener('change', (e) => e.isTrusted || seen.push('changed ' + e.target.id)); $('g2').checked = true; $('b').click(); $('x').click(); await wait(600); see()`,
			want:   []string{"changed b", "changed x", "a+g2"}},
		{name: "no rpc.js, beside a checkbox of the same name and another group", missing: "rpc",
			page:   inForm(choices("", "") + `<input type="checkbox" id="q" name="p"><input type="radio" id="g1" name="g" checked><input type="radio" id="g2" name="g">`),
			script: `$('q').click(); $('g2').click(); $('b').click(); await wait(600); see()`, want: []string{"a+q+g2"}},
		{name: "no rpc.js, radios with an empty name", missing: "rpc",
			page:   inForm(`<input type="radio" id="u" name="" data-cui-rpc="/act"><input type="radio" id="v" name="">`),
			script: `$('v').click(); $('u').click(); await wait(600); see()`, want: []string{"v"}},
		{name: "no rpc.js, clicks since", missing: "rpc",
			page:   inForm(choices("", "")+plainD) + rpcBox + rpcBox2 + `<input type="radio" id="u" data-cui-rpc="/act">`,
			script: `$('b').click(); $('d').click(); $('x').checked = true; $('x').click(); $('y').click(); $('y').click(); $('u').click(); await wait(600); see()`,
			want:   []string{"d+x"}},
		{name: "no rpc.js, radios swapped in since", missing: "rpc",
			page:   `<div id="page">` + choices("", "") + `</div>`,
			script: "$('b').click(); $('page').innerHTML = `" + choices("", "") + plainD + "`; $('d').click(); await wait(600); see()",
			want:   []string{"d"}},
		{name: "no rpc.js, an unnamed radio rendered checked", missing: "rpc", page: `<input type="radio" id="u" data-cui-rpc="/act" checked>`,
			script: `$('u').click(); await wait(600); see()`, want: []string{"u"}},
		{name: "no rpc.js, then the browser's own submit", missing: "rpc",
			page: `<form id="f" method="post" action="/act" data-cui-spa>` + rpcBox + `<button id="save">Save</button></form>`,
			script: `$('f').addEventListener('submit', (e) => { if ($('f')._cuiNativeSubmit) { e.preventDefault(); seen.push('sent x ' + new FormData($('f')).get('x')); } });
$('x').click(); $('save').click(); await wait(600); see()`,
			want: []string{"sent x on", ""}},
		{name: "a button without rpc.js", missing: "rpc",
			page:   inForm(`<input type="radio" id="a" name="p" checked><input type="radio" id="b" name="p"><button type="button" id="k" name="p" data-cui-rpc="/act">Check</button>`),
			script: `$('b').click(); $('f').addEventListener('change', see); $('k').click(); await wait(600); see()`, want: []string{"b"}},
	} {
		t.Run(tc.name, tc.run)
	}
}

// A checkbox or radio behind data-cui-confirm sends its new value once the question is accepted.
func TestConfirmedCheckableRPC(t *testing.T) {
	chromedptest.Parallel(t)
	askBox := `<input type="checkbox" id="x" name="x" data-cui-rpc="/act"` + askAttr
	for _, tc := range []choiceCase{
		{name: "checkbox accepted", page: inForm(askBox + `>`),
			script: `$('x').click(); await asked(); await reply('accept'); await answer(1, 204); see()`, want: []string{"x"}, sent: []string{`{"x":"on"}`}},
		{name: "radio accepted, then refused", page: inForm(choices("", askAttr)),
			script: `$('b').click(); await asked(); await reply('accept'); await answer(1, 422); see()`, want: []string{"a"}, sent: []string{`{"p":"b"}`}},
		{name: "checkbox accepted on input", page: inForm(askBox + onInput + `>`),
			script: `$('x').click(); await asked(); await reply('accept'); await answer(1, 204); see()`, want: []string{"x"}, sent: []string{`{"x":"on"}`}},
		{name: "checkbox declined", page: inForm(askBox + `>`),
			script: `$('x').click(); await asked(); await reply('cancel'); see()`, want: []string{""}, sent: []string{}},
		{name: "checkbox declined on input", page: inForm(askBox + onInput + `>`),
			script: `$('x').click(); await asked(); await reply('cancel'); see()`, want: []string{"x"}, sent: []string{}},
		{name: "checkbox clicked twice", page: inForm(askBox + `>`), slow: "confirm",
			script: `$('x').click(); await wait(100); $('x').click(); await asked(); see(); await reply('accept'); await answer(1, 204); see()`,
			want:   []string{"x", "x"}, sent: []string{`{"x":"on"}`}},
		{name: "declined after a save carried it", page: saved(askBox+`>`, ""), slow: "confirm",
			script: `$('f').addEventListener('gofastr:formresult', (e) => seen.push('saved ' + e.detail.ok));
$('x').click(); await wait(100); $('save').click(); await asked(); await reply('cancel'); see(); await answer(1, 200); see()`,
			want: []string{"x", "saved true", "x"}, sent: []string{`{"x":"on"}`}},
		{name: "declined while a button's request is out", page: inForm(askBox + `><button type="button" id="k" data-cui-rpc="/act/publish">Publish</button>`), slow: "confirm",
			script: onSaved + `$('x').click(); await wait(100); $('k').click(); await sent(1); await asked(); await reply('cancel'); see(); await answer(1, 200)`,
			want:   []string{"", "saved true"}},
		{name: "radio accepted", page: inForm(choices("", askAttr)),
			script: `$('b').click(); await asked(); await reply('accept'); await answer(1, 204); see()`, want: []string{"b"}, sent: []string{`{"p":"b"}`}},
		{name: "radio declined", page: inForm(choices("", askAttr)),
			script: `$('b').click(); await asked(); await reply('cancel'); see()`, want: []string{"a"}, sent: []string{}},
		{name: "radio clicked twice", page: inForm(choices("", askAttr)), slow: "confirm",
			script: `$('b').click(); await wait(100); $('b').click(); await asked(); see(); await reply('accept'); await answer(1, 204); see()`,
			want:   []string{"b", "b"}, sent: []string{`{"p":"b"}`}},
		{name: "two radios that both ask", page: inForm(choices(askAttr, "")), slow: "confirm",
			script: `$('b').click(); await wait(100); $('c').click(); await asked(); see(); await reply('accept'); await answer(1, 204); see()`,
			want:   []string{"b", "b"}, sent: []string{`{"p":"b"}`}},
		{name: "declined after another radio was sent", page: inForm(choices("", askAttr)), slow: "confirm",
			script: `$('b').click(); await wait(100); $('c').click(); await asked(); await sent(1); await reply('cancel'); see(); await answer(1, 204); see()`,
			want:   []string{"c", "c"}, sent: []string{`{"p":"c"}`}},
		{name: "accepted after another radio was sent", page: inForm(choices("", askAttr)), slow: "confirm",
			script: `$('f').addEventListener('change', (e) => e.isTrusted || seen.push('moved ' + e.target.id));
$('b').click(); await wait(100); $('c').click(); await asked(); await sent(1); await reply('accept'); await sent(2); see(); await answer(1, 204); await answer(2, 422); see()`,
			want: []string{"moved b", "b", "moved c", "c"}, sent: []string{`{"p":"c"}`, `{"p":"b"}`}},
		{name: "refused after an accepted question", page: inForm(choices("", askAttr)), slow: "confirm",
			script: `$('b').click(); await wait(100); $('c').click(); await asked(); await answer(1, 204); await reply('accept'); await answer(2, 204); $('a').click(); await answer(3, 422); see()`,
			want:   []string{"b"}},
		{name: "a button without confirm.js", page: `<button id="k" data-cui-rpc="/act"` + askAttr + `>Go</button>`, missing: "confirm",
			script: `console.warn = (m) => seen.push(m); $('k').click(); await wait(600)`, want: []string{"[gofastr] RPC module unavailable"}, sent: []string{}},
		{name: "no confirm.js", page: inForm(choices("", "") + askBox + `>`), missing: "confirm",
			script: `$('b').click(); await answer(1, 204); $('c').setAttribute('data-cui-confirm', 'Sure?'); $('c').click(); $('x').click(); await wait(600); see()`,
			want:   []string{"b"}, sent: []string{`{"p":"b"}`}},
	} {
		t.Run(tc.name, tc.run)
	}
}

// Clicks, saves and answers in random orders end on what the server last accepted: the newest accepted request that.
func TestCheckableRPCInAnyOrder(t *testing.T) {
	chromedptest.Parallel(t)
	choiceCase{page: `<div id="page"></div>`, script: `
const NS = window.__gofastr, out = [], turn = async () => { for (let i = 0; i < 9; i++) await new Promise((r) => { const c = new MessageChannel(); c.port1.onmessage = r; c.port2.postMessage(0); }); };
for (const m of ['rpc', 'confirm', 'formerrors']) await NS.loadModule(m);
let seed = 7, question, sentSoFar;
const rnd = (n) => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return (seed >> 8) % n; };
NS.fetch = (url, o) => new Promise((done, drop) => out.push({ n: ++sentSoFar, url, body: JSON.parse(o.body), done, drop }));
NS.ask = () => new Promise((done) => { question = done; });
const radio = (id, more) => '<input type="radio" id="' + id + '" name="p" value="' + id + '" data-cui-rpc="/act" ' + more + '>';
for (let trial = 0; trial < 400 && !seen.length; trial++) {
  $('page').innerHTML = '<form id="f" data-cui-rpc="/act/save" data-cui-rpc-method="PUT">' + radio('a', 'checked') + radio('b', trial % 2 ? 'data-cui-confirm="Sure?"' : '') + radio('c', '') +
    '<input type="checkbox" id="x" name="x" data-cui-rpc="/act"><input type="checkbox" id="y" name="y" data-cui-rpc="/act/y"></form>';
  const log = [], accepted = [];
  sentSoFar = 0;
  const answered = async () => {
    if (question) { const yes = !!rnd(2), q = question; question = null; log.push(yes ? 'yes' : 'no'); q(yes); return turn(); }
    const [r] = out.splice(rnd(out.length), 1), ok = rnd(5) < 2;
    log.push('request ' + r.n + (ok ? ' accepted' : ' refused'));
    if (ok) accepted.push(r);
    rnd(4) || ok ? r.done(new Response('{}', { status: ok ? 200 : 422 })) : r.drop(new TypeError('dropped'));
    await turn();
  };
  const one = () => $('f').querySelectorAll('[type=radio]:checked').length === 1 || seen.push('not one radio checked after ' + log.join(', '));
  for (let i = 4 + rnd(9); i > 0; i--) {
    const k = rnd(10);
    if (k > 6) { if (question || out.length) await answered(); }
    else if (k > 5) { log.push('save'); $('f').requestSubmit(); }
    else if (!question) { log.push('abcxxy'[k]); $('abcxxy'[k]).click(); }
    await turn(); one();
  }
  while (question || out.length) { await answered(); one(); }
  const last = (path) => accepted.filter((r) => r.url === path || r.url === '/act/save').sort((r, s) => s.n - r.n)[0]?.body;
  const want = [(last('/act') || { p: 'a' }).p, last('/act')?.x ? 'x' : '', last('/act/y')?.y ? 'y' : ''].filter(Boolean).join('+');
  const got = [...$('f').querySelectorAll('input:checked')].map((c) => c.id).join('+');
  if (got !== want) seen.push('shows ' + got + ', the server has ' + want + ' after ' + log.join(', '));
}`}.run(t)
}

// TestRPCAddressFollowsWhatThePageShows: the address of an RPC's answer names what that answer shows, so it is.
func TestRPCAddressFollowsWhatThePageShows(t *testing.T) {
	chromedptest.Parallel(t)
	page := `<!doctype html><html><head><title>rpc address</title></head><body>
<p id="is" data-cui-signal="is">one</p>
<button id="go" data-cui-rpc="/api/two" data-cui-rpc-signal="is">Go</button>
<button id="cut" data-cui-rpc="/api/cut" data-cui-rpc-signal="is" data-cui-rpc-error-toast="Cut off.">Cut</button>
` + toastStackHTML() + `
<script src="/__gofastr/runtime.js"></script>
</body></html>`
	url := startPollServer(t, page, map[string]http.HandlerFunc{
		"/api/two": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Push-State", "/?at=two")
			fmt.Fprint(w, "two")
		},
		"/api/cut": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Push-State", "/?at=cut")
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, "half")
		},
	})
	for name, tc := range map[string]struct{ first, press, want string }{
		"written":        {``, "go", "two /?at=two ?at=two"},
		"ignored":        {`history.pushState = () => {}`, "go", "two / Could not change the address: a reload shows an earlier state."},
		"refused":        {`history.pushState = () => { throw new DOMException('too many', 'SecurityError'); }`, "go", "two / Could not change the address: a reload shows an earlier state."},
		"half an answer": {``, "cut", "Request failed (?) — Network error: please try again / Cut off."},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var got string
			const shows = `[document.getElementById('is').textContent, location.pathname + location.search, ...(window.__set ? [window.__set] : []), ...[...document.querySelectorAll('[data-hui-toast-id]')].map((el) => el.querySelector('[data-hui-toast-title]')?.textContent ?? el.textContent)].join(' ')`
			chromedptest.MustDo(t, ctx, chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(tc.press)), chromedp.Evaluate[chromedp.Void](tc.first+`; window.__shows = () => `+shows+`;
					const set = window.__gofastr.setSignal;
					window.__gofastr.setSignal = (name, value) => { if (name === 'is') window.__set ??= location.search; return set.call(window.__gofastr, name, value); }`), chromedp.Click(chromedp.ID(tc.press)), chromedp.Poll[chromedp.Void](`document.getElementById('is').textContent !== 'one' && !document.querySelector('[aria-busy]')`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`window.__shows()`, &got))
			if got != tc.want {
				t.Errorf("the page shows %q, want %q", got, tc.want)
			}
		})
	}
}

// held answers /held in the page, with its head at once or when gate.head is
// called, and the end of its body when gate.end is.
const held = `
	window.gate = {};
	const real = window.__gofastr.fetch;
	const answer = () => new Response(new ReadableStream({ start: (body) => {
		gate.end = () => { body.enqueue(new TextEncoder().encode('done')); body.close(); };
	} }), { headers: { 'Content-Type': 'text/html', 'X-Gofastr-Push-State': '?at=held' } });
	window.__gofastr.fetch = (url, how) => !String(url).includes('/held') ? real.call(window.__gofastr, url, how)
		: window.late ? new Promise((then) => { gate.head = () => then(answer()); }) : Promise.resolve(answer());
	window.press = (beside) => {
		const button = document.createElement('button');
		button.setAttribute('data-cui-rpc', '/held');
		document.getElementById(beside).after(button);
		return window.__gofastr.loadModule('rpc').then(() => button.click());
	};`

// TestRPCAddressStaysWithTheReader: an answer that ends when the reader is on the way to another page, or has opened.
func TestRPCAddressStaysWithTheReader(t *testing.T) {
	chromedptest.Parallel(t)
	site := startInterceptStackServer(t)
	const escape = `document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`
	const leave = `window.__gofastr.navigate('/slow-page')`
	back := `window.__gofastr.invalidate('/list'); history.back()`
	site.pageDelay.Store(800)
	for name, tc := range map[string]struct{ beside, first, act, until, want string }{
		"on the page":                   {"to-a", ``, ``, `true`, "/list?at=held"},
		"in the pane":                   {"a-sort", ``, ``, `true`, "/rec/a?at=held"},
		"a page that loads":             {"to-a", ``, leave, `location.pathname === '/slow-page'`, "/slow-page"},
		"a page that loads, a late one": {"to-a", `window.late = true;`, leave, `location.pathname === '/slow-page'`, "/slow-page"},
		"back to a page that loads":     {"plain-screen", ``, back, `location.pathname === '/list'`, "/list"},
		"a closed pane":                 {"a-sort", ``, escape, `!document.getElementById('a-sort')`, "/list"},
		"a closed pane, a late one":     {"a-sort", `window.late = true;`, escape, `!document.getElementById('a-sort')`, "/list"},
		"an open pane":                  {"to-a", ``, `document.getElementById('to-a').click()`, `!!document.getElementById('a-sort')`, "/rec/a"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx, chromedp.Navigate(site.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID("ready")))
			switch tc.beside {
			case "a-sort":
				stackStep(t, ctx, 0)
			case "plain-screen":
				chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/plain')`))
			}
			wait := func(js string) chromedp.Action[chromedp.Void] {
				return chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(10*time.Second))
			}
			var got string
			chromedptest.MustDo(t, ctx, wait(`!!document.getElementById('`+tc.beside+`')`),
				chromedp.Evaluate[chromedp.Void](held+tc.first+`press('`+tc.beside+`')`), wait(`!!(gate.end || gate.head)`),
				chromedp.Evaluate[chromedp.Void](tc.act), wait(tc.until),
				chromedp.Evaluate[chromedp.Void](`gate.head?.()`), wait(`!!gate.end`), chromedp.Evaluate[chromedp.Void](`gate.end()`),
				wait(`!document.querySelector('[aria-busy]')`), chromedp.Sleep(300*time.Millisecond),
				chromedptest.EvalInto(`location.pathname + location.search`, &got))
			if got != tc.want {
				t.Errorf("the address is %s, want %s", got, tc.want)
			}
		})
	}
}

// sent answers each request for /sent/<name> when the test calls its gate, with an
// address that names it and counts.
const sent = `
	const G = window.__gofastr, gate = {}, id = (it) => document.getElementById(it);
	const real = G.fetch;
	G.fetch = (url, how) => {
		const name = /sent\/(\w+)/.exec(url)?.[1];
		if (!name) return real.call(G, url, how);
		return new Promise((then) => (gate[name] ||= []).push(() => then(new Response(name, { headers: { 'Content-Type': 'text/html', 'X-Gofastr-Push-State': '?at=' + name + gate[name].length } }))));
	};
	const until = async (what) => {
		for (let i = 0; i < 400; i++) { if (what()) return; await new Promise((r) => setTimeout(r, 20)); }
		throw new Error('never: ' + what);
	};
	// Every step ends with a while for what must not happen.
	const rest = () => new Promise((r) => setTimeout(r, 150));
	const put = (beside, name, tag = 'button') => {
		const el = document.createElement(tag);
		el.setAttribute('data-cui-rpc', '/sent/' + name);
		el.setAttribute('data-cui-rpc-signal', name);
		id(beside).after(el);
		return el;
	};
	const press = async (beside, name) => { put(beside, name).click(); await until(() => gate[name]); };
	const answer = async (name, n = 0) => { await until(() => gate[name]?.[n]); gate[name][n](); await until(() => G.getSignal(name) === name); await rest(); };
	const open = async () => { id('to-a').click(); await until(() => id('a-sort')); };
	const shut = async () => { id('a-close').click(); await until(() => !id('a-sort') && location.pathname === '/list'); await rest(); };
	const widget = async (name, from) => { await until(() => G._widgetCatalog?.[name]); await G.openWidget(name, { btn: id(from) }); await until(() => id(name + '-action')); };
	// Back to the first of two contents of a pane, which takes a while to come.
	const loads = async () => {
		await open(); id('pg-slow').click(); await until(() => id('rec-a-page-slow'));
		id('pg-2').click(); await until(() => id('rec-a-page-2')); await rest();
		history.back(); await until(() => at() === '/rec/a?page=slow');
	};
	// The button of a pane whose answer opens a widget, and goes to dest. Without a
	// signal it is disabled meanwhile, which takes the focus from it.
	const opens = async (dest) => {
		await until(() => G._widgetCatalog?.nested);
		const button = put('a-sort', 'one');
		button.removeAttribute('data-cui-rpc-signal');
		button.setAttribute('data-cui-rpc-open', 'nested');
		if (dest) button.setAttribute('data-cui-rpc-navigate', dest);
		button.focus(); button.click();
		await until(() => gate.one && document.activeElement === document.body);
	};
	const at = () => location.pathname + location.search;`

// TestRPCAddressIsOfThePaneTheControlIsIn: an answer writes the address when it is that of the page or the pane its.
func TestRPCAddressIsOfThePaneTheControlIsIn(t *testing.T) {
	chromedptest.Parallel(t)
	site := ownedModalSite(t, "back", false, "")
	for name, tc := range map[string]struct{ run, want string }{
		"two controls of a pane": {`await open(); await press('a-sort', 'one'); await press('a-sort', 'two'); await answer('one'); const first = at(); await answer('two'); return first + ' ' + at();`,
			"/rec/a?at=one1 /rec/a?at=two1"},
		"two controls after a pane": {`await open(); await shut(); await press('to-a', 'one'); await press('to-a', 'two'); await answer('one'); const first = at(); await answer('two'); return first + ' ' + at();`,
			"/list?at=one1 /list?at=two1"},
		"a pane that came and went": {`await press('to-a', 'one'); await open(); await shut(); await answer('one'); return at();`,
			"/list?at=one1"},
		"a request of the page under a pane": {`const input = put('to-a', 'one', 'input'); await open(); G.dispatchRPC(input, 'input'); await answer('one'); return at();`,
			"/rec/a"},
		"a pane that is closing": {`const go = history.go; history.go = (n) => setTimeout(() => go.call(history, n), 400);
			await press('to-a', 'one'); await open(); id('a-close').click(); await answer('one'); const first = at(); await until(() => at() !== first); await rest(); return first + ' ' + at();`,
			"/rec/a /list"},
		"a Back that was declined": {`const go = history.go; history.go = (n) => setTimeout(() => go.call(history, n), 400);
			await open(); await press('a-sort', 'one'); const was = G._leaveGuard; G._leaveGuard = { ...was, ok: () => false }; history.back(); await until(() => at() === '/list'); G._leaveGuard = was;
			await answer('one'); const first = at(); await until(() => at() !== '/list').catch(() => 0); await rest(); return first + ' ' + at() + ' ' + !!id('a-sort');`,
			"/list /rec/a true"},
		"a link to a page": {`const go = history.go; history.go = (n) => setTimeout(() => go.call(history, n), 400);
			await press('to-a', 'one'); await open(); id('a-page').click(); await until(() => !id('a-sort')); await answer('one'); return at();`,
			"/rec/a"},
		"Back to what a pane had": {`await open(); id('pg-slow').click(); await until(() => id('rec-a-page-slow')); id('pg-2').click(); await until(() => id('rec-a-page-2')); await press('pg-2', 'one');
			history.back(); await until(() => at() === '/rec/a?page=slow'); await answer('one'); const first = at(); await until(() => id('rec-a-page-slow')); return first + ' ' + at();`,
			"/rec/a?page=slow /rec/a?page=slow"},
		"a pane with another content": {`await open(); await press('a-sort', 'one'); id('pg-2').click(); await until(() => id('rec-a-page-2')); await answer('one'); return at();`,
			"/rec/a?page=2"},
		"a pane after Back": {`await open(); id('pg-2').click(); await until(() => id('rec-a-page-2')); history.back(); await until(() => id('rec-a')); await press('a-sort', 'one'); await answer('one'); return at();`,
			"/rec/a?at=one1"},
		"a widget that a pane opened": {`await open(); await widget('nested', 'a-close'); await press('nested-action', 'one'); await answer('one'); return at();`,
			"/rec/a?at=one1"},
		"a widget that the page opened": {`await widget('unrelated', 'to-a'); await open(); await press('unrelated-action', 'one'); await answer('one'); return at();`,
			"/rec/a"},
		"a pane over the pane": {`await open(); await press('a-sort', 'one'); await press('a-sort', 'two'); id('a-to-rel').click(); await until(() => id('rel-r1')); await answer('one'); const first = at();
			history.back(); await until(() => !id('rel-r1')); await rest(); await answer('two'); return first + ' ' + at();`,
			"/rel/r1 /rec/a?at=two1"},
		"a widget that an answer opened in a pane": {`await open(); await opens(); gate.one[0](); await until(() => id('nested-action')); await press('nested-action', 'two'); await answer('two'); const first = at(); await shut(); return first + ' ' + at() + ' ' + !!id('nested-action');`,
			"/rec/a?at=two1 /list false"},
		"a widget that an answer opened as it closed the pane": {`await open(); await opens('/list'); gate.one[0](); await until(() => id('nested-action') && !id('a-sort')); await rest(); await press('nested-action', 'two'); await answer('two'); return at();`,
			"/list?at=two1"},
		"a widget that an answer opened as it renewed the pane": {`await open(); const old = id('a-sort'); await opens('/rec/a'); gate.one[0](); await until(() => id('nested-action') && id('a-sort') !== old); await rest(); return at() + ' ' + !!id('nested-action');`,
			"/rec/a?at=one1 true"},
		"a widget that an answer opened after the pane": {`await open(); await opens(); await shut(); gate.one[0](); await until(() => id('nested-action')); await press('nested-action', 'two'); await answer('two'); return at();`,
			"/list?at=two1"},
		"a widget that outlives its pane": {`await until(() => G._widgetCatalog?.nested); G._widgetCatalog.loose = { hidden: true, cfg: { name: 'loose', chromePath: '/chrome/loose' } };
			const load = G.fetch; G.fetch = (url, how) => String(url).includes('/chrome/loose') ? Promise.resolve(new Response('<div data-cui-widget="loose"><button id="loose-action">x</button></div>')) : load(url, how);
			await open(); await widget('loose', 'a-close'); await shut(); await press('loose-action', 'one'); await answer('one'); return at();`,
			"/list?at=one1"},
		// The pane has the address Back went to and not yet its content, and what
		// comes next drops the request for that, or the request fails.
		"a pane over one that loads": {`await open(); id('pg-slow').click(); await until(() => id('rec-a-page-slow')); const home = document.createElement('a'); home.href = '/rec/a'; id('pg-2').after(home); home.click(); await until(() => id('a-to-rel')); await rest();
			history.back(); await until(() => at() === '/rec/a?page=slow'); id('a-to-rel').click(); await until(() => id('rel-r1')); await rest(); history.back(); await until(() => id('rec-a-page-slow')); await press('pg-2', 'one'); await answer('one'); return at();`,
			"/rec/a?at=one1"},
		"a pane that stays as it was": {`await loads(); const kept = id('rec-a-page-2'), was = G._leaveGuard; G._leaveGuard = { ...was, ok: () => false }; document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })); G._leaveGuard = was;
			await press('pg-2', 'one'); await answer('one'); const first = at(), over = document.createElement('a'); over.href = '/rel/r1'; id('pg-2').after(over);
			over.click(); await until(() => id('rel-r1')); await rest(); history.back(); await until(() => !id('rel-r1')); await new Promise((r) => setTimeout(r, 800)); return first + ' ' + (id('rec-a-page-2') === kept);`,
			"/rec/a?at=one1 true"},
		// As the leave guard does when the reader stays.
		"a pane with a link that was declined": {`await loads(); G._navEpoch++; await press('pg-2', 'one'); await answer('one'); return at();`,
			"/rec/a?at=one1"},
		"a pane that does not load": {`await open(); id('pg-2').click(); await until(() => id('rec-a-page-2')); const load = G.fetch; G.fetch = (url, how) => url === '/rec/a' ? Promise.reject(new TypeError('offline')) : load(url, how);
			let asked; G._navAsk = () => { asked = true; }; history.back(); await until(() => asked); await press('pg-2', 'one'); await answer('one'); return at();`,
			"/rec/a?at=one1"},
		"a write that the browser ignores": {`history.pushState({ second: 'the second' }, '', '/list'); await open(); const push = history.pushState; history.pushState = () => {}; await press('a-sort', 'one'); await answer('one'); history.pushState = push;
			const first = at(); await shut(); return first + ' ' + history.state.second + ' ' + at();`,
			"/rec/a the second /list"},
		"a page that does not load": {`const load = window.fetch; let fail; window.fetch = (url, how) => String(url.url || url).includes('/plain') ? new Promise((_, no) => { fail = no; }) : load.call(window, url, how);
			G.navigate('/plain'); await until(() => fail); await press('to-a', 'one'); await press('to-a', 'two'); await answer('one'); const first = at();
			fail(new TypeError('offline')); await until(() => location.pathname === '/list'); await rest(); await answer('two'); return first + ' ' + at();`,
			"/plain /list?at=two1"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var got string
			chromedptest.MustDo(t, ctx, chromedp.Navigate(site.URL+"/list"), chromedp.WaitVisible(chromedp.ID("ready")),
				chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('rpc').then(async () => {`+sent+tc.run+`}).then((v) => { window.got = v; }, (e) => { window.got = String(e); })`),
				chromedp.Poll[chromedp.Void](`!!window.got`, chromedp.WithPollingTimeout(30*time.Second)), chromedptest.EvalInto(`window.got`, &got))
			if got != tc.want {
				t.Errorf("the address is %s, want %s", got, tc.want)
			}
		})
	}
}

// TestRPCInAnEmbedWritesNoAddress: an embed has no router, also when it loads the
// module for view transitions, and what an answer does there is all the same.
func TestRPCInAnEmbedWritesNoAddress(t *testing.T) {
	chromedptest.Parallel(t)
	embedJS, err := EmbedJS()
	if err != nil {
		t.Fatal(err)
	}
	for name, mark := range map[string]string{"plain": ``, "with a transition": ` data-cui-vt="row"`} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			handleRuntimeModules(t, mux)
			mux.HandleFunc("/embed.js", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/javascript")
				fmt.Fprint(w, embedJS)
			})
			mux.HandleFunc("/api/two", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Gofastr-Push-State", "/?at=two")
				fmt.Fprint(w, "two")
			})
			mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
				writeHTML(w, `<!doctype html><html><head><title>embed</title></head><body><p`+mark+`>Row</p>
<p id="is" data-cui-signal="is">one</p><button id="go" data-cui-rpc="/api/two" data-cui-rpc-signal="is" data-cui-rpc-error-toast="Failed.">Go</button>
`+toastStackHTML()+`<script src="/embed.js"></script></body></html>`)
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var got string
			chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("go")))
			if mark != "" && !interceptWait(ctx, `!!window.__gofastr.loadedModules?.transition`) {
				t.Fatal("the transition module does not load")
			}
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.pushState = () => { window.wrote = true; }`), chromedp.Click(chromedp.ID("go")),
				chromedp.Poll[chromedp.Void](`document.getElementById('is').textContent !== 'one'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(400*time.Millisecond),
				chromedptest.EvalInto(`[document.getElementById('is').textContent, !!window.wrote, ...[...document.querySelectorAll('[data-hui-toast-id]')].map((el) => el.textContent)].join(' ')`, &got))
			if got != "two false" {
				t.Errorf("the embed shows %q, want %q", got, "two false")
			}
		})
	}
}

// busyRig serves page under a /rpc that holds every request until the
// returned channel closes, counting arrivals.
func busyRig(t *testing.T, page string) (*httptest.Server, *atomic.Int32, chan struct{}) {
	t.Helper()
	hits := new(atomic.Int32)
	hold := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, MustRuntimeJS())
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-hold:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><body>`+page+`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		select {
		case <-hold:
		default:
			close(hold)
		}
	})
	return srv, hits, hold
}

// A data-cui-rpc trigger the runtime cannot disable (a span, a link) sends one request per settled dispatch: a.
func TestBusyRPCTriggerSendsOnce(t *testing.T) {
	chromedptest.Parallel(t)
	srv, hits, hold := busyRig(t, `<span id="go" data-cui-rpc="/rpc">Go</span>`)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	twice := `(() => { const g = document.getElementById('go'); g.click(); g.click(); })()`
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.Evaluate[chromedp.Void](twice), chromedp.Sleep(400*time.Millisecond))
	if n := hits.Load(); n != 1 {
		t.Fatalf("cold double click sent %d requests, want 1", n)
	}
	close(hold)
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!document.getElementById('go').hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Evaluate[chromedp.Void](twice), chromedp.Sleep(300*time.Millisecond))
	if n := hits.Load(); n != 2 {
		t.Fatalf("warm double click: %d requests in total, want 2", n)
	}
}

// A control carries a value, so a second change while the first is in
// flight still goes out: the server must see the newest state.
func TestControlRPCSendsEveryChange(t *testing.T) {
	chromedptest.Parallel(t)
	srv, hits, _ := busyRig(t, `<input type="checkbox" id="go" name="on" data-cui-rpc="/rpc">`)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.Evaluate[chromedp.Void](`(() => { const g = document.getElementById('go'); g.click(); g.click(); })()`), chromedp.Sleep(400*time.Millisecond))
	if n := hits.Load(); n != 2 {
		t.Fatalf("two changes sent %d requests, want 2", n)
	}
}

// A data-cui-rpc form whose method is POST creates, so a re-submit while its own POST is in flight is dropped: a.
func TestFormPOSTResubmitInFlightSendsOnce(t *testing.T) {
	chromedptest.Parallel(t)
	thrice := `(() => { const f = document.getElementById('f'); f.requestSubmit(); f.requestSubmit(); f.requestSubmit(); })()`
	for _, tc := range []struct {
		method string
		want   int32
	}{{"POST", 1}, {"PATCH", 3}} {
		t.Run(tc.method, func(t *testing.T) {
			srv, hits, hold := busyRig(t, `<form id="f" data-cui-rpc="/rpc" data-cui-rpc-method="`+tc.method+`"><input name="title" value="x"><button type="submit">Save</button></form>`)
			ctx := chromedptest.Context(t, chromedptest.Reusable())
			chromedptest.MustDo(t, ctx,
				chromedp.Navigate(srv.URL),
				chromedp.Evaluate[chromedp.Void](thrice),
				chromedp.Sleep(400*time.Millisecond),
			)
			if n := hits.Load(); n != tc.want {
				t.Fatalf("three submits of a %s form sent %d requests, want %d", tc.method, n, tc.want)
			}
			if tc.method != "POST" {
				return
			}
			close(hold)
			chromedptest.MustDo(t, ctx,
				chromedp.Poll[chromedp.Void](`!document.getElementById('f').hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(5*time.Second)),
				chromedp.Evaluate[chromedp.Void](`document.getElementById('f').requestSubmit()`),
				chromedp.Sleep(300*time.Millisecond),
			)
			if n := hits.Load(); n != 2 {
				t.Fatalf("a submit after the first POST settled: %d requests in total, want 2", n)
			}
		})
	}
}

// A data-cui-rpc carrier that is not a form serializes its named, enabled controls "exactly like a form's".
func TestNonFormCarrierLeavesButtonInputsOut(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	var bodies []map[string]any
	js := MustRuntimeJS()
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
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
		writeHTML(w, `<!doctype html><html><body>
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
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.WaitReady(chromedp.CSS(`#q`)), chromedp.SendKeys(chromedp.CSS(`#q`), "abc"), chromedp.Sleep(600*time.Millisecond))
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
		writeJS(w, js)
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><body>
<div id="carrier" data-cui-rpc="/rpc" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="20">
  <input id="q" name="q">
</div>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.WaitReady(chromedp.CSS(`#q`)), chromedp.Click(chromedp.CSS(`#q`)), chromedp.Sleep(200*time.Millisecond))
	if n := hits.Load(); n != 0 {
		t.Fatalf("clicking the input inside an input-triggered carrier fired %d RPCs, want 0", n)
	}
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.CSS(`#q`), "x"), chromedp.Sleep(200*time.Millisecond))
	if hits.Load() == 0 {
		t.Fatal("typing into the input-triggered carrier did not fire the RPC")
	}
}

// An input-triggered carrier nested inside an outer non-form click carrier must stop click dispatch instead of.
func TestNestedInputCarrierBlocksOuterRPCInDocumentAndWidget(t *testing.T) {
	chromedptest.Parallel(t)
	var outerHits, innerHits, btnHits atomic.Int32
	js := MustRuntimeJS()
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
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
		writeJSON(w, `[{"hidden":true,"cfg":{"name":"panel","chromePath":"/widget/panel/chrome"}}]`)
	})
	mux.HandleFunc("/widget/panel/chrome", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<div class="cui-widget" data-cui-widget="panel">`+nested("w")+`</div>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><body>
`+nested("doc")+`
<button id="open-panel" type="button" data-cui-open="panel">Open</button>
<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.WaitReady(chromedp.CSS(`#doc-q`)), chromedp.Click(chromedp.CSS(`#doc-q`)), chromedp.Click(chromedp.CSS(`#open-panel`)), chromedp.WaitVisible(chromedp.CSS(`#w-q`)), chromedp.Click(chromedp.CSS(`#w-q`)), chromedp.Sleep(200*time.Millisecond))
	if o, i := outerHits.Load(), innerHits.Load(); o != 0 || i != 0 {
		t.Fatalf("clicking nested input fired outer=%d inner=%d, want 0/0", o, i)
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#doc-btn`)), chromedp.Click(chromedp.CSS(`#w-btn`)), chromedp.Sleep(250*time.Millisecond))
	if b, o := btnHits.Load(), outerHits.Load(); b != 2 || o != 0 {
		t.Fatalf("nested click buttons fired btn=%d outer=%d, want 2/0", b, o)
	}
}

func TestRPCRequestContentTypes(t *testing.T) {
	chromedptest.Parallel(t)
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE", "GET", "HEAD", "multipart"} {
		t.Run(method, func(t *testing.T) { rpcRequestContentType(t, method) })
	}
}

// rpcRequestContentType clicks an RPC trigger for method, or a multipart
// form, and checks the request's content type and body.
func rpcRequestContentType(t *testing.T, method string) {
	var received atomic.Pointer[formRequest]
	srv := rpcContentTypeServer(t, method, &received)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.body.textContent.includes('Done')`, chromedp.WithPollingTimeout(5*time.Second)),
	)
	r := received.Load()
	if r == nil {
		t.Fatal("RPC was not received")
	}
	switch method {
	case "GET", "HEAD":
		if r.contentType != "" || r.jsonBody != "" {
			t.Fatalf("bodyless read received content type %q and body %q", r.contentType, r.jsonBody)
		}
	case "multipart":
		if !strings.HasPrefix(r.contentType, "multipart/form-data; boundary=") || !strings.Contains(r.jsonBody, "First deal") {
			t.Fatalf("multipart request lost its boundary or form data: %+v", r)
		}
	default:
		if r.contentType != "application/json" || r.jsonBody != "" {
			t.Fatalf("bodyless write received content type %q and body %q", r.contentType, r.jsonBody)
		}
	}
}

// rpcContentTypeServer serves an RPC trigger for method, or a multipart
// form, and stores the request /rpc receives in received.
func rpcContentTypeServer(t *testing.T, method string, received *atomic.Pointer[formRequest]) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, MustRuntimeJS())
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		received.Store(&formRequest{method: r.Method, contentType: r.Header.Get("Content-Type"), jsonBody: string(body)})
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		trigger := fmt.Sprintf(`<button id="go" data-cui-rpc="/rpc" data-cui-rpc-method="%s" data-cui-rpc-after-text="Done">Go</button>`, method)
		if method == "multipart" {
			trigger = `<form data-cui-rpc="/rpc" enctype="multipart/form-data" data-cui-rpc-after-text="Done"><input name="title" value="First deal"><button id="go" type="submit">Go</button></form>`
		}
		fmt.Fprint(w, `<!doctype html><html><body>`+trigger+`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestRPCMixedCaseJSONResponse(t *testing.T) {
	chromedptest.Parallel(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, MustRuntimeJS())
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", r.URL.Query().Get("ct"))
		fmt.Fprint(w, `{"v":1}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><button id="go" data-cui-rpc="/rpc?%s" data-cui-rpc-signal="result">Go</button>
<script src="/__gofastr/runtime.js"></script>`, (url.Values{"ct": {r.URL.Query().Get("ct")}}).Encode())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	for _, ct := range []string{"Application/JSON; charset=utf-8", "application/json charset=utf-8", "text/plain", ""} {
		want := "string"
		if strings.Contains(mediatype.Fold(ct), "application/json") {
			want = "object"
		}
		var got string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(srv.URL+"/?"+url.Values{"ct": {ct}}.Encode()),
			chromedp.Click(chromedp.ID("go")),
			chromedp.Poll[chromedp.Void](`window.__gofastr._signals.result?.value !== undefined`, chromedp.WithPollingTimeout(5*time.Second)),
			chromedptest.EvalInto(`typeof window.__gofastr._signals.result.value`, &got),
		); err != nil {
			t.Fatalf("Content-Type %q: %v", ct, err)
		}
		if got != want {
			t.Errorf("Content-Type %q: signal type = %s, want %s", ct, got, want)
		}
	}
}

// TestQueuedSaveSendsWhatWasConfirmed: save "one", change to "two" and save (queued behind the first), then type without saving.
func TestQueuedSaveSendsWhatWasConfirmed(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		for _, typed := range []string{"three", "one"} {
			t.Run(kind+" then "+typed, func(t *testing.T) { queuedSaveSendsConfirmed(t, kind, typed) })
		}
	}
}

func queuedSaveSendsConfirmed(t *testing.T, kind, typed string) {
	srv := commitSite(t, commitForm(kind), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var second string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)), setEmail("one"), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), setEmail("two"), chromedp.Click(chromedp.ID(`save`)), setEmail(typed), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Poll[chromedp.Void](`window.__bodies.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`window.__bodies[1]`, &second))
	if !strings.Contains(second, "two") || strings.Contains(second, typed) {
		t.Errorf("queued save sent %q, want the confirmed \"two\", not the unsaved %q", second, typed)
	}
}

// holdRPCModule defers the RPC module's script tag until
// window.__releaseRpc(), so the module stays cold while it is held.
const holdRPCModule = `(() => {
  const ap = document.head.appendChild;
  document.head.appendChild = function (n) {
    if (!String(n.src || '').includes('/runtime/rpc.js')) return ap.call(this, n);
    window.__releaseRpc = () => ap.call(this, n);
    return n;
  };
})()`

// TestColdSubmitStaysOnItsPage: a layout form submitted on /a while the RPC module is still loading belongs to /a.
func TestColdSubmitStaysOnItsPage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var bodies string
	var cold bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedptest.EvalInto(`!window.__gofastr.loadedModules?.rpc`, &cold), chromedp.Evaluate[chromedp.Void](holdRPCModule+`; `+holdSaves(okAnswer)), setEmail("on-a"), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`!!window.__releaseRpc`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`to-b`)), waitOnB, setEmail("unsaved-on-b"), chromedp.Evaluate[chromedp.Void](`window.__releaseRpc()`), chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.rpc`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies))
	if !cold {
		t.Fatal("fixture: the RPC module was loaded before the submit")
	}
	if bodies != `[]` {
		t.Errorf("bodies sent after the module landed on /b = %s, want none", bodies)
	}
}

// TestDebouncedInputStaysOnItsPage: a layout form that saves as you type, edited on /a.
func TestDebouncedInputStaysOnItsPage(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="1500"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var bodies string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.rpc`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)), chromedp.SendKeys(chromedp.ID(`email`), "on-a"), chromedp.Click(chromedp.ID(`to-b`)), waitOnB, setEmail("unsaved-on-b"), chromedp.Sleep(2000*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies))
	if bodies != `[]` {
		t.Errorf("bodies the debounce sent on /b = %s, want none", bodies)
	}
}

// TestFormBusyClearsAfterAButtonInside: a form's save and then an RPC button inside that form, both in flight.
func TestFormBusyClearsAfterAButtonInside(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `<button type="submit"`,
		`<button type="button" id="ping" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="PATCH">Ping</button><button type="submit"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var busy string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`ping`)), chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0](); window.__held[1]()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`['f', 'ping'].filter((id) => { const n = document.getElementById(id); return n.hasAttribute('aria-busy') || n.classList.contains('cui-loading'); }).join(' ')`, &busy))
	if busy != "" {
		t.Errorf("still busy after both answered: %q, want none", busy)
	}
}

// TestAfterDisableWithNamedSetAttribute: a form marked data-cui-rpc-after-disable holds a control named.
func TestAfterDisableWithNamedSetAttribute(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-after-disable data-cui-rpc-signal="save-result">`,
		`<input type="hidden" name="setAttribute" value="x">`, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var signal, disabled string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__results.length > 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal), chromedptest.EvalInto(`document.getElementById('f').getAttribute('aria-disabled') || ''`, &disabled))
	if signal != `{"ok":true}` || disabled != "true" {
		t.Errorf("after the save: signal %s, aria-disabled %q; want {\"ok\":true}, \"true\"", signal, disabled)
	}
}

// TestRPCErrorToastShowsServerMessage: a non-form data-cui-rpc button carrying data-cui-rpc-error-toast turns a.
func TestRPCErrorToastShowsServerMessage(t *testing.T) {
	chromedptest.Parallel(t)
	page := `<!doctype html><html><head><title>rpc error</title></head><body>
<button id="del" data-cui-rpc="/api/things/1" data-cui-rpc-method="DELETE"
  data-cui-rpc-error-toast="Could not delete this thing.">Delete</button>
` + toastStackHTML() + `
<script src="/__gofastr/runtime.js"></script>
</body></html>`
	url := startPollServer(t, page, map[string]http.HandlerFunc{
		"/api/things/1": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"code":409,"error":"conflict: the record is referenced by, or references, another record","success":false}`)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var text string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url+"/"), chromedp.WaitVisible(chromedp.ID(`del`)), chromedp.Click(chromedp.ID(`del`)), chromedp.WaitVisible(chromedp.CSS(`[data-hui-toast-id]`)), chromedptest.EvalInto(`document.querySelector('[data-hui-toast-id]').textContent`, &text))
	if !strings.Contains(text, "Could not delete this thing.") {
		t.Errorf("toast text %q lacks the attribute's title", text)
	}
	if !strings.Contains(text, "referenced by, or references, another record") {
		t.Errorf("toast text %q lacks the server's error message", text)
	}
}

// ARCHITECTURE.md "Screen cache + invalidation": an RPC that changes what the current screen shows returns island.

// islandSrv serves /a, a list an island RPC adds to, and /b. Every
// render of /a is counted, so a Back that re-fetches it shows.
type islandSrv struct {
	srv *httptest.Server
	mu  sync.Mutex
	// notes is the server's state; rendersA counts the times /a rendered.
	notes, rendersA int
}

func startIslandSrv(t *testing.T, method string) *islandSrv {
	t.Helper()

	s := &islandSrv{}
	rows := func() string {
		s.mu.Lock()
		defer s.mu.Unlock()
		return strings.Repeat(`<li class="note">note</li>`, s.notes)
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	// The island's answer: a 200 with its fresh HTML, no navigate and no
	// X-Gofastr-Invalidate (the documented shape for the current screen).
	mux.HandleFunc("/rpc/add", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.notes++
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, rows())
	})
	// The toggle an action posts to: it answers 204 and the page paints
	// the new state itself.
	mux.HandleFunc("/rpc/pin", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.notes++
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	routes := `<script type="application/json" id="gofastr-routes">[{"path":"/a"},{"path":"/b"}]</script>`
	page := func(body func() string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				fmt.Fprint(w, body())
				return
			}
			fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+routes+`</head><body>`+
				`<main role="main" tabindex="-1">`+body()+`</main>`+
				`<script src="/__gofastr/runtime.js"></script></body></html>`)
		}
	}
	mux.HandleFunc("/a", page(func() string {
		s.mu.Lock()
		s.rendersA++
		s.mu.Unlock()
		return `<h1 id="screen-a">A</h1>` +
			`<ul id="list" data-cui-signal="notes" data-cui-signal-mode="html">` + rows() + `</ul>` +
			`<button id="add" type="button" data-cui-rpc="/rpc/add" data-cui-rpc-method="` + method + `" data-cui-rpc-signal="notes">Add</button>` +
			`<button id="pin" type="button" data-state="idle">Pin</button>` +
			`<a id="to-b" href="/b">B</a>`
	}))
	mux.HandleFunc("/b", page(func() string { return `<h1 id="screen-b">B</h1>` }))
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// leaveAndReturn follows the link to /b and presses Back, then reports
// how many notes /a shows and whether the document survived.
func leaveAndReturn(shown *int, sameDoc *bool) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		chromedp.Evaluate[chromedp.Void](`history.back(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`document.querySelectorAll('#list .note').length`, shown),
		chromedptest.EvalInto(`window.__stamp === 1`, sameDoc),
	)
}

// TestBackAfterIslandMutationShowsServerState: a POST island RPC adds a row; a link away and Back must show the row.
func TestBackAfterIslandMutationShowsServerState(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		method  string
		renders int // of /a, by the end
	}{{"POST", 2}, {"GET", 1}} {
		t.Run(tc.method, func(t *testing.T) {
			s := startIslandSrv(t, tc.method)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var shown int
			var sameDoc bool
			chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`window.__stamp = 1; true`), chromedp.Click(chromedp.ID(`add`)), chromedp.Poll[chromedp.Void](`document.querySelectorAll('#list .note').length === 1`), leaveAndReturn(&shown, &sameDoc))
			s.mu.Lock()
			defer s.mu.Unlock()
			if !sameDoc {
				t.Fatal("Back loaded a new document: the eviction must cost a partial fetch, never a reload")
			}
			if s.rendersA != tc.renders {
				t.Errorf("/a rendered %d time(s) after a %s island RPC, a link away and Back; want %d", s.rendersA, tc.method, tc.renders)
			}
			// The GET arm's handler counts too, so its replayed page is one
			// behind by construction; only the write's page must match.
			if tc.method == "POST" && shown != s.notes {
				t.Fatalf("Back to /a after an island mutation on it: the list shows %d note(s), the server holds %d", shown, s.notes)
			}
		})
	}
}

// TestBackAfterActionShowsServerState: the action primitive (the toggle and optimistic adapters' request) is a write too.
func TestBackAfterActionShowsServerState(t *testing.T) {
	chromedptest.Parallel(t)
	s := startIslandSrv(t, "POST")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var shown int
	var sameDoc bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`window.__stamp = 1; window.__gofastr.loadModule('action').then(() => { window.__gofastr.action.bind(document.getElementById('pin'), { endpoint: '/rpc/pin' }); window.__armed = true; }); true`), chromedp.Poll[chromedp.Void](`window.__armed === true`), chromedp.Click(chromedp.ID(`pin`)), chromedp.Poll[chromedp.Void](`document.getElementById('pin').getAttribute('data-state') === 'committed'`), leaveAndReturn(&shown, &sameDoc))
	s.mu.Lock()
	defer s.mu.Unlock()
	if !sameDoc {
		t.Fatal("Back loaded a new document")
	}
	if shown != s.notes || s.rendersA != 2 {
		t.Fatalf("Back to /a after an action on it: the list shows %d note(s), the server holds %d; /a rendered %d time(s), want 2", shown, s.notes, s.rendersA)
	}
}

// lateAnswers are what a layout form's submit gets back after the reader moved on: a success, a refusal whose body.
var lateAnswers = map[string]string{
	"200":      `res(new Response('"a-ok"', { status: 200, headers: { 'Content-Type': 'application/json' } }))`,
	"422 body": `res(new Response(new ReadableStream({ start(c) { c.error(new TypeError('cut')); } }), { status: 422, headers: { 'Content-Type': 'application/json' } }))`,
	"rejected": `rej(new TypeError('offline'))`,
	"redirect": `{ const r = new Response('<p>sign in</p>', { status: 200, headers: { 'Content-Type': 'text/html' } }); Object.defineProperty(r, 'redirected', { value: true }); res(r); }`,
}

// TestLateAnswerLeavesTheNextPage: a layout form outlives the swap to /b, so its answer from /a, whatever it is, is /a's.
func TestLateAnswerLeavesTheNextPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		for _, answer := range []string{"200", "422 body", "rejected", "redirect"} {
			if kind == "plain" && answer == "redirect" {
				continue // a plain form follows a redirect with a document load
			}
			t.Run(kind+" "+answer, func(t *testing.T) { lateAnswerLeavesNextPage(t, kind, lateAnswers[answer]) })
		}
	}
}

func lateAnswerLeavesNextPage(t *testing.T, kind, answer string) {
	form := strings.Replace(commitForm(kind), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-signal="save-result"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	hold := `const base = window.__gofastr_transport;
window.__gofastr_transport = (input, init) => {
  if (!String((input && input.url) || input).includes('/rpc/refuse')) return base(input, init);
  return new Promise((res, rej) => { window.__release = () => ` + answer + `; });
};
window.__soft = 1; window.__results = [];
document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));`
	var soft, connected bool
	var signal, results string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](hold), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/b'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('save-result', 'b-text'); window.__release()`), chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(`window.__soft === 1`, &soft), chromedptest.EvalInto(`document.getElementById('f').isConnected`, &connected), chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal), chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results))
	if !soft || !connected {
		t.Fatalf("fixture: client navigation %v, layout form connected %v", soft, connected)
	}
	if signal != `"b-text"` {
		t.Errorf("/a's late answer replaced /b's save-result signal: got %s, want \"b-text\"", signal)
	}
	if results != `[]` {
		t.Errorf("/a's late answer reported the form on /b: formresult %s, want []", results)
	}
}

// The bridge calls preventDefault() before awaiting src/rpc.js so a click that lands mid-download is not lost.
func TestFormSubmitSurvivesMissingRPCModule(t *testing.T) {
	chromedptest.Parallel(t)
	var posts atomic.Int32

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	// Deliberately NOT serving /__gofastr/runtime/rpc.js, this is the
	// misconfigured host the fallback exists for.
	mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		writeHTML(w, `<!doctype html><html><body><span id="done">saved</span></body></html>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><body>
<form id="f" action="/save" method="POST" data-cui-spa
      enctype="application/x-www-form-urlencoded">
  <input name="note" value="kept">
  <!-- name="submit" shadows form.submit via HTML named-property lookup -->
  <button id="go" type="submit" name="submit" value="1">Save</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(1200*time.Millisecond))

	if got := posts.Load(); got != 1 {
		t.Fatalf("form POSTed %d time(s), want 1 — the submit was swallowed when the RPC module failed to load", got)
	}
}

// The counterpart: a data-cui-rpc form must NOT be submitted natively when the module is missing.
func TestRPCFormIsNotNativelySubmittedWhenModuleMissing(t *testing.T) {
	chromedptest.Parallel(t)
	var posts atomic.Int32

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	// rpc.js is deliberately not served.
	mux.HandleFunc("/api/things", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		writeJSON(w, `{"code":415,"error":"unsupported media type"}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><body>
<form id="f" action="/api/things" method="POST"
      data-cui-rpc="/api/things" data-cui-rpc-method="POST">
  <input id="note" name="note" value="typed by the user">
  <button id="go" type="submit">Save</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	var stillThere string
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(1200*time.Millisecond), chromedptest.EvalInto(`(document.getElementById('note')||{}).value || ''`, &stillThere))

	if got := posts.Load(); got != 0 {
		t.Errorf("form was submitted natively %d time(s) to a JSON endpoint — that answers 415 and navigates the user off the page", got)
	}
	if stillThere != "typed by the user" {
		t.Errorf("the user's input is gone (field = %q) — the page navigated away instead of staying put", stillThere)
	}
}

// evictSrv serves a record screen whose buttons run an RPC and then navigate to the list: a DELETE (the entityui.
func evictSrv(t *testing.T) *httptest.Server {
	t.Helper()

	var mu sync.Mutex
	counts := map[string]int{}
	bump := func(uri string) int {
		mu.Lock()
		defer mu.Unlock()
		counts[uri]++
		return counts[uri]
	}
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		src, ok := Module(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p, rest := "", r.URL.Path
		if strings.HasPrefix(rest, "/es/") {
			p, rest = "/es", strings.TrimPrefix(rest, "/es")
		}
		var body string
		switch rest {
		case "/api/rec/7":
			// The runtime sends a page's RPCs under its locale prefix.
			w.WriteHeader(http.StatusNoContent)
			return
		case "/rec/7":
			body = fmt.Sprintf(`<h1 id="v">rec %d</h1>
<button id="del" data-cui-rpc="/api/rec/7" data-cui-rpc-method="DELETE" data-cui-rpc-navigate="%s/list">d</button>
<button id="peek" data-cui-rpc="/api/rec/7" data-cui-rpc-method="GET" data-cui-rpc-navigate="%s/list">p</button>`, bump(r.URL.RequestURI()), p, p)
		case "/list":
			body = fmt.Sprintf(`<h1 id="v">list %d</h1>`, bump(r.URL.RequestURI()))
		case "/":
			body = fmt.Sprintf(`<a id="rec" href="%s/rec/7?tab=1">rec</a>`, p)
		default:
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>evict</title>
<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/rec/7"},{"path":"/list"}]</script>
<script type="application/json" id="gofastr-locales">{"prefixes":["es"]}</script></head><body>
<main role="main" tabindex="-1">%s</main><span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script></body></html>`, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A delete that navigates away leaves its own page stale: Back served the deleted record from the screen cache.
func TestUnsafeRPCEvictsItsPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, prefix := range []string{"", "/es"} {
		t.Run("prefix="+prefix, func(t *testing.T) {
			srv := evictSrv(t)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			back := chromedp.Evaluate[chromedp.Void](`history.back()`)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+prefix+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)))
			steps := []struct {
				name string
				act  chromedp.Action[chromedp.Void]
				want string
			}{
				{"open the record", chromedp.Click(chromedp.ID("rec")), "rec 1"},
				{"GET RPC, then navigate", chromedp.Click(chromedp.ID("peek")), "list 1"},
				{"Back after the GET", back, "rec 1"},
				{"DELETE RPC, then navigate", chromedp.Click(chromedp.ID("del")), "list 2"},
				{"Back after the DELETE", back, "rec 2"},
			}
			for _, s := range steps {
				if err := chromedp.Do(ctx, s.act, waitText("#v", s.want)); err != nil {
					var got, at string
					_ = chromedp.Do(ctx,
						chromedptest.EvalInto(`document.querySelector('#v')?.textContent`, &got),
						chromedptest.EvalInto(`location.pathname + location.search`, &at))
					t.Fatalf("%s: screen = %q at %s, want %q: %v", s.name, got, at, s.want, err)
				}
			}
		})
	}
}

// streamAnswer is a 200 JSON answer whose body stays open until
// window.__body.close(); window.__body.enqueue writes to it.
const streamAnswer = `new Response(new ReadableStream({ start(c) { window.__body = c; } }), { status: 200, headers: { 'Content-Type': 'application/json' } })`

// endStream writes "ok" to the held body and closes it.
const endStream = `window.__body.enqueue(new TextEncoder().encode('"ok"')); window.__body.close()`

// TestStreamedSaveKeepsNewerEdits: a data-cui-rpc-reset form saves, the 200 answers, and the reader types while its.
func TestStreamedSaveKeepsNewerEdits(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" data-cui-rpc-reset`, 1)
	for _, tc := range []struct{ name, typed, want string }{
		{"edited", `setEmail('three');`, "three"},
		{"untouched", ``, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := `setEmail('one'); save(); await held(1); window.__held[0](); await tick(); ` + tc.typed + ` ` + endStream + `;`
			saveKeepsStreamedEdit(t, form, flow, tc.want)
		})
	}
}

func saveKeepsStreamedEdit(t *testing.T, form, flow, want string) {
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var value string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(streamAnswer)), chromedp.Evaluate[chromedp.Void](`(async () => { `+editFlow+` `+flow+` })()`, chromedp.EvalAwaitPromise), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`document.getElementById('email').value`, &value))
	if value != want {
		t.Errorf("field after the streamed answer = %q, want %q", value, want)
	}
}

// stubWidget registers widget qa: its dismiss counts in __dismissed and
// takes the form out with it, as a closing modal does.
const stubWidget = `window.__dismissed = 0; window.__gofastr._widgets.qa = { dismiss() { window.__dismissed++; document.getElementById('f').remove(); } }`

// TestCloseAndNavigateKeepNewerEdits: a quick-add form that closes its widget and navigates on success.
func TestCloseAndNavigateKeepNewerEdits(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div data-cui-widget="qa">` + strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-close data-cui-rpc-navigate="/b"`, 1) + `</div>`
	for _, tc := range []struct {
		name, typed, page string
		dismissed         int
	}{
		{"edited", `setEmail('Still typing');`, "/a", 0},
		{"untouched", ``, "/b", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := commitSite(t, form, false, false)
			flow := `setEmail('one'); save(); await held(1); ` + tc.typed + ` window.__held[0]();`
			var page string
			var dismissed int
			runHeldSaveFlow(t, srv.URL, stubWidget, flow, 800*time.Millisecond,
				chromedptest.EvalInto(`document.getElementById('page').textContent`, &page),
				chromedptest.EvalInto(`window.__dismissed`, &dismissed),
			)
			if page != tc.page || dismissed != tc.dismissed {
				t.Errorf("after the save: page %s, widget closed %d times; want %s, %d", page, dismissed, tc.page, tc.dismissed)
			}
		})
	}
}

// TestNamedInputTriggerReportsClean: a named input inside a form sends itself as you type.
func TestNamedInputTriggerReportsClean(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f">`, `<input id="q" name="q" data-cui-rpc="/rpc/save" data-cui-rpc-trigger="input">`, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var results string
	var disabled bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`q`)), chromedp.Evaluate[chromedp.Void](`const q = document.getElementById('q'); q.value = 'x'; q.dispatchEvent(new Event('input', { bubbles: true }))`), chromedp.Sleep(1200*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results), chromedptest.EvalInto(`document.getElementById('q').disabled`, &disabled))
	if results != `[true]` || disabled {
		t.Errorf("formresult events %s, input disabled %v; want [true], false", results, disabled)
	}
}

// TestNavigateAfterToastKeepsNewerEdits: a save that toasts before it navigates, with the toast module slow to load.
func TestNavigateAfterToastKeepsNewerEdits(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"`, 1)
	const spyNav = `const G = window.__gofastr, nav = G.navigate; window.__did = []; G.navigate = function (p, o) { window.__did.push(p); return nav.call(this, p, o); }`
	for _, tc := range []struct{ name, typed, want string }{
		{"edited", `typed during the toast`, `[]`},
		{"untouched", ``, `["/b"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := commitSite(t, form, false, false)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var did string
			chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__skipLoad = true; `+holdModule("headless-feedback")+`; `+spyNav), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`if (`+strconv.Quote(tc.typed)+`) document.getElementById('email').value = `+strconv.Quote(tc.typed)+`; window.__releaseModule()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did))
			if did != tc.want {
				t.Errorf("navigations after the toast = %s, want %s", did, tc.want)
			}
		})
	}
}

// spyEffects records each navigation in __did and each widget the save opens in __opened.
const spyEffects = `(() => {
  const G = window.__gofastr, nav = G.navigate;
  window.__did = []; window.__opened = [];
  G.navigate = function (p, o) { window.__did.push(p); return nav.call(this, p, o); };
  G.openWidget = (n) => window.__opened.push(n);
})()`

// afterSave sets the email to "one" on /a, runs setup, presses click and answers the save.
func afterSave(t *testing.T, form, click, hold, setup, typed string) (did, opened string) {
	t.Helper()
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__skipLoad = true; `+holdModule(hold)+`; `+spyEffects+`; `+setup), setEmail("one"), chromedp.Evaluate[chromedp.Void](`document.getElementById(`+strconv.Quote(click)+`).click()`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](typed+`; window.__releaseModule()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did), chromedptest.EvalInto(`JSON.stringify(window.__opened)`, &opened))
	return did, opened
}

// withAttrs is the commit form with attrs on its <form> tag.
func withAttrs(attrs string) string {
	return strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" `+attrs, 1)
}

const typeTwo = `document.getElementById('email').value = 'two'`

type effectCase struct {
	name, form, click, hold, setup, typed string
	did, opened                           string
}

func runEffectCases(t *testing.T, cases []effectCase) {
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			did, opened := afterSave(t, tc.form, tc.click, tc.hold, tc.setup, tc.typed)
			if did != tc.did || opened != tc.opened {
				t.Errorf("after the save: navigations %s, opens %s; want %s, %s", did, opened, tc.did, tc.opened)
			}
		})
	}
}

// TestResetSaveStillOpensAndNavigates: a data-cui-rpc-reset form that also opens a widget or navigates.
func TestResetSaveStillOpensAndNavigates(t *testing.T) {
	chromedptest.Parallel(t)
	opens := withAttrs(`data-cui-rpc-reset data-cui-rpc-open="next"`)
	navs := withAttrs(`data-cui-rpc-reset data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"`)
	runEffectCases(t, []effectCase{
		{"open, untouched", opens, "save", "widgets", ``, ``, `[]`, `["next"]`},
		{"open, edited after the reset", opens, "save", "widgets", ``, typeTwo, `[]`, `[]`},
		{"navigate, untouched", navs, "save", "headless-feedback", ``, ``, `["/b"]`, `[]`},
		{"navigate, edited after the reset", navs, "save", "headless-feedback", ``, typeTwo, `[]`, `[]`},
	})
}

// TestFixedBodySaveKeepsNewerEdits: a form whose data-cui-rpc-body is fixed still holds what the reader types in its fields.
func TestFixedBodySaveKeepsNewerEdits(t *testing.T) {
	chromedptest.Parallel(t)
	const body = `data-cui-rpc-body='{"save":true}' `
	navs := withAttrs(body + `data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"`)
	runEffectCases(t, []effectCase{
		{"navigate, edited", navs, "save", "headless-feedback", ``, typeTwo, `[]`, `[]`},
		{"navigate, untouched", navs, "save", "headless-feedback", ``, ``, `["/b"]`, `[]`},
	})
	t.Run("reset, edited while streaming", func(t *testing.T) {
		flow := `setEmail('one'); save(); await held(1); window.__held[0](); await tick(); setEmail('three'); ` + endStream + `;`
		saveKeepsStreamedEdit(t, withAttrs(body+`data-cui-rpc-reset`), flow, "three")
	})
}

// TestDisabledTriggerStillOpensAndNavigates: a named input disables itself while its save is in flight and is.
func TestDisabledTriggerStillOpensAndNavigates(t *testing.T) {
	chromedptest.Parallel(t)
	input := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<input id="q" name="q" value="x" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-rpc-open="next"><div data-hui-field="">`, 1)
	sel := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<select id="s" name="s" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-rpc-after-disable `+
			`data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"><option>a</option><option>b</option></select><div data-hui-field="">`, 1)
	runEffectCases(t, []effectCase{
		{"named input, untouched", input, "q", "widgets", ``, ``, `[]`, `["next"]`},
		{"named input, other field edited", input, "q", "widgets", ``, typeTwo, `[]`, `[]`},
		{"after-disable select, untouched", sel, "s", "headless-feedback", ``, ``, `["/b"]`, `[]`},
		{"after-disable select, other field edited", sel, "s", "headless-feedback", ``, typeTwo, `[]`, `[]`},
	})
}

// TestHiddenWidgetKeepsReopenedDraft: a save that closes its widget, toasts and navigates.
func TestHiddenWidgetKeepsReopenedDraft(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div data-cui-widget="qa">` + withAttrs(`data-cui-rpc-close data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"`) + `</div>`
	const hides = `window.__gofastr._widgets.qa = { dismiss() { document.getElementById('f').hidden = true; } }`
	const reopen = `document.getElementById('f').hidden = false; document.getElementById('email').value = 'second draft'`
	runEffectCases(t, []effectCase{
		{"hidden in place, reopened and typed", form, "save", "headless-feedback", hides, reopen, `[]`, `[]`},
		{"hidden in place, untouched", form, "save", "headless-feedback", hides, ``, `["/b"]`, `[]`},
		{"removed with its widget", form, "save", "headless-feedback", stubWidget, ``, `["/b"]`, `[]`},
	})
}

// TestOverlappingInputAndFormSaveKeepsFieldAndNavigates: a named input with its own debounced RPC stays enabled.
func TestOverlappingInputAndFormSaveKeepsFieldAndNavigates(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(withAttrs(`data-cui-rpc-navigate="/b"`), `<div data-hui-field="">`,
		`<input id="q" name="q" value="alpha" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="10"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var secondBody, results, did string
	const listenRes = `window.__res = []; document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+spyEffects+`; `+listenRes), setEmail("one"), chromedp.Evaluate[chromedp.Void](`const q = document.getElementById('q'); q.value = 'beta'; q.dispatchEvent(new Event('input', { bubbles: true }));`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0](); setTimeout(() => window.__held[1](), 20);`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`window.__bodies[1] || ''`, &secondBody), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did))
	if !strings.Contains(secondBody, `"q":"beta"`) {
		t.Errorf("overlapping form POST dropped named input q: secondBody=%s", secondBody)
	}
	if results != `[true]` || did != `["/b"]` {
		t.Errorf("overlapping save: secondBody=%s, formresult=%s, navigations=%s; want [true], [\"/b\"]", secondBody, results, did)
	}
}

// TestUnnamedFieldEditNotErasedByReset: a fixed-body reset form carrying an unnamed input (and a multiple email.
func TestUnnamedFieldEditNotErasedByReset(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(withAttrs(`data-cui-rpc-body='{"save":true}' data-cui-rpc-reset`), `<div data-hui-field="">`,
		`<input id="note" type="text"><input id="multi" type="email" multiple value="a@b.c"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var val, results string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__res = []; document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('note').value = 'new draft'; window.__held[0]();`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`document.getElementById('note').value`, &val), chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results))
	if val != "new draft" || results != `[]` {
		t.Errorf("unnamed field after save = %q, formresult = %s; want \"new draft\", []", val, results)
	}
}

// TestSignalDetachBeforeDismissCancelsNavigate: when a form's own success signal synchronously replaces the region.
func TestSignalDetachBeforeDismissCancelsNavigate(t *testing.T) {
	chromedptest.Parallel(t)
	form := `<div data-cui-widget="qa"><div id="slot" data-cui-signal="box" data-cui-signal-mode="html">` +
		withAttrs(`data-cui-rpc-signal="box" data-cui-rpc-close data-cui-rpc-navigate="/b"`) +
		`</div></div>`
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var did string
	var dismissed int
	const setup = `window.__dismissed = 0; window.__gofastr._widgets.qa = { dismiss() { window.__dismissed++; } };`
	const htmlAnswer = `new Response('<p>replaced</p>', { status: 200, headers: { 'Content-Type': 'text/html' } })`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(htmlAnswer)+`; `+spyEffects+`; `+setup), chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did), chromedptest.EvalInto(`window.__dismissed`, &dismissed))
	if did != `[]` || dismissed != 0 {
		t.Errorf("signal-detached form: navigations=%s, dismissed=%d; want [], 0", did, dismissed)
	}
}

// holdModule makes the page's loadModule hold every load of name until window.__releaseModule() runs; a load then.
func holdModule(name string) string {
	return `(() => {
  const G = window.__gofastr, lm = G.loadModule;
  window.__holds = [];
  G.loadModule = function (n) {
    if (n !== ` + strconv.Quote(name) + `) return lm.apply(this, arguments);
    return new Promise((r) => window.__holds.push(() => r(window.__skipLoad ? undefined : lm.call(G, n))));
  };
  window.__releaseModule = () => window.__holds.splice(0).forEach((f) => f());
})()`
}

// spyInvalidate records every screen-cache eviction in __inv.
const spyInvalidate = `(() => {
  const G = window.__gofastr, inv = G.invalidate;
  window.__inv = [];
  G.invalidate = function (...s) { window.__inv.push(s.join(',')); return inv.apply(this, s); };
})()`

// okAnswer is a 200 JSON answer to a held form submit.
const okAnswer = `new Response('"ok"', { status: 200, headers: { 'Content-Type': 'application/json' } })`

// holdSaves makes the page's transport hold each submit of the form (to /rpc/refuse) until window.__held[i]().
func holdSaves(answer string) string {
	return `(() => {
  const base = window.__gofastr_transport;
  window.__bodies = []; window.__held = [];
  window.__gofastr_transport = (input, init) => {
    if (!String((input && input.url) || input).includes('/rpc/refuse')) return base(input, init);
    window.__bodies.push(String(init.body));
    return new Promise((res) => window.__held.push(() => res(` + answer + `)));
  };
})()`
}

func setEmail(v string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](`document.getElementById('email').value = ` + strconv.Quote(v))
}

var waitOnB = chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/b'`, chromedp.WithPollingTimeout(10*time.Second))

// TestQueuedSaveIsDroppedOnTheNextPage: a changed save queued behind the one in flight on /a is /a's.
func TestQueuedSaveIsDroppedOnTheNextPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		t.Run(kind, func(t *testing.T) { queuedSaveDropped(t, kind) })
	}
}

func queuedSaveDropped(t *testing.T, kind string) {
	srv := commitSite(t, commitForm(kind), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var soft, busy bool
	var bodies, later string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__soft = 1`),
		setEmail("one"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("two"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		setEmail("unsaved-on-b"),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
		chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies),
		chromedptest.EvalInto(`(() => { const f = document.getElementById('f'); return f.hasAttribute('aria-busy') || f.classList.contains('cui-loading'); })()`, &busy),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__bodies.length > 1`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`window.__bodies[1]`, &later),
	); err != nil {
		t.Fatalf("chromedp: %v (bodies sent: %s)", err, bodies)
	}
	if !soft {
		t.Fatal("fixture: the navigation to /b reloaded the document")
	}
	if strings.Count(bodies, "one") != 1 || strings.Contains(bodies, "unsaved-on-b") || strings.Contains(bodies, "two") {
		t.Errorf("bodies sent after /a's save answered on /b = %s, want only /a's first save", bodies)
	}
	if busy {
		t.Error("the form stayed busy after its queued save was dropped")
	}
	if !strings.Contains(later, "unsaved-on-b") {
		t.Errorf("a save on /b sent %q, want /b's edit", later)
	}
}

// TestSuccessEffectsStayOnTheirPage: a 200 whose success effect waits on a module (the toast before.
func TestSuccessEffectsStayOnTheirPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, attrs, module, spy, read string }{
		{"navigate after the toast", `data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/a"`, "headless-feedback",
			`const G = window.__gofastr, nav = G.navigate; window.__did = []; G.navigate = function (p, o) { window.__did.push(p); return nav.call(this, p, o); }`, `JSON.stringify(window.__did)`},
		{"open a widget", `data-cui-rpc-open="details"`, "widgets",
			`window.__did = []; window.__gofastr.openWidget = (n) => { window.__did.push(n); }`, `JSON.stringify(window.__did)`},
	} {
		for _, carrier := range []string{"form", "button"} {
			t.Run(tc.name+" "+carrier, func(t *testing.T) { successEffectStays(t, carrier, tc.attrs, tc.module, tc.spy, tc.read) })
		}
	}
}

func successEffectStays(t *testing.T, carrier, attrs, module, spy, read string) {
	markup := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" `+attrs, 1)
	if carrier == "button" {
		markup = `<button type="button" id="save" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" ` + attrs + `>Save</button>`
	}
	srv := commitSite(t, markup, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var did, path string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__skipLoad = true; `+holdModule(module)+`; `+spy), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`to-b`)), waitOnB, chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(read, &did), chromedptest.EvalInto(`location.pathname`, &path))
	if did != `[]` || path != "/b" {
		t.Errorf("/a's success effect ran on /b: calls %s, path %s; want none, /b", did, path)
	}
}

// TestSupersededBodyLeavesTheSignal: a 200 whose body is still reading when the reader queues a changed save is.
func TestSupersededBodyLeavesTheSignal(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-signal="save-result"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	// The first save's body streams on window.__body(); the next save waits.
	const held = `new Response(new ReadableStream({ start(c) { window.__body = () => { c.enqueue(new TextEncoder().encode('"stale"')); c.close(); }; } }), { status: 200, headers: { 'Content-Type': 'application/json' } })`
	var signal string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(held)+`; window.__gofastr.setSignal('save-result', 'before')`), setEmail("one"), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Poll[chromedp.Void](`!!window.__body`, chromedp.WithPollingTimeout(10*time.Second)), setEmail("two"), chromedp.Click(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](`window.__body()`), chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal))
	if signal != `"before"` {
		t.Errorf("the superseded save's body reached the signal: %s, want \"before\" while the newer save is pending", signal)
	}
}

// TestSupersededWriteStillEvicts: a 200 to a save the reader has since superseded still evicts what the server names.
func TestSupersededWriteStillEvicts(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("rpc"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	// The first save answers 200 naming /list; the next one 422.
	const answer = `window.__bodies.length === 1 ? new Response('"ok"', { status: 200, headers: { 'Content-Type': 'application/json', 'X-Gofastr-Invalidate': '["/list"]' } }) : new Response('{"error":"no"}', { status: 422, headers: { 'Content-Type': 'application/json' } })`
	var inv string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(answer)+`; `+spyInvalidate), setEmail("one"), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), setEmail("two"), chromedp.Click(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[1]()`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__inv)`, &inv))
	if !strings.Contains(inv, `"/list"`) || !strings.Contains(inv, `"/a"`) {
		t.Errorf("evictions = %s, want /list (the header) and /a (the page the write ran on)", inv)
	}
}

// TestWriteDuringNavigationEvictsTheShownPage: a save sent while a navigation to /b is loading ran on /a, the page.
func TestWriteDuringNavigationEvictsTheShownPage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("rpc"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var inv string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+spyInvalidate+`; window.__holdNav = true`), chromedp.Click(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](`!!window.__releaseNav && location.pathname === '/b'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__releaseNav()`), waitOnB, chromedp.Evaluate[chromedp.Void](`window.__inv = []; window.__held[0]()`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__inv)`, &inv))
	if inv != `["/a"]` {
		t.Errorf("evictions after the save answered = %s, want [\"/a\"] (the page shown when it was sent)", inv)
	}
}

// TestDeferredErrorClearSkipsTheNextPage: a 200 to a form showing the server's error clears it once formerrors loads.
func TestDeferredErrorClearSkipsTheNextPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		t.Run(kind, func(t *testing.T) { deferredClearSkipped(t, kind) })
	}
}

func deferredClearSkipped(t *testing.T, kind string) {
	form := strings.Replace(commitForm(kind), `name="email" value=""`, `name="email" value="" aria-invalid="true"`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var invalid string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+holdModule("formerrors")), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`to-b`)), waitOnB, chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`), chromedp.Poll[chromedp.Void](`!!window.__gofastr._formErrors`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`document.getElementById('email').getAttribute('aria-invalid') || ''`, &invalid))
	if invalid != "true" {
		t.Errorf("/a's deferred error clear ran on /b: aria-invalid = %q, want \"true\"", invalid)
	}
}

// holdScript defers the script tag of the runtime module name until window.__releaseScript() appends it, or.
func holdScript(name string) string {
	return `(() => {
  const ap = document.head.appendChild;
  document.head.appendChild = function (n) {
    if (!String(n.src || '').includes('/runtime/` + name + `.js')) return ap.call(this, n);
    window.__releaseScript = () => ap.call(this, n);
    window.__failScript = () => n.onerror();
    return n;
  };
})()`
}

// recordResults records each gofastr:formresult's ok in __results.
const recordResults = `window.__results = []; document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok))`

// refuseAnswer is a 422 answer to a held form submit.
const refuseAnswer = `new Response('{"error":"validation failed","fields":{"email":["is required"]}}', { status: 422, headers: { 'Content-Type': 'application/json' } })`

// TestFailedRPCLoadSkipsTheNativeReplay: a plain SPA form submitted on /a while the RPC module loads.
func TestFailedRPCLoadSkipsTheNativeReplay(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	const spyReplay = `window.__replays = []; HTMLFormElement.prototype.requestSubmit = function () { window.__replays.push(new FormData(this).get('email')); }`
	var replays string
	var cold bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedptest.EvalInto(`!window.__gofastr.loadedModules?.rpc`, &cold), chromedp.Evaluate[chromedp.Void](holdScript("rpc")+`; `+spyReplay), setEmail("on-a"), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`!!window.__failScript`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`to-b`)), waitOnB, setEmail("unsaved-on-b"), chromedp.Evaluate[chromedp.Void](`window.__failScript()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__replays)`, &replays))
	if !cold {
		t.Fatal("fixture: the RPC module was loaded before the submit")
	}
	if replays != `[]` {
		t.Errorf("native submits after the module failed on /b = %s, want none", replays)
	}
}

// confirmCarriers are the controls a data-cui-confirm gates: a data-cui-rpc form and a plain SPA form (the submit.
var confirmCarriers = []struct{ name, form, click string }{
	{"rpc form", strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" data-cui-confirm="Sure?"`, 1), "save"},
	{"plain form", strings.Replace(commitForm("plain"), `data-cui-spa`, `data-cui-spa data-cui-confirm="Sure?"`, 1), "save"},
	{"rpc button", strings.Replace(commitForm("rpc"), `<button type="submit"`,
		`<button type="button" id="ask" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-confirm="Sure?">Ask</button><button type="submit"`, 1), "ask"},
}

// acceptConfirm presses the open confirm dialog's accept, if any.
const acceptConfirm = `document.querySelector('body > dialog [data-cui-confirm-part="accept"]')?.click()`

// TestConfirmStaysOnItsPage: a gated save asked on /a.
func TestConfirmStaysOnItsPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, c := range confirmCarriers {
		t.Run(c.name+" load", func(t *testing.T) { confirmDuringLoad(t, c.form+confirmTemplate, c.click) })
		t.Run(c.name+" open", func(t *testing.T) { confirmWhileOpen(t, c.form+confirmTemplate, c.click) })
	}
}

func confirmDuringLoad(t *testing.T, form, click string) {
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var shown bool
	var bodies string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+holdScript("confirm")), setEmail("on-a"), chromedp.Click(chromedp.ID(click)), chromedp.Poll[chromedp.Void](`!!window.__releaseScript`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`to-b`)), waitOnB, setEmail("unsaved-on-b"), chromedp.Evaluate[chromedp.Void](`window.__releaseScript()`), chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.confirm`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`!!document.querySelector('body > dialog')`, &shown), chromedp.Evaluate[chromedp.Void](acceptConfirm), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies))
	if shown || bodies != `[]` {
		t.Errorf("/a's question on /b: dialog shown %v, bodies sent %s; want no dialog, none", shown, bodies)
	}
}

func confirmWhileOpen(t *testing.T, form, click string) {
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var bodies string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)), setEmail("on-a"), chromedp.Click(chromedp.ID(click)), chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/b')`), waitOnB, setEmail("unsaved-on-b"), chromedp.Evaluate[chromedp.Void](acceptConfirm), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies))
	if bodies != `[]` {
		t.Errorf("bodies sent by an accept given on /b = %s, want none", bodies)
	}
}

// TestNextPageSaveIsNotADoubleClick: a layout form's save is in flight from /a when the reader moves to /b and saves.
func TestNextPageSaveIsNotADoubleClick(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		t.Run(kind, func(t *testing.T) { nextPageSaveSent(t, kind) })
	}
}

func nextPageSaveSent(t *testing.T, kind string) {
	srv := commitSite(t, commitForm(kind), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var sent int
	var results string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(refuseAnswer)), setEmail("same"), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(chromedp.ID(`to-b`)), waitOnB, chromedp.Evaluate[chromedp.Void](recordResults), chromedp.Click(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Sleep(500*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__held[1]?.()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`window.__bodies.length`, &sent), chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results))
	if sent != 2 || results != `[false]` {
		t.Errorf("/b's save of the value /a had in flight: %d POSTs, results %s; want 2, [false]", sent, results)
	}
}

// TestSuccessEffectsSkipARemovedForm: a 200 whose success effect waits on a module (the toast before.
func TestSuccessEffectsSkipARemovedForm(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, attrs, module, spy string }{
		{"navigate after the toast", `data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/b"`, "headless-feedback",
			`const G = window.__gofastr, nav = G.navigate; window.__did = []; G.navigate = function (p, o) { window.__did.push(p); return nav.call(this, p, o); }`},
		{"open a widget", `data-cui-rpc-open="details"`, "widgets",
			`window.__did = []; window.__gofastr.openWidget = (n) => { window.__did.push(n); }`},
	} {
		t.Run(tc.name, func(t *testing.T) { removedFormSkipsEffect(t, tc.attrs, tc.module, tc.spy) })
	}
}

func removedFormSkipsEffect(t *testing.T, attrs, module, spy string) {
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" `+attrs, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var did string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; window.__skipLoad = true; `+holdModule(module)+`; `+spy), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__held[0]()`), chromedp.Poll[chromedp.Void](`window.__holds.length > 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('f').remove(); window.__releaseModule()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did))
	if did != `[]` {
		t.Errorf("the removed form's success effect ran: calls %s, want none", did)
	}
}

// TestRedirectReadOnAnotherPageStaysThere: a plain form's save on /a answers with a redirect, and the page reads the.
func TestRedirectReadOnAnotherPageStaysThere(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), true, false)
	const redirected = `Object.defineProperties(new Response('<p>saved</p>'), { redirected: { value: true }, url: { value: location.origin + '/a?saved=1' } })`
	for name, moves := range map[string]bool{"moved": true, "stayed": false} {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx,
				chromedp.Navigate(srv.URL+"/a"),
				chromedp.WaitVisible(chromedp.ID(`save`)),
				chromedp.Evaluate[chromedp.Void](holdSaves(redirected)+`; window.__gofastr._carry = () => new Promise((read) => { window.__read = read; })`),
				setEmail("on-a"),
				chromedp.Click(chromedp.ID(`save`)),
				chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
				chromedp.Poll[chromedp.Void](`!!window.__read`, chromedp.WithPollingTimeout(10*time.Second)))
			if moves {
				chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`to-b`)), waitOnB)
			}
			var at string
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](`window.__read()`),
				chromedp.Sleep(700*time.Millisecond),
				chromedptest.EvalInto(`location.pathname + location.search`, &at))
			if want := map[bool]string{true: "/b", false: "/a?saved=1"}[moves]; at != want {
				t.Errorf("the page is at %s, want %s", at, want)
			}
		})
	}
}

// A data-cui-rpc form with two named submit buttons sends the one the user pressed, as a native submit would.
func TestRPCFormSendsClickedSubmitter(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	var bodies []map[string]any

	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/rpc/save", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		bodies = append(bodies, m)
		mu.Unlock()
		writeJSON(w, `{"ok":true}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>sub</title></head><body>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">
  <input name="title" value="Draft">
  <button type="submit" id="save" name="intent" value="save">Save</button>
  <button type="submit" id="publish" name="intent" value="publish">Publish</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`publish`)), chromedp.Click(chromedp.ID(`publish`)), chromedp.Sleep(700*time.Millisecond))
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("form RPC hit %d time(s), want 1", len(bodies))
	}
	if got := bodies[0]["intent"]; got != "publish" {
		t.Errorf("intent = %v, want \"publish\" (the pressed button's name=value)", got)
	}
	if got := bodies[0]["title"]; got != "Draft" {
		t.Errorf("title = %v, want \"Draft\"", got)
	}
}

// An RPC carrying data-cui-rpc-success-action puts that action on its success toast: a button labelled as the.
func TestRPCSuccessToastCarriesItsAction(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var undone atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/del", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"success":true}`)
	})
	mux.HandleFunc("/__gofastr/undo", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			undone.Add(1)
		}
		writeJSON(w, `{"success":true}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		writeHTML(w, `<!doctype html><html><head><title>rpc action</title></head><body>
<main role="main" tabindex="-1">
<button id="del" type="button" data-cui-rpc="/__gofastr/del" data-cui-rpc-method="DELETE"
  data-cui-rpc-success-toast="Invoice deleted"
  data-cui-rpc-success-action='{"label":"Undo","attrs":{"data-cui-rpc":"/__gofastr/undo","data-cui-rpc-method":"POST","data-cui-rpc-success-toast":"Invoice restored"}}'>Delete</button>
</main>
`+toastStackHTML()+`
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var label string
	var ttl int
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`del`)), chromedp.Click(chromedp.ID(`del`)), chromedp.WaitVisible(chromedp.CSS(`[data-hui-toast-action]`)), chromedptest.EvalInto(`document.querySelector('[data-hui-toast-action]').textContent`, &label), chromedptest.EvalInto(`+document.querySelector('[data-hui-toast-id]').getAttribute('data-hui-toast-ttl-ms')`, &ttl), chromedp.Click(chromedp.CSS(`[data-hui-toast-action]`)))
	if label != "Undo" {
		t.Errorf("action label = %q, want Undo", label)
	}
	if ttl < 10000 {
		t.Errorf("an action toast lives %dms, want at least 10000", ttl)
	}
	var restored bool
	if err := chromedp.Do(ctx, chromedptest.PollInto(`[...document.querySelectorAll('[data-hui-toast-title]')].some(e => e.textContent === 'Invoice restored')`,
		&restored, chromedp.WithPollingTimeout(10*time.Second))); err != nil || !restored {
		t.Fatalf("the undo's own toast never showed: %v", err)
	}
	if undone.Load() != 1 {
		t.Errorf("undo endpoint posted %d times, want 1", undone.Load())
	}
}

// TestRPCSuccessToastShowsTitleAndSurvivesNavigate: a form RPC carrying data-cui-rpc-success-toast toasts the.
func TestRPCSuccessToastShowsTitleAndSurvivesNavigate(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/__gofastr/save", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"success":true}`)
	})
	mux.HandleFunc("/saved", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		fmt.Fprint(w, `<h1 id="landed">saved page</h1>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		writeHTML(w, `<!doctype html><html><head><title>rpc success</title>
<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/saved"}]</script>
</head><body>
<main role="main" tabindex="-1">
<form id="f" data-cui-rpc="/__gofastr/save" data-cui-rpc-method="POST"
  data-cui-rpc-success-toast="Saved." data-cui-rpc-navigate="/saved">
<input name="title"><button type="submit" id="save">Save</button></form>
</main>
`+toastStackHTML()+`
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	// First-use feedback can load after the navigation response. Keep that
	// race deterministic instead of depending on the host's fetch timing.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/headless-feedback.js") {
			time.Sleep(500 * time.Millisecond)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var path, toastText string
	var toastConnected bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Click(chromedp.ID(`save`)), chromedp.WaitVisible(chromedp.ID(`landed`)), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`(() => {
  const t = document.querySelector('[data-hui-toast-id]');
  return t ? t.textContent : '';
})()`, &toastText), chromedptest.EvalInto(`!!(document.querySelector('[data-hui-toast-id]') || {}).isConnected`, &toastConnected))
	if path != "/saved" {
		t.Fatalf("navigation path = %q, want /saved — the toast fired but the navigate did not follow", path)
	}
	if !toastConnected {
		t.Fatal("the success toast did not survive the SPA navigation; the stack must sit outside the swapped region")
	}
	if !strings.Contains(toastText, "Saved.") {
		t.Errorf("toast text %q lacks the attribute's title", toastText)
	}
}

// segmentedRadio emits the exact <input type="radio"> markup the framework/ui.SegmentedControl component renders for.
const segmentedRadio = `
<input type="radio" name="%s" value="%s" class="fui-segmented__input" id="%s--%s"
       data-cui-rpc="%s" data-cui-rpc-method="POST"%s>`

func segmentedPage(form bool, extraInputAttrs, signalSpan string) string {
	var signalAttr string
	if signalSpan != "" {
		signalAttr = ` data-cui-rpc-signal="` + signalSpan + `"`
	}
	radio := func(val string) string {
		return fmt.Sprintf(segmentedRadio, "plan", val, "plan", val, "/plan/set", signalAttr+extraInputAttrs)
	}
	open, closeTag := "<div>", "</div>"
	if form {
		open, closeTag = `<form id="picker">`, `</form>`
	}
	echo := "single"
	if signalSpan == "" {
		echo = ""
	}
	return fmt.Sprintf(`<!doctype html><html><head><title>seg</title></head><body>
%s
  <div class="fui-segmented" role="radiogroup" aria-label="Plan" data-count="2">
    <label class="fui-segmented__option" for="plan--single" data-position="0">%s<span>Single machine</span></label>
    <label class="fui-segmented__option" for="plan--unlimited" data-position="1">%s<span>Unlimited machines</span></label>
  </div>
%s
<p>Chosen: <span id="echo" data-cui-signal="plan-echo" data-cui-signal-mode="text">%s</span></p>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`, open, radio("single"), radio("unlimited"), closeTag, echo)
}

// planSetHandler records the decoded JSON body and replies with the chosen plan value, falling back to the SAME.
func planSetHandler(t *testing.T, mu *sync.Mutex, recorded *map[string]string, hits *int) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]string
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &m)
		}
		mu.Lock()
		*hits++
		*recorded = m
		mu.Unlock()
		chosen := m["plan"]
		if chosen == "" {
			chosen = "single" // the confidently-wrong default the empty-body bug produces
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, chosen)
	}
}

// TestSegmentedControl_RPCPostsSelectedValue is the core proof for #194: a SegmentedControl radio inside a <form>.
func TestSegmentedControl_RPCPostsSelectedValue(t *testing.T) {
	chromedptest.Parallel(t)

	var mu sync.Mutex
	var recorded map[string]string
	hits := 0

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/plan/set", planSetHandler(t, &mu, &recorded, &hits))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, segmentedPage(true, "", "plan-echo"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var echo string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`plan--unlimited`)), chromedp.Sleep(800*time.Millisecond), chromedptest.Into(&echo, chromedp.Text(chromedp.ID(`echo`))))

	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("plan RPC hit %d time(s), want 1", hits)
	}
	got := recorded["plan"]
	if got != "unlimited" {
		t.Errorf("server received plan=%q, want \"unlimited\" — the radio's selection did not round-trip in the body (recorded=%v)", got, recorded)
	}
	// The echo is the user-visible symptom: before the fix the empty body made the handler render its default, so the.
	if echo != "unlimited" {
		t.Errorf("echo rendered %q, want \"unlimited\" — the server echoed its default because the selection never arrived", echo)
	}
}

// TestSegmentedControl_RPCExplicitBodyWins pins the precedence contract: an explicit data-cui-rpc-body must still.
func TestSegmentedControl_RPCExplicitBodyWins(t *testing.T) {
	chromedptest.Parallel(t)

	var mu sync.Mutex
	var recorded map[string]string
	hits := 0

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/plan/set", planSetHandler(t, &mu, &recorded, &hits))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		// data-cui-rpc-body on the radio; the form also carries a plan field
		// whose value differs, so the assertion can tell which source won.
		fmt.Fprint(w, segmentedPage(true, ` data-cui-rpc-body='{"plan":"override"}'`, ""))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`plan--unlimited`)), chromedp.Sleep(800*time.Millisecond))

	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("plan RPC hit %d time(s), want 1", hits)
	}
	if recorded["plan"] != "override" {
		t.Errorf("plan=%q, want \"override\" — explicit data-cui-rpc-body must win over form serialization", recorded["plan"])
	}
}

// TestSegmentedControl_RPCNoFormDoesNotError pins requirement #3: a form control with NO enclosing form (node.form.
func TestSegmentedControl_RPCNoFormDoesNotError(t *testing.T) {
	chromedptest.Parallel(t)

	var mu sync.Mutex
	var recorded map[string]string
	hits := 0

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/plan/set", planSetHandler(t, &mu, &recorded, &hits))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>seg-noform</title></head><body>
<script>window.__pageErrors=[];window.addEventListener('error',function(e){window.__pageErrors.push(e.message||String(e));});</script>
<div class="fui-segmented" role="radiogroup" aria-label="Plan" data-count="2">
  <label class="fui-segmented__option" for="plan--single" data-position="0">
    <input type="radio" name="plan" value="single" class="fui-segmented__input" id="plan--single" data-cui-rpc="/plan/set" data-cui-rpc-method="POST" data-cui-rpc-signal="plan-echo" checked>
    <span>Single machine</span>
  </label>
  <label class="fui-segmented__option" for="plan--unlimited" data-position="1">
    <input type="radio" name="plan" value="unlimited" class="fui-segmented__input" id="plan--unlimited" data-cui-rpc="/plan/set" data-cui-rpc-method="POST" data-cui-rpc-signal="plan-echo">
    <span>Unlimited machines</span>
  </label>
</div>
<span id="echo" data-cui-signal="plan-echo" data-cui-signal-mode="text">single</span>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var pageErrs []string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`plan--unlimited`)), chromedp.Sleep(700*time.Millisecond), chromedptest.EvalInto(`window.__pageErrors`, &pageErrs))

	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("plan RPC hit %d time(s), want 1 — a form control with no enclosing form must still dispatch (empty body), not error", hits)
	}
	if len(pageErrs) > 0 {
		t.Errorf("unexpected page error(s) dispatching a form-control RPC with no form: %v", pageErrs)
	}
	// No form → legacy empty body. The recorded map has no plan; that is
	// today's documented behaviour, NOT a regression.
	if plan, ok := recorded["plan"]; ok && plan != "" {
		t.Errorf("no-form control posted plan=%q unexpectedly; a control with no enclosing form must keep the legacy empty body", plan)
	}
}

// TestKiln_RPCFormControlCarriesValue covers the SIBLING dispatcher (_dispatchKiln) for the same class of bug: a.
func TestKiln_RPCFormControlCarriesValue(t *testing.T) {
	chromedptest.Parallel(t)

	var mu sync.Mutex
	var recorded map[string]string
	hits := 0

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/kiln/tool/set-plan", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]string
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &m)
		}
		mu.Lock()
		hits++
		recorded = m
		mu.Unlock()
		writeJSON(w, `{}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>kiln</title></head><body class="kiln-app">
<form id="picker">
  <div class="fui-segmented" role="radiogroup" aria-label="Plan" data-count="2">
    <label class="fui-segmented__option" for="plan--single" data-position="0">
      <input type="radio" name="plan" value="single" class="fui-segmented__input" id="plan--single" data-kiln-tool="set-plan" checked>
      <span>Single machine</span>
    </label>
    <label class="fui-segmented__option" for="plan--unlimited" data-position="1">
      <input type="radio" name="plan" value="unlimited" class="fui-segmented__input" id="plan--unlimited" data-kiln-tool="set-plan">
      <span>Unlimited machines</span>
    </label>
  </div>
</form>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`plan--unlimited`)), chromedp.Sleep(700*time.Millisecond))

	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("kiln tool hit %d time(s), want 1", hits)
	}
	if recorded["plan"] != "unlimited" {
		t.Errorf("kiln tool received plan=%q, want \"unlimited\" — a data-kiln-tool form control must serialize its form, not post '' (recorded=%v)", recorded["plan"], recorded)
	}
}
