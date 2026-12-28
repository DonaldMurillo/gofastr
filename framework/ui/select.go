package ui

import (
	"context"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// SelectOption describes a single <option>.
type SelectOption struct {
	Value    string
	Text     string
	Selected bool
	// ExtraAttrs lands on the <option>; value, selected and disabled are dropped.
	ExtraAttrs html.Attrs
}

// SelectConfig configures a Select.
type SelectConfig struct {
	// Ctx carries the render ID scope.
	Ctx context.Context
	// Name is the form-field name. Required.
	Name string
	// Label is the accessible label. Required.
	Label   string
	Options []SelectOption
	// Selected is the chosen value, listed or not; non-empty, it
	// overrides the options' Selected flags.
	Selected string
	// Placeholder adds a disabled first option with an empty value.
	Placeholder string
	Required    bool
	Disabled    bool
	Help        string
	Error       string
	ID          string
	Class       string
	// LabelHidden hides the label from view but not from assistive tech.
	LabelHidden bool
	// Action is the caller's control drawn after the select on its row.
	Action render.HTML
	// ExtraAttrs lands on the <select>; keys the component owns are dropped.
	ExtraAttrs html.Attrs
}

// Select renders a labelled native <select> dropdown.
func Select(cfg SelectConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: Select requires Name")
	}
	if cfg.Label == "" {
		panic("ui: Select requires Label")
	}
	id := scopedControlID(cfg.Ctx, cfg.ID, cfg.Name, "-hint", "-error")
	selected, flagged := cfg.Selected, cfg.Selected != ""
	for _, opt := range cfg.Options {
		if cfg.Selected == "" && opt.Selected {
			selected, flagged = opt.Value, true
		}
	}
	if !flagged && cfg.Placeholder == "" && slices.ContainsFunc(cfg.Options, func(o SelectOption) bool { return o.Value == "" }) {
		selected = cfg.Options[0].Value
	}
	control := func(c headless.FieldControl) render.HTML {
		opts := make([]headless.Option, 0, len(cfg.Options))
		for _, opt := range cfg.Options {
			opts = append(opts, headless.Option{Value: opt.Value, Label: opt.Text, ExtraAttrs: html.SafeExtraAttrs(opt.ExtraAttrs, "value", "selected", "disabled")})
		}
		sel := selectStyle.WrapHTML(headless.Select(headless.SelectProps{
			Name:        cfg.Name,
			DescribedBy: c.DescribedBy,
			Options:     opts,
			Selected:    selected,
			Placeholder: cfg.Placeholder,
			Required:    c.Required,
			Disabled:    cfg.Disabled,
			Invalid:     c.Invalid,
			ID:          c.ID,
			Extra: html.SafeExtraAttrs(cfg.ExtraAttrs,
				"name", "disabled", "required", "aria-invalid", "aria-describedby"),
		}, selectClasses.get()))
		sel = render.Tag("div", map[string]string{"class": "fui-select__control", "data-cui-internal": ""}, sel)
		if cfg.Action == "" {
			return sel
		}
		return render.Tag("div", map[string]string{"class": "fui-select__row"}, sel, cfg.Action)
	}
	return formFieldStyle.WrapHTML(headless.Field(headless.FieldProps{
		Label:    cfg.Label,
		For:      id,
		Hint:     cfg.Help,
		Error:    cfg.Error,
		Required: cfg.Required,
		Parts:    rootClassParts(strings.TrimSpace(modifierClass("fui-field--label-hidden", cfg.LabelHidden) + " " + cfg.Class)),
	}, fieldClasses.get(), control))
}

var selectStyle = registry.LazyStyle{Name: "ui-select", CSS: selectCSS}

func selectCSS(theme style.Theme) string {
	return staticCSS("select.css") + style.TextControlCSS(".fui-select", theme) + staticCSS("select_2.css")
}
