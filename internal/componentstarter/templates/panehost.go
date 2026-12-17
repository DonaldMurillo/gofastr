package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func PaneHost(ctx context.Context, primary, secondary render.HTML, secondaryLabel string) render.HTML {
	if secondary != "" {
		if secondaryLabel == "" {
			secondaryLabel = "Details"
		}
		primary = ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			interactive.OpenPaneOnClick(ui.Button(ui.ButtonConfig{
				Ctx:     ctx,
				Label:   secondaryLabel,
				Variant: ui.ButtonSecondary,
			}), "secondary"),
			primary,
		)
		secondary = ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			interactive.ClosePaneOnClick(ui.Button(ui.ButtonConfig{
				Ctx:     ctx,
				Label:   "Close",
				Variant: ui.ButtonGhost,
			}), "secondary"),
			secondary,
		)
	}
	return ui.PaneHost(ui.PaneHostConfig{
		Ctx:            ctx,
		Primary:        primary,
		Secondary:      secondary,
		SecondaryLabel: secondaryLabel,
	})
}
