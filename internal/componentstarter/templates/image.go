package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Image(src, alt string, width, height int, sources []ui.ImageSource) render.HTML {
	return ui.OptimizedImage(ui.OptimizedImageConfig{
		Src:     src,
		Alt:     alt,
		Width:   width,
		Height:  height,
		Sources: sources,
		Fit:     ui.ImageFitCover,
		Rounded: true,
	})
}
