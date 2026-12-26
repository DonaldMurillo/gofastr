package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// namedMatches is the control that shadows a form's matches method.
const namedMatches = `<input type="hidden" name="matches" value="x">`

// TestNamedMatchesKeepsSubmitIntercepted: a control named matches
// shadows the form's matches method (HTML's named access). An RPC form
// and a plain SPA form holding one still submit through the bridge: the
// page stays, and the save reports the form committed once. Before the
// fix the submit bridge called the control, threw before
// preventDefault, and the browser posted the form natively, leaving the
// page for the raw JSON answer.
func TestNamedMatchesKeepsSubmitIntercepted(t *testing.T) {
	chromedptest.Parallel(t)
	for name, form := range map[string]string{
		"rpc":   `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">`,
		"plain": `<form id="f" action="/rpc/save" method="POST" data-cui-spa>`,
	} {
		t.Run(name, func(t *testing.T) { namedMatchesSubmit(t, form) })
	}
}

func namedMatchesSubmit(t *testing.T, form string) {
	srv := formErrorsServer(t, namedControlPage(form, namedMatches, false), func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var results string
	var stayed bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`window.__stay = true`),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Sleep(800*time.Millisecond),
		chromedptest.EvalInto(`window.__stay === true`, &stayed),
		chromedptest.EvalInto(`JSON.stringify(window.__results || null)`, &results),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !stayed || results != `[true]` {
		t.Errorf("page stayed %v, formresult events %s; want the page kept and [true]", stayed, results)
	}
}

// TestNamedMatchesFallbackReplays: a plain SPA form holding a control
// named matches, submitted while the RPC module fails to load. The
// bridge already cancelled the submit, so its fallback replays it
// natively. Before the fix the fallback called the control, threw, and
// the submission the reader made was dropped.
func TestNamedMatchesFallbackReplays(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" action="/rpc/save" method="POST" data-cui-spa>`, namedMatches, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	const spyReplay = `window.__replays = 0; HTMLFormElement.prototype.requestSubmit = function () { window.__replays++; }`
	var replays int
	var cold bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedptest.EvalInto(`!window.__gofastr.loadedModules?.rpc`, &cold),
		chromedp.Evaluate[chromedp.Void](holdScript("rpc")+`; `+spyReplay),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__failScript`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__failScript()`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.__replays`, &replays),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !cold {
		t.Fatal("fixture: the RPC module was loaded before the submit")
	}
	if replays != 1 {
		t.Errorf("native replays after the module failed = %d, want 1", replays)
	}
}
