package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func NumberInput(name, label string, value, minVal, maxVal int) render.HTML {
	return ui.NumberInput(ui.NumberInputConfig{
		Name:  name,
		Label: label,
		Value: value,
		Min:   minVal,
		Max:   maxVal,
		Step:  1,
	})
}
