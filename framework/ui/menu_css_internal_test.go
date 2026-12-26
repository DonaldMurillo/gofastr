package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestMenuCSSHidesClosedPanel(t *testing.T) {
	t.Parallel()
	css := menuCSS(style.Theme{})
	if !strings.Contains(css, `details[data-cui-comp="ui-menu"]:not([open]) .fui-menu__panel { display: none; }`) {
		t.Fatal("menuCSS must hide closed panels explicitly through a details-typed root: the author display:flex on .fui-menu__panel defeats the UA sheet's closed-details hiding, and the TriggerElement path's root is a div that never carries [open], so an untyped root-keyed rule would hide the panel unconditionally (#386)")
	}
}

// Safari/WebKit 26 stretches auto grid tracks of a [popover] anchored with
// position-area to the full block-end cell height. Keeping .fui-menu__panel a
// column flex container with explicit block-size: max-content on [popover]
// prevents giant stretched menu items on iOS Safari.
func TestMenuCSSPopoverFlexColumnAndMaxContentBlockSize(t *testing.T) {
	t.Parallel()
	css := menuCSS(style.Theme{})
	if !strings.Contains(css, "display: flex;\n  flex-direction: column;") {
		t.Fatal("menuCSS must lay out .fui-menu__panel as a flex column to avoid WebKit grid+position-area popover row stretching")
	}
	if !strings.Contains(css, "block-size: max-content;") {
		t.Fatal("menuCSS must set block-size: max-content on the anchored [popover] menu panel so Safari/WebKit hugs the item stack")
	}
	if !strings.Contains(css, "@media (hover: hover)") {
		t.Fatal("menuCSS must guard hover states with @media (hover: hover)")
	}
	if !strings.Contains(css, "@media "+style.BelowMD(style.Theme{})) || !strings.Contains(css, "details.fui-menu__sub > .fui-menu__panel {\n    position: static;") {
		t.Fatal("menuCSS must expand nested submenus inline below md so phones never clip side flyouts off-screen")
	}
	if !strings.Contains(css, ".fui-menu__panel[popover]::backdrop {\n    display: none;") {
		t.Fatal("menuCSS must hide the unused [popover]::backdrop pseudo-element so iOS 26 Safari does not clip page content above the collapsed bottom bar")
	}
}
