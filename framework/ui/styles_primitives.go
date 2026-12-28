package ui

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

var (
	layoutStyle      = registry.LazyStyle{Name: "ui-layout", CSS: layoutCSS}
	stickyStyle      = registerStaticCSS("ui-sticky", "sticky.css")
	aspectRatioStyle = registerStaticCSS("ui-aspect-ratio", "aspectRatio.css")
	cardStyle        = registry.LazyStyle{Name: "ui-card", CSS: cardCSS}
	imageStyle       = registerStaticCSS("ui-image", "image.css")
	toggleStyle      = registry.LazyStyle{Name: "ui-toggle", CSS: toggleCSS}
	tooltipStyle     = registerStaticCSS("ui-tooltip", "tooltip.css")
	tagStyle         = registry.LazyStyle{Name: "ui-tag", CSS: tagCSS}
	spinnerStyle     = registerStaticCSS("ui-spinner", "spinner.css")
	dividerStyle     = registerStaticCSS("ui-divider", "divider.css")
)

func gridMinStepsCSS() string {
	var b strings.Builder
	for n := 1; n <= 64; n++ {
		fmt.Fprintf(&b, "[data-cui-comp=\"ui-layout\"].fui-grid[data-min=\"%drem\"] { --ui-grid-min: %drem; }\n", n, n)
	}
	return b.String()
}

func layoutCSS(_ style.Theme) string {
	return staticCSS("layout.css") + gridMinStepsCSS() + staticCSS("layout_2.css")
}

func cardCSS(t style.Theme) string {
	return staticCSS("card.css") +
		style.BelowMD(t) +
		staticCSS("card_2.css") +
		customModsCSS(cardMods, "ui-card", "fui-card", t)
}

func toggleCSS(t style.Theme) string {
	return staticCSS("toggle.css") + style.BelowMD(t) + staticCSS("toggle_2.css")
}

func tagCSS(t style.Theme) string {
	return staticCSS("tag.css") + style.BelowMD(t) + staticCSS("tag_2.css") + customStatusCSS("ui-tag", "fui-tag", t)
}
