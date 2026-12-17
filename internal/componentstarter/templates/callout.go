package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Callout(title string, body ...render.HTML) render.HTML {
	return ui.Callout(ui.CalloutConfig{
		Title:    title,
		Variant:  ui.StatusInfo,
		Standing: true,
	}, body...)
}
