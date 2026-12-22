package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// HomeScreen is the landing page, with links that match who is looking.
type HomeScreen struct{ component.ContextOnly }

func (h *HomeScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (h *HomeScreen) RenderCtx(ctx context.Context) render.HTML {
	actions := ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		ui.LinkButton(ui.LinkButtonConfig{Label: "Sign in", Href: "/login"}),
		ui.LinkButton(ui.LinkButtonConfig{Label: "Create account", Href: "/register", Variant: ui.ButtonSecondary}),
	)
	if _, ok := auth.SessionFrom(ctx); ok {
		actions = ui.LinkButton(ui.LinkButtonConfig{Label: "Open jobs", Href: "/jobs"})
	}
	return ui.PageHeader(ui.PageHeaderConfig{
		Eyebrow:  "Field service",
		Title:    "FieldOps",
		Subtitle: "Customers, sites, jobs and technicians in one place.",
		Actions:  actions,
	})
}
