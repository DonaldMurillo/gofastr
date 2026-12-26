package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestEnvelopeLeaveSkipsAnInvalidatedPage: on a page with an outlet, a
// save on /a answers 200 after a newer save took over (the cache drops
// /a), and the newer save is refused. The page shown is no truer than
// the entry the write evicted, so leaving it captures nothing: Back to
// /a fetches it again. Before the fix the leave-capture cached the live
// DOM, refusal marks included, and Back replayed it: at the leave with
// the module in, or at its boot capture when it loads with the first
// navigation.
func TestEnvelopeLeaveSkipsAnInvalidatedPage(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, warm string }{
		{"module loaded before the save", `window.__gofastr.loadModule('envelope')`},
		{"module loaded by the navigation", `0`},
	} {
		t.Run(tc.name, func(t *testing.T) { leaveSkipsInvalidated(t, tc.warm) })
	}
}

func leaveSkipsInvalidated(t *testing.T, warm string) {
	srv := commitSite(t, commitForm("rpc"), false, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	// The first save answers 200; the queued one is refused.
	const answer = `window.__bodies.length === 1 ? new Response('"ok"', { status: 200, headers: { 'Content-Type': 'application/json' } }) : new Response('{"error":"no","fields":{"email":["is taken"]}}', { status: 422, headers: { 'Content-Type': 'application/json' } })`
	// __pages counts the page fetches of /a.
	const countA = `(() => { const t = window.__gofastr_transport; window.__pages = 0; window.__gofastr_transport = (input, init) => { if (String((input && input.url) || input).endsWith('/a')) window.__pages++; return t(input, init); }; })()`
	var pages int
	var envelopeRan bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](warm),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](holdSaves(answer)),
		setEmail("one"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("two"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[1]()`),
		chromedp.Poll[chromedp.Void](`document.getElementById('email').getAttribute('aria-invalid') === 'true'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](countA),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		chromedp.Poll[chromedp.Void](`!document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/a'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.__pages`, &pages),
		chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &envelopeRan),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !envelopeRan {
		t.Fatal("fixture: the envelope navigator did not run")
	}
	if pages != 1 {
		t.Errorf("fetches of /a on Back = %d, want 1 (its invalidated live DOM is not cached on leave)", pages)
	}
}
