package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func BackToTop(ctx context.Context, scrollTarget string) render.HTML {
	return ui.BackToTop(ui.BackToTopConfig{
		Ctx:          ctx,
		Position:     ui.BackToTopBottomRight,
		Variant:      ui.BackToTopSecondary,
		ThresholdPx:  400,
		ScrollTarget: scrollTarget,
	})
}
