package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func StepRail(ctx context.Context, title string, activeIndex int, items ...ui.StepRailItem) render.HTML {
	return ui.StepRail(ui.StepRailConfig{
		Ctx:         ctx,
		Title:       title,
		ActiveIndex: activeIndex,
		Items:       items,
	})
}
