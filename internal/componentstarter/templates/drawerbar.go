package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func DrawerBar(ctx context.Context, path, prev, next string, actions ...render.HTML) render.HTML {
	return ui.DrawerBar(ui.DrawerBarConfig{
		Ctx:     ctx,
		Path:    path,
		Prev:    prev,
		Next:    next,
		PageURL: path,
		Actions: actions,
	})
}
