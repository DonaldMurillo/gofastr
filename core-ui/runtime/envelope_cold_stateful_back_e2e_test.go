package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestColdEnvelopeLandsOnTheLatestBack: history /rail-a,
// /rail-a?pane=1 (a stateful pane param), /rail-b, on a page whose
// envelope module has not loaded. A first Back to /rail-a?pane=1 waits
// on the module; a second Back to /rail-a only drops the pane param, so
// the router moves to it without a new navigation. When the module
// lands it loads /rail-a: the URL, the router's path and the
// gofastr:navigate event all name /rail-a. Before the fix the module
// loaded the first Back's /rail-a?pane=1 under the URL /rail-a.
func TestColdEnvelopeLandsOnTheLatestBack(t *testing.T) {
	chromedptest.Parallel(t)
	srv := railSite(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	const pane = `document.body.insertAdjacentHTML('beforeend', '<div data-hui-pane-deeplink="pane" hidden></div>')`
	// An outlet makes the next navigation the envelope module's; it was
	// not on the page at boot, so the module is still cold.
	const outlet = `document.querySelector('[data-cui-layout]').insertAdjacentHTML('afterbegin', '<div data-cui-outlet="l:site#side" id="side">SIDE</div>');
window.__navs = []; addEventListener('gofastr:navigate', (e) => window.__navs.push(e.detail.path))`
	var url, current, navs string
	var cold, soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/rail-a"),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1; `+pane),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL('/rail-a?pane=1')`),
		chromedp.Click(chromedp.ID(`to-other`)),
		chromedp.WaitVisible(chromedp.ID(`rail-b`)),
		chromedptest.EvalInto(`!window.__gofastr.loadedModules?.envelope`, &cold),
		chromedp.Evaluate[chromedp.Void](outlet+`; `+holdModule("envelope")),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.search === '?pane=1' && window.__holds.length > 0`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/rail-a' && location.search === ''`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__releaseModule()`),
		chromedp.WaitVisible(chromedp.ID(`rail-a`)),
		chromedp.Poll[chromedp.Void](`!document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`location.pathname + location.search`, &url),
		chromedptest.EvalInto(`window.__gofastr.currentPath`, &current),
		chromedptest.EvalInto(`JSON.stringify(window.__navs)`, &navs),
		chromedptest.EvalInto(`window.__soft === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !cold || !soft {
		t.Fatalf("fixture: envelope cold before the Backs %v, client navigation %v", cold, soft)
	}
	if url != "/rail-a" || current != "/rail-a" || navs != `["/rail-a"]` {
		t.Errorf("after the module landed: URL %s, currentPath %s, navigate events %s; want /rail-a, /rail-a, [\"/rail-a\"]", url, current, navs)
	}
}
