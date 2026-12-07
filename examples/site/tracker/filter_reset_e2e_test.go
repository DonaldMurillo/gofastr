package tracker

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestTrackerFilterFollowsURLE2E: the issue list shows what its URL
// asks for after a client navigation that changes the filter. The list
// lived in the project layer, which the router keeps across one
// project's pages and never re-renders, while it read ?filter=. Reset
// (and the sidebar's project link, from a filtered issue) moved the URL
// to /projects/billing and left the filtered list and the old filter
// text on screen: a refresh of the same URL showed a different page.
func TestTrackerFilterFollowsURLE2E(t *testing.T) {
	base := trackerServe(t)
	ctx, _ := trackerTab(t, trackerBrowser(t, 1280, 800), 120*time.Second)

	visibleRows := `Array.from(document.querySelectorAll('.fui-card[data-key]')).filter(r => r.offsetParent !== null).length`
	wantAll := func(step string) {
		t.Helper()
		// Reset is a full document load when the toolbar has no
		// ClientNavigation (D-37): a poll running while the old page is
		// torn down errors with a destroyed context, so poll again on the
		// new document.
		var ok bool
		var err error
		for attempt := 0; attempt < 3 && !ok; attempt++ {
			err = chromedp.Do(ctx, chromedptest.PollInto(
				`location.search === '' && `+visibleRows+` === 8 && document.querySelector('#filter-search-filter').value === ''`,
				&ok, chromedp.WithPollingTimeout(10*time.Second)))
		}
		if err != nil || !ok {
			var rows int
			var val, loc string
			_ = chromedp.Do(ctx, chromedptest.EvalInto(visibleRows, &rows),
				chromedptest.EvalInto(`document.querySelector('#filter-search-filter').value`, &val),
				chromedptest.EvalInto(`location.pathname + location.search`, &loc))
			t.Fatalf("%s: at %s the list shows %d rows with filter %q, want all 8 and an empty filter", step, loc, rows, val)
		}
	}

	// Reset from a filtered list.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/projects/billing?filter=BIL-42"),
		chromedp.WaitVisible(chromedp.CSS(`#filter-search-filter[value="BIL-42"]`)),
		chromedp.Click(chromedp.CSS(`[data-cui-comp="ui-filter-toolbar"] a[href="/projects/billing"]`)),
	); err != nil {
		t.Fatalf("reset: %v", err)
	}
	wantAll("Reset")

	// The sidebar's project link from a filtered issue.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/projects/billing/issues/42?filter=BIL-42"),
		chromedp.WaitVisible(chromedp.CSS(`#issue-detail h2`)),
		chromedp.Click(chromedp.CSS(`.fui-content-row__nav nav a[href="/projects/billing"]`)),
	); err != nil {
		t.Fatalf("sidebar: %v", err)
	}
	wantAll("sidebar Billing")

	// Moving between a filtered list's issues still keeps the filter.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/projects/billing?filter=retry"),
		chromedp.WaitVisible(chromedp.CSS(`#filter-search-filter[value="retry"]`)),
		chromedp.Click(chromedp.CSS(`a.fui-card[data-key="BIL-42"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#issue-detail h2`)),
	); err != nil {
		t.Fatalf("filtered issue: %v", err)
	}
	var rows int
	var val string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(visibleRows, &rows),
		chromedptest.EvalInto(`document.querySelector('#filter-search-filter').value`, &val)); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || val != "retry" {
		t.Fatalf("on a filtered issue the list shows %d rows with filter %q, want 1 and retry", rows, val)
	}
}
