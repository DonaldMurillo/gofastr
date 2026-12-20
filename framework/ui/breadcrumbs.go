package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// Crumb is one step in the breadcrumb trail.
type Crumb struct {
	// Text is the step's visible label. Required.
	Text string
	// Href is the step's destination; empty on the last step.
	Href string
	// Current marks the step as the current page whatever its Href.
	Current bool
}

// BreadcrumbsConfig configures the trail.
type BreadcrumbsConfig struct {
	// Items are the steps, shallowest first.
	Items []Crumb

	// Label names the nav landmark; empty is the i18n "Breadcrumb".
	Label string
	// CompactMobile shows only the last two steps on narrow viewports.
	CompactMobile bool

	ID    string
	Class string
	// ExtraAttrs land on the nav; class, id and aria-label are the component's.
	ExtraAttrs html.Attrs

	// Ctx is the request, for the default label's language.
	Ctx context.Context
}

// Breadcrumbs renders the trail: Items, then the variadic crumbs.
func Breadcrumbs(cfg BreadcrumbsConfig, crumbs ...Crumb) render.HTML {
	items := make([]headless.Breadcrumb, 0, len(cfg.Items)+len(crumbs))
	for _, c := range cfg.Items {
		items = append(items, headless.Breadcrumb{Text: c.Text, Href: c.Href, Current: c.Current})
	}
	for _, c := range crumbs {
		items = append(items, headless.Breadcrumb{Text: c.Text, Href: c.Href, Current: c.Current})
	}
	classes := headless.Classes{
		headless.PartRoot:           "fui-breadcrumbs",
		headless.PartBreadcrumbList: "fui-breadcrumbs__list",
		headless.PartBreadcrumbItem: "fui-breadcrumbs__item",
		headless.PartBreadcrumbLink: "fui-breadcrumbs__link",
	}
	if cfg.CompactMobile {
		classes[headless.PartRoot] += " fui-breadcrumbs--compact-mobile"
	}
	if cfg.Class != "" {
		classes[headless.PartRoot] += " " + cfg.Class
	}
	nav := headless.Breadcrumbs(headless.BreadcrumbsProps{
		Label:           cfg.Label,
		Items:           items,
		SeparatorsInCSS: true,
		ID:              cfg.ID,
		ExtraAttrs:      headless.Safe(cfg.ExtraAttrs, "class", "id", "aria-label"),
		Strings:         StringsFor(cfg.Ctx),
	}, classes)
	return breadcrumbsStyle.WrapHTML(nav)
}

var breadcrumbsStyle = registry.RegisterStyle("ui-breadcrumbs", breadcrumbsCSS)

func breadcrumbsCSS(_ style.Theme) string {
	return `:where([data-cui-comp="ui-breadcrumbs"]).fui-breadcrumbs--compact-mobile {
  min-inline-size: 0;
}
[data-cui-comp="ui-breadcrumbs"] .fui-breadcrumbs__list {
  display: flex;
  flex-wrap: wrap;
  gap: var(--spacing-sm, 4px);
  list-style: none;
  margin: 0;
  padding: 0;
  font-size: var(--text-sm, 0.875rem);
  color: var(--color-text-muted, #52525B);
}
[data-cui-comp="ui-breadcrumbs"] .fui-breadcrumbs__item {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm, 4px);
}
/* The separator is generated content with empty alternative text: it
   is not in the trail's text, so a copy is the steps' words and a screen
   reader says no slash. The first declaration is for engines without
   the alternative-text form. */
[data-cui-comp="ui-breadcrumbs"] .fui-breadcrumbs__item + .fui-breadcrumbs__item::before {
  content: "/";
  content: "/" / "";
  color: var(--color-text-muted, #52525B);
  opacity: var(--opacity-disabled, 0.5);
}
[data-cui-comp="ui-breadcrumbs"] .fui-breadcrumbs__link {
  color: var(--color-text-muted, #52525B);
  text-decoration: none;
}
@media (hover: hover) {
  [data-cui-comp="ui-breadcrumbs"] a.fui-breadcrumbs__link:hover {
    color: var(--color-primary, #18181B);
    text-decoration: underline;
  }
}
[data-cui-comp="ui-breadcrumbs"] a.fui-breadcrumbs__link:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
  border-radius: var(--radii-sm, 6px);
}
[data-cui-comp="ui-breadcrumbs"] .fui-breadcrumbs__link[aria-current="page"] {
  color: var(--color-text, #09090B);
  font-weight: var(--font-weight-semibold);
  text-decoration: none;
}
@media (pointer: coarse) {
  [data-cui-comp="ui-breadcrumbs"] a.fui-breadcrumbs__link {
    display: inline-block;
    min-block-size: var(--spacing-touch-target, 44px);
    align-content: center;
  }
}
` + compactBreadcrumbsCSS
}

//gofastr:allow(GOFASTR1812) phone compaction uses the viewport so trail text keeps its natural width in a toolbar
const compactBreadcrumbsCSS = `@media (max-width: 47.99rem) {
  [data-cui-comp="ui-breadcrumbs"].fui-breadcrumbs--compact-mobile .fui-breadcrumbs__item:not(:nth-last-child(-n+2)) { display: none; }
  [data-cui-comp="ui-breadcrumbs"].fui-breadcrumbs--compact-mobile .fui-breadcrumbs__item:nth-last-child(2)::before { content: none; }
  /* One line on a phone: the crumbs ellipsize instead of stacking the
     trail over two lines of the toolbar, the parent giving way before
     the page's own name. The trail narrows only as far as its
     container lets it (a Shrink cluster in a toolbar). */
  [data-cui-comp="ui-breadcrumbs"].fui-breadcrumbs--compact-mobile .fui-breadcrumbs__list { flex-wrap: nowrap; }
  [data-cui-comp="ui-breadcrumbs"].fui-breadcrumbs--compact-mobile .fui-breadcrumbs__item { min-inline-size: 0; flex-shrink: 4; }
  [data-cui-comp="ui-breadcrumbs"].fui-breadcrumbs--compact-mobile .fui-breadcrumbs__item:last-child { flex-shrink: 1; }
  [data-cui-comp="ui-breadcrumbs"].fui-breadcrumbs--compact-mobile .fui-breadcrumbs__link {
    min-inline-size: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
}`
