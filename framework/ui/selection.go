package ui

import (
	"context"
	"encoding/hex"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/internal/idslug"
)

// SelectionConfig configures a Selection.
type SelectionConfig struct {
	// Bar is the bulk-action form over Body's checkboxes. Required.
	Bar render.HTML
	// Body holds the selectable rows. Required.
	Body render.HTML
	// Floating pins the bar to the screen's bottom with a count.
	Floating bool
	// CustomBar, with Floating, renders Bar alone inside the floating pill
	// without the built-in count, copy or clear chrome.
	CustomBar bool
	// Form is the row checkboxes' form id; with Floating the bar can
	// reset it. Required by Checkbox, RowCheckbox and Item.
	Form string
	// Name is the checkbox form field name shared by SelectAll, Checkbox,
	// RowCheckbox and Item.
	Name string
	// SignalName mirrors the checked-row count to a client signal and
	// enables selection:change events even when Floating is false.
	SignalName string
	// Copy, with Floating, adds a Copy CSV button fetching this route
	// for the checked ids.
	Copy string
	Ctx  context.Context

	ID    string
	Class string
	// ExtraAttrs land on the root; class and id are the component's.
	ExtraAttrs html.Attrs
}

// Selection renders selectable rows and the bar that acts on them,
// shown only while a row checkbox is checked, through headless.Selection.
func Selection(cfg SelectionConfig) render.HTML {
	if strings.TrimSpace(string(cfg.Bar)) == "" {
		panic("ui: Selection requires Bar — with nothing to act on the selection, render Body alone")
	}
	if strings.TrimSpace(string(cfg.Body)) == "" {
		panic("ui: Selection requires Body — the rows the bar acts on")
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	w := StringsFor(ctx)
	var copyBtn render.HTML
	if cfg.Copy != "" && cfg.Floating && !cfg.CustomBar {
		copyBtn = headless.Own(Button(ButtonConfig{
			Ctx:     ctx,
			Label:   w.Resolve().SelectionCopy,
			Icon:    "copy",
			Variant: ButtonSecondary,
		}))
	}
	rootClass := strings.TrimSpace(
		modifierClass("fui-selection--floating", cfg.Floating) + " " +
			modifierClass("fui-selection--custom-bar", cfg.Floating && cfg.CustomBar) + " " +
			cfg.Class,
	)
	return selectionStyle.WrapHTML(headless.Selection(headless.SelectionProps{
		Bar:        cfg.Bar,
		Body:       cfg.Body,
		Floating:   cfg.Floating,
		CustomBar:  cfg.CustomBar,
		Form:       cfg.Form,
		Signal:     cfg.SignalName,
		Copy:       copyBtn,
		CopyURL:    cfg.Copy,
		ID:         cfg.ID,
		ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs, "class", "id"),
		Parts:      rootClassParts(rootClass),
		Strings:    w,
	}, selectionClasses))
}

// SelectAll returns a DataTable column whose header checkbox toggles every
// row checkbox carrying cfg.Name. Requires Name.
func (cfg SelectionConfig) SelectAll(header string) Column {
	if cfg.Name == "" {
		panic("ui: SelectionConfig.SelectAll requires Name")
	}
	return Column{Header: header, SelectAll: cfg.Name, Fit: true, Phone: PhoneLead}
}

// Checkbox renders a selection checkbox bound to cfg.Form and cfg.Name with a
// visible label, for lists outside a DataTable. Requires Form, Name, value and
// label.
func (cfg SelectionConfig) Checkbox(value, label string) render.HTML {
	return cfg.checkbox(value, label, false)
}

// RowCheckbox renders a selection checkbox bound to cfg.Form and cfg.Name with
// a visually hidden label, for DataTable cells whose row already names the
// record. Requires Form, Name, value and label.
func (cfg SelectionConfig) RowCheckbox(value, label string) render.HTML {
	return cfg.checkbox(value, label, true)
}

// Item wraps custom clickable visual content (an avatar, card, or tile) in a
// real selection checkbox bound to cfg.Form and cfg.Name via
// headless.SelectionItem. Requires Form, Name, value, label and content.
func (cfg SelectionConfig) Item(value, label string, content render.HTML) render.HTML {
	if cfg.Form == "" {
		panic("ui: SelectionConfig.Item requires Form — items sit outside Bar and need form= to submit with it")
	}
	if cfg.Name == "" {
		panic("ui: SelectionConfig.Item requires Name")
	}
	if value == "" {
		panic("ui: SelectionConfig.Item requires value")
	}
	if label == "" {
		panic("ui: SelectionConfig.Item requires label")
	}
	if strings.TrimSpace(string(content)) == "" {
		panic("ui: SelectionConfig.Item requires content")
	}
	id := cfg.controlID(value, "item")
	return selectionStyle.WrapHTML(headless.SelectionItem(headless.SelectionItemProps{
		Name:    cfg.Name,
		Value:   value,
		Label:   label,
		Form:    cfg.Form,
		ID:      id,
		Content: content,
	}, selectionItemClasses))
}

