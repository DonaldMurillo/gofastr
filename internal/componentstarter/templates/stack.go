package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Stack(children ...render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{
		Gap: ui.GapMD,
	}, children...)
}
