package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SkipLink(ctx context.Context, target string) render.HTML {
	return ui.SkipLink(ui.SkipLinkConfig{
		Ctx:    ctx,
		Target: target,
	})
}
