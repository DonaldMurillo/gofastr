package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Sidebar(currentPath string, brand render.HTML, items []ui.SidebarItem) component.Component {
	var prepend component.Component
	if brand != "" {
		prepend = app.NewStaticComponent(brand)
	}
	return ui.Sidebar(ui.SidebarConfig{
		NavLabel:      "Primary navigation",
		Variant:       ui.SidebarPersistent,
		SectionLabels: true,
		CurrentPath:   currentPath,
		Prepend:       prepend,
		Items:         items,
	})
}
