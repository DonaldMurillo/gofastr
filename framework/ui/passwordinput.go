package ui

import (
	"context"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// PasswordInputConfig configures a PasswordInput.
type PasswordInputConfig struct {
	// Name is the form-field name. Required.
	Name string
	// ID is the input's id. Required unless Field carries one.
	ID          string
	Placeholder string
	Required    bool
	// Disabled disables both the password input and its reveal toggle.
	Disabled bool
	// Autocomplete lands on the inner input.
	Autocomplete string
	// MinLength and EnterKeyHint land on the inner input.
	MinLength    int
	EnterKeyHint string
	Class        string
	// ExtraAttrs lands on the shell; keys the component owns are dropped.
	ExtraAttrs map[string]string

	// Ctx resolves the reveal button's words; nil reads English.
	Ctx context.Context

	// Field is an enclosing FormField's wiring; it wins over ID and Required.
	Field headless.FieldControl
}

// PasswordInput renders a password field with a show/hide reveal
// button bound by the headless behaviour module.
func PasswordInput(cfg PasswordInputConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: PasswordInput requires Name")
	}
	id := cfg.ID
	if cfg.Field.ID != "" {
		id = cfg.Field.ID
	}
	if id == "" {
		panic("ui: PasswordInput requires ID (or a Field carrying one)")
	}

	inputExtra := html.Attrs{}
	if cfg.Autocomplete != "" {
		inputExtra["autocomplete"] = cfg.Autocomplete
	}
	if cfg.MinLength > 0 {
		inputExtra["minlength"] = strconv.Itoa(cfg.MinLength)
	}
	if cfg.EnterKeyHint != "" {
		inputExtra["enterkeyhint"] = cfg.EnterKeyHint
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	words := StringsFor(ctx).Resolve()
	return passwordInputStyle.WrapHTML(headless.Password(headless.PasswordProps{
		Name:        cfg.Name,
		Placeholder: cfg.Placeholder,
		Required:    cfg.Required || cfg.Field.Required,
		Disabled:    cfg.Disabled,
		Invalid:     cfg.Field.Invalid,
		ID:          id,
		DescribedBy: cfg.Field.DescribedBy,
		Extra:       inputExtra,
		Parts: headless.Parts{Attrs: headless.PartAttrs{
			headless.PartAffixButton: html.Attrs{"data-label": words.RevealShow},
			headless.PartRoot: html.SafeExtraAttrs(cfg.ExtraAttrs,
				"type", "name", "placeholder", "required", "disabled", "autocomplete",
				"minlength", "enterkeyhint", "spellcheck", "autocapitalize",
				"aria-invalid", "aria-describedby"),
		}},
		Strings: words,
	}, withRootClass(passwordClasses, cfg.Class)))
}

var passwordInputStyle = registry.RegisterStyle("ui-password-input", passwordInputCSS)

func passwordInputCSS(_ style.Theme) string {
	return `.fui-password {
  display: flex;
  align-items: stretch;
  border: var(--stroke-thin, 1px) solid var(--ui-control-border, var(--color-text-subtle));
  border-radius: var(--fui-field-radius);
  background: var(--color-surface, #FFFFFF);
  box-shadow: var(--shadow-xs);
  overflow: clip;
}
/* The shell is the control: typing in the input rings the whole field. */
.fui-password:has(.fui-password__input:focus-visible) {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
.fui-password__input {
  flex: 1;
  border: 0;
  background: transparent;
  color: var(--color-text, #09090B);
  font: inherit;
  font-size: var(--text-sm, 0.875rem);
  padding: var(--ui-control-padding-y, 10px) calc(var(--spacing-sm, 4px) * 3);
  min-block-size: var(--fui-density-control-h);
  min-inline-size: 0;
}
.fui-password__input::placeholder { color: var(--color-text-subtle); }
.fui-password__input:focus-visible {
  outline: none;
}
/* Phones and touch devices keep text-base so iOS does not zoom into the focused control. */
@media (max-width: 767.98px) { .fui-password__input { font-size: var(--text-base, 1rem); } }
@media (pointer: coarse) { .fui-password__input { font-size: var(--text-base, 1rem); } }
/* A ghost button inset in the field, not a gray slab bolted on. */
.fui-password__reveal {
  display: inline-grid;
  place-content: center;
  justify-items: center;
  max-inline-size: 50%;
  overflow-wrap: anywhere;
  align-self: center;
  margin-inline-end: var(--spacing-sm, 4px);
  min-block-size: calc(var(--fui-density-control-h) - 2 * var(--spacing-sm, 4px));
  min-inline-size: max(var(--spacing-touch-target, 44px), var(--ui-password-reveal-min-width, 3.75rem));
  padding-inline: var(--spacing-md, 8px);
  background: transparent;
  border: 0;
  border-radius: var(--radii-sm, 6px);
  font: inherit;
  font-size: var(--text-sm, 0.875rem);
  font-weight: var(--font-weight-medium);
  color: var(--color-text-muted, #52525B);
  cursor: pointer;
  user-select: none;
}
/* One column reserves the wider translation in both states. */
.fui-password__reveal::before { content: attr(data-label); }
.fui-password__reveal::after { content: attr(data-hui-reveal-hide); }
.fui-password__reveal::before,
.fui-password__reveal::after {
  visibility: hidden;
  block-size: 0;
  overflow: clip;
}
.fui-password__reveal:hover {
  background: var(--color-surface-soft, #F4F4F5);
  color: var(--color-text, #09090B);
}
.fui-password__reveal:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: 0;
}
.fui-password__reveal:disabled {
  opacity: var(--opacity-muted, 0.6);
  cursor: not-allowed;
}
.fui-password:has(> .fui-password__input:disabled) {
  background: var(--color-surface-soft, #F4F4F5);
}
.fui-password__input:disabled {
  color: var(--color-text-muted, #52525B);
  opacity: var(--opacity-muted, 0.6);
  cursor: not-allowed;
}
/* The invalid state arrives as data-invalid on the shell when the page
   renders with the error, or as aria-invalid on the input when the
   form-errors runtime places a server's refusal after a submit. The
   input has no border of its own to colour, so either marks the shell. */
.fui-password[data-invalid],
.fui-password:has(> .fui-password__input:is(:user-invalid, [aria-invalid="true"])) {
  border-color: var(--color-danger, #B91C1C);
  box-shadow: inset 0 0 0 var(--stroke-thin, 1px) var(--color-danger, #B91C1C);
}`
}
