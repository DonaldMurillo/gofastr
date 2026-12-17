package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func CopyButton(targetID, label string) render.HTML {
	return ui.CopyButton(ui.CopyButtonConfig{
		Target: targetID,
		Label:  label,
	})
}
