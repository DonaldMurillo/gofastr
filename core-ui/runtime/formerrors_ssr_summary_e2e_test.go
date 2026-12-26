package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// summaryForms are a form the server rendered refused: its summary
// (data-hui-form-errors and the focusable alert) and no invalid control,
// the shape of a page whose refusal named no field.
var summaryForms = map[string]string{
	"rpc":   `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-hui-form-errors="">`,
	"plain": `<form id="f" action="/rpc/save" method="POST" data-cui-spa data-hui-form-errors="">`,
}

func summaryPage(kind string) string {
	return `<!doctype html><html><head><title>summary</title></head><body>` + summaryForms[kind] + `
<div role="alert" tabindex="-1">Try again</div>
<div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value="a@b.c"></div>
<button type="submit" id="save">Save</button></form>
<script src="/__gofastr/runtime.js"></script></body></html>`
}

// TestRetryClearsServerSummary: a successful retry of a form the server
// rendered refused takes the summary down, whether formerrors was loaded
// (warm) or not (cold), and a second refusal replaces it. Before the fix
// rpc.js loaded formerrors only for an invalid control and clear() left
// the summary, so "Try again" stayed over a saved form.
func TestRetryClearsServerSummary(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		for _, c := range []struct {
			name   string
			warm   bool
			status int
		}{{"cold 200", false, 200}, {"warm 200", true, 200}, {"422", false, 422}} {
			t.Run(kind+" "+c.name, func(t *testing.T) { retryClearsSummary(t, kind, c.warm, c.status) })
		}
	}
}

func retryClearsSummary(t *testing.T, kind string, warm bool, status int) {
	body := `{"ok":true}`
	if status != 200 {
		body = `{"error":"validation failed","fields":{"email":["is taken"]}}`
	}
	srv := formErrorsServer(t, summaryPage(kind), func(int32) (int, string) { return status, body })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	warmJS := `true`
	if warm {
		warmJS = `window.__gofastr.loadModule('formerrors').then(() => true)`
	}
	var summary, marked bool
	var invalid int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](warmJS, chromedp.EvalAwaitPromise),
		chromedp.Evaluate[chromedp.Void](`window.__results = []; document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok))`),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__results.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(400*time.Millisecond), // a cold formerrors load
		chromedptest.EvalInto(`[...document.querySelectorAll('[role="alert"]')].some((e) => e.textContent.includes('Try again'))`, &summary),
		chromedptest.EvalInto(`document.getElementById('f').hasAttribute('data-hui-form-errors')`, &marked),
		chromedptest.EvalInto(`document.querySelectorAll('[aria-invalid="true"]').length`, &invalid),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if summary || marked {
		t.Errorf("the server's summary outlived the answer %d: alert shown %v, data-hui-form-errors %v", status, summary, marked)
	}
	if want := map[bool]int{true: 0, false: 1}[status == 200]; invalid != want {
		t.Errorf("%d controls marked invalid after the answer %d, want %d", invalid, status, want)
	}
}
