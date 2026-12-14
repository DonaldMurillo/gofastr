package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func SectionMenu(ctx context.Context, drawerName, ariaLabel string, groups []interactive.SectionGroup) (render.HTML, *widget.Builder) {
	cfg := interactive.SectionMenuConfig{
		Ctx:        ctx,
		DrawerName: drawerName,
		AriaLabel:  ariaLabel,
		Filter:     true,
		Groups:     groups,
	}
	return interactive.SectionMenu(cfg), interactive.SectionMenuDrawer(cfg)
}
