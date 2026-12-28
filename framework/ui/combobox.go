package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// ComboboxOption is one row in a Combobox or GlobalSearch listbox.
type ComboboxOption = headless.ComboboxOption

// ComboboxConfig configures a Combobox.
type ComboboxConfig struct {
	// ID, Name and Label are required; the listbox takes <ID>-listbox.
	ID    string
	Name  string
	Label string
	// LabelHidden keeps the label for readers only.
	LabelHidden bool
	Placeholder string

	// Options is the initial list rendered in the listbox. Without Island
	// it is filtered client-side; with Island it renders at first paint
	// until the endpoint swaps in results.
	Options []ComboboxOption

	// Island is the endpoint that re-renders the listbox and its signal.
	Island *headless.Island
	// NoScriptAction is the same-origin GET a reader without script
	// submits the query to. Required with Island.
	NoScriptAction string

	// DebounceMs is the input debounce. Default 250.
	DebounceMs int

	// EmptyText is the non-clickable message shown when no options match
	// the query. Empty defaults to localized "No matches".
	EmptyText string

	// Class rides the wrapper beside the component's own class.
	Class string

	// ExtraAttrs forwards attributes to the combobox's root; keys the
	// component owns are dropped.
	ExtraAttrs html.Attrs

	// Ctx resolves the combobox's sentences. Nil means English.
	Ctx context.Context
}

// Combobox renders the suggestion input with its listbox.
func Combobox(cfg ComboboxConfig) render.HTML {
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	labelClass := "fui-combobox__label"
	if cfg.LabelHidden {
		labelClass += " fui-visually-hidden"
	}
	classes := headless.Classes{
		headless.PartLabel:           labelClass,
		headless.PartComboboxForm:    "fui-combobox__form",
		headless.PartComboboxInput:   "fui-combobox__input",
		headless.PartComboboxListbox: "fui-combobox__listbox",
		headless.PartComboboxOption:  "fui-combobox__option",
		headless.PartComboboxEmpty:   "fui-combobox__empty",
		headless.PartComboboxStatus:  "fui-visually-hidden",
		headless.PartText:            "fui-combobox__option-label",
		headless.PartComboboxMeta:    "fui-combobox__option-meta",
	}
	out := headless.Combobox(headless.ComboboxProps{
		ID:             cfg.ID,
		Name:           cfg.Name,
		Label:          cfg.Label,
		Placeholder:    cfg.Placeholder,
		Island:         cfg.Island,
		NoScriptAction: cfg.NoScriptAction,
		DebounceMS:     cfg.DebounceMs,
		EmptyText:      cfg.EmptyText,
		Options:        cfg.Options,
		ExtraAttrs:     headless.Safe(cfg.ExtraAttrs),
		Strings:        stringsForReadOnly(ctx),
	}, classes)
	out = headless.Own(out)

	cls := "fui-combobox"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	wrapAttrs := html.Attrs{"class": cls}
	return comboboxStyle.WrapHTML(render.Tag("div", wrapAttrs, out))
}

var comboboxStyle = registry.LazyStyle{Name: "ui-combobox", CSS: comboboxCSS}

func comboboxCSS(theme style.Theme) string {
	return staticCSS("combobox.css") + style.TextControlCSS(`[data-cui-comp="ui-combobox"] .fui-combobox__input`, theme) + staticCSS("combobox_2.css")
}
