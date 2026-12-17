package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func FormRepeater(ctx context.Context, name string, rows [][]render.HTML) render.HTML {
	return ui.FormRepeater(ui.FormRepeaterConfig{
		Ctx:      ctx,
		Name:     name,
		MinItems: 1,
		Items:    rows,
	})
}
