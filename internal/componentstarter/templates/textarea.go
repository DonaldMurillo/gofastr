package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TextArea(name, label, value string) render.HTML {
	return ui.TextArea(ui.TextAreaConfig{
		Name:     name,
		Label:    label,
		Value:    value,
		Rows:     3,
		Autogrow: true,
	})
}
