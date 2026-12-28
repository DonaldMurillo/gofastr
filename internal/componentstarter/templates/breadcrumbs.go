package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Breadcrumbs(ctx context.Context, crumbs ...ui.Crumb) render.HTML {
	return ui.Breadcrumbs(ui.BreadcrumbsConfig{
		Ctx:           ctx,
		CompactMobile: true,
	}, crumbs...)
}