func unscopedSelectionIDPart(s string) string {
	slug := idslug.Make(s)
	if slug != "" && slug == s {
		return slug
	}
	return slug + "_" + hex.EncodeToString([]byte(s))
}

func (cfg SelectionConfig) controlID(value, kind string) string {
	if !render.HasIDScope(cfg.Ctx) {
		return unscopedSelectionIDPart(cfg.Form) + "--" +
			unscopedSelectionIDPart(cfg.Name) + "--" +
			kind + "--" +
			unscopedSelectionIDPart(value)
	}
	nameSlug := idslug.Make(cfg.Name)
	slug := idslug.Make(value)
	if slug == "" {
		slug = kind
	}
	base := cfg.Form + "-" + nameSlug
	if kind == "item" {
		base += "-item"
	}
	return scopedControlID(cfg.Ctx, "", base+"-"+slug, "-hint", "-error")
}

func (cfg SelectionConfig) checkbox(value, label string, hidden bool) render.HTML {
	if cfg.Form == "" {
		panic("ui: SelectionConfig checkbox requires Form — checkboxes sit outside Bar and need form= to submit with it")
	}
	if cfg.Name == "" {
		panic("ui: SelectionConfig checkbox requires Name")
	}
	if value == "" {
		panic("ui: SelectionConfig checkbox requires value")
	}
	if label == "" {
		panic("ui: SelectionConfig checkbox requires label")
	}
	kind := "cb"
	if hidden {
		kind = "row"
	}
	id := cfg.controlID(value, kind)
	return Checkbox(ToggleConfig{
		Ctx:         cfg.Ctx,
		ID:          id,
		Name:        cfg.Name,
		Value:       value,
		Label:       label,
		LabelHidden: hidden,
		ExtraAttrs:  html.Attrs{"form": cfg.Form},
	})
}

var selectionClasses = headless.Classes{
	headless.PartRoot:          "fui-selection",
	headless.PartBody:          "fui-selection__body",
	headless.PartActions:       "fui-selection__bar",
	headless.PartStatus:        "fui-selection__count",
	headless.PartControl:       "fui-selection__clear",
	headless.PartSelectionCopy: "fui-selection__copy",
}

var selectionItemClasses = headless.Classes{
	headless.PartRoot:    "fui-selection__item",
	headless.PartControl: "fui-selection__item-input",
	headless.PartBody:    "fui-selection__item-content",
}

var selectionStyle = registry.RegisterStyle("ui-selection", selectionCSS)

