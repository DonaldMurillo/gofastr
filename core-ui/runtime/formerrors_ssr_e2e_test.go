package runtime

import (
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// ssrErroredFormPage is the shape headless.Field renders for a form
// the server refused on a full page: each errored control carries
// aria-invalid and points at a filled error paragraph whose hook value
// is empty (the server's, not the module's).
const ssrErroredFormPage = `<!doctype html><html><head><title>ssr errors</title></head><body>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">
  <div data-hui-field="">
    <label for="a">A</label>
    <input id="a" name="a" value="" aria-invalid="true" aria-describedby="a-error">
    <p id="a-error" role="alert" data-hui-field-error="">A was wrong</p>
  </div>
  <div data-hui-field="">
    <label for="b">B</label>
    <input id="b" name="b" value="" aria-invalid="true" aria-describedby="b-error">
    <p id="b-error" role="alert" data-hui-field-error="">B was wrong</p>
  </div>
  <button type="submit" id="go">Save</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`

const ssrErrorState = `JSON.stringify({
	a: document.getElementById('a-error').textContent,
	b: document.getElementById('b-error').textContent,
	aInvalid: document.getElementById('a').getAttribute('aria-invalid') || '',
	bInvalid: document.getElementById('b').getAttribute('aria-invalid') || '',
})`

// TestSSRErrorClearedOnJSRetry: a page served with errors on A and B
// retries through data-cui-rpc and the server now refuses only B. A's
// server-rendered message goes with its aria-invalid; B shows the new
// message. Before the fix clear() emptied only nodes the module had
// filled, so A's stale message stayed on screen.
func TestSSRErrorClearedOnJSRetry(t *testing.T) {
	chromedptest.Parallel(t)
	srv := formErrorsServer(t, ssrErroredFormPage, func(int32) (int, string) {
		return http.StatusUnprocessableEntity, `{"error":"validation failed","fields":{"b":["B is still wrong"]}}`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	var state string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('b-error').textContent === 'B is still wrong'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(ssrErrorState, &state),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	want := `{"a":"","b":"B is still wrong","aInvalid":"","bInvalid":"true"}`
	if state != want {
		t.Errorf("after the retry refused only B:\n got %s\nwant %s", state, want)
	}
}

// TestSSRErrorClearedOnJSSuccess: the same page whose first retry
// succeeds. The formerrors module has not loaded (nothing failed yet
// in this document), and the server's messages still have to go.
func TestSSRErrorClearedOnJSSuccess(t *testing.T) {
	chromedptest.Parallel(t)
	srv := formErrorsServer(t, ssrErroredFormPage, func(int32) (int, string) {
		return http.StatusOK, `{"ok":true}`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	var state string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('a-error').textContent === '' && document.getElementById('b-error').textContent === ''`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(ssrErrorState, &state),
	); err != nil {
		t.Fatalf("chromedp: %v (the server's messages stayed after a successful retry)", err)
	}
	if want := `{"a":"","b":"","aInvalid":"","bInvalid":""}`; state != want {
		t.Errorf("after a successful retry:\n got %s\nwant %s", state, want)
	}
}

// TestSSRExternalErrorClearedOnJSSuccess: the only error the server
// rendered sits on a control outside the form, associated by form="f",
// and the first retry succeeds with the formerrors module not loaded.
// The error still has to go, on the data-cui-rpc path and the plain
// bridge alike. Before the fix both looked for an error inside the form
// only, so they never loaded the module and the message stayed.
func TestSSRExternalErrorClearedOnJSSuccess(t *testing.T) {
	chromedptest.Parallel(t)
	outside := map[string]string{
		"field": `<div data-hui-field=""><label for="x">X</label>
  <input id="x" name="x" form="f" value="" aria-invalid="true" aria-describedby="x-error">
  <p id="x-error" role="alert" data-hui-field-error="">X was wrong</p></div>`,
		"bare choice": `<label data-hui-choice=""><input type="checkbox" id="x" name="x" form="f" value="yes" aria-invalid="true" aria-describedby="x-error"> X</label>
<p id="x-error" role="alert" data-hui-field-error="">X was wrong</p>`,
	}
	forms := map[string]string{
		"rpc":   `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">`,
		"plain": `<form id="f" action="/rpc/save" method="POST" enctype="application/json">`,
	}
	for kind, open := range forms {
		for shape, field := range outside {
			page := `<!doctype html><html><head><title>external ssr error</title></head><body>
<section>` + field + `</section>
` + open + `
  <div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value="a@b.c"></div>
  <button type="submit" id="go">Save</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`
			t.Run(kind+" "+shape, func(t *testing.T) { runExternalErrorSuccess(t, page) })
		}
	}
}

// runExternalErrorSuccess serves page, whose control x outside the form
// shows the server's error, submits the form to a 200 and reports what
// x still shows.
func runExternalErrorSuccess(t *testing.T, page string) {
	srv := formErrorsServer(t, page, func(int32) (int, string) {
		return http.StatusOK, `{"ok":true}`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var cold bool
	var state string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedptest.EvalInto(`!window.__gofastr?.loadedModules?.formerrors`, &cold),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('x-error').textContent === ''`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`(document.getElementById('x').getAttribute('aria-invalid') || '') + '|' + document.getElementById('x-error').textContent`, &state),
	); err != nil {
		t.Fatalf("chromedp: %v (the external control's server error stayed after a successful retry)", err)
	}
	if !cold {
		t.Fatal("fixture: the formerrors module loaded before the retry")
	}
	if state != "|" {
		t.Errorf("the external control after a successful retry reads %q (aria-invalid|message), want both cleared", state)
	}
}
