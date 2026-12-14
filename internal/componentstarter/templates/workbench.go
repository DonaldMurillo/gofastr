package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Workbench(rail, pane render.HTML) render.HTML {
	return ui.Workbench(ui.WorkbenchConfig{
		RailWidth: ui.WorkbenchRailDefault,
		Rail:      rail,
		Pane:      pane,
	})
}
