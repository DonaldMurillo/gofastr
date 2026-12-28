package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Tooltip(ctx context.Context, text string, trigger render.HTML) render.HTML {
	return ui.Tooltip(ui.TooltipConfig{
		Ctx:       ctx,
		Text:      text,
		Placement: ui.TooltipTop,
	}, trigger)
}
