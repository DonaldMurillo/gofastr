package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Combobox(name, label string, options []headless.ComboboxOption) render.HTML {
	return ui.Combobox(ui.ComboboxConfig{
		ID:      name,
		Name:    name,
		Label:   label,
		Options: options,
	})
}
