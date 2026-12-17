package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Center(children ...render.HTML) render.HTML {
	return ui.Center(ui.CenterConfig{}, children...)
}
