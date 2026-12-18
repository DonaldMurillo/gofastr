package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TOC(ctx context.Context, target string, items ...ui.TOCItem) render.HTML {
	return ui.TableOfContents(ui.TOCConfig{
		Ctx:    ctx,
		Target: target,
		Sticky: true,
		Items:  items,
	})
}
