package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Collapsible(summary string, open bool, body ...render.HTML) render.HTML {
	return ui.Collapsible(ui.CollapsibleConfig{
		Summary: summary,
		Open:    open,
	}, body...)
}
