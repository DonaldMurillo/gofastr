package gallery

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

var (
	demoModalTitle  = i18n.Define("gallery.modal.title", "Edit user")
	demoDrawerTitle = i18n.Define("gallery.drawer.title", "Filters")
	demoSheetTitle  = i18n.Define("gallery.bottomsheet.title", "Share")
)

// DemoWidgetPages lists the routes for each overlay. An empty list leaves that overlay global.
type DemoWidgetPages struct {
	Modal, Drawer, BottomSheet, Sidebar []string
}

func demoOverlayHeader(ctx context.Context, headingID, title string) render.HTML {
	return ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, NoWrap: true, Gap: ui.GapMD},
		html.Heading(html.HeadingConfig{Level: 3, ID: headingID}, render.Text(title)),
		ui.Button(ui.ButtonConfig{
			Ctx:        ctx,
			Label:      "Close",
			Icon:       icons.X,
			IconOnly:   true,
			Variant:    ui.ButtonGhost,
			ExtraAttrs: html.Attrs{"data-cui-action": "close"},
		}),
	)
}

func demoModalSlot(ctx context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		demoOverlayHeader(ctx, "site-demo-modal-heading", demoModalTitle.Text(ctx)),
		ui.TextField(ui.TextFieldConfig{
			ID:    "site-demo-modal-name",
			Name:  "display_name",
			Label: "Display name",
			Value: "Ada Lovelace",
		}),
		ui.Select(ui.SelectConfig{
			ID:       "site-demo-modal-role",
			Name:     "role",
			Label:    "Role",
			Selected: "admin",
			Options: []ui.SelectOption{
				{Value: "admin", Text: "Admin"},
				{Value: "editor", Text: "Editor"},
				{Value: "viewer", Text: "Viewer"},
			},
		}),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd, Gap: ui.GapSM},
			ui.Button(ui.ButtonConfig{
				Ctx:        ctx,
				Label:      "Cancel",
				Variant:    ui.ButtonGhost,
				ExtraAttrs: html.Attrs{"data-cui-action": "close"},
			}),
			interactive.ToastOnClick(
				ui.Button(ui.ButtonConfig{
					Ctx:        ctx,
					Label:      "Save changes",
					Variant:    ui.ButtonPrimary,
					ExtraAttrs: html.Attrs{"data-cui-action": "close"},
				}),
				interactive.Toast{Variant: "success", Title: "User updated", Body: "Saved changes for Ada Lovelace."},
			),
		),
	)
}

func demoDrawerSlot(ctx context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		demoOverlayHeader(ctx, "site-demo-drawer-heading", demoDrawerTitle.Text(ctx)),
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Select(ui.SelectConfig{
				ID:       "site-demo-drawer-status",
				Name:     "status",
				Label:    "Status",
				Selected: "open",
				Options: []ui.SelectOption{
					{Value: "all", Text: "All statuses"},
					{Value: "open", Text: "Open"},
					{Value: "shipped", Text: "Shipped"},
				},
			}),
			ui.Select(ui.SelectConfig{
				ID:       "site-demo-drawer-region",
				Name:     "region",
				Label:    "Region",
				Selected: "all",
				Options: []ui.SelectOption{
					{Value: "all", Text: "All regions"},
					{Value: "us-east", Text: "US East"},
					{Value: "eu-central", Text: "EU Central"},
				},
			}),
			ui.Switch(ui.ToggleConfig{
				ID:      "site-demo-drawer-mine",
				Name:    "assigned_to_me",
				Label:   "Only assigned to me",
				Checked: true,
			}),
		),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd, Gap: ui.GapSM},
			ui.Button(ui.ButtonConfig{
				Ctx:        ctx,
				Label:      "Reset",
				Variant:    ui.ButtonGhost,
				ExtraAttrs: html.Attrs{"data-cui-action": "close"},
			}),
			interactive.ToastOnClick(
				ui.Button(ui.ButtonConfig{
					Ctx:        ctx,
					Label:      "Apply filters",
					Variant:    ui.ButtonPrimary,
					ExtraAttrs: html.Attrs{"data-cui-action": "close"},
				}),
				interactive.Toast{Variant: "info", Title: "Filters applied", Body: "Showing open items assigned to you."},
			),
		),
	)
}

func demoBottomSheetSlot(ctx context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		demoOverlayHeader(ctx, "site-demo-sheet-heading", demoSheetTitle.Text(ctx)),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true},
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
				html.Code(html.TextConfig{ID: "site-demo-share-url"}, render.Text("https://gofastr.dev/releases/v1.4.0")),
				ui.CopyButton(ui.CopyButtonConfig{
					Ctx:         ctx,
					Target:      "site-demo-share-url",
					Label:       "Copy link",
					Icon:        icons.Copy,
					ToastOnCopy: true,
					ToastTitle:  "Link copied",
				}),
			),
		),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd, Gap: ui.GapSM},
			ui.Button(ui.ButtonConfig{
				Ctx:        ctx,
				Label:      "Done",
				Variant:    ui.ButtonSecondary,
				ExtraAttrs: html.Attrs{"data-cui-action": "close"},
			}),
		),
	)
}

// MountDemoWidgets registers the demo overlays with per-overlay page scopes.
// Call it once per router before mounting its UIHost.
func MountDemoWidgets(routes *router.Router, pages DemoWidgetPages) {
	for _, demo := range []struct {
		builder *widget.Builder
		heading string
		slot    func(context.Context) render.HTML
		pages   []string
	}{
		{preset.Modal("site-demo-modal").DeepLink("modal", "user-edit").DeepLinkParam("user_id"), "site-demo-modal-heading", demoModalSlot, pages.Modal},
		{preset.Drawer("site-demo-drawer"), "site-demo-drawer-heading", demoDrawerSlot, pages.Drawer},
		{preset.BottomSheet("site-demo-bottomsheet"), "site-demo-sheet-heading", demoBottomSheetSlot, pages.BottomSheet},
	} {
		widget.MountBuilder(routes, demo.builder.LabelledBy(demo.heading).
			Slot("body", app.NewContextComponent(demo.slot)).Hidden().Pages(demo.pages...))
	}
	ui.MountSidebar(routerWidgetMounter{routes}, SidebarShowcaseConfig, pages.Sidebar...)
}

type routerWidgetMounter struct{ r *router.Router }

func (m routerWidgetMounter) MountWidget(def *widget.Definition) { widget.Mount(m.r, def) }
