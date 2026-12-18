package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Slider(name, label string, value, minVal, maxVal int) render.HTML {
	return ui.Slider(ui.SliderConfig{
		Name:      name,
		Label:     label,
		Min:       minVal,
		Max:       maxVal,
		Value:     value,
		ShowValue: true,
	})
}
