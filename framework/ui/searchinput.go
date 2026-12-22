package ui

import (
	"context"
	_ "embed"
	"strconv"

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

var _ = registry.RegisterBehavior("searchinput", searchInputJS, registry.Markers(`[data-cui-comp="ui-search-input"]`))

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
	// SubmitLabel, when set, puts a submit button with these words beside
	// the field. It needs Action.
	SubmitLabel string
	// Method is "GET" (default) or "POST".
	Method string
	// Autofocus puts the cursor in an empty field when its page opens, after a
	// client navigation too. It takes focus from nothing the reader is using.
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

// searchInputForm is the landmark and form around a field that has an Action.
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
	// Back opens the page of an earlier search, and the browser refills the
	// field with what was typed there last: the words of the next search.
	// autocomplete="off" keeps the page's own.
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

var searchInputStyle = registry.RegisterStyle("ui-search-input", searchInputCSS)

func searchInputCSS(theme style.Theme) string {
	return `.fui-search {
  display: inline-flex;
  /* A size attribute sets the preferred width; the page sets the most. */
  max-inline-size: 100%;
  align-items: stretch;
  border: var(--stroke-thin, 1px) solid var(--ui-control-border, var(--color-text-subtle));
  border-radius: var(--radii-md, 8px);
  background: var(--color-surface, #FFFFFF);
  box-shadow: var(--shadow-xs);
  overflow: clip;
  /* The frame is the control: its height counts the border, so the
     field lines up with the buttons beside it. The input and the clear
     button stretch to fill it. */
  box-sizing: border-box;
  min-block-size: var(--fui-density-control-h, var(--spacing-touch-target, 44px));
}
.fui-search .fui-search__icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding-block: 0;
  padding-inline: calc(var(--spacing-sm, 4px) * 3) var(--spacing-sm, 4px);
  color: var(--color-text-subtle, #71717A);
  user-select: none;
}
.fui-search .fui-search__input {
  flex: 1;
  /* An input's own minimum is about 20 characters: without this a
     narrow field pushes the clear button out of its frame. */
  min-inline-size: 0;
  border: 0;
  background: transparent;
  padding: var(--ui-control-padding-y, 10px) var(--spacing-xs, 2px);
  color: var(--color-text, #09090B);
  /* Remove native search clear button (we provide our own). */
  appearance: none;
  -webkit-appearance: none;
}
.fui-search .fui-search__input::placeholder {
  color: var(--color-text-subtle, #71717A);
}
` + style.TextControlCSS(".fui-search .fui-search__input", theme) + `
.fui-search .fui-search__input::-webkit-search-cancel-button,
.fui-search .fui-search__input::-webkit-search-decoration {
  -webkit-appearance: none;
}
.fui-search .fui-search__input:focus,
.fui-search .fui-search__input:focus-visible {
  /* One ring, drawn on the input itself. The input fills the frame,
     so its outline lands at the frame's inner edge and reads as a
     single ring. The frame's old :focus-within outline showed nothing
     on the focused control itself, which a keyboard user scanning the
     control (and any element-local focus check) reads as no indicator. */
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: calc(-1 * var(--stroke-focus-offset, 2px));
  border-radius: var(--radii-md, 8px);
}
.fui-search .fui-search__clear:focus-visible {
  border-radius: var(--radii-md, 8px);
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: calc(-1 * var(--stroke-focus-offset, 2px));
}
.fui-search .fui-search__clear {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-inline-size: var(--ui-search-clear-min-width, 2rem);
  background: transparent;
  border: 0;
  color: var(--color-text-subtle, #71717A);
  cursor: pointer;
  user-select: none;
  padding: 0 var(--spacing-sm, 4px);
}
.fui-search .fui-search__clear:hover {
  color: var(--color-text, #09090B);
  background: var(--color-surface-soft, #F4F4F5);
}
.fui-search .fui-search__clear[hidden] {
  display: none;
}
/* The <search> landmark is the root and draws nothing of its own: it
   lays out like the form it wraps (an engine that predates the element
   would draw it inline), and the form fills whatever width a parent
   gives the root. */
.fui-search__landmark {
  display: inline-flex;
  max-inline-size: 100%;
}
.fui-search__landmark > .fui-search__form {
  flex: 1 1 auto;
  min-inline-size: 0;
}
.fui-search__form {
  display: inline-flex;
  gap: var(--spacing-sm, 4px);
}
/* When a parent gives the form a width, the label must fill it so the
   input's flex:1 spans the box instead of shrink-wrapping. */
.fui-search__form > .fui-search {
  flex: 1 1 auto;
  min-inline-size: 0;
}`
}
