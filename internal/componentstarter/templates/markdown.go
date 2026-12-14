package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Markdown(ctx context.Context, source string) render.HTML {
	return ui.Markdown(ui.MarkdownConfig{
		Ctx:     ctx,
		Source:  source,
		Measure: true,
	})
}
