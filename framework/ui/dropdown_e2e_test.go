package ui_test

import (
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// A dropdown inside a GET form: its panel floats (it does not push the
// page down), a click outside closes it, and Enter in a field outside
// the closed panel still submits the panel's fields with the form.
func TestE2E_DropdownInsideAForm(t *testing.T) {
	t.Parallel()
	dd := ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters", Icon: "filter",
		Content: render.HTML(`<select name="status" id="status" aria-label="Status">` +
			`<option value="">Any</option><option value="paid" selected>Paid</option></select>`)})
	srv := menuTriggerAxeServer(t, `<form method="get" action="/">`+
		`<input name="q" id="q" aria-label="Search">`+string(dd)+`</form>`+
		`<p id="below">below</p>`)
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Sleep(700*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	var before, after float64
	var open bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('below').getBoundingClientRect().top`, &before),
		chromedp.Click(chromedp.CSS(`#dd > summary`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('below').getBoundingClientRect().top`, &after),
		chromedptest.EvalInto(`document.getElementById('dd').open`, &open),
	); err != nil {
		t.Fatal(err)
	}
	if !open {
		t.Fatal("the trigger did not open the dropdown")
	}
	if after != before {
		t.Errorf("the open panel moved the content below it from %v to %v; it must float", before, after)
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#below`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('dd').open`, &open),
	); err != nil {
		t.Fatal(err)
	}
	if open {
		t.Fatal("a click outside left the dropdown open")
	}
	var search string
	if err := chromedp.Do(ctx,
		chromedp.SendKeys(chromedp.CSS(`#q`), "acme"+kb.Enter),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`location.search`, &search),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(search, "q=acme") || !strings.Contains(search, "status=paid") {
		t.Errorf("Enter submitted %q; want the search and the closed panel's status", search)
	}
}

// A popup anchored to the start edge of a trigger at the viewport's end
// opens back inside the viewport, a dropdown and a menu alike: the
// anchor edge is chosen at render, and only a measure after open knows
// whether it has room.
func TestE2E_PopupPanelStaysInTheViewport(t *testing.T) {
	t.Parallel()
	dd := ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters",
		Content: render.HTML(`<p>a panel at least fourteen rem wide</p>`)})
	mn := ui.Menu(ui.MenuConfig{ID: "mn", Label: "Columns",
		Items: []ui.MenuItem{{Label: "A column with a long name", Href: "/a"}}})
	srv := menuTriggerAxeServer(t, `<div class="cui-test-end">`+string(dd)+string(mn)+`</div>`+
		`<style>.cui-test-end{display:flex;justify-content:flex-end;gap:4px}</style>`)
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(390, 700),
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Sleep(700*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	for id, root := range map[string]string{"dd": "#dd", "mn": `[data-hui-menu="mn"]`} {
		var edges []float64
		if err := chromedp.Do(ctx,
			chromedp.Click(chromedp.CSS(root+` > summary`)),
			chromedp.Sleep(300*time.Millisecond),
			chromedptest.EvalInto(`(() => { const r = document.querySelector('`+root+` > :not(summary)').getBoundingClientRect();
				return [r.left, r.right, document.documentElement.clientWidth]; })()`, &edges),
			chromedp.Click(chromedp.CSS(`body`)),
			chromedp.Sleep(200*time.Millisecond),
		); err != nil {
			t.Fatal(err)
		}
		if edges[0] < 0 || edges[1] > edges[2] {
			t.Errorf("%s: the open panel spans %v..%v in a %v-wide viewport", id, edges[0], edges[1], edges[2])
		}
	}
}
