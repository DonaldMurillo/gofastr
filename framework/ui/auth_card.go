package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// AuthCardConfig configures an AuthCard.
type AuthCardConfig struct {
	// Title is the card's h1.
	Title string
	// Alert is an error above the body, rendered role=alert.
	Alert render.HTML
	// Notice is a non-error message above the body, rendered role=status.
	Notice render.HTML
	// Body is the card's content, typically a Form.
	Body render.HTML
	// Footer is a row below the body.
	Footer     render.HTML
	Class      string
	ExtraAttrs html.Attrs
}

// AuthCard renders the centered, narrow card of a sign-in or sign-up screen.
func AuthCard(cfg AuthCardConfig) render.HTML {
	hasSlot := cfg.Alert != "" || cfg.Notice != "" || cfg.Body != "" || cfg.Footer != ""
	var titleAttrs html.Attrs
	if hasSlot {
		titleAttrs = html.Attrs{"data-cui-internal": ""}
	}
	inner := make([]render.HTML, 0, 4)
	if cfg.Title != "" {
		inner = append(inner, html.Heading(html.HeadingConfig{Level: 1, Class: "fui-auth-card__title", ExtraAttrs: titleAttrs}, render.Text(cfg.Title)))
	}
	if cfg.Alert != "" {
		inner = append(inner, html.Div(html.DivConfig{Class: "fui-auth-card__alert", Role: "alert"}, cfg.Alert))
	}
	if cfg.Notice != "" {
		inner = append(inner, html.Div(html.DivConfig{Class: "fui-auth-card__notice", Role: "status"}, cfg.Notice))
	}
	if cfg.Body != "" {
		inner = append(inner, cfg.Body)
	}
	if cfg.Footer != "" {
		inner = append(inner, html.Div(html.DivConfig{Class: "fui-auth-card__footer"}, cfg.Footer))
	}
	cls := "fui-auth-card"
	if cfg.Class != "" {
		cls = cls + " " + cfg.Class
	}
	var panelAttrs html.Attrs
	if !hasSlot {
		panelAttrs = html.Attrs{"data-cui-internal": ""}
	}
	panel := html.Div(html.DivConfig{Class: "fui-auth-card__panel", ExtraAttrs: panelAttrs}, inner...)
	return authCardStyle.WrapHTML(html.Div(html.DivConfig{
		Class: cls, ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs),
	}, panel))
}

var authCardStyle = registry.LazyStyle{Name: "ui-auth-card", CSS: authCardCSS}

func authCardCSS(_ style.Theme) string {
	return staticCSS("authCard.css")
}
