package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// TabNavItem is one link in the strip.
type TabNavItem struct {
	// Text is the visible label. Required.
	Text string
	// Href is the tab's destination. Required.
	Href string
	// Current marks the tab being viewed (aria-current="page"); at most one.
	Current bool
	// Badge is an aria-hidden count inside the tab.
	Badge string
}

// TabNavConfig configures the strip.
type TabNavConfig struct {
	// Items are the tabs, in order. Required, at least one.
	Items []TabNavItem

	// Label names the nav landmark. Required.
	Label string
	// End is a control at the strip's trailing edge, beside the nav.
	End render.HTML

	ID    string
	Class string
	// ExtraAttrs land on the nav; class, id and aria-label are dropped.
	ExtraAttrs html.Attrs
}

// TabNav renders a strip of links whose current tab the destination page settles.
func TabNav(cfg TabNavConfig) render.HTML {
	if cfg.Label == "" {
		panic("ui: TabNav requires Label — an unnamed nav landmark cannot be told from the page's other navs")
	}
	if len(cfg.Items) == 0 {
		panic("ui: TabNav requires at least one item")
	}
	links := make([]render.HTML, 0, len(cfg.Items))
	current := 0
	for _, it := range cfg.Items {
		if it.Current {
			current++
		}
	}
	if current > 1 {
		panic("ui: TabNav marks at most one item Current — each would claim aria-current=\"page\"")
	}
	for _, it := range cfg.Items {
		if it.Text == "" {
			panic("ui: TabNav item requires Text")
		}
		if it.Href == "" {
			panic("ui: TabNav item requires Href")
		}
		extra := html.Attrs{"class": "fui-tab-nav__link", "data-cui-internal": ""}
		if it.Current {
			extra["aria-current"] = "page"
		}
		content := []render.HTML{render.Text(it.Text)}
		if it.Badge != "" {
			content = append(content, html.Span(html.TextConfig{
				Class:      "fui-tab-nav__badge",
				ExtraAttrs: html.Attrs{"aria-hidden": "true", "data-cui-internal": ""},
			}, render.Text(it.Badge)))
		}
		links = append(links, html.LinkHTML(html.LinkHTMLConfig{
			Href:       it.Href,
			Content:    render.Join(content...),
			ExtraAttrs: extra,
		}))
	}
	cls := "fui-tab-nav"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	nav := html.Nav(html.NavConfig{
		Label:      cfg.Label,
		Class:      cls,
		ID:         cfg.ID,
		ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs, "class", "id", "aria-label"),
	}, links...)
	if cfg.End == "" {
		return tabNavStyle.WrapHTML(nav)
	}
	return tabNavStyle.WrapHTML(html.Div(html.DivConfig{Class: "fui-tab-nav-row"},
		headless.Own(nav),
		html.Div(html.DivConfig{Class: "fui-tab-nav__end"}, cfg.End),
	))
}

var tabNavStyle = registry.LazyStyle{Name: "ui-tab-nav", CSS: tabNavCSS}

func tabNavCSS(_ style.Theme) string {
	return staticCSS("tabNav.css")
}
