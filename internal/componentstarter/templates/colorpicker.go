package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ColorPicker(name, label, value string) render.HTML {
	return ui.ColorPicker(ui.ColorPickerConfig{
		Name:  name,
		Label: label,
		Value: value,
	})
}
