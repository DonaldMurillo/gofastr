// Package sitefooter is the GoFastr site's colophon.
package sitefooter

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type Link struct {
	Label, Href string
	External    bool
}

type Column struct {
	Title string
	Links []Link
}

type Config struct {

	// Version is the release label beside the name ("dev", "v0.8.0").
	Version string
	Tagline string

	Columns []Column
	Bottom  []render.HTML
}

func Render(cfg Config) render.HTML {
	lead := html.Div(html.DivConfig{},
		html.Div(html.DivConfig{Class: Style.Brand()},
			html.Span(html.TextConfig{Class: Style.BrandMark()}),
			render.Text(" GoFastr "),
			html.Span(html.TextConfig{Class: Style.BrandVer()}, render.Text(cfg.Version)),
		),
		html.Paragraph(html.TextConfig{Class: Style.Copy()}, render.Text(cfg.Tagline)),
	)
	cols := make([]render.HTML, 1, len(cfg.Columns)+1)
	cols[0] = lead
	for _, c := range cfg.Columns {
		items := make([]render.HTML, len(c.Links))
		for i, l := range c.Links {
			var attrs html.Attrs
			if l.External {
				attrs = html.Attrs{"rel": "external", "target": "_blank"}
			}
			items[i] = html.ListItem(html.ListItemConfig{}, html.Link(html.LinkConfig{Href: l.Href, Text: l.Label, ExtraAttrs: attrs}))
		}
		cols = append(cols, html.Div(html.DivConfig{},
			html.Paragraph(html.TextConfig{Class: Style.Title()}, render.Text(c.Title)),
			html.UnorderedList(html.ListConfig{Class: Style.Links()}, items...),
		))
	}
	return Style.Scope(html.Footer(html.FooterConfig{ContentInfo: true},
		html.Div(html.DivConfig{Class: Style.Grid()}, cols...),
		html.Div(html.DivConfig{Class: Style.Bottom()}, cfg.Bottom...),
	))
}
