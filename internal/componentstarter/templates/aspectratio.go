package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func AspectRatio(child render.HTML) render.HTML {
	return ui.AspectRatioComponent(ui.AspectRatioConfig{
		Ratio: ui.AspectRatio16_9,
	}, child)
}
