package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func RatingDisplay(ctx context.Context, value float64, maxScore int, label string) render.HTML {
	return ui.Rating(ui.RatingDisplayConfig{
		Ctx:   ctx,
		Value: value,
		Max:   maxScore,
		Label: label,
	})
}
