package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func MetricBand(label string, items []ui.MetricBandItem) render.HTML {
	return ui.MetricBand(ui.MetricBandConfig{
		Label: label,
		Items: items,
	})
}
