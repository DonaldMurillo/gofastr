package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ShortID(ctx context.Context, value string) render.HTML {
	return ui.ShortID(ui.ShortIDConfig{
		Ctx:    ctx,
		Value:  value,
		Length: 8,
	})
}
