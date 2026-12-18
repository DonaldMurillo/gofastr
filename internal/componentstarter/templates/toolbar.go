package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Toolbar(label string, groups ...ui.ToolbarGroup) render.HTML {
	return ui.Toolbar(ui.ToolbarConfig{
		Label:  label,
		Groups: groups,
	})
}
