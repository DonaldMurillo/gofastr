package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func DateField(name, label, value string) render.HTML {
	return ui.DateField(ui.DateFieldConfig{
		Name:  name,
		Label: label,
		Value: value,
	})
}
