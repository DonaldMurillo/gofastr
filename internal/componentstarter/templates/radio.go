package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Radio(name, legend string, options []ui.RadioGroupOption) render.HTML {
	return ui.RadioGroup(ui.RadioGroupConfig{
		Name:    name,
		Legend:  legend,
		Options: options,
	})
}
