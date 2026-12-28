package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TimePicker(name, label, value string) render.HTML {
	return ui.TimePicker(ui.TimePickerConfig{
		Name:  name,
		Label: label,
		Value: value,
	})
}
