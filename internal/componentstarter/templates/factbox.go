package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func FactBox(label, value string) render.HTML {
	return ui.FactBox(ui.FactBoxConfig{
		Label: label,
		Value: value,
		Style: ui.FactStyleLabelFirst,
	})
}
