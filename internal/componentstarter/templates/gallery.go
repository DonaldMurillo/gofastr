package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Gallery(ctx context.Context, label, lightboxName string, items []ui.GalleryItem) render.HTML {
	return ui.Gallery(ui.GalleryConfig{
		Ctx:         ctx,
		Label:       label,
		Columns:     3,
		Lightbox:    lightboxName,
		CaptionMode: ui.GalleryCaptionBelow,
		Items:       items,
	})
}
