package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// A form refusal belongs to the page its submit went out on. A form on
// /a publishes its answer to data-cui-rpc-signal="save-result"; the
// reader moves to /b, which holds its own value in that signal, before
// the 422 answers. The refusal must leave /b's value alone, whether the
// form left the document with /a's main or stayed in the layout. Before
// the fix rpc.js published the refusal before formerrors' page check,
// so /a's validation failure replaced /b's text.
func TestLateRefusalKeepsTheNextPagesSignal(t *testing.T) {
	chromedptest.Parallel(t)
	for _, envelope := range []bool{false, true} {
		for _, inLayout := range []bool{false, true} {
			name := "plain navigator"
			if envelope {
				name = "envelope navigator"
			}
			if inLayout {
				name += ", layout form"
			} else {
				name += ", form in main"
			}
			t.Run(name, func(t *testing.T) { runLateRefusalSignal(t, envelope, inLayout) })
		}
	}
}

func runLateRefusalSignal(t *testing.T, envelope, inLayout bool) {
	form := strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`,
		`data-cui-rpc-method="POST" data-cui-rpc-signal="save-result"`, 1)
	srv := commitSite(t, form, inLayout, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var soft, envelopeRan, connected bool
	var signal string
	var invalid int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1; window.__form = document.getElementById('f')`),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/b'`, chromedp.WithPollingTimeout(10*time.Second)),
		// /b's own value in the signal.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('save-result', 'b-text')`),
		chromedp.Evaluate[chromedp.Void](`window.__release()`),
		chromedp.Sleep(600*time.Millisecond), // the refusal, a formerrors load and its 50ms beat
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
		chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan),
		chromedptest.EvalInto(`window.__form.isConnected`, &connected),
		chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal),
		chromedptest.EvalInto(`document.querySelectorAll('[aria-invalid="true"]').length`, &invalid),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft || envelopeRan != envelope || connected != inLayout {
		t.Fatalf("fixture: client navigation %v, envelope navigator %v (want %v), form connected %v (want %v)",
			soft, envelopeRan, envelope, connected, inLayout)
	}
	if signal != `"b-text"` {
		t.Errorf("/a's late refusal replaced /b's save-result signal: got %s, want \"b-text\"", signal)
	}
	if invalid != 0 {
		t.Errorf("/a's late refusal marked %d controls invalid on /b", invalid)
	}
}
