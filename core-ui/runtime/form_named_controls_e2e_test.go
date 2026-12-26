package runtime

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// namedControlPage is a page with one form whose controls are body. The
// transport holds POST /rpc/save until window.__release() when hold is
// set, and every formresult the form dispatches lands in __results.
func namedControlPage(form, body string, hold bool) string {
	transport := ``
	if hold {
		transport = `<script>window.__gofastr_transport = (input, init) => {
  const p = fetch(input, init);
  if (!String((input && input.url) || input).includes('/rpc/save')) return p;
  return new Promise((r) => { window.__release = () => r(p); });
};</script>`
	}
	return `<!doctype html><html><head><title>named</title>` + transport + `</head><body>
<div id="host">` + form + body + `
<div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value="a@b.c"></div>
<button type="submit" id="save">Save</button></form></div>
<script>window.__results = []; document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));</script>
<script src="/__gofastr/runtime.js"></script></body></html>`
}

// TestNamedControlKeepsPlainFormClean: a control named querySelector
// shadows the form's method (HTML's named access). A successful plain
// SPA submit reports the form committed once. Before the fix clearing
// its errors called the control, threw, and the catch reported the
// saved form failed: [true, false].
func TestNamedControlKeepsPlainFormClean(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" action="/rpc/save" method="POST" data-cui-spa>`,
		`<input type="hidden" name="querySelector" value="x">`, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var results string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__results.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if results != `[true]` {
		t.Errorf("formresult events = %s, want [true]", results)
	}
}

// TestNamedControlDetachedFormRefusal: a form whose control is named
// isConnected leaves the page while its submit is in flight; the
// refusal must not land in its signal. Before the fix form.isConnected
// read the control (truthy), so the detached form's 422 replaced the
// signal.
func TestNamedControlDetachedFormRefusal(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-signal="save-result">`,
		`<input type="hidden" name="isConnected" value="x">`, true)
	srv := formErrorsServer(t, page, func(int32) (int, string) {
		return 422, `{"error":"validation failed","fields":{"email":["is taken"]}}`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var signal string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('f').remove(); window.__gofastr.setSignal('save-result', 'kept'); window.__release()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if signal != `"kept"` {
		t.Errorf("a detached form's refusal replaced the signal: got %s, want \"kept\"", signal)
	}
}

// TestRemovedFormIsNotAnnounced: formerrors announces a refusal after a
// 50ms beat. A form removed within the beat is gone, so its errors are
// not announced. Before the fix the queue kept the detached form and the
// live region read its errors.
func TestRemovedFormIsNotAnnounced(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">`, ``, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) {
		return 422, `{"error":"validation failed","fields":{"email":["is taken"]}}`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var region string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		// Removes the form as soon as the report marks a control, inside
		// the beat.
		chromedp.Evaluate[chromedp.Void](`new MutationObserver((_, o) => {
  const f = document.getElementById('f');
  if (f?.querySelector('[aria-invalid="true"]')) { f.remove(); window.__removed = true; o.disconnect(); }
}).observe(document.body, { subtree: true, attributes: true, attributeFilter: ['aria-invalid'] })`),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__removed`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('cui-form-errors')?.textContent || ''`, &region),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if region != "" {
		t.Errorf("the removed form's errors were announced: %q", region)
	}
}

// TestNamedControlsLetTheFormFinish: controls named setAttribute,
// removeAttribute and reset shadow the form's own methods. An RPC save
// that succeeds still marks and clears the form busy, resets it, and
// frees it for the next submit. Before the fix the busy marks and the
// reset called the controls: the dispatch threw, the form stayed busy
// and later saves never went out.
func TestNamedControlsLetTheFormFinish(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-reset>`,
		`<input type="hidden" name="setAttribute" value="x"><input type="hidden" name="removeAttribute" value="x"><button type="button" name="reset">Reset</button>`, false)
	var hits atomic.Int32
	srv := formErrorsServer(t, page, func(n int32) (int, string) { hits.Store(n); return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var results, email string
	var busy bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('email').value = 'changed'`),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__results.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results),
		chromedptest.EvalInto(`document.getElementById('email').value`, &email),
		chromedptest.EvalInto(`(() => { const f = document.getElementById('f'); return f.hasAttribute('aria-busy') || f.classList.contains('cui-loading'); })()`, &busy),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__results.length > 1`, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("chromedp: %v (results %s, hits %d)", err, results, hits.Load())
	}
	if results != `[true]` || email != "a@b.c" || busy {
		t.Errorf("after the save: results %s, email %q, busy %v; want [true], reset to \"a@b.c\", not busy", results, email, busy)
	}
	if hits.Load() != 2 {
		t.Errorf("saves sent = %d, want 2 (the form is free after the first)", hits.Load())
	}
}

// TestSecondPressAfterAResetSendsNothing: the second press of a double click
// can land after the first one's answer emptied the form. It sends nothing;
// a later press, or one after typing, does.
func TestSecondPressAfterAResetSendsNothing(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-reset>`, ``, false)
	var hits atomic.Int32
	srv := formErrorsServer(t, page, func(n int32) (int, string) { hits.Store(n); return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		// Presses again in the same moment the form is reset, then types and presses.
		chromedp.Evaluate[chromedp.Void](`(() => {
			const f = document.getElementById('f'), save = document.getElementById('save');
			f.addEventListener('gofastr:formresult', () => setTimeout(() => { window.__again = 1; save.click(); }, 50), { once: true });
			document.getElementById('email').value = 'changed'; save.click();
		})()`),
		chromedp.Poll[chromedp.Void](`window.__again`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("a double press sent the form %d times, want 1", n)
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__results.length > 1`, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("a later press: %v", err)
	}
	if n := hits.Load(); n != 2 {
		t.Errorf("after a later press the form was sent %d times, want 2", n)
	}
}
