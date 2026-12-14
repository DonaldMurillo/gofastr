package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func FormField(label, name, value, fieldErr string) render.HTML {
	return ui.FormField(ui.FormFieldConfig{
		Label:    label,
		For:      name,
		Error:    fieldErr,
		Required: true,
		Input: func(control headless.FieldControl) render.HTML {
			return ui.Control(ui.ControlConfig{
				Field: control,
				Type:  "text",
				Name:  name,
				Value: value,
			})
		},
	})
}
