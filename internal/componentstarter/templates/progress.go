package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Progress(label string, value, maxValue float64, description string) render.HTML {
	return ui.Progress(ui.ProgressConfig{
		Label:       label,
		Value:       value,
		Max:         maxValue,
		ShowLabel:   true,
		Description: description,
	})
}
