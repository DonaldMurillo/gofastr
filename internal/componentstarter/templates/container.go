package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Container(children ...render.HTML) render.HTML {
	return ui.Container(ui.ContainerConfig{
		Width: ui.ContainerDefault,
	}, children...)
}
