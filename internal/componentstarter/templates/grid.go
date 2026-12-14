package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Grid(children ...render.HTML) render.HTML {
	return ui.Grid(ui.GridConfig{
		Min: "16rem",
		Gap: ui.GapMD,
	}, children...)
}
