package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// OnboardingScreen names the company of a user who has none yet.
type OnboardingScreen struct{ component.ContextOnly }

func (s *OnboardingScreen) ScreenTitle(context.Context) string       { return "Set up your company" }
func (s *OnboardingScreen) ScreenDescription(context.Context) string { return "" }
func (s *OnboardingScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (s *OnboardingScreen) RenderCtx(ctx context.Context) render.HTML {
	var alert render.HTML
	switch app.QueryFromContext(ctx).Get("error") {
	case "required":
		alert = render.Text("Enter your name and your company's name.")
	case "failed":
		alert = render.Text("The company could not be created. Try again.")
	}
	return ui.AuthCard(ui.AuthCardConfig{
		Title: "Set up your company",
		Alert: alert,
		Body: ui.Form(ui.FormConfig{Ctx: ctx, Action: "/actions/company", SubmitLabel: "Create company", SubmitFullWidth: true},
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "company", Label: "Company name", Required: true, MaxLength: 200}),
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "name", Label: "Your name", Required: true, MaxLength: 200, AutoComplete: "name"}),
		),
	})
}
