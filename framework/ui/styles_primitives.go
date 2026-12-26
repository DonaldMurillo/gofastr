package ui

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

var (
	layoutStyle      = registry.RegisterStyle("ui-layout", layoutCSS)
	stickyStyle      = registry.RegisterStyle("ui-sticky", stickyCSS)
	aspectRatioStyle = registry.RegisterStyle("ui-aspect-ratio", aspectRatioCSS)
	cardStyle        = registry.RegisterStyle("ui-card", cardCSS)
	imageStyle       = registry.RegisterStyle("ui-image", imageCSS)
	toggleStyle      = registry.RegisterStyle("ui-toggle", toggleCSS)
	tooltipStyle     = registry.RegisterStyle("ui-tooltip", tooltipCSS)
	tagStyle         = registry.RegisterStyle("ui-tag", tagCSS)
	spinnerStyle     = registry.RegisterStyle("ui-spinner", spinnerCSS)
	dividerStyle     = registry.RegisterStyle("ui-divider", dividerCSS)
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

func imageCSS(_ style.Theme) string {
	return staticCSS("image.css")
}

func toggleCSS(t style.Theme) string {
	return staticCSS("toggle.css") + style.BelowMD(t) + staticCSS("toggle_2.css")
}

func tooltipCSS(_ style.Theme) string {
	return staticCSS("tooltip.css")
}

func tagCSS(t style.Theme) string {
	return staticCSS("tag.css") + style.BelowMD(t) + staticCSS("tag_2.css") + customStatusCSS("ui-tag", "fui-tag", t)
}

func spinnerCSS(_ style.Theme) string {
	return staticCSS("spinner.css")
}

func dividerCSS(_ style.Theme) string {
	return staticCSS("divider.css")
}

func stickyCSS(_ style.Theme) string {
	return staticCSS("sticky.css")
}

func aspectRatioCSS(_ style.Theme) string {
	return staticCSS("aspectRatio.css")
}
