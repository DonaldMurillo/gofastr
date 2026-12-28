package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func JSONViewer(ctx context.Context, value any) render.HTML {
	return ui.JSONViewer(ui.JSONViewerConfig{
		Ctx:       ctx,
		Value:     value,
		OpenDepth: 1,
	})
}
