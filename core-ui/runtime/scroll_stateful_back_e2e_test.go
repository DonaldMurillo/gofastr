package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestStatefulBackKeepsThePendingRail: history /rail-a, /rail-a?pane=1
// (a stateful pane param), /rail-b. A first Back to /rail-a?pane=1 is
// held loading; a second Back to /rail-a differs from it only in the
// pane param. /rail-b still shows, so a scroll of its rail is /rail-b's,
// and the commit restores /rail-a's rail (50). Before the fix the
// stateful-only move cleared the held entry first: /rail-b's 310 landed
// in /rail-a's record and the commit restored it.
func TestStatefulBackKeepsThePendingRail(t *testing.T) {
	chromedptest.Parallel(t)
	for _, envelope := range []bool{false, true} {
		name := "plain navigator"
		if envelope {
			name = "envelope navigator"
		}
		t.Run(name, func(t *testing.T) { statefulBackKeepsRail(t, envelope) })
	}
}

func statefulBackKeepsRail(t *testing.T, envelope bool) {
	srv := railSite(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	const top = `document.getElementById('rail').scrollTop`
	const settled = `!document.documentElement.hasAttribute('aria-busy')`
	// The pane param is stateful: a marker outside main declares it.
	const pane = `document.body.insertAdjacentHTML('beforeend', '<div data-hui-pane-deeplink="pane" hidden></div>')`
	var backTop float64
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/rail-a"),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1; `+pane+`; `+top+` = 50`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL('/rail-a?pane=1')`),
		chromedp.Evaluate[chromedp.Void](top+` = 120`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Click(chromedp.ID(`to-other`)),
		chromedp.WaitVisible(chromedp.ID(`rail-b`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](top+` = 250`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](holdRailA),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.search === '?pane=1' && !!window.__releaseA`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/rail-a' && location.search === ''`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](top+` = 310`),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr_transport = null; window.__releaseA()`),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		chromedp.Poll[chromedp.Void](settled, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(top, &backTop),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("fixture: a navigation reloaded the document")
	}
	if backTop < 45 || backTop > 55 {
		t.Errorf("commit: /rail-a's rail scrollTop = %v, want ≈50 (its own entry, not /rail-b's 310)", backTop)
	}
}
