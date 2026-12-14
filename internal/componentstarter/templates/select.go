package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Select(name, label, selected string, options []ui.SelectOption) render.HTML {
	return ui.Select(ui.SelectConfig{
		Name:     name,
		Label:    label,
		Selected: selected,
		Options:  options,
	})
}
