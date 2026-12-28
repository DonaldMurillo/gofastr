package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TabNav(label string, items ...ui.TabNavItem) render.HTML {
	return ui.TabNav(ui.TabNavConfig{
		Label: label,
		Items: items,
	})
}
