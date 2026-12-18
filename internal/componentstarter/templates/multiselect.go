package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func MultiSelect(name, label string, options []ui.MultiSelectOption) render.HTML {
	return ui.MultiSelect(ui.MultiSelectConfig{
		Name:    name,
		Label:   label,
		Options: options,
	})
}
