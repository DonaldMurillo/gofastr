package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// lateAnswers are what a layout form's submit gets back after the reader
// moved on: a success, a refusal whose body read fails, no answer, and a
// redirect (an expired session's sign-in page).
var lateAnswers = map[string]string{
	"200":      `res(new Response('"a-ok"', { status: 200, headers: { 'Content-Type': 'application/json' } }))`,
	"422 body": `res(new Response(new ReadableStream({ start(c) { c.error(new TypeError('cut')); } }), { status: 422, headers: { 'Content-Type': 'application/json' } }))`,
	"rejected": `rej(new TypeError('offline'))`,
	"redirect": `{ const r = new Response('<p>sign in</p>', { status: 200, headers: { 'Content-Type': 'text/html' } }); Object.defineProperty(r, 'redirected', { value: true }); res(r); }`,
}

// TestLateAnswerLeavesTheNextPage: a layout form outlives the swap to
// /b, so its answer from /a, whatever it is, is /a's. It must not land
// in /b's signal or report the form committed or failed there. Before
// the fix only a refusal was checked: a late 200 replaced /b's signal,
// and a failed body read, a rejected fetch or a redirect wrote a
// network error into it and dispatched a formresult on /b.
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
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](hold),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/b'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('save-result', 'b-text'); window.__release()`),
		chromedp.Sleep(600*time.Millisecond), // the answer, a formerrors load and its 50ms beat
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
		chromedptest.EvalInto(`document.getElementById('f').isConnected`, &connected),
		chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal),
		chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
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
