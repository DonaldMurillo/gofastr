package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SkeletonTimeline(ctx context.Context, label string, rows int) render.HTML {
	return ui.SkeletonTimeline(ui.SkeletonTimelineConfig{
		Ctx:   ctx,
		Label: label,
		Rows:  rows,
	})
}
