package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SidebarDrawerTrigger(ctx context.Context, drawerName string) render.HTML {
	return ui.SidebarDrawerTrigger(ui.SidebarConfig{
		Ctx:        ctx,
		DrawerName: drawerName,
		Variant:    ui.SidebarPersistent,
	})
}
