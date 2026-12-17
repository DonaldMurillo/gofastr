package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func CheckboxGroup(name, legend string, options []ui.CheckboxGroupOption) render.HTML {
	return ui.CheckboxGroup(ui.CheckboxGroupConfig{
		Name:    name,
		Legend:  legend,
		Options: options,
	})
}
