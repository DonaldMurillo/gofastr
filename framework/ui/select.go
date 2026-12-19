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
		}, selectClasses))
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
	}, fieldClasses, control))
}

var selectStyle = registry.RegisterStyle("ui-select", selectCSS)

func selectCSS(_ style.Theme) string {
	return `.fui-select__control { position: relative; min-inline-size: 0; }
.fui-select__control::after {
  content: "";
  position: absolute;
  inset-inline-end: calc(var(--spacing-sm, 4px) * 3);
  inset-block: 0;
  margin-block: auto;
  inline-size: var(--ui-select-chevron-size, 12px);
  block-size: var(--ui-select-chevron-size, 12px);
  background: var(--color-text-muted, currentColor);
  -webkit-mask: var(--fui-chevron-down-mask) center / contain no-repeat;
  mask: var(--fui-chevron-down-mask) center / contain no-repeat;
  pointer-events: none;
}
.fui-select__control:has(> .fui-select:disabled)::after { opacity: var(--opacity-disabled, 0.5); }
@media (forced-colors: active) {
  .fui-select__control::after { forced-color-adjust: none; background: CanvasText; }
}
.fui-select {
  font: inherit;
  font-size: var(--text-sm, 0.875rem);
  padding: var(--ui-control-padding-y, 10px) calc(var(--spacing-sm, 4px) * 3);
  border: var(--stroke-thin, 1px) solid var(--ui-control-border, var(--color-text-subtle));
  box-shadow: var(--shadow-xs);
  transition: border-color var(--duration-fast, 150ms);
  /* Same field surface as the text inputs (.fui-input): without an
     explicit background the UA paints its own base colour, which in
     dark schemes is a lighter grey than --color-surface. */
  background-color: var(--color-surface, #FFFFFF);
  border-radius: var(--fui-field-radius);
  color: var(--color-text, #09090B);
  appearance: none;
  -webkit-appearance: none;
  padding-inline-end: calc(var(--spacing-sm, 4px) * 9);
  cursor: pointer;
  min-block-size: var(--fui-density-control-h);
  inline-size: 100%;
}
.fui-select:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
.fui-select:is(:user-invalid, [aria-invalid="true"]) {
  border-color: var(--color-danger, #B91C1C);
  box-shadow: inset 0 0 0 var(--stroke-thin, 1px) var(--color-danger, #B91C1C);
}
.fui-select:disabled {
  opacity: var(--opacity-disabled, 0.5);
  cursor: not-allowed;
}
/* Phones and touch devices keep text-base so iOS does not zoom into the focused control. */
@media (max-width: 767.98px) { .fui-select { font-size: var(--text-base, 1rem); } }
@media (pointer: coarse) { .fui-select { font-size: var(--text-base, 1rem); } }
/* An Action sits after the select on one row; the select takes the
   rest of it. */
.fui-select__row {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm, 4px);
}
.fui-select__row > .fui-select__control { flex: 1; }`
}
