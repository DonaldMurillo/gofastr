package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SidebarBrand(name, sub, logo string) render.HTML {
	return ui.SidebarBrand(ui.SidebarBrandConfig{
		Name: name,
		Sub:  sub,
		Logo: logo,
	})
}
