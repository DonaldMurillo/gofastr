package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Avatar(ctx context.Context, name, src string, status ui.AvatarStatus) render.HTML {
	return ui.Avatar(ui.AvatarConfig{
		Ctx:    ctx,
		Name:   name,
		Src:    src,
		Size:   ui.AvatarMd,
		Status: status,
	})
}
