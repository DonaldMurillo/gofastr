package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func PricingCard(ctx context.Context, name, price, period string, features []string, ctaHref string, featured bool) render.HTML {
	return ui.PricingCard(ui.PricingCardConfig{
		Ctx:      ctx,
		Name:     name,
		Price:    price,
		Period:   period,
		Features: features,
		CTAHref:  ctaHref,
		Featured: featured,
	})
}
