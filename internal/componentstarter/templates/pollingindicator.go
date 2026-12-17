package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func PollingIndicator(ctx context.Context, label string, paused bool) render.HTML {
	return ui.PollingIndicator(ui.PollingIndicatorConfig{
		Ctx:    ctx,
		Label:  label,
		Paused: paused,
	})
}
