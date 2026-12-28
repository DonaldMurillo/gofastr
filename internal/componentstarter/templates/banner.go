package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Banner(ctx context.Context, title, body, dismissID string, action render.HTML) render.HTML {
	return ui.Banner(ui.BannerConfig{
		Ctx:         ctx,
		Title:       title,
		Body:        body,
		Variant:     ui.BannerInfo,
		Dismissible: dismissID != "",
		DismissID:   dismissID,
		Action:      action,
	})
}
