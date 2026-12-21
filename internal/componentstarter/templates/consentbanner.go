package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ConsentBanner(ctx context.Context, action, returnPath, policyHref string, categories []ui.ConsentCategory) render.HTML {
	return ui.ConsentBanner(ui.ConsentBannerConfig{
		Ctx:        ctx,
		Title:      "This site uses cookies",
		Body:       "Some cookies are needed for the site to work. The others stay off unless you allow them.",
		PolicyHref: policyHref,
		Action:     action,
		Return:     returnPath,
		Categories: categories,
	})
}
