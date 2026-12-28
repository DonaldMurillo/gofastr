package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

func Icon(name, ariaLabel string) render.HTML {
	if name == "" {
		name = icons.CheckCircle
	}
	return ui.Icon(name, ui.IconConfig{
		Size:      "20",
		AriaLabel: ariaLabel,
	})
}
