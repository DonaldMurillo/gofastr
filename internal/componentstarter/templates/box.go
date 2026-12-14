package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Box(children ...render.HTML) render.HTML {
	return ui.Box(ui.BoxConfig{
		Pad:      ui.BoxPadMD,
		Surface:  true,
		Outlined: true,
	}, children...)
}
