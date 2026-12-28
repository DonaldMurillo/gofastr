package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// SidebarBrandConfig configures a SidebarBrand.
type SidebarBrandConfig struct {
	// Name is the product or workspace name. Required.
	Name string
	// Sub is the muted line under the name. Optional.
	Sub string
	// Logo is the tile's image URL. Empty draws the name's initial.
	Logo string
	// ExtraAttrs land on the root; class, id and data-cui-* are dropped.
	ExtraAttrs html.Attrs
}

// SidebarBrand renders the product mark for a sidebar's Prepend.
func SidebarBrand(cfg SidebarBrandConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: SidebarBrand requires Name")
	}
	text := []render.HTML{html.Span(html.TextConfig{Class: "fui-sidebar-brand__name"}, render.Text(cfg.Name))}
	if cfg.Sub != "" {
		text = append(text, html.Span(html.TextConfig{Class: "fui-sidebar-brand__sub"}, render.Text(cfg.Sub)))
	}
	internal := html.Attrs{"data-cui-internal": ""}
	return sidebarBrandStyle.WrapHTML(html.Div(html.DivConfig{Class: "fui-sidebar-brand",
		ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs)},
		html.Span(html.TextConfig{Class: "fui-sidebar-brand__tile",
			ExtraAttrs: html.Attrs{"aria-hidden": "true", "data-cui-internal": ""}},
			Avatar(AvatarConfig{Name: cfg.Name, Src: cfg.Logo, Square: true})),
		html.Span(html.TextConfig{Class: "fui-sidebar-brand__text", ExtraAttrs: internal}, text...)))
}

var sidebarBrandStyle = registry.LazyStyle{Name: "ui-sidebar-brand", CSS: sidebarBrandCSS}

func sidebarBrandCSS(_ style.Theme) string {
	return staticCSS("sidebarBrand.css")
}
