package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func LineChart(ctx context.Context, id, title string, labels []string, series []ui.LineSeries) render.HTML {
	titleID := id + "-title"
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		html.Heading(html.HeadingConfig{Level: 3, ID: titleID}, render.Text(title)),
		ui.LineChart(ui.LineChartConfig{
			Ctx:        ctx,
			ID:         id,
			LabelledBy: titleID,
			Labels:     labels,
			Series:     series,
			ShowLegend: true,
		}),
	)
}
