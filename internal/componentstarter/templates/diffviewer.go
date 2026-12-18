package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func DiffViewer(ctx context.Context, patch string, mode ui.DiffMode) render.HTML {
	return ui.DiffViewer(ui.DiffViewerConfig{
		Ctx:   ctx,
		Patch: patch,
		Mode:  mode,
	})
}
