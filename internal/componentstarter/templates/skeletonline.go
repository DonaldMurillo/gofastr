package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SkeletonLine(ctx context.Context, label string) render.HTML {
	return ui.SkeletonLine(ui.SkeletonLineConfig{
		Ctx:   ctx,
		Label: label,
	})
}
