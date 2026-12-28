package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func PieChart(ctx context.Context, id, title string, slices []ui.PieSlice) render.HTML {
	titleID := id + "-title"
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		html.Heading(html.HeadingConfig{Level: 3, ID: titleID}, render.Text(title)),
		ui.PieChart(ui.PieChartConfig{
			Ctx:         ctx,
			ID:          id,
			LabelledBy:  titleID,
			Slices:      slices,
			Size:        180,
			InnerRadius: 0.6,
		}),
	)
}
