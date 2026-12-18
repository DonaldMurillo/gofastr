package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func RangeSlider(name, label string, low, high, minVal, maxVal int) render.HTML {
	return ui.RangeSlider(ui.RangeSliderConfig{
		Name:      name,
		Label:     label,
		Min:       minVal,
		Max:       maxVal,
		ValueLow:  &low,
		ValueHigh: &high,
		ShowValue: true,
	})
}
