package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Resizable(children ...render.HTML) render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		Min:      240,
		ShowSize: true,
		Presets: []ui.ResizablePreset{
			{Label: "320px", Width: 320},
			{Label: "540px", Width: 540},
			{Width: 0},
		},
	}, children...)
}
