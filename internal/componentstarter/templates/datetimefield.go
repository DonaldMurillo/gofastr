package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func DateTimeField(name, label, value string) render.HTML {
	return ui.DateTimeField(ui.DateTimeFieldConfig{
		Name:  name,
		Label: label,
		Value: value,
	})
}
