package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func InputGroup(name, label, value, prefix, suffix string) render.HTML {
	return ui.FormField(ui.FormFieldConfig{
		Label: label,
		For:   name,
		Input: func(control headless.FieldControl) render.HTML {
			return ui.InputGroup(ui.InputGroupConfig{
				Prepend: render.Text(prefix),
				Input: ui.Control(ui.ControlConfig{
					Field: control,
					Name:  name,
					Value: value,
				}),
				Append: render.Text(suffix),
			})
		},
	})
}
