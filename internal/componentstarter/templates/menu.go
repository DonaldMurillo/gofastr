package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Menu(label string, items ...ui.MenuItem) render.HTML {
	return ui.Menu(ui.MenuConfig{
		Label:    label,
		Position: ui.MenuBottomEnd,
		Items:    items,
	})
}
