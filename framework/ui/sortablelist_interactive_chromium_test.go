package ui_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// sortableBoardCards are three issue cards, each with a link, a badge
// and a small ghost button, the shape a project board column renders.
func sortableBoardCards() []ui.SortableItem {
	card := func(key, title, status string) ui.SortableItem {
		return ui.SortableItem{Key: key, Label: title, Content: ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			ui.Link(ui.LinkConfig{Href: "#" + key, Text: title, ID: "link-" + key}),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
				ui.StatusBadge(ui.StatusBadgeConfig{Label: status}),
				ui.Button(ui.ButtonConfig{Label: "Assign", Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall, ID: "assign-" + key}),
			),
		)}
	}
	return []ui.SortableItem{
		card("a", "Fix the login redirect loop on expired sessions", "In progress"),
		card("b", "Ship the billing docs", "Todo"),
		card("c", "Audit focus rings in the settings drawer", "Review"),
	}
}

// sortableCardsGeom measures the first card: sideways overflow, the grip
// and the card's button against the row.
const sortableCardsGeom = `(() => {
	const g = document.querySelector('[data-hui-sort-key="a"] > [data-hui-sortable-grip]').getBoundingClientRect();
	const row = document.querySelector('[data-hui-sort-key="a"]').getBoundingClientRect();
	const btn = document.getElementById('assign-a').getBoundingClientRect();
	return {
		overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
		gripH: g.height, gripInRow: g.left >= row.left && g.right <= row.right,
		btnInRow: btn.right <= row.right + 0.5,
	};
})()`

type sortableShot struct {
	mode, viewport, scheme string
	w, h                   int64
}

// TestSortableInteractiveCardsLayout renders a board column of cards in
// both modes, at a phone and a desktop width under both schemes, and
// checks what a screenshot of it shows: the grip button is a full-height
// tap target beside the card, the card's controls keep their own size,
// and nothing scrolls sideways on a phone. The screenshots land in the
// test's artifact directory (go test -artifacts).
func TestSortableInteractiveCardsLayout(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	for _, mode := range []string{"listbox", "interactive"} {
		body := string(ui.SortableList(ui.SortableListConfig{
			Label: "In progress", RPCPath: "/commit", InteractiveItems: mode == "interactive", Items: sortableBoardCards(),
		}))
		srv := themeTestPageWithHead(t, head, `<div id="board">`+body+`</div>`)
		for _, shot := range []sortableShot{
			{mode, "desktop", "light", 1280, 800}, {mode, "desktop", "dark", 1280, 800},
			{mode, "phone", "light", 375, 812}, {mode, "phone", "dark", 375, 812},
		} {
			checkSortableCardsShot(t, srv.URL, shot)
		}
	}
}

// checkSortableCardsShot loads one mode at one size and scheme, grabs the
// first card in the light interactive shots, saves the screenshot and
// checks the geometry.
func checkSortableCardsShot(t *testing.T, url string, s sortableShot) {
	t.Helper()
	ctx := moduleTestCtxURL(t, url, chromedp.EmulateViewport(s.w, s.h), prefersScheme(s.scheme))
	if s.mode == "interactive" && s.scheme == "light" {
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').focus()`),
			chromedp.KeyEvent(" "),
			chromedp.Sleep(150*time.Millisecond),
		)
	}
	var png []byte
	if err := chromedp.Do(ctx, chromedptest.Into(&png, chromedp.FullScreenshot(100))); err == nil {
		_ = os.WriteFile(filepath.Join(t.ArtifactDir(), fmt.Sprintf("sortable-%s-%s-%s.png", s.mode, s.viewport, s.scheme)), png, 0o600)
	}
	var got map[string]any
	chromedptest.MustDof(t, ctx, "geometry", chromedptest.EvalInto(sortableCardsGeom, &got))
	where := s.mode + "/" + s.viewport + "/" + s.scheme
	if got["overflow"].(float64) > 0 {
		t.Errorf("%s: the page scrolls sideways by %vpx", where, got["overflow"])
	}
	if got["gripInRow"] != true || got["btnInRow"] != true {
		t.Errorf("%s: the grip or the card's button spills out of the row: %v", where, got)
	}
	if s.mode == "interactive" && got["gripH"].(float64) < 44 {
		t.Errorf("%s: the grip button is %vpx tall, under the 44px touch floor", where, got["gripH"])
	}
}
