package components

import (
	"context"
	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Waterfall(ctx context.Context, label string, total time.Duration, steps []ui.WaterfallStep) render.HTML {
	return ui.Waterfall(ui.WaterfallConfig{
		Ctx:   ctx,
		Label: label,
		Total: total,
		Steps: steps,
	})
}
