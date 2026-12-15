package ui

import (
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// ActionListItem is one row: either Separator, or a labelled row setting
// exactly one of Href (a link) and Action (a button).
type ActionListItem struct {
	// Label is the row's text. Required unless Separator is true.
	Label string
	// Description is optional muted secondary text shown below Label.
	Description string
	Href        string
	// External opens Href in a new tab with rel="noopener noreferrer".
	External bool
	Action   *interactive.Action
	// Icon names a registered icon drawn before the label.
	Icon   string
	Danger bool
	// Disabled renders the row non-interactive and omits its href or RPC wiring.
	Disabled bool
	// Separator renders a horizontal rule between groups of rows; other fields are ignored.
	Separator bool
}

// ActionListConfig configures an ActionList.
type ActionListConfig struct {
	// Items are the rows. Required.
	Items []ActionListItem
	Label string
	ID    string
	Class string
	// ExtraAttrs land on the <ul>, minus class, id and aria-label.
	ExtraAttrs html.Attrs
}

// ActionList renders rows drawn as a menu's are, as a plain list for a
// panel that also holds other controls.
func ActionList(cfg ActionListConfig) render.HTML {
	if len(cfg.Items) == 0 {
		panic("ui: ActionList requires Items")
	}
	rows := make([]render.HTML, len(cfg.Items))
	for i, it := range cfg.Items {
		rows[i] = actionListRow(i, it)
	}
	attrs := html.SafeExtraAttrs(cfg.ExtraAttrs, "aria-label")
	if attrs == nil {
		attrs = html.Attrs{}
	}
	attrs["class"] = cls("fui-action-list", cfg.Class)
	if cfg.Label != "" {
		attrs["aria-label"] = cfg.Label
	}
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	return actionListStyle.WrapHTML(render.Tag("ul", attrs, rows...))
}

func actionListRow(i int, it ActionListItem) render.HTML {
	if it.Separator {
		return render.Tag("li", html.Attrs{"aria-hidden": "true", "data-cui-internal": ""},
			render.VoidTag("hr", html.Attrs{"class": "fui-action-list__sep"}))
	}
	if strings.TrimSpace(it.Label) == "" {
		panic("ui: ActionList item " + strconv.Itoa(i) + " requires Label")
	}
	if (it.Href == "") == (it.Action == nil) {
		panic("ui: ActionList item " + strconv.Quote(it.Label) + " sets exactly one of Href and Action")
	}
	body := actionListBody(it)
	class := actionListItemClass(it)
	var row render.HTML
	if it.Href != "" {
		row = actionListLink(it, class, body)
	} else {
		row = actionListButton(it, class, body)
	}
	return render.Tag("li", html.Attrs{"data-cui-internal": ""}, headless.Own(row))
}

func actionListBody(it ActionListItem) []render.HTML {
	var body []render.HTML
	if it.Icon != "" {
		if !IconRegistered(it.Icon) {
			panic("ui: ActionList Icon " + strconv.Quote(it.Icon) + " is not a registered icon")
		}
		body = append(body, Icon(it.Icon, IconConfig{Size: "16", ExtraAttrs: html.Attrs{"aria-hidden": "true"}}))
	}
	label := html.Span(html.TextConfig{Class: "fui-action-list__label"}, render.Text(it.Label))
	if it.Description == "" {
		return append(body, label)
	}
	desc := html.Span(html.TextConfig{Class: "fui-action-list__desc"}, render.Text(it.Description))
	return append(body, html.Span(html.TextConfig{Class: "fui-action-list__text"}, label, desc))
}

func actionListItemClass(it ActionListItem) string {
	class := "fui-action-list__item"
	if it.Danger {
		class += " fui-action-list__item--danger"
	}
	if it.Disabled {
		class += " fui-action-list__item--disabled"
	}
	return class
}

func actionListLink(it ActionListItem, class string, body []render.HTML) render.HTML {
	if it.Disabled {
		return render.Tag("span", html.Attrs{"class": class, "aria-disabled": "true"}, body...)
	}
	href := urlsafe.CleanAnchor(it.Href)
	if href == "" {
		return render.Tag("span", html.Attrs{"class": class, "aria-disabled": "true"}, body...)
	}
	attrs := html.Attrs{"class": class, "href": href}
	if it.External {
		attrs["target"] = "_blank"
		attrs["rel"] = "noopener noreferrer"
	}
	return render.Tag("a", attrs, body...)
}

func actionListButton(it ActionListItem, class string, body []render.HTML) render.HTML {
	attrs := html.Attrs{"class": class, "type": "button"}
	if it.Disabled {
		attrs["disabled"] = ""
		return render.Tag("button", attrs, body...)
	}
	for k, v := range it.Action.Attrs() {
		attrs[k] = v
	}
	attrs["class"] = class
	attrs["type"] = "button"
	return render.Tag("button", attrs, body...)
}

var actionListStyle = registry.RegisterStyle("ui-action-list", actionListCSS)

func actionListCSS(_ style.Theme) string {
	return `:where([data-cui-comp="ui-action-list"]).fui-action-list {
  display: grid;
  margin: 0;
  padding: 0;
  list-style: none;
}
[data-cui-comp="ui-action-list"] .fui-action-list__item {
  display: flex;
  align-items: center;
  gap: var(--spacing-md, 8px);
  inline-size: 100%;
  box-sizing: border-box;
  text-align: start;
  padding: var(--spacing-sm, 4px) var(--spacing-md, 8px);
  background: transparent;
  color: inherit;
  border: 0;
  border-radius: var(--radii-md, 8px);
  cursor: pointer;
  font: inherit;
  font-size: var(--text-sm, 0.875rem);
  text-decoration: none;
  min-height: var(--spacing-touch-target, 44px);
}
[data-cui-comp="ui-action-list"] .fui-action-list__item:hover,
[data-cui-comp="ui-action-list"] .fui-action-list__item:focus-visible {
  background: var(--color-surface-soft, #F4F4F5);
}
[data-cui-comp="ui-action-list"] .fui-action-list__item:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle, #71717A);
  outline-offset: calc(-1 * var(--stroke-focus, 2px));
}
[data-cui-comp="ui-action-list"] .fui-action-list__item svg { flex: none; color: var(--color-text-muted, #52525B); }
[data-cui-comp="ui-action-list"] .fui-action-list__item--danger { color: var(--color-danger, #B91C1C); }
[data-cui-comp="ui-action-list"] .fui-action-list__item--danger svg { color: currentColor; }
[data-cui-comp="ui-action-list"] .fui-action-list__item--danger:hover,
[data-cui-comp="ui-action-list"] .fui-action-list__item--danger:focus-visible {
  background: color-mix(in oklab, var(--color-danger, #B91C1C) 10%, transparent);
}
[data-cui-comp="ui-action-list"] .fui-action-list__item--disabled {
  opacity: var(--opacity-disabled, 0.5);
  cursor: not-allowed;
  pointer-events: none;
}
[data-cui-comp="ui-action-list"] .fui-action-list__sep {
  border: 0;
  border-block-start: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
  margin: var(--spacing-xs, 2px) 0;
}
[data-cui-comp="ui-action-list"] .fui-action-list__label { flex: 1; min-inline-size: 0; }
[data-cui-comp="ui-action-list"] .fui-action-list__text {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-inline-size: 0;
}
[data-cui-comp="ui-action-list"] .fui-action-list__desc {
  font-size: var(--text-xs, 0.75rem);
  color: var(--color-text-muted, #52525B);
}
`
}
