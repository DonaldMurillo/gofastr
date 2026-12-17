package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TagInput(name, label string, values []string) render.HTML {
	return ui.TagInput(ui.TagInputConfig{
		Name:   name,
		Label:  label,
		Values: values,
	})
}
