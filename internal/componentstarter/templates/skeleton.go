package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Skeleton(ctx context.Context, label string) render.HTML {
	return ui.SkeletonCard(ui.SkeletonCardConfig{
		Ctx:        ctx,
		Label:      label,
		BodyLines:  2,
		ShowFooter: true,
	})
}
