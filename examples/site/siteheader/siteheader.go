// Package siteheader renders the site's shared banner. The page-tall
// ui.Stack pins the banner and publishes its height to the rails below.
package siteheader

import (
	"context"

	brandassets "github.com/DonaldMurillo/gofastr/assets/brand"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

// Config is what the site passes in.
type Config struct {
	Ctx     context.Context
	Version string
	// DocsLink is the layout outlet, filled only on the homepage.
	DocsLink   render.HTML
	DocsDrawer string
	// Radio is the optional GoFastr FM trigger button.
	Radio render.HTML
}

func HomeDocs() render.HTML {
	return ui.LinkButton(ui.LinkButtonConfig{Href: "/philosophy", Label: "Docs", Variant: ui.ButtonGhost})
}

func browseDocs(drawer string) render.HTML {
	if drawer == "" {
		return ""
	}
	return html.Div(html.DivConfig{Class: Style.Menu()}, ui.Button(ui.ButtonConfig{
		Label: "Browse docs", Icon: icons.Menu, IconOnly: true, Variant: ui.ButtonGhost,
		ExtraAttrs: html.Attrs{"data-cui-open": drawer, "aria-haspopup": "dialog"},
	}))
}

func searchButton(ctx context.Context) render.HTML {
	const chord = "Mod+K"
	return html.LinkHTML(html.LinkHTMLConfig{
		Href:  "/search",
		Class: Style.Cmd(),
		ExtraAttrs: html.Attrs{
			"aria-label":              "Open search to find a doc, component, or example",
			"data-cui-open":           "site-command-palette",
			"data-hui-shortcut-click": chord,
		},
		Content: render.Join(
			ui.Icon(icons.Search, ui.IconConfig{Size: "16"}),
			html.Span(html.TextConfig{Class: Style.CmdLabel()},
				render.Text("Find docs, components, examples…"),
				ui.ShortcutHint(ui.ShortcutHintConfig{Ctx: ctx, Chord: chord}),
			),
		),
	})
}

// brand is the go-arrow lockup and the live version
// capsule; the capsule is GoFastr's identity, so it renders from
// Config.Version, never caller markup.
func brand(version string) render.HTML {
	return html.LinkHTML(html.LinkHTMLConfig{
		Href:  "/",
		Class: Style.Brand(),
		ExtraAttrs: html.Attrs{
			"aria-label": "gofastr, " + version + " (v0.x, APIs may change)",
		},
		Content: render.Join(
			html.Span(html.TextConfig{Class: Style.BrandMark()}, render.HTML(brandassets.SVG())),
			html.Span(html.TextConfig{
				Class:      Style.BrandStatus(),
				ExtraAttrs: html.Attrs{"title": "v0.x. Pin a version; APIs may change between releases."},
			},
				html.Span(html.TextConfig{Class: Style.BrandPulse()}),
				html.Span(html.TextConfig{Class: Style.BrandVer()}, render.Text(version)),
			),
		),
	})
}

// Render builds one bar with the same controls at every viewport width.
func Render(cfg Config) render.HTML {
	return Style.Scope(html.Header(html.HeaderConfig{Banner: true},
		html.Div(html.DivConfig{Class: Style.Bar()},
			brand(cfg.Version),
			html.Div(html.DivConfig{Class: Style.Docs()}, cfg.DocsLink),
			searchButton(cfg.Ctx),
			cfg.Radio,
			ui.LinkButton(ui.LinkButtonConfig{
				Label:      "GitHub",
				Href:       "https://github.com/DonaldMurillo/gofastr",
				Icon:       icons.Github,
				IconOnly:   true,
				Variant:    ui.ButtonGhost,
				ExtraAttrs: html.Attrs{"rel": "external"},
			}),
			ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: cfg.Ctx, Variant: ui.ThemeToggleIcon}),
			browseDocs(cfg.DocsDrawer),
		)))
}
