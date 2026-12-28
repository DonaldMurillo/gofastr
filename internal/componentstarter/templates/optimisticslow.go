package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func OptimisticSlow(ctx context.Context, endpoint, healthEndpoint, idleLabel, successLabel string) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.NetworkRetryBanner(ui.NetworkRetryBannerConfig{
			Ctx:            ctx,
			HealthEndpoint: healthEndpoint,
		}),
		ui.OptimisticAction(ui.OptimisticActionConfig{
			Ctx:          ctx,
			Endpoint:     endpoint,
			IdleLabel:    idleLabel,
			SuccessLabel: successLabel,
			FailedText:   "Save failed. Press again to retry.",
			Variant:      ui.ButtonPrimary,
		}),
	)
}
