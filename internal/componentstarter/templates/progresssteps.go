package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ProgressSteps(ctx context.Context, label string, steps []ui.ProgressStep) render.HTML {
	return ui.ProgressSteps(ui.ProgressStepsConfig{
		Ctx:   ctx,
		Label: label,
		Steps: steps,
	})
}
