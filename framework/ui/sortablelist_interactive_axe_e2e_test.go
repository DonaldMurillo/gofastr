package ui_test

import (
	"context"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// interactiveSortableCards are rows that each hold a link and a button,
// the card shape a project board renders.
func interactiveSortableCards() []ui.SortableItem {
	card := func(key, label string) ui.SortableItem {
		return ui.SortableItem{Key: key, Label: label, Content: render.Join(
			ui.Link(ui.LinkConfig{Href: "#" + key, Text: label}),
			ui.Button(ui.ButtonConfig{Label: "Assign"}),
		)}
	}
	return []ui.SortableItem{card("a", "Fix login"), card("b", "Ship docs")}
}

// sortableAxeViolations loads body in the shared axe fixture page under
// scheme, optionally grabs the first row by keyboard, and returns the
// violation ids axe reports with target-size switched on.
func sortableAxeViolations(t *testing.T, browser context.Context, srvURL, scheme string, grab bool) []string {
	t.Helper()
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	acts := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srvURL + "/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Sleep(700 * time.Millisecond),
		axetest.Prepare(scheme),
	}
	if grab {
		acts = append(acts,
			chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] [data-hui-sortable-grip]').focus()`),
			chromedp.KeyEvent(" "),
			chromedp.Sleep(150*time.Millisecond),
		)
	}
	if err := chromedp.Do(ctx, acts...); err != nil {
		t.Fatalf("axe setup (%s): %v", scheme, err)
	}
	vs, err := axetest.Scan(ctx, scheme, nil, axetest.WithEnabledRules("target-size"))
	if err != nil {
		t.Fatalf("axe scan (%s): %v", scheme, err)
	}
	ids := make([]string, 0, len(vs))
	for _, v := range vs {
		id := v.ID + ": " + v.Help
		for _, n := range v.Nodes {
			id += "\n    " + n.HTML + "\n    " + n.FailureSummary
		}
		ids = append(ids, id)
	}
	return ids
}

// TestSortableInteractiveItemsAxeClean: a list of cards with links and
// buttons scans clean with InteractiveItems, at rest and with a row
// grabbed, under both color schemes and the real component CSS.
func TestSortableInteractiveItemsAxeClean(t *testing.T) {
	t.Parallel()
	body := string(ui.SortableList(ui.SortableListConfig{
		Label: "Backlog", RPCPath: "/commit", InteractiveItems: true, Items: interactiveSortableCards(),
	}))
	srv := menuTriggerAxeServer(t, body)
	browser := axetest.NewBrowser(t)
	for _, scheme := range axetest.Schemes {
		for _, grab := range []bool{false, true} {
			for _, v := range sortableAxeViolations(t, browser, srv.URL, scheme, grab) {
				t.Errorf("(%s, grabbed=%v) %s", scheme, grab, v)
			}
		}
	}
}

// TestSortableListboxAroundCardsFailsAxe is the control: the same cards
// in the default listbox mode put links and buttons inside a focusable
// option, which axe reports. Without it, a scanner blind to the rule
// would make the clean scan above vacuous.
func TestSortableListboxAroundCardsFailsAxe(t *testing.T) {
	t.Parallel()
	body := string(ui.SortableList(ui.SortableListConfig{
		Label: "Backlog", RPCPath: "/commit", Items: interactiveSortableCards(),
	}))
	srv := menuTriggerAxeServer(t, body)
	for _, v := range sortableAxeViolations(t, axetest.NewBrowser(t), srv.URL, axetest.Schemes[0], false) {
		if len(v) >= len("nested-interactive") && v[:len("nested-interactive")] == "nested-interactive" {
			return
		}
	}
	t.Error("a listbox of cards holding links and buttons produced no nested-interactive violation: the axe gate is blind to the rule InteractiveItems exists to satisfy")
}
