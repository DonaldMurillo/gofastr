package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func BarChart(ctx context.Context, id, title string, bars []ui.BarChartBar) render.HTML {
	titleID := id + "-title"
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		html.Heading(html.HeadingConfig{Level: 3, ID: titleID}, render.Text(title)),
		ui.BarChart(ui.BarChartConfig{
			Ctx:        ctx,
			ID:         id,
			LabelledBy: titleID,
			ShowAxis:   true,
			ShowLabels: true,
			FitHeight:  true,
			Bars:       bars,
		}),
	)
}
