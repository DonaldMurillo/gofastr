package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// HomeScreen greets visitors and links signed-in users to their work.
type HomeScreen struct{ component.ContextOnly }

func (h *HomeScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (h *HomeScreen) RenderCtx(ctx context.Context) render.HTML {
	actions := []render.HTML{
		ui.LinkButton(ui.LinkButtonConfig{Label: "Sign in", Href: "/login"}),
		ui.LinkButton(ui.LinkButtonConfig{Label: "Create account", Href: "/register", Variant: ui.ButtonSecondary}),
	}
	if auth.GetCurrentUser(ctx) != nil {
		actions = []render.HTML{
			ui.LinkButton(ui.LinkButtonConfig{Label: "Open the board", Href: "/board"}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "View jobs", Href: "/jobs", Variant: ui.ButtonSecondary}),
		}
	}
	return ui.PageHeader(ui.PageHeaderConfig{
		Eyebrow:  "Field service",
		Title:    "FieldOps",
		Subtitle: "Customers, sites, jobs and technicians in one place.",
		Actions:  ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, actions...),
	})
}
