package headless

import (
	"testing"
)

// A rail armed on a view above every section marks the first one, even
// when an anchor further down arrived already marked (a restore made
// for another scroll offset): a deep heading never stays lit at the top
// of the page.
func TestE2E_RailAtTheTopReplacesAStaleMark(t *testing.T) {
	t.Parallel()
	nav := Rail(RailProps{
		Label: "On this page", ObserveSelector: "#region",
		Items: []RailItem{
			{Anchor: "one", Text: "One"},
			{Anchor: "two", Text: "Two"},
			{Anchor: "three", Text: "Three"},
		},
	}, nil)
	// Every section starts below the top band, and the last anchor
	// carries a mark before the module loads.
	stale := `<script>(() => { const a = document.querySelector('[data-hui-rail] a[href="#three"]');` +
		`a.classList.add('is-active'); a.setAttribute('aria-current', 'true'); })()</script>`
	body := string(nav) + `<div style="height:60vh"></div>` + railPage(t, "") + stale
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-rail'])`) {
		t.Fatal("the rail marker never loaded headless-rail")
	}
	if !pollTrue(ctx, railActiveExpr("[data-hui-rail]", "one")) {
		t.Fatal("at the top of the page the rail kept the stale mark instead of marking the first section")
	}
	if n := evalString(t, ctx, `String(document.querySelectorAll('[data-hui-rail] a[aria-current], [data-hui-rail] a.is-active').length)`); n != "1" {
		t.Fatalf("%s anchors carry the mark, want only the first: the stale one survived", n)
	}
}
