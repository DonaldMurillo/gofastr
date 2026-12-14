package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func HeroSplit(ariaLabel string, copy, media render.HTML) render.HTML {
	return ui.HeroSplit(ui.HeroSplitConfig{
		AriaLabel: ariaLabel,
		Ratio:     ui.HeroSplitEqual,
		Copy:      copy,
		Media:     media,
	})
}
