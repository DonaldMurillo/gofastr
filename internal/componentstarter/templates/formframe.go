package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func FormFrame(main, side []render.HTML) render.HTML {
	return ui.FormFrame(ui.FormFrameConfig{
		SidePanel: true,
		SideWidth: ui.FormFrameSideDefault,
		Main:      main,
		Side:      side,
	})
}
