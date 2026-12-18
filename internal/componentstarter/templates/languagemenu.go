package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func LanguageMenu(ctx context.Context) render.HTML {
	return ui.LanguageMenu(ui.LanguageMenuConfig{
		Ctx:      ctx,
		Position: ui.MenuBottomEnd,
	})
}
