package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Divider(label string) render.HTML {
	return ui.Divider(ui.DividerConfig{
		Label: label,
	})
}