func selectionCSS(_ style.Theme) string {
	return `:where([data-cui-comp="ui-selection"]).fui-selection {
  display: flex;
  flex-direction: column;
  gap: var(--ui-selection-gap, var(--spacing-lg, 16px));
  min-inline-size: 0;
}
@supports selector(:has(*)) {
  [data-cui-comp="ui-selection"]:not(:has(> .fui-selection__body input[type="checkbox"]:not([data-hui-table-select-all]):not(.fui-selection__body form input):checked)) > .fui-selection__bar {
    display: none;
  }
}
/* Floating: an inverse pill held to the bottom of the screen while the
   rows scroll under it. */
[data-cui-comp="ui-selection"].fui-selection--floating > .fui-selection__bar {
  position: sticky;
  inset-block-end: var(--spacing-lg, 16px);
  z-index: var(--z-sticky, 200);
  align-self: center;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: var(--spacing-sm, 4px) var(--spacing-md, 8px);
  max-inline-size: 100%;
  box-sizing: border-box;
  padding-block: var(--spacing-xs, 2px);
  padding-inline: var(--spacing-lg, 16px) var(--spacing-xs, 2px);
  background: var(--color-text);
  color: var(--color-background);
  border-radius: var(--radii-xl, 14px);
  box-shadow: var(--shadow-lg);
}
[data-cui-comp="ui-selection"].fui-selection--custom-bar > .fui-selection__bar {
  padding-block: var(--spacing-sm, 4px);
  padding-inline: var(--spacing-lg, 16px);
}
/* A narrow screen gives the pill the full width: the count and the
   clear button on one line, the bar's own controls on the next. */
@media (max-width: 40rem) {
  [data-cui-comp="ui-selection"].fui-selection--floating > .fui-selection__bar {
    align-self: stretch;
    justify-content: space-between;
    padding-block: var(--spacing-xs, 2px) var(--spacing-md, 8px);
    padding-inline: var(--spacing-lg, 16px) var(--spacing-xs, 2px);
  }
  [data-cui-comp="ui-selection"].fui-selection--floating > .fui-selection__bar > .fui-selection__count { order: 1; }
  [data-cui-comp="ui-selection"].fui-selection--floating > .fui-selection__bar > .fui-selection__clear { order: 2; }
  [data-cui-comp="ui-selection"].fui-selection--floating > .fui-selection__bar > :not(.fui-selection__count):not(.fui-selection__clear) {
    order: 3;
    flex-basis: 100%;
  }
}
[data-cui-comp="ui-selection"] .fui-selection__count {
  font-size: var(--text-sm, 0.875rem);
  font-weight: var(--font-weight-semibold, 600);
  white-space: nowrap;
}
[data-cui-comp="ui-selection"] .fui-selection__copy { display: inline-flex; }
[data-cui-comp="ui-selection"] .fui-selection__clear {
  font-size: var(--text-lg, 1.125rem);
  line-height: 1;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  inline-size: var(--ui-touch-target, 44px);
  block-size: var(--ui-touch-target, 44px);
  padding: 0;
  border: 0;
  border-radius: var(--radii-lg, 10px);
  background: transparent;
  color: inherit;
  cursor: pointer;
}
[data-cui-comp="ui-selection"] .fui-selection__clear:hover {
  background: color-mix(in oklab, currentColor 14%, transparent);
}
[data-cui-comp="ui-selection"] .fui-selection__clear:focus-visible {
  outline: var(--stroke-focus, 2px) solid currentColor;
  outline-offset: var(--stroke-focus-offset, 2px);
}
:where([data-cui-comp="ui-selection"]).fui-selection__item,
[data-cui-comp="ui-selection"] .fui-selection__item {
  position: relative;
  display: inline-flex;
  align-items: center;
  border-radius: var(--radii-lg, 10px);
  cursor: pointer;
  user-select: none;
  transition: transform var(--duration-fast, 150ms) var(--easing-ease-out, ease-out);
}
[data-cui-comp="ui-selection"].fui-selection__item:has(> .fui-selection__item-content > .fui-avatar:not(.fui-avatar--square)),
[data-cui-comp="ui-selection"] .fui-selection__item:has(> .fui-selection__item-content > .fui-avatar:not(.fui-avatar--square)) {
  border-radius: var(--radii-full, 9999px);
}
[data-cui-comp="ui-selection"] .fui-selection__item-input {
  position: absolute;
  inline-size: 1px;
  block-size: 1px;
  padding: 0;
  margin: -1px;
  overflow: clip;
  clip-path: inset(50%);
  white-space: nowrap;
  border: 0;
}
[data-cui-comp="ui-selection"] .fui-selection__item-content {
  display: inline-flex;
  align-items: center;
  border-radius: inherit;
}
[data-cui-comp="ui-selection"] .fui-selection__item:has(> .fui-selection__item-input:checked),
[data-cui-comp="ui-selection"].fui-selection__item:has(> .fui-selection__item-input:checked) {
  box-shadow: 0 0 0 var(--stroke-focus-offset, 2px) var(--color-background), 0 0 0 calc(var(--stroke-focus-offset, 2px) + var(--stroke-thick, 2px)) var(--color-primary);
}
[data-cui-comp="ui-selection"] .fui-selection__item:has(> .fui-selection__item-input:focus-visible),
[data-cui-comp="ui-selection"].fui-selection__item:has(> .fui-selection__item-input:focus-visible) {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: calc(var(--stroke-focus-offset, 2px) * 2);
}
@media (forced-colors: active) {
  [data-cui-comp="ui-selection"] .fui-selection__item:has(> .fui-selection__item-input:checked),
  [data-cui-comp="ui-selection"].fui-selection__item:has(> .fui-selection__item-input:checked) {
    outline: var(--stroke-thick, 2px) solid Highlight;
    outline-offset: var(--stroke-focus-offset, 2px);
  }
}
@media (prefers-reduced-motion: reduce) {
  [data-cui-comp="ui-selection"].fui-selection__item,
  [data-cui-comp="ui-selection"] .fui-selection__item {
    transition: none;
  }
}`
}
