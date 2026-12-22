package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type navLink struct{ href, text string }

// newShell builds the app layout. The nav is a route area, so it follows
// sign-in and sign-out without a full page load.
func newShell() *app.Layout {
	return app.NewLayout("app", app.LayoutSpec{Areas: []app.AreaSpec{{Name: "nav"}}}, appLayout)
}

func appLayout(_ context.Context, layout *app.LayoutTree) render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerWide},
		ui.Stack(ui.StackConfig{Gap: ui.GapXL}, layout.RouteArea("nav", navArea), layout.Primary()),
	)
}

func navArea(ctx context.Context, _ app.Match) render.HTML {
	items := []render.HTML{}
	for _, l := range navLinks(ctx) {
		items = append(items, ui.Link(ui.LinkConfig{Href: l.href, Text: l.text}))
	}
	if _, ok := auth.SessionFrom(ctx); ok {
		items = append(items, ui.SignOut(ui.SignOutConfig{Ctx: ctx, Next: "/login"}))
	}
	return html.Nav(html.NavConfig{Label: "Main"}, ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD}, items...))
}

func navLinks(ctx context.Context) []navLink {
	if _, ok := auth.SessionFrom(ctx); !ok {
		return []navLink{{"/", "Home"}, {"/login", "Sign in"}}
	}
	if _, ok := memberFrom(ctx); !ok {
		return []navLink{{"/", "Home"}}
	}
	links := []navLink{{"/", "Home"}, {"/board", "Board"}, {"/search", "Search"}}
	for _, p := range pages {
		if framework.Can(ctx, access.Permission(p.entity+":read")) {
			links = append(links, navLink{p.base, p.plural})
		}
	}
	if framework.Can(ctx, permTeam) {
		links = append(links, navLink{"/team", "Team"}, navLink{"/admin/audit", "Audit log"})
	}
	return append(links, navLink{"/agents", "Agents"})
}
