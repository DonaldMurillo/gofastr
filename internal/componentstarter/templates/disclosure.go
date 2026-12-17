package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Disclosure(summary string, body ...render.HTML) render.HTML {
	return ui.Collapsible(ui.CollapsibleConfig{
		Summary: summary,
	}, body...)
}
