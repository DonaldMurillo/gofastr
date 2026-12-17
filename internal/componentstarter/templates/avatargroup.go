package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func AvatarGroup(ctx context.Context, label string, avatars []ui.AvatarConfig, limit int) render.HTML {
	return ui.AvatarGroup(ui.AvatarGroupConfig{
		Ctx:       ctx,
		Label:     label,
		Avatars:   avatars,
		Max:       limit,
		Size:      ui.AvatarMd,
		ShowNames: true,
	})
}
