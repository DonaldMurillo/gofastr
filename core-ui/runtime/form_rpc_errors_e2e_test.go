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

// TestDispatchRPC_FormFailureShowsFieldErrors: a form whose submission
// the server refuses with the validation envelope shows each field's
// error beside its control through the headless hooks and nothing
// else: a rendered error node ([data-hui-field-error], here the
// reserved empty one) is filled in place and marked "filled"; a field
// without one gets a live paragraph (value "live") as its last child;
// a bare choice gets it right after the label. Each control is marked
// invalid and described by its node, and the next submission that
// succeeds clears all of it: live nodes go, the reserved node empties
// back to its reserved state. The module names no kit class, so the
// live nodes carry none. Before this the runtime swallowed the 400
// and the user saw nothing move.
func TestDispatchRPC_FormFailureShowsFieldErrors(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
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
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>errors</title></head><body>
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
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('f-estimate-error').getAttribute('data-hui-field-error') === 'filled'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.Into(&reservedMsg, chromedp.Text(chromedp.ID(`f-estimate-error`))),
		chromedptest.EvalInto(`document.getElementById('f-estimate-error').getAttribute('data-hui-field-error')`, &reservedState),
		chromedptest.EvalInto(`document.getElementById('f-estimate').closest('[data-hui-field]').querySelectorAll('[data-hui-field-error]').length`, &reservedNodes),
		chromedptest.AttrInto(&invalid, chromedp.AttributeValue(chromedp.ID(`f-estimate`), "aria-invalid")),
		chromedptest.AttrInto(&describedBy, chromedp.AttributeValue(chromedp.ID(`f-estimate`), "aria-describedby")),
		chromedptest.EvalInto(`document.getElementById('f-title').closest('[data-hui-field]').lastElementChild.textContent`, &liveMsg),
		chromedptest.EvalInto(`document.getElementById('f-title').closest('[data-hui-field]').lastElementChild.id`, &liveID),
		chromedptest.AttrInto(&liveDescribedBy, chromedp.AttributeValue(chromedp.ID(`f-title`), "aria-describedby")),
		chromedptest.EvalInto(`document.querySelector('[data-hui-choice]').nextElementSibling.textContent`, &boxMsg),
		chromedptest.EvalInto(`document.querySelector('[data-hui-choice]').nextElementSibling.matches('p[data-hui-field-error="live"]:not([role])')`, &boxAfterLabel),
		chromedptest.EvalInto(`document.querySelectorAll('[data-hui-field-error="live"][class]').length`, &classedLive),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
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
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.querySelectorAll('[data-hui-field-error="live"], [data-hui-field-error="filled"]').length === 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`document.querySelectorAll('[aria-invalid="true"]').length`, &errCount),
		chromedptest.EvalInto(`document.getElementById('f-estimate-error').textContent + '|' + document.getElementById('f-estimate-error').getAttribute('data-hui-field-error')`, &reservedText),
	); err != nil {
		t.Fatalf("second submit: %v", err)
	}
	if errCount != 0 {
		t.Fatalf("aria-invalid controls after a successful submit = %d", errCount)
	}
	if reservedText != "|" {
		t.Fatalf("reserved node after a successful submit = %q, want empty and reserved", reservedText)
	}
}

// TestDispatchRPC_RetryKeepsErrorsUntilResponse: re-submitting a refused
// data-cui-rpc form must not clear aria-invalid or its error text before the
// retry fetch returns; clearing mid-flight flashes valid borders and collapses
// wrapped error slots until the 422 comes back. A subsequent 2xx still clears
// every error once the server accepts the form.
func TestDispatchRPC_RetryKeepsErrorsUntilResponse(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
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
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>retry</title></head><body>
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
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`go`)),
		// First submit refuses immediately and populates the error.
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('f-slug-error').textContent === 'must match pattern'`, chromedp.WithPollingTimeout(10*time.Second)),
		// Second submit sleeps 250ms on the server: observe state while aria-busy is active.
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('f').getAttribute('aria-busy') === 'true'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`JSON.stringify({
			inv: document.getElementById('f-slug').getAttribute('aria-invalid'),
			txt: document.getElementById('f-slug-error').textContent,
		})`, &inFlightState),
		chromedp.Poll[chromedp.Void](`!document.getElementById('f').hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second)),
		// Third submit succeeds and clears both aria-invalid and error text.
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('f-slug').getAttribute('aria-invalid') === null`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`document.getElementById('f-slug-error').textContent + '|' + document.getElementById('f-slug-error').getAttribute('data-hui-field-error')`, &afterSuccess),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if want := `{"inv":"true","txt":"must match pattern"}`; inFlightState != want {
		t.Fatalf("error state while retry was in flight = %s, want %s", inFlightState, want)
	}
	if afterSuccess != "|" {
		t.Fatalf("reserved error node after 2xx = %q, want empty and reserved", afterSuccess)
	}
}
