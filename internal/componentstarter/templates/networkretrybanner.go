package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func NetworkRetryBanner(ctx context.Context, healthEndpoint string) render.HTML {
	return ui.NetworkRetryBanner(ui.NetworkRetryBannerConfig{
		Ctx:            ctx,
		HealthEndpoint: healthEndpoint,
	})
}
