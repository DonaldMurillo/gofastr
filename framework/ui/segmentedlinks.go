package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// SegmentLink is one segment.
type SegmentLink struct {
	// Text names the segment, shown or as an icon-only one's name.
	Text string
	// Href is the segment's destination. Required.
	Href string
	// Icon is a registered icon drawn before the text.
	Icon string
	// Count is a muted figure after the text, part of the name.
	Count   string
	Current bool
}

// SegmentedLinksConfig configures the strip.
type SegmentedLinksConfig struct {
	// Label names the strip ("Layout"). Required.
	Label string
	Items []SegmentLink
	// IconOnly hides each segment's text visually.
	IconOnly bool
	// FullWidth stretches the strip across its container with equal-width
	// segments so a single 2-4 item switcher leaves no ragged gap on mobile.
	FullWidth bool
	// ExtraAttrs forwards attributes to the root.
	ExtraAttrs html.Attrs
	Ctx        context.Context
}

// SegmentedLinks renders a single 2-4 item URL view switcher (such as
// Table/Cards or one time range), one current. Never stack multiple
// SegmentedLinks as multi-facet list filters — use FilterToolbar with
// Dropdown: true and Compact: true so mobile stays one compact row.
func SegmentedLinks(cfg SegmentedLinksConfig) render.HTML {
	if cfg.Label == "" || len(cfg.Items) == 0 {
		panic("ui: SegmentedLinks requires Label and Items")
	}
	kids := make([]render.HTML, 0, len(cfg.Items))
	for _, it := range cfg.Items {
		kids = append(kids, renderSegmentLink(it, cfg.IconOnly))
	}
	root := map[string]string{}
	for k, v := range html.SafeExtraAttrs(cfg.ExtraAttrs, "role", "aria-label") {
		root[k] = v
	}
	cls := "fui-seglinks"
	if cfg.FullWidth {
		cls += " fui-seglinks--full"
	}
	root["class"] = cls
	root["role"] = "group"
	root["aria-label"] = cfg.Label
	return segmentedLinksStyle.WrapHTML(render.Tag("div", root, kids...))
}

func renderSegmentLink(it SegmentLink, iconOnly bool) render.HTML {
	if it.Href == "" || it.Text == "" {
		panic("ui: SegmentedLinks item requires Text and Href")
	}
	attrs := map[string]string{"class": "fui-seglinks__item", "data-cui-internal": ""}
	tag := "span"
	if href := urlsafe.CleanAnchor(it.Href); href != "" {
		tag = "a"
		attrs["href"] = href
	} else {
		attrs["aria-disabled"] = "true"
	}
	if it.Current {
		attrs["aria-current"] = "true"
	}
	var body []render.HTML
	if it.Icon != "" {
		body = append(body, Icon(it.Icon, IconConfig{Size: "16"}))
	}
	if iconOnly {
		attrs["aria-label"] = it.Text
		attrs["title"] = it.Text
		return render.Tag(tag, attrs, body...)
	}
	body = append(body, render.Text(it.Text))
	if it.Count != "" {
		body = append(body, render.Tag("span", map[string]string{"class": "fui-seglinks__count"}, render.Text(it.Count)))
	}
	return render.Tag(tag, attrs, body...)
}

var segmentedLinksStyle = registry.LazyStyle{Name: "ui-segmented-links", CSS: segmentedLinksCSS}

func segmentedLinksCSS(_ style.Theme) string {
	return staticCSS("segmentedLinks.css")
}
