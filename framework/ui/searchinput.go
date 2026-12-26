package ui

import (
	"context"
	_ "embed"
	"strconv"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/internal/searchfield"
)

//go:embed searchinput.js
var searchInputJS string

var searchInputBehOnce sync.Once

func ensureSearchInputBehavior() {
	searchInputBehOnce.Do(func() {
		registry.RegisterBuiltins(func() {
			_ = registry.RegisterBehavior("searchinput", searchInputJS, registry.Markers(`[data-cui-comp="ui-search-input"]`))
		})
	})
}

// SearchInputConfig configures a SearchInput.
type SearchInputConfig struct {
	// Name is the input's form name. Required.
	Name string
	// ID is the input's id. Required.
	ID string
	// Value prefills the search input's value, e.g. from the URL query.
	Value string
	// Label sets the input's accessible aria-label; empty uses the localized "Search".
	Label string
	// Placeholder defaults to "Search...".
	Placeholder string
	// Action, when set, wraps the field in a <form> inside a <search>
	// landmark. A non-empty Action that the anchor policy refuses panics.
	Action string
	// SubmitLabel puts a submit button with these words beside the field. It needs Action.
	SubmitLabel string
	// Method is "GET" (default) or "POST".
	Method string
	// Autofocus puts the cursor in an empty field when its page opens, unless the reader is using something.
	Autofocus bool
	// Class adds classes to the wrapper.
	Class string
	// ExtraAttrs land on the input; class, id, data-cui-*, type and name are dropped (typed Value and Label win when set).
	ExtraAttrs map[string]string
	// Ctx resolves the default words. Nil uses English.
	Ctx context.Context
}

// SearchInput renders a search field with icon prefix and clear button.
func SearchInput(cfg SearchInputConfig) render.HTML {
	ensureSearchInputBehavior()
	if cfg.Name == "" {
		panic("ui: SearchInput requires Name")
	}
	if cfg.ID == "" {
		panic("ui: SearchInput requires ID")
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	placeholder := cfg.Placeholder
	if placeholder == "" {
		placeholder = i18nui.SearchInputPlaceholder.Text(ctx)
	}
	if cfg.SubmitLabel != "" && cfg.Action == "" {
		panic("ui: SearchInput SubmitLabel requires Action")
	}
	method := cfg.Method
	if method == "" {
		method = "GET"
	}
	if method != "GET" && method != "POST" {
		panic("ui: SearchInput Method must be GET or POST, got " + method)
	}

	cls := "fui-search"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}

	label := cfg.Label
	if label == "" {
		label = i18nui.SearchLabel.Text(ctx)
	}
	field := searchfield.Field{
		Class:       "fui-search__input",
		Label:       label,
		Placeholder: placeholder,
		Name:        cfg.Name,
		ID:          cfg.ID,
		SafeAttrs:   searchInputAttrs(cfg),
	}

	inner := []render.HTML{
		html.Span(html.TextConfig{
			Class:      "fui-search__icon",
			ExtraAttrs: html.Attrs{"aria-hidden": "true"},
		}, Icon("search", IconConfig{Size: "16"})),
		field.Render(),
		render.Tag("button", map[string]string{
			"type":       "button",
			"class":      "fui-search__clear",
			"aria-label": i18nui.SearchClear.Text(ctx),
			"hidden":     "",
		}, Icon("close", IconConfig{Size: "16"})),
	}

	labelAttrs := map[string]string{"class": cls, "for": cfg.ID}
	if cfg.Action != "" {
		labelAttrs["data-cui-internal"] = ""
	}
	labelled := render.Tag("label", labelAttrs, inner...)
	if cfg.Action == "" {
		return searchInputStyle.WrapHTML(labelled)
	}
	return searchInputStyle.WrapHTML(searchInputForm(ctx, cfg, method, labelled))
}

func searchInputForm(ctx context.Context, cfg SearchInputConfig, method string, field render.HTML) render.HTML {
	action := urlsafe.CleanAnchor(cfg.Action)
	if action == "" {
		panic("ui: SearchInput Action " + strconv.Quote(cfg.Action) + " is not a URL the anchor policy allows")
	}
	if cfg.SubmitLabel != "" {
		field += Button(ButtonConfig{Ctx: ctx, Label: cfg.SubmitLabel, Type: "submit", Variant: ButtonSecondary})
	}
	return render.Tag("search", map[string]string{"class": "fui-search__landmark"},
		render.Tag("form", map[string]string{
			"action":            action,
			"method":            method,
			"class":             "fui-search__form",
			"data-cui-internal": "",
		}, field))
}

func searchInputAttrs(cfg SearchInputConfig) html.Attrs {
	drop := []string{"type", "name"}
	if cfg.Label != "" {
		drop = append(drop, "aria-label")
	}
	if cfg.Value != "" {
		drop = append(drop, "value")
	}
	safe := html.SafeExtraAttrs(cfg.ExtraAttrs, drop...)
	if cfg.Value != "" {
		if safe == nil {
			safe = html.Attrs{}
		}
		safe["value"] = cfg.Value
	}
	// On Back the browser would refill the field with the words of the next search; "off" keeps the page's own.
	if _, own := safe["autocomplete"]; cfg.Action != "" && cfg.Method != "POST" && !own {
		if safe == nil {
			safe = html.Attrs{}
		}
		safe["autocomplete"] = "off"
	}
	if cfg.Autofocus {
		if safe == nil {
			safe = html.Attrs{}
		}
		safe["autofocus"] = ""
	}
	return safe
}

var searchInputStyle = lazyStyle{name: "ui-search-input", fn: searchInputCSS}

func searchInputCSS(theme style.Theme) string {
	return staticCSS("searchInput.css") + style.TextControlCSS(".fui-search .fui-search__input", theme) + staticCSS("searchInput_2.css")
}
