package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Gauge(ctx context.Context, label string, value float64, valueText string) render.HTML {
	return ui.Gauge(ui.GaugeConfig{
		Ctx:       ctx,
		Label:     label,
		Value:     value,
		ValueText: valueText,
		Bands: []ui.GaugeBand{
			{From: 0, Tone: ui.GaugeSuccess},
			{From: 70, Tone: ui.GaugeWarning},
			{From: 90, Tone: ui.GaugeDanger},
		},
		Size: 180,
	})
}
