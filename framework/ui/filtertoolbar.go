package ui

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/internal/idslug"
)

// FacetKind selects how a facet renders its options.
type FacetKind string

const (
	// FacetSelect renders a labelled native <select> (the default).
	FacetSelect FacetKind = ""
	// FacetPills renders a wrapping radio-pill group.
	FacetPills FacetKind = "pills"
)

// FacetOption is one choice within a facet.
type FacetOption struct {
	// Label is the visible option text. Required.
	Label string
	// Value is the submitted value; "" is the "all" choice.
	Value string
}

// Facet is one filter dimension: a labelled group of exclusive options.
type Facet struct {
	// Name is the field name and URL query key. Required.
	Name string
	// Label is the group's accessible name. Required.
	Label string
	// Options are the choices. Required.
	Options []FacetOption
	// Value is the active Option.Value; one no option lists draws as
	// its own choice.
	Value string
	Kind  FacetKind
	// AllLabel names the prepended "all" choice; ignored when an
	// Option has Value "".
	AllLabel string
}

// SortOption is one choice in the sort control.
type SortOption struct {
	// Label is the visible text. Required.
	Label string
	// Value is the submitted sort key. Required.
	Value string
}

// FilterSearch configures the toolbar's optional search field.
type FilterSearch struct {
	// Name is the field name and URL query key. Required.
	Name        string
	Value       string
	Placeholder string
	Label       string
	// Shortcut is a chord ("/") that focuses the search from outside a
	// text field.
	Shortcut string
}

// HiddenField is request state the toolbar form carries through a submit.
type HiddenField struct {
	// Name is the query key. Required; it panics when it names one of
	// the form's own controls.
	Name  string
	Value string
}

// FilterToolbarConfig configures a FilterToolbar.
type FilterToolbarConfig struct {
	// Action is the list route the form GETs. Required; one the anchor
	// policy refuses panics.
	Action string
	// ClientNavigation submits through the client navigator; leave it
	// false when a kept layout renders filter-dependent content.
	ClientNavigation bool
	Facets           []Facet
	Search           *FilterSearch
	Hidden           []HiddenField
	Sort             []SortOption
	// SortName defaults to "sort".
	SortName   string
	SortValue  string
	SortLabel  string
	ApplyLabel string
	ResetLabel string
	HideReset  bool
	// Compact keeps search and actions on one row in a narrow list, while
	// keeping a 10rem floor on the search input so trailing Tools wrap cleanly.
	Compact bool
	// Dropdown moves the facets, sort, Extra and Apply/Reset into a
	// Filters dropdown whose badge counts the facets set plus Applied.
	// Set Dropdown: true (with Compact: true when Search is present)
	// whenever a list has 2 or more facets or a sort control so mobile
	// viewports do not stack a tall vertical tower of filter controls
	// above the data.
	Dropdown bool
	// Extra are more controls of the form, drawn after the facets.
	Extra []render.HTML
	// Applied counts the filters Extra holds. Must not be negative.
	Applied int
	// Tools are drawn at the row's end inside the form; one holding a
	// <form> panics.
	Tools []render.HTML
	// Label is the search landmark's name. Default "Filters".
	Label string
	// Ctx resolves the toolbar's strings; nil uses English.
	Ctx   context.Context
	ID    string
	Class string
	// ExtraAttrs land on the <form>; class, id, data-cui-*, method,
	// action, role and aria-label are the component's.
	ExtraAttrs html.Attrs
}

// FilterToolbar renders a list screen's filter and sort controls as one
// GET form to Action, with Apply and a Reset link to the bare Action.
func FilterToolbar(cfg FilterToolbarConfig) render.HTML {
	if cfg.Compact {
		cfg.Class = cls(cfg.Class, "fui-filter-toolbar--compact")
	}
	if cfg.Dropdown {
		cfg.Class = cls(cfg.Class, "fui-filter-toolbar--dropdown")
	}
	ctx, action := validateFilterToolbar(&cfg)

	label := cfg.Label
	if label == "" {
		label = i18nui.FilterToolbarLabel.Text(ctx)
	}

	controls, search, applied := renderFilterToolbarControls(ctx, cfg)
	actions := renderFilterToolbarActions(ctx, cfg, action)
	hidden := renderFilterToolbarHidden(cfg)
	row := assembleFilterToolbarRow(ctx, cfg, label, applied, hidden, controls, search, actions)

	formAttrs := html.Attrs{
		"class":      cls("fui-filter-toolbar", cfg.Class),
		"method":     "GET",
		"action":     action,
		"role":       "search",
		"aria-label": label,
	}
	if cfg.ClientNavigation {
		formAttrs["data-cui-spa"] = ""
	}
	if cfg.ID != "" {
		formAttrs["id"] = cfg.ID
	}
	maps.Copy(formAttrs, html.SafeExtraAttrs(cfg.ExtraAttrs, "action", "method", "role", "aria-label"))
	formAttrs["action"] = action

	return filterToolbarStyle.WrapHTML(render.Tag("form", flattenAttrs(formAttrs), row...))
}

