package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Spinner(ctx context.Context, label string) render.HTML {
	return ui.Spinner(ui.SpinnerConfig{
		Ctx:     ctx,
		Label:   label,
		Size:    ui.SpinnerMd,
		Variant: ui.SpinnerRing,
	})
}
