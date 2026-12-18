package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Heatmap(ctx context.Context, id, title string, rows, cols []string, values [][]float64) render.HTML {
	titleID := id + "-title"
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		html.Heading(html.HeadingConfig{Level: 3, ID: titleID}, render.Text(title)),
		ui.Heatmap(ui.HeatmapConfig{
			Ctx:        ctx,
			ID:         id,
			LabelledBy: titleID,
			Rows:       rows,
			Cols:       cols,
			Values:     values,
			Color:      "primary",
			ShowLegend: true,
		}),
	)
}
