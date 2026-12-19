package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Fullscreen(title string, children ...render.HTML) render.HTML {
	return ui.Fullscreen(ui.FullscreenConfig{
		Title:  title,
		Padded: true,
	}, children...)
}
