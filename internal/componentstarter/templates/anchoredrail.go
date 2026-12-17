package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func AnchoredRail(ctx context.Context, label, observeSelector string, items ...ui.RailItem) render.HTML {
	return ui.AnchoredRail(ui.AnchoredRailConfig{
		Ctx:             ctx,
		Label:           label,
		ObserveSelector: observeSelector,
		Items:           items,
	})
}
