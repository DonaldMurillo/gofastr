package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func StatStrip(label string, cells ...render.HTML) render.HTML {
	return ui.StatStrip(ui.StatStripConfig{
		Label: label,
		Cells: cells,
	})
}
