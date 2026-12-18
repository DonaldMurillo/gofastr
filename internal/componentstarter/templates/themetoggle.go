package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ThemeToggle(ctx context.Context) render.HTML {
	return ui.ThemeToggle(ui.ThemeToggleConfig{
		Ctx:     ctx,
		Variant: ui.ThemeTogglePill,
	})
}
