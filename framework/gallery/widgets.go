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
	demoModalTitle   = i18n.Define("gallery.modal.title", "Edit user")
	demoDrawerTitle  = i18n.Define("gallery.drawer.title", "Filters")
	demoSheetTitle   = i18n.Define("gallery.bottomsheet.title", "Share")
	demoPopoverTitle = i18n.Define("gallery.popover.title", "Quick share")
)

// DemoWidgetPages lists the routes for each overlay. An empty list leaves that overlay global.
type DemoWidgetPages struct {
	Modal, Drawer, BottomSheet, Popover, Sidebar []string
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
		demoOverlayActions(ctx, "Cancel", "Save changes",
			interactive.Toast{Variant: "success", Title: "User updated", Body: "Saved changes for Ada Lovelace."}),
	)
}

func demoOverlayActions(ctx context.Context, dismissLabel, primaryLabel string, toast interactive.Toast) render.HTML {
	return ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd, Gap: ui.GapSM},
		ui.Button(ui.ButtonConfig{
			Ctx:        ctx,
			Label:      dismissLabel,
			Variant:    ui.ButtonGhost,
			ExtraAttrs: html.Attrs{"data-cui-action": "close"},
		}),
		interactive.ToastOnClick(
			ui.Button(ui.ButtonConfig{
				Ctx:        ctx,
				Label:      primaryLabel,
				Variant:    ui.ButtonPrimary,
				ExtraAttrs: html.Attrs{"data-cui-action": "close"},
			}),
			toast,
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
		demoOverlayActions(ctx, "Reset", "Apply filters",
			interactive.Toast{Variant: "info", Title: "Filters applied", Body: "Showing open items assigned to you."}),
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

func demoPopoverSlot(ctx context.Context) render.HTML {
	switch widget.ChromeContext(ctx) {
	case "release":
		return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			demoOverlayHeader(ctx, "site-demo-popover-heading", "Release v1.4.0"),
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Gap: ui.GapSM},
				ui.StatusBadge(ui.StatusBadgeConfig{Label: "Healthy", Variant: ui.StatusSuccess, Dot: true}),
				ui.Muted(render.Text("us-east-1 · 2m ago · 0 errors")),
			),
			ui.Muted(render.Text("Triggers can carry data-cui-ctx so one mounted popover renders different server-side content per button.")),
			demoOverlayActions(ctx, "Close", "Acknowledge",
				interactive.Toast{Variant: "success", Title: "Release acknowledged", Body: "v1.4.0 marked healthy in us-east-1."}),
		)
	case "shortcuts":
		row := func(keys render.HTML, desc string) render.HTML {
			return ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapMD},
				keys,
				ui.Muted(render.Text(desc)),
			)
		}
		return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			demoOverlayHeader(ctx, "site-demo-popover-heading", "Keyboard & dismiss"),
			ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				row(html.Kbd(html.TextConfig{}, render.Text("Esc")), "Close popover"),
				row(html.Kbd(html.TextConfig{}, render.Text("Tab")), "Move focus inside"),
				row(html.Kbd(html.TextConfig{}, render.Text("Outside")), "Dismiss without dim"),
			),
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd},
				ui.Button(ui.ButtonConfig{
					Ctx:        ctx,
					Label:      "Got it",
					Variant:    ui.ButtonSecondary,
					Size:       ui.ButtonSizeSmall,
					ExtraAttrs: html.Attrs{"data-cui-action": "close"},
				}),
			),
		)
	case "side-bottom", "side-top", "side-left", "side-right":
		sideLabels := map[string]struct{ title, note string }{
			"side-bottom": {"Anchored: Bottom", "Preferred side is bottom. Flips to top if the trigger sits near the bottom edge of the viewport."},
			"side-top":    {"Anchored: Top", "Preferred side is top. Flips to bottom when there is not enough space above the trigger."},
			"side-left":   {"Anchored: Left", "Preferred side is left. On narrow screens where the left side does not fit, it auto-flips to bottom or top."},
			"side-right":  {"Anchored: Right", "Preferred side is right. On narrow screens where the right side does not fit, it auto-flips to bottom or top."},
		}
		info := sideLabels[widget.ChromeContext(ctx)]
		return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			demoOverlayHeader(ctx, "site-demo-popover-heading", info.title),
			ui.Muted(render.Text(info.note)),
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd},
				ui.Button(ui.ButtonConfig{
					Ctx:        ctx,
					Label:      "Close",
					Variant:    ui.ButtonSecondary,
					Size:       ui.ButtonSizeSmall,
					ExtraAttrs: html.Attrs{"data-cui-action": "close"},
				}),
			),
		)
	default:
		return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			demoOverlayHeader(ctx, "site-demo-popover-heading", demoPopoverTitle.Text(ctx)),
			ui.Muted(render.Text("Popovers stay open so readers can click buttons, copy text, or follow links inside.")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true},
				ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
					html.Code(html.TextConfig{ID: "demo-popover-url"}, render.Text("https://gofastr.dev/docs")),
					ui.CopyButton(ui.CopyButtonConfig{
						Ctx:         ctx,
						Target:      "demo-popover-url",
						Label:       "Copy",
						Icon:        icons.Copy,
						ToastOnCopy: true,
						ToastTitle:  "Link copied",
					}),
				),
			),
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
				ui.LinkButton(ui.LinkButtonConfig{
					Label:   "Compare with Tooltip",
					Href:    "/components/tooltip",
					Variant: ui.ButtonGhost,
					Size:    ui.ButtonSizeSmall,
				}),
				ui.Button(ui.ButtonConfig{
					Ctx:        ctx,
					Label:      "Done",
					Variant:    ui.ButtonSecondary,
					Size:       ui.ButtonSizeSmall,
					ExtraAttrs: html.Attrs{"data-cui-action": "close"},
				}),
			),
		)
	}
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
		{preset.Popover("site-demo-popover"), "site-demo-popover-heading", demoPopoverSlot, pages.Popover},
	} {
		widget.MountBuilder(routes, demo.builder.LabelledBy(demo.heading).
			Slot("body", app.NewContextComponent(demo.slot)).Hidden().Pages(demo.pages...))
	}
	ui.MountSidebar(routerWidgetMounter{routes}, SidebarShowcaseConfig, pages.Sidebar...)
}

type routerWidgetMounter struct{ r *router.Router }

func (m routerWidgetMounter) MountWidget(def *widget.Definition) { widget.Mount(m.r, def) }
