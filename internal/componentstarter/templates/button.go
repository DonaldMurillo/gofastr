package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Button(label string) render.HTML {
	return ui.Button(ui.ButtonConfig{
		Label:   label,
		Type:    "submit",
		Variant: ui.ButtonPrimary,
	})
}
