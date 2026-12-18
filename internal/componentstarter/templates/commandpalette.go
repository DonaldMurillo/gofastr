package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func CommandPalette(ctx context.Context, fallbackHref string, commands []ui.PaletteCommand) (render.HTML, *widget.Builder) {
	return ui.CommandPalette(ui.CommandPaletteConfig{
		Ctx:          ctx,
		Trigger:      ui.PaletteTriggerField,
		FallbackHref: fallbackHref,
		Commands:     commands,
	})
}
