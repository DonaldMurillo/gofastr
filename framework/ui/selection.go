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
	// Floating pins the bar to the screen's bottom with a count. The bar takes
	// the text colour, so give its buttons ButtonSecondary: a primary one can
	// have the bar's own colour.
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
	w := stringsForReadOnly(ctx)
	var copyBtn render.HTML
	if cfg.Copy != "" && cfg.Floating && !cfg.CustomBar {
		copyBtn = headless.Own(Button(ButtonConfig{
			Ctx:     ctx,
			Label:   w.SelectionCopy,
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
	}, selectionClasses.get()))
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
	}, selectionItemClasses.get()))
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

var selectionClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:          "fui-selection",
		headless.PartBody:          "fui-selection__body",
		headless.PartActions:       "fui-selection__bar",
		headless.PartStatus:        "fui-selection__count",
		headless.PartControl:       "fui-selection__clear",
		headless.PartSelectionCopy: "fui-selection__copy",
	}
}}

var selectionItemClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:    "fui-selection__item",
		headless.PartControl: "fui-selection__item-input",
		headless.PartBody:    "fui-selection__item-content",
	}
}}

var selectionStyle = registry.LazyStyle{Name: "ui-selection", CSS: selectionCSS}

func selectionCSS(_ style.Theme) string {
	return staticCSS("selection.css")
}
