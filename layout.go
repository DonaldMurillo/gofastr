package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func appLayout(ctx context.Context, layout *app.LayoutTree) render.HTML {
	links := []render.HTML{ui.Link(ui.LinkConfig{Href: "/", Text: "FieldOps"})}
	if _, ok := auth.SessionFrom(ctx); ok {
		if access.Can(ctx, "jobs:read") {
			links = append(links, ui.Link(ui.LinkConfig{Href: "/board", Text: "Board"}),
				ui.Link(ui.LinkConfig{Href: "/search", Text: "Search"}))
		}
		for _, s := range sections {
			if access.Can(ctx, access.Permission(s.entity+":read")) {
				links = append(links, ui.Link(ui.LinkConfig{Href: s.path, Text: s.title}))
			}
		}
		if access.Can(ctx, "team:manage") {
			links = append(links, ui.Link(ui.LinkConfig{Href: "/team", Text: "Team"}))
		}
		if isAdmin(ctx) {
			links = append(links, ui.Link(ui.LinkConfig{Href: "/admin/audit", Text: "Audit log"}))
		}
		if access.Can(ctx, "jobs:read") {
			links = append(links, ui.Link(ui.LinkConfig{Href: "/agents", Text: "Agent access"}))
		}
		links = append(links, ui.SignOut(ui.SignOutConfig{Ctx: ctx, Next: "/login"}))
	} else {
		links = append(links, ui.Link(ui.LinkConfig{Href: "/login", Text: "Sign in"}))
	}
	nav := html.Nav(html.NavConfig{Label: "Main"}, ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD}, links...))
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerWide},
		ui.Stack(ui.StackConfig{Gap: ui.GapXL}, nav, layout.Primary()),
	)
}
