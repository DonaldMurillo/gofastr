package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func OneTimeCode(name, label string, digits int) render.HTML {
	return ui.FormField(ui.FormFieldConfig{
		Label:    label,
		For:      name,
		Required: true,
		Input: func(control headless.FieldControl) render.HTML {
			return ui.OneTimeCode(ui.OneTimeCodeConfig{
				Field:  control,
				Name:   name,
				Digits: digits,
			})
		},
	})
}
