package ui

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// ListDetailConfig configures the two panes of a ListDetail.
type ListDetailConfig struct {
	// Ctx carries the request context the default back label is written in; nil is English.
	Ctx context.Context

	// List is kept chrome in a group layout, not a per-route outlet.
	List render.HTML
	// ListLabel labels the independently scrolling list. Required.
	ListLabel string
	// Detail is the group's primary slot, replaced on detail navigation.
	Detail render.HTML
	// MobileSinglePane shows either list or detail on phones instead of
	// stacking them. Render ListDetailPlaceholder for the index screen.
	MobileSinglePane bool
	// BackHref adds a back link above the detail, shown only on a phone showing a
	// selected detail alone. It requires MobileSinglePane.
	BackHref string
	// BackLabel is the back link's text. Default "Back".
	BackLabel string
	// ExtraAttrs forwards safe data-* and ARIA attributes to the root.
	// LayoutTree.VTRegion's two transition attributes are also accepted.
	ExtraAttrs html.Attrs
}

// ListDetail places a scrolling list beside a detail region, stacked on phones.
// In a group layout the list keeps its DOM and scroll while navigation replaces Detail.
func ListDetail(cfg ListDetailConfig) render.HTML {
	if cfg.ListLabel == "" {
		panic("ui: ListDetail requires ListLabel")
	}
	attrs := filterListDetailRootAttrs(html.SafeCarrierAttrs(cfg.ExtraAttrs))
	if cfg.BackHref != "" && !cfg.MobileSinglePane {
		panic("ui: ListDetail BackHref requires MobileSinglePane: the back link only exists when a phone shows the detail pane alone")
	}
	class := "fui-list-detail"
	if cfg.MobileSinglePane {
		class += " fui-list-detail--single-mobile"
	}
	back := listDetailBack(cfg)
	listAttrs := map[string]string{"class": "fui-list-detail__list", "aria-label": cfg.ListLabel, "tabindex": "0"}
	if cfg.List == "" {
		listAttrs["data-cui-internal"] = ""
	}
	detailAttrs := html.Attrs{}
	if cfg.Detail == "" {
		detailAttrs["data-cui-internal"] = ""
	}
	gridAttrs := html.Attrs{}
	if cfg.List == "" && cfg.Detail == "" {
		gridAttrs["data-cui-internal"] = ""
	}
	return listDetailStyle.WrapHTML(html.Div(html.DivConfig{Class: class, ExtraAttrs: attrs},
		html.Div(html.DivConfig{Class: "fui-list-detail__grid", ExtraAttrs: gridAttrs},
			render.Tag("nav", listAttrs, cfg.List),
			html.Div(html.DivConfig{Class: "fui-list-detail__detail", ExtraAttrs: detailAttrs}, back, cfg.Detail),
		),
	))
}

func filterListDetailRootAttrs(attrs html.Attrs) html.Attrs {
	for key := range attrs {
		lk := strings.ToLower(key)
		if (strings.HasPrefix(lk, "data-cui-") || strings.HasPrefix(lk, "data-fui-")) && key != "data-cui-vt" && key != "data-cui-vt-when" {
			delete(attrs, key)
		}
	}
	return attrs
}

func listDetailBack(cfg ListDetailConfig) render.HTML {
	if cfg.BackHref == "" {
		return ""
	}
	label := cfg.BackLabel
	if label == "" {
		label = i18nui.ListDetailBack.Text(cfg.Ctx)
	}
	backAttrs := html.Attrs{}
	if cfg.Detail != "" {
		backAttrs["data-cui-internal"] = ""
	}
	return html.Div(html.DivConfig{Class: "fui-list-detail__back", ExtraAttrs: backAttrs}, LinkButton(LinkButtonConfig{
		Href: cfg.BackHref, Label: label, Variant: ButtonGhost, Icon: "chevron-left",
	}))
}

// ListDetailPlaceholder marks an unselected detail screen, which a MobileSinglePane
// ListDetail swaps for the list on phones. Not for missing-record screens.
func ListDetailPlaceholder(body render.HTML) render.HTML {
	return listDetailStyle.WrapHTML(html.Div(html.DivConfig{Class: "fui-list-detail__placeholder"}, body))
}

var listDetailStyle = registry.RegisterStyle("ui-list-detail", listDetailCSS)

func listDetailCSS(_ style.Theme) string {
	return `
.fui-list-detail { container-type: inline-size; min-inline-size: 0; }
.fui-list-detail__grid { display: grid; grid-template-columns: minmax(0, min(var(--ui-list-detail-list-width, 20rem), 42%)) minmax(0, 1fr); min-inline-size: 0; gap: var(--spacing-lg); }
.fui-list-detail__list { min-inline-size: 0; max-block-size: var(--ui-list-detail-list-height, 70vh); max-block-size: var(--ui-list-detail-list-height, 70dvh); overflow-y: auto; overscroll-behavior: contain; scrollbar-gutter: stable; --ui-sticky-top: 0px; }
.fui-list-detail__detail { min-inline-size: 0; }
.fui-list-detail__back { display: none; margin-block-end: var(--spacing-md); }
@container (max-width: 37.99rem) {
  .fui-list-detail--single-mobile > .fui-list-detail__grid > .fui-list-detail__detail > .fui-list-detail__back { display: block; }
  .fui-list-detail__grid { grid-template-columns: minmax(0, 1fr); }
  .fui-list-detail--single-mobile > .fui-list-detail__grid:has(> .fui-list-detail__detail .fui-list-detail__placeholder) > .fui-list-detail__detail { display: none; }
  .fui-list-detail--single-mobile > .fui-list-detail__grid:not(:has(> .fui-list-detail__detail .fui-list-detail__placeholder)) > .fui-list-detail__list { display: none; }
}
/* A viewport row confines scrolling to the panes and pads its cells;
  the layout cell a group layer renders inside the DETAIL pane carries no
  row padding — this pane owns its own insets. The condition keys the
  row's public --viewport modifier (ContentRowConfig.Viewport), the styled
  element is this component's own subtree. Lived in the page shell's
  sheet before, keyed on this component's pane class from outside. */
.fui-content-row--viewport .fui-list-detail__detail > .layout-content { padding: 0; gap: 0; }
`
}
