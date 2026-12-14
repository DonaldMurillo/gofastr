package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Sparkline(ctx context.Context, values []float64, color ui.SparklineColor) render.HTML {
	return ui.Sparkline(ui.SparklineConfig{
		Ctx:    ctx,
		Values: values,
		Shape:  ui.SparklineArea,
		Color:  color,
	})
}
