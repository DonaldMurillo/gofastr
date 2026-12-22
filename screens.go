package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// HomeScreen is the landing page for visitors and a start page once signed in.
type HomeScreen struct{ component.ContextOnly }

func (h *HomeScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (h *HomeScreen) RenderCtx(ctx context.Context) render.HTML {
	if _, ok := auth.SessionFrom(ctx); !ok {
		return ui.PageHeader(ui.PageHeaderConfig{
			Eyebrow:  "Field service operations",
			Title:    "FieldOps",
			Subtitle: "Customers, sites, technicians and jobs in one place.",
			Actions: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
				ui.LinkButton(ui.LinkButtonConfig{Label: "Sign in", Href: "/login"}),
				ui.LinkButton(ui.LinkButtonConfig{Label: "Create account", Href: "/register", Variant: ui.ButtonSecondary}),
			),
		})
	}
	if _, ok := memberFrom(ctx); !ok {
		return ui.PageHeader(ui.PageHeaderConfig{
			Title:    "Welcome",
			Subtitle: "Name your company to get started.",
			Actions:  ui.LinkButton(ui.LinkButtonConfig{Label: "Set up your company", Href: "/onboarding"}),
		})
	}
	return ui.PageHeader(ui.PageHeaderConfig{
		Title:    "FieldOps",
		Subtitle: "Pick up where you left off.",
		Actions: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.LinkButton(ui.LinkButtonConfig{Label: "Dispatch board", Href: "/board"}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "Jobs", Href: "/jobs", Variant: ui.ButtonSecondary}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "Customers", Href: "/customers", Variant: ui.ButtonSecondary}),
		),
	})
}
