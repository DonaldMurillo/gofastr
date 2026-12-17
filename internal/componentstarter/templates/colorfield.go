package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ColorField(name, label, value string) render.HTML {
	return ui.FormField(ui.FormFieldConfig{
		Label: label,
		For:   name,
		Input: func(control headless.FieldControl) render.HTML {
			return ui.ColorField(ui.ColorFieldConfig{
				Name:        name,
				Value:       value,
				SwatchLabel: label,
				Field:       control,
			})
		},
	})
}
