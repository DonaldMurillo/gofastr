package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func StatCard(label, value, trend string, direction ui.TrendDirection) render.HTML {
	return ui.StatCard(ui.StatCardConfig{
		Label:     label,
		Value:     value,
		Trend:     trend,
		Direction: direction,
	})
}
