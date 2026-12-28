package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TextField(name, label, value string) render.HTML {
	return ui.TextField(ui.TextFieldConfig{
		Name:  name,
		Label: label,
		Value: value,
	})
}
