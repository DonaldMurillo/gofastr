package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SegmentedLinks(ctx context.Context, label string, items ...ui.SegmentLink) render.HTML {
	return ui.SegmentedLinks(ui.SegmentedLinksConfig{
		Ctx:   ctx,
		Label: label,
		Items: items,
	})
}
