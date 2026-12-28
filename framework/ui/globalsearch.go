package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// GlobalSearchConfig configures a GlobalSearch.
type GlobalSearchConfig struct {
	// ID is the page-unique input id. Required.
	ID string
	// Name is the input's form name. Required.
	Name string
	// Label is the visually hidden label. Required.
	Label string
	// RPCPath is the search endpoint; it answers with GlobalSearchRows or cfg.Rows. Required.
	RPCPath string
	// SignalName is the signal the listbox HTML is swapped through. Required.
	SignalName string
	// NoScriptAction is the same-origin GET destination without script. Required.
	NoScriptAction string
	// Placeholder defaults to "Search…".
	Placeholder string
	// Shortcut is the chord that focuses the input. Empty is "/"; " " turns it off.
	Shortcut string
	// ShowHint draws the chord chip. Default true when there is a shortcut.
	ShowHint *bool
	// DebounceMs is the input debounce window. Default 200.
	DebounceMs int
	// Sticky pins the bar under the sticky header.
	Sticky bool
	Class  string
	// ExtraAttrs land on the wrapper; class, the data-hui-* wiring and the chords are dropped.
	ExtraAttrs html.Attrs
	// Ctx resolves the default words. Nil uses English.
	Ctx context.Context
}

func validateGlobalSearchConfig(cfg GlobalSearchConfig) {
	if cfg.ID == "" {
		panic("ui: GlobalSearch requires ID")
	}
	if cfg.Name == "" {
		panic("ui: GlobalSearch requires Name")
	}
	if cfg.Label == "" {
		panic("ui: GlobalSearch requires Label")
	}
	if cfg.RPCPath == "" {
		panic("ui: GlobalSearch requires RPCPath")
	}
	if cfg.SignalName == "" {
		panic("ui: GlobalSearch requires SignalName")
	}
}

func globalSearchShortcut(cfg GlobalSearchConfig) (string, bool) {
	shortcut := cfg.Shortcut
	if shortcut == "" {
		shortcut = "/"
	} else if shortcut == " " {
		shortcut = ""
	}
	showHint := shortcut != ""
	if cfg.ShowHint != nil {
		showHint = *cfg.ShowHint
	}
	return shortcut, showHint
}

// GlobalSearch renders the search bar.
func GlobalSearch(cfg GlobalSearchConfig) render.HTML {
	validateGlobalSearchConfig(cfg)
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	placeholder := cfg.Placeholder
	if placeholder == "" {
		placeholder = i18nui.SearchPlaceholder.Text(ctx)
	}
	shortcut, showHint := globalSearchShortcut(cfg)
	debounceMs := cfg.DebounceMs
	if debounceMs == 0 {
		debounceMs = 200
	}

	classes := headless.Classes{
		headless.PartLabel:           "fui-visually-hidden",
		headless.PartComboboxForm:    "fui-global-search__field",
		headless.PartComboboxInput:   "fui-global-search__input",
		headless.PartComboboxListbox: "fui-global-search__listbox",
		headless.PartComboboxOption:  globalSearchRowClasses.get()[headless.PartComboboxOption],
		headless.PartComboboxEmpty:   "fui-global-search__empty",
		headless.PartComboboxStatus:  "fui-visually-hidden",
		headless.PartText:            globalSearchRowClasses.get()[headless.PartText],
		headless.PartComboboxMeta:    globalSearchRowClasses.get()[headless.PartComboboxMeta],
	}

	box := headless.Combobox(headless.ComboboxProps{
		ID:             cfg.ID,
		Name:           cfg.Name,
		Label:          cfg.Label,
		Placeholder:    placeholder,
		Island:         &headless.Island{Endpoint: cfg.RPCPath, Signal: cfg.SignalName},
		NoScriptAction: cfg.NoScriptAction,
		DebounceMS:     debounceMs,
		Strings:        stringsForReadOnly(ctx),
	}, classes)
	box = headless.Own(box)

	cls := "fui-global-search"
	if cfg.Sticky {
		cls += " fui-global-search--sticky"
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	wrapAttrs := headless.Safe(cfg.ExtraAttrs, "class")
	wrapAttrs["class"] = cls
	if shortcut != "" {
		wrapAttrs["data-hui-shortcut-focus"] = shortcut
		wrapAttrs["data-hui-shortcut-target"] = "#" + cfg.ID
	}
	children := []render.HTML{box}
	if showHint && shortcut != "" {
		children = append(children, html.Span(html.TextConfig{
			Class:      "fui-global-search__hint",
			ExtraAttrs: html.Attrs{"aria-hidden": "true", "data-cui-internal": ""},
		}, render.Tag("kbd", map[string]string{"class": "fui-global-search__chord"}, render.Text(shortcut))))
	}
	boxWrapped := html.Div(html.DivConfig{ExtraAttrs: wrapAttrs}, children...)
	return globalSearchStyle.WrapHTML(boxWrapped)
}

var globalSearchRowClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartComboboxOption: "fui-global-search__option",
		headless.PartText:           "fui-global-search__option-label",
		headless.PartComboboxMeta:   "fui-global-search__option-meta",
	}
}}

// GlobalSearchRows renders the suggestion rows a GlobalSearch endpoint
// answers for the search input whose ID is id.
func GlobalSearchRows(id string, opts []ComboboxOption) render.HTML {
	if id == "" {
		panic("ui: GlobalSearchRows requires id")
	}
	return headless.ComboboxRows(id+"-listbox", opts, globalSearchRowClasses.get())
}

// Rows renders the suggestion rows for this search bar's listbox.
func (cfg GlobalSearchConfig) Rows(opts []ComboboxOption) render.HTML {
	return GlobalSearchRows(cfg.ID, opts)
}

var globalSearchStyle = registry.LazyStyle{Name: "ui-global-search", CSS: globalSearchCSS}

func globalSearchCSS(theme style.Theme) string {
	return staticCSS("globalSearch.css") + style.TextControlCSS(`[data-cui-comp="ui-global-search"] .fui-global-search__input`, theme) + staticCSS("globalSearch_2.css")
}
