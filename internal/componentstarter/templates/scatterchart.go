package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ScatterChart(ctx context.Context, id, title, xLabel, yLabel string, series []ui.ScatterSeries) render.HTML {
	titleID := id + "-title"
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		html.Heading(html.HeadingConfig{Level: 3, ID: titleID}, render.Text(title)),
		ui.ScatterChart(ui.ScatterChartConfig{
			Ctx:        ctx,
			ID:         id,
			LabelledBy: titleID,
			XLabel:     xLabel,
			YLabel:     yLabel,
			ShowLegend: true,
			Series:     series,
		}),
	)
}
