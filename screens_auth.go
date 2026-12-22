package main

import (
	"context"
	"net/url"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type LoginScreen struct{ component.ContextOnly }

func (s *LoginScreen) ScreenTitle(ctx context.Context) string       { return "Sign in" }
func (s *LoginScreen) ScreenDescription(ctx context.Context) string { return "" }
func (s *LoginScreen) ScreenType() app.ScreenType                   { return app.ScreenPage }

func (s *LoginScreen) RenderCtx(ctx context.Context) render.HTML {
	q := app.QueryFromContext(ctx)
	var notice render.HTML
	if q.Get("registered") == "1" {
		notice = render.Text("Account created. Sign in to continue.")
	}
	// A screen behind auth.SessionPolicy sends the visitor here with
	// ?next=<where they were going>; carry it through the form. The auth
	// battery redirects only to a same-site relative path, whatever the
	// form posts.
	next := q.Get("next")
	if next == "" {
		next = "/"
	}
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow},
		ui.AuthCard(ui.AuthCardConfig{
			Title:  "Sign in",
			Alert:  authError(ctx),
			Notice: notice,
			Body: ui.Form(ui.FormConfig{Ctx: ctx, Action: "/auth/login", Method: "POST", SubmitLabel: "Sign in", SubmitFullWidth: true},
				html.Input(html.InputConfig{Type: "hidden", Name: "next", Value: next}),
				emailField(),
				passwordField(ctx, "current-password", 0),
			),
			Footer: ui.Link(ui.LinkConfig{Href: "/register?next=" + url.QueryEscape(next), Text: "Create an account"}),
		}),
	)
}

type RegisterScreen struct{ component.ContextOnly }

func (s *RegisterScreen) ScreenTitle(ctx context.Context) string       { return "Create account" }
func (s *RegisterScreen) ScreenDescription(ctx context.Context) string { return "" }
func (s *RegisterScreen) ScreenType() app.ScreenType                   { return app.ScreenPage }

// Registering does not sign the user in. battery/auth answers a new
// address and an already-registered one with the same redirect, so the
// form cannot be used to learn who has an account; a session cookie set
// only for new accounts would give that away. The user lands on /login
// with a notice and signs in.
func (s *RegisterScreen) RenderCtx(ctx context.Context) render.HTML {
	after := "/login?registered=1"
	if next := app.QueryFromContext(ctx).Get("next"); next != "" {
		after += "&next=" + url.QueryEscape(next)
	}
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow},
		ui.AuthCard(ui.AuthCardConfig{
			Title: "Create your account",
			Alert: authError(ctx),
			Body: ui.Form(ui.FormConfig{Ctx: ctx, Action: "/auth/register", Method: "POST", SubmitLabel: "Create account", SubmitFullWidth: true},
				html.Input(html.InputConfig{Type: "hidden", Name: "next", Value: after}),
				emailField(),
				passwordField(ctx, "new-password", 8),
			),
			Footer: ui.Link(ui.LinkConfig{Href: "/login", Text: "Already have an account? Sign in"}),
		}),
	)
}

func emailField() render.HTML {
	return ui.FormField(ui.FormFieldConfig{Label: "Email", For: "auth-email", Required: true, Input: func(c headless.FieldControl) render.HTML {
		return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "email", AutoComplete: "username", EnterKeyHint: "next", NoSpellCheck: true})
	}})
}

// minLength mirrors battery/auth's 8-character rule on the register
// form only: a sign-in form leaves the check to the server. The field
// has a show-password toggle.
func passwordField(ctx context.Context, autocomplete string, minLength int) render.HTML {
	return ui.FormField(ui.FormFieldConfig{Label: "Password", For: "auth-password", Required: true, Input: func(c headless.FieldControl) render.HTML {
		return ui.PasswordInput(ui.PasswordInputConfig{Ctx: ctx, Field: c, Name: "password", Autocomplete: autocomplete, MinLength: minLength, EnterKeyHint: "go"})
	}})
}

// authError maps the ?error= code battery/auth redirects back with to the
// message the card shows. The copy is yours to change.
func authError(ctx context.Context) render.HTML {
	switch app.QueryFromContext(ctx).Get("error") {
	case "":
		return ""
	case "invalid_credentials":
		return render.Text("Invalid email or password.")
	case "credentials_required":
		return render.Text("Enter your email and password.")
	case "invalid_email":
		return render.Text("Enter a valid email address.")
	case "weak_password":
		return render.Text("Use a password of at least 8 characters.")
	case "rate_limit":
		return render.Text("Too many attempts. Wait a moment and try again.")
	default:
		return render.Text("Something went wrong. Try again.")
	}
}
