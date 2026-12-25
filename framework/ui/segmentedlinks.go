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

var segmentedLinksStyle = registry.RegisterStyle("ui-segmented-links", segmentedLinksCSS)

func segmentedLinksCSS(_ style.Theme) string {
	return `:where([data-cui-comp="ui-segmented-links"]).fui-seglinks {
  display: inline-flex;
  /* The strip keeps its own width in a flex column too, and a strip
     wider than its box wraps onto a second line: scrolling it would
     hide the last choices, and the current one with them, on a phone. */
  inline-size: fit-content;
  max-inline-size: 100%;
  box-sizing: border-box;
  flex-wrap: wrap;
  gap: var(--spacing-xs, 2px);
  padding: var(--spacing-xs, 2px);
  border: var(--stroke-thin, 1px) solid var(--color-border);
  border-radius: var(--radii-md, 8px);
  background: var(--color-surface-soft);
}
:where([data-cui-comp="ui-segmented-links"]).fui-seglinks--full {
  display: flex;
  inline-size: 100%;
}
[data-cui-comp="ui-segmented-links"].fui-seglinks--full .fui-seglinks__item {
  flex: 1 1 0;
}
[data-cui-comp="ui-segmented-links"] .fui-seglinks__item {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: var(--spacing-sm, 4px);
  min-block-size: calc(var(--fui-density-control-h, 36px) - 2 * var(--spacing-xs, 2px) - 2 * var(--stroke-thin, 1px));
  padding-inline: var(--spacing-md, 8px);
  border-radius: calc(var(--radii-md, 8px) - var(--spacing-xs, 2px));
  color: var(--color-text-muted);
  text-decoration: none;
  font-size: var(--text-sm, 0.875rem);
  flex: 1 0 auto;
  white-space: nowrap;
}
@media (hover: hover) {
  [data-cui-comp="ui-segmented-links"] a.fui-seglinks__item:not([aria-disabled="true"]):hover {
    color: var(--color-text);
  }
}
[data-cui-comp="ui-segmented-links"] .fui-seglinks__item:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: calc(-1 * var(--stroke-focus-offset, 2px));
}
[data-cui-comp="ui-segmented-links"] .fui-seglinks__item[aria-disabled="true"] {
  opacity: var(--opacity-disabled, 0.5);
  cursor: not-allowed;
}
@media (pointer: coarse) {
  [data-cui-comp="ui-segmented-links"] .fui-seglinks__item {
    min-block-size: var(--spacing-touch-target, 44px);
    min-inline-size: var(--spacing-touch-target, 44px);
  }
}
[data-cui-comp="ui-segmented-links"] .fui-seglinks__count {
  color: var(--color-text-muted);
  font-weight: var(--font-weight-normal, 400);
  font-variant-numeric: tabular-nums;
}
[data-cui-comp="ui-segmented-links"] .fui-seglinks__item[aria-current="true"] {
  background: var(--color-surface);
  color: var(--color-text);
  box-shadow: var(--shadow-xs);
  font-weight: var(--font-weight-medium);
}
/* Forced colours drop the current segment's fill and shadow, so it
   takes a Highlight outline, like ui.SegmentedControl's checked one. */
@media (forced-colors: active) {
  [data-cui-comp="ui-segmented-links"] .fui-seglinks__item[aria-current="true"] {
    outline: var(--stroke-thick, 2px) solid Highlight;
    outline-offset: calc(-1 * var(--stroke-thick, 2px));
  }
  [data-cui-comp="ui-segmented-links"] .fui-seglinks__item[aria-current="true"]:focus-visible {
    outline-offset: var(--stroke-focus-offset, 2px);
  }
  [data-cui-comp="ui-segmented-links"] .fui-seglinks__item[aria-disabled="true"] {
    color: GrayText;
  }
}`
}