func validateFilterToolbar(cfg *FilterToolbarConfig) (context.Context, string) {
	if cfg.Action == "" {
		panic("ui: FilterToolbar requires Action")
	}
	action := urlsafe.CleanAnchor(cfg.Action)
	if action == "" {
		panic("ui: FilterToolbar Action " + strconv.Quote(cfg.Action) + " is not a URL the anchor policy allows")
	}
	if len(cfg.Facets) == 0 && cfg.Search == nil && len(cfg.Sort) == 0 && len(cfg.Extra) == 0 {
		panic("ui: FilterToolbar requires at least one of Facets, Search, Sort or Extra")
	}
	for _, t := range cfg.Tools {
		if strings.Contains(strings.ToLower(string(t)), "<form") {
			panic("ui: FilterToolbar Tools must not hold a <form>: they render inside the toolbar's form, and a nested form is dropped")
		}
	}
	if cfg.Applied < 0 {
		panic("ui: FilterToolbar Applied must not be negative")
	}
	if cfg.SortName == "" {
		cfg.SortName = "sort"
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.ID != "" {
		ctx = render.WithIDNamespace(ctx, cfg.ID)
	}
	return ctx, action
}

func renderFilterToolbarControls(ctx context.Context, cfg FilterToolbarConfig) ([]render.HTML, render.HTML, int) {
	controls := make([]render.HTML, 0, len(cfg.Facets)+len(cfg.Extra)+3)
	applied := cfg.Applied

	for _, f := range cfg.Facets {
		controls = append(controls, renderFilterToolbarFacet(ctx, f))
		if f.Value != "" {
			applied++
		}
	}

	var search render.HTML
	if cfg.Search != nil {
		if cfg.Search.Name == "" {
			panic("ui: FilterToolbar Search requires Name")
		}
		search = renderSearchFacet(ctx, *cfg.Search)
		if !cfg.Dropdown {
			controls = append(controls, search)
		}
	}

	if len(cfg.Sort) > 0 {
		controls = append(controls, renderSortFacet(ctx, cfg))
	}
	for _, x := range cfg.Extra {
		controls = append(controls, html.Div(html.DivConfig{Class: "fui-filter-toolbar__facet"}, x))
	}
	return controls, search, applied
}

func renderFilterToolbarFacet(ctx context.Context, f Facet) render.HTML {
	if f.Name == "" {
		panic("ui: FilterToolbar Facet requires Name")
	}
	if f.Label == "" {
		panic("ui: FilterToolbar Facet requires Label")
	}
	if len(f.Options) == 0 {
		panic("ui: FilterToolbar Facet requires at least one Option")
	}
	if f.Kind == FacetPills {
		return renderPillFacet(ctx, f)
	}
	return renderSelectFacet(ctx, f)
}

func renderFilterToolbarActions(ctx context.Context, cfg FilterToolbarConfig, action string) render.HTML {
	applyLabel := cfg.ApplyLabel
	if applyLabel == "" {
		applyLabel = i18nui.FilterApply.Text(ctx)
	}
	actionsKids := []render.HTML{
		Button(ButtonConfig{
			Ctx:     ctx,
			Label:   applyLabel,
			Variant: ButtonPrimary,
			Type:    "submit",
			Class:   "fui-filter-toolbar__apply",
		}),
	}
	if !cfg.HideReset {
		resetLabel := cfg.ResetLabel
		if resetLabel == "" {
			resetLabel = i18nui.FilterReset.Text(ctx)
		}
		var resetAttrs html.Attrs
		if !cfg.ClientNavigation {
			resetAttrs = html.Attrs{"data-cui-nav": "off"}
		}
		actionsKids = append(actionsKids, LinkButton(LinkButtonConfig{
			Label:      resetLabel,
			Href:       action,
			Variant:    ButtonGhost,
			Class:      "fui-filter-toolbar__reset",
			ExtraAttrs: resetAttrs,
		}))
	}
	return html.Div(html.DivConfig{
		Class:      "fui-filter-toolbar__actions",
		ExtraAttrs: html.Attrs{"data-cui-internal": ""},
	}, actionsKids...)
}

func renderFilterToolbarHidden(cfg FilterToolbarConfig) []render.HTML {
	owned := map[string]bool{}
	if cfg.Search != nil {
		owned[cfg.Search.Name] = true
	}
	if len(cfg.Sort) > 0 {
		owned[cfg.SortName] = true
	}
	for _, f := range cfg.Facets {
		owned[f.Name] = true
	}
	var hidden []render.HTML
	for _, h := range cfg.Hidden {
		if h.Name == "" {
			panic("ui: FilterToolbar HiddenField requires Name")
		}
		if owned[h.Name] {
			panic("ui: FilterToolbar Hidden name " + h.Name + " collides with one of the form's controls; the control owns the key")
		}
		hidden = append(hidden, html.Input(html.InputConfig{Type: "hidden", Name: h.Name, Value: h.Value, ExtraAttrs: html.Attrs{"data-cui-internal": ""}}))
	}
	return hidden
}

func assembleFilterToolbarRow(
	ctx context.Context,
	cfg FilterToolbarConfig,
	label string,
	applied int,
	hidden, controls []render.HTML,
	search, actions render.HTML,
) []render.HTML {
	var row []render.HTML
	if cfg.Dropdown {
		row = append(hidden, search)
		if len(controls) > 0 {
			id := ""
			if cfg.ID != "" {
				id = cfg.ID + "-filters"
			}
			row = append(row, Dropdown(DropdownConfig{
				Label: label,
				Icon:  "filter",
				Count: applied,
				Ctx:   ctx,
				ID:    id,
				Class: "fui-filter-toolbar__filters",
				Content: html.Div(html.DivConfig{
					Class:      "fui-filter-toolbar__panel",
					ExtraAttrs: html.Attrs{"data-cui-internal": ""},
				}, append(controls, actions)...),
			}))
		}
	} else {
		row = append(hidden, controls...)
		row = append(row, actions)
	}
	if len(cfg.Tools) > 0 {
		row = append(row, html.Div(html.DivConfig{Class: "fui-filter-toolbar__tools"}, cfg.Tools...))
	}
	return row
}

func renderSelectFacet(ctx context.Context, f Facet) render.HTML {
	opts := make([]SelectOption, 0, len(f.Options)+1)
	if !hasEmptyValue(f.Options) {
		allLabel := f.AllLabel
		if allLabel == "" {
			allLabel = i18nui.FilterAll.Text(ctx, map[string]any{"label": f.Label})
		}
		opts = append(opts, SelectOption{Value: "", Text: allLabel, Selected: f.Value == ""})
	}
	for _, o := range facetOptions(f) {
		opts = append(opts, SelectOption{Value: o.Value, Text: o.Label, Selected: o.Value == f.Value})
	}
	return html.Div(html.DivConfig{Class: "fui-filter-toolbar__facet", ExtraAttrs: html.Attrs{"data-cui-internal": ""}},
		Select(SelectConfig{Ctx: ctx, Name: f.Name, Label: f.Label, Options: opts}))
}

func facetOptions(f Facet) []FacetOption {
	if f.Value == "" || slices.ContainsFunc(f.Options, func(o FacetOption) bool { return o.Value == f.Value }) {
		return f.Options
	}
	return append(slices.Clip(f.Options), FacetOption{Label: f.Value, Value: f.Value})
}

func renderSortFacet(ctx context.Context, cfg FilterToolbarConfig) render.HTML {
	name := cfg.SortName
	sortLabel := cfg.SortLabel
	if sortLabel == "" {
		sortLabel = i18nui.FilterSortBy.Text(ctx)
	}
	opts := make([]SelectOption, 0, len(cfg.Sort))
	for _, o := range cfg.Sort {
		if o.Label == "" || o.Value == "" {
			panic("ui: FilterToolbar SortOption requires Label and Value")
		}
		opts = append(opts, SelectOption{Value: o.Value, Text: o.Label, Selected: o.Value == cfg.SortValue})
	}
	if cfg.SortValue != "" && !slices.ContainsFunc(cfg.Sort, func(o SortOption) bool { return o.Value == cfg.SortValue }) {
		opts = append(opts, SelectOption{Value: cfg.SortValue, Text: cfg.SortValue, Selected: true})
	}
	return html.Div(html.DivConfig{Class: "fui-filter-toolbar__facet fui-filter-toolbar__sort",
		ExtraAttrs: html.Attrs{"data-cui-internal": ""}},
		Select(SelectConfig{Ctx: ctx, Name: name, Label: sortLabel, Options: opts}))
}

func renderSearchFacet(ctx context.Context, s FilterSearch) render.HTML {
	placeholder := s.Placeholder
	if placeholder == "" {
		placeholder = i18nui.SearchPlaceholder.Text(ctx)
	}
	id := render.UniqueID(ctx, "filter-search-"+idslug.Make(s.Name))
	wrap := html.Attrs{"data-cui-internal": ""}
	kids := []render.HTML{SearchInput(SearchInputConfig{
		Ctx:         ctx,
		Name:        s.Name,
		ID:          id,
		Value:       s.Value,
		Label:       s.Label,
		Placeholder: placeholder,
	})}
	if s.Shortcut != "" {
		wrap["data-hui-shortcut-focus"] = s.Shortcut
		wrap["data-hui-shortcut-target"] = "#" + id
		kids = append(kids, ShortcutHint(ShortcutHintConfig{Chord: s.Shortcut, Class: "fui-filter-toolbar__search-key", Ctx: ctx}))
	}
	return html.Div(html.DivConfig{Class: "fui-filter-toolbar__facet fui-filter-toolbar__search",
		ExtraAttrs: wrap}, kids...)
}

func renderPillFacet(ctx context.Context, f Facet) render.HTML {
	pills := make([]render.HTML, 0, len(f.Options)+1)
	seen := map[string]int{}
	pillID := func(o FacetOption) string {
		id := "filter-" + idslug.Make(f.Name) + "-" + idslug.Make(o.Value+"-"+o.Label)
		seen[id]++
		if n := seen[id]; n > 1 {
			id += "-" + strconv.Itoa(n)
		}
		return render.UniqueID(ctx, id)
	}
	if !hasEmptyValue(f.Options) {
		allLabel := f.AllLabel
		if allLabel == "" {
			allLabel = i18nui.FilterAllPlain.Text(ctx)
		}
		all := FacetOption{Label: allLabel, Value: ""}
		pills = append(pills, pill(f.Name, all, f.Value == "", pillID(all)))
	}
	for _, o := range facetOptions(f) {
		if o.Label == "" {
			panic("ui: FilterToolbar FacetOption requires Label")
		}
		pills = append(pills, pill(f.Name, o, o.Value == f.Value, pillID(o)))
	}
	legend := render.Tag("legend", map[string]string{"class": "fui-filter-toolbar__legend"}, render.Text(f.Label))
	group := render.Tag("div", map[string]string{"class": "fui-filter-toolbar__pill-group"}, pills...)
	return render.Tag("fieldset",
		map[string]string{"class": "fui-filter-toolbar__facet fui-filter-toolbar__pills"},
		legend, group)
}

func pill(name string, o FacetOption, checked bool, id string) render.HTML {
	inputAttrs := map[string]string{
		"type":  "radio",
		"name":  name,
		"value": o.Value,
		"class": "fui-filter-toolbar__pill-input",
		"id":    id,
	}
	if checked {
		inputAttrs["checked"] = ""
	}
	return render.Tag("label", map[string]string{"class": "fui-filter-toolbar__pill"},
		render.Tag("input", inputAttrs),
		html.Span(html.TextConfig{Class: "fui-filter-toolbar__pill-text"}, render.Text(o.Label)),
	)
}

func hasEmptyValue(opts []FacetOption) bool {
	for _, o := range opts {
		if o.Value == "" {
			return true
		}
	}
	return false
}

func cls(base, extra string) string {
	if extra == "" {
		return base
	}
	return base + " " + extra
}

var filterToolbarStyle = registry.LazyStyle{Name: "ui-filter-toolbar", CSS: filterToolbarCSS}

func filterToolbarCSS(_ style.Theme) string {
	return staticCSS("filterToolbar.css")
}
