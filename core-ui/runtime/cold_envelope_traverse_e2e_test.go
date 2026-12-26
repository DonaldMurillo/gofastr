package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestForwardSupersedesColdEnvelopeBack: a Back that waits on the
// envelope module is pending like a click. A Forward to the page the
// reader came from, before the module lands, supersedes it: the reader
// ends on /b. Before the fix the cold load left the router's path on
// the page before the Back, so the Forward read as a same-page move,
// and the module's arrival swapped /a in under the URL /b.
func TestForwardSupersedesColdEnvelopeBack(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, setup string }{
		// A click to /b waits on the module; Back and Forward follow.
		{"click then back", `document.getElementById('to-b').click()`},
		// The router's own push puts /b on the history (as a pane deep
		// link does); Back to /a is the first load.
		{"back from a pushed entry", `window.__gofastr._pushURL('/b')`},
	} {
		t.Run(tc.name, func(t *testing.T) { forwardSupersedesColdBack(t, tc.setup) })
	}
}

func forwardSupersedesColdBack(t *testing.T, setup string) {
	srv := coldEnvelopeSite(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var path, page string
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`to-b`)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1; `+holdModule("envelope")+`; `+setup),
		chromedp.Poll[chromedp.Void](`location.pathname === '/b'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/a' && window.__holds.length > 0`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/b'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._navHooks?.envelope && !document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`document.getElementById('page').textContent`, &page),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("fixture: a navigation reloaded the document")
	}
	if path != "/b" || page != "/b" {
		t.Errorf("after Back then Forward while the module loads: URL %s, page %s; want /b, /b", path, page)
	}
}
