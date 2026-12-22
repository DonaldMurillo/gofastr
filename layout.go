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

// appLayout keeps navigation mounted while GoFastr swaps layout.Primary().
func appLayout(ctx context.Context, layout *app.LayoutTree) render.HTML {
	links := []render.HTML{ui.Link(ui.LinkConfig{Href: "/", Text: "Home"})}
	if auth.GetCurrentUser(ctx) == nil {
		links = append(links, ui.Link(ui.LinkConfig{Href: "/login", Text: "Sign in"}))
	} else {
		if access.Can(ctx, "jobs:read") {
			links = append(links, ui.Link(ui.LinkConfig{Href: "/board", Text: "Board"}),
				ui.Link(ui.LinkConfig{Href: "/search", Text: "Search"}))
		}
		for _, sec := range crudSections {
			if access.Can(ctx, access.Permission(sec.entity+":read")) {
				links = append(links, ui.Link(ui.LinkConfig{Href: "/" + sec.entity, Text: sec.plural}))
			}
		}
		if access.Can(ctx, "team:manage") {
			links = append(links, ui.Link(ui.LinkConfig{Href: "/team", Text: "Team"}))
		}
		if access.Can(ctx, "audit:read") {
			links = append(links, ui.Link(ui.LinkConfig{Href: "/audit", Text: "Audit log"}))
		}
		if access.Can(ctx, "jobs:read") {
			links = append(links, ui.Link(ui.LinkConfig{Href: "/agents", Text: "Agents"}))
		}
		links = append(links, ui.SignOut(ui.SignOutConfig{}))
	}
	nav := html.Nav(html.NavConfig{Label: "Main"},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD}, links...),
	)
	return ui.Container(ui.ContainerConfig{},
		ui.Stack(ui.StackConfig{Gap: ui.GapXL}, nav, layout.Primary()),
	)
}
