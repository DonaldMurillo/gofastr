package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func PasswordInput(name, label, autocomplete string) render.HTML {
	return ui.FormField(ui.FormFieldConfig{
		Label:    label,
		For:      name,
		Required: true,
		Input: func(control headless.FieldControl) render.HTML {
			return ui.PasswordInput(ui.PasswordInputConfig{
				Name:         name,
				Field:        control,
				Autocomplete: autocomplete,
			})
		},
	})
}
