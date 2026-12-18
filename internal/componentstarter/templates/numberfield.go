package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func NumberField(name, label, value string) render.HTML {
	return ui.NumberField(ui.NumberFieldConfig{
		Name:  name,
		Label: label,
		Value: value,
	})
}
