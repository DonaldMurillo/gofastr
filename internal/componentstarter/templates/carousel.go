package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Carousel(ctx context.Context, label string, slides []ui.CarouselSlide) render.HTML {
	return ui.Carousel(ui.CarouselConfig{
		Ctx:            ctx,
		Label:          label,
		Slides:         slides,
		VisiblePerView: 1,
	})
}
