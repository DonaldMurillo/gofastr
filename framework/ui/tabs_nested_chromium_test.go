package ui_test

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// An outer strip's active index styles only its own tabs and panels:
// a Tabs nested in its second panel keeps showing its own first panel.
func TestNestedTabsKeepTheirOwnPanel(t *testing.T) {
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
	inner := ui.Tabs(ui.TabsConfig{SignalName: "inner", Tabs: []ui.TabItem{
		{Label: "One", Content: `<p id="in0">inner one</p>`},
		{Label: "Two", Content: `<p id="in1">inner two</p>`},
	}})
	custom := render.HTML(`<div id="custom-tabs"><div role="tablist"><button id="custom-tab-0" role="tab" aria-selected="true">Custom</button></div><div id="custom-panel-0" role="tabpanel">custom body</div></div>`)
	outer := ui.Tabs(ui.TabsConfig{SignalName: "outer", Tabs: []ui.TabItem{
		{Label: "A", Content: `<p>outer a</p>`},
		{Label: "B", Content: inner + custom},
	}})
	head := "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	srv := themeTestPageWithHead(t, head, string(outer))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(800, 600))
	if !pollJS(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-tabs'])`) {
		t.Fatal("headless-tabs never loaded")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`window.__gofastr.setSignal("outer", "1")`)); err != nil {
		t.Fatal(err)
	}
	// checkVisibility is false inside a hidden="until-found" panel, which
	// the browser hides with content-visibility rather than display.
	if !pollJS(ctx, `document.querySelector("#in0").checkVisibility()`) {
		t.Fatal("the outer strip's second panel never showed")
	}
	var got map[string]any
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const shown = el => el.checkVisibility();
		const tab = document.querySelectorAll('[data-cui-signal="inner"] .fui-tab');
		return {in0: shown(document.querySelector("#in0")), in1: shown(document.querySelector("#in1")),
			raised0: getComputedStyle(tab[0]).boxShadow !== "none", raised1: getComputedStyle(tab[1]).boxShadow !== "none",
			customSelected: document.querySelector("#custom-tab-0").getAttribute("aria-selected"),
			customPanelShown: shown(document.querySelector("#custom-panel-0"))};
	})()`, &got)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if got["in0"] != true || got["in1"] != false {
		t.Errorf("the outer strip's index chose the inner panel: %v", got)
	}
	if got["raised0"] != true || got["raised1"] != false {
		t.Errorf("the outer strip's index raised an inner tab: %v", got)
	}
	if got["customSelected"] != "true" {
		t.Errorf("the outer strip's signal clobbered a custom descendant [role=tab]: %v", got)
	}
	if got["customPanelShown"] != true {
		t.Errorf("the outer strip hid a custom descendant [role=tabpanel]: %v", got)
	}
}
