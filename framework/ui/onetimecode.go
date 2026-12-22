package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// OneTimeCodeConfig configures a OneTimeCode control.
type OneTimeCodeConfig struct {
	// Field is the wiring the enclosing FormField handed its builder:
	// the id its label points at, the description and the invalid
	// state. Required, as for Control.
	Field headless.FieldControl
	// Name is the form-field name. Default "code", the field
	// battery/auth's /2fa/challenge reads.
	Name string
	// Digits is how many digits the code has. Default 6, an
	// authenticator app's TOTP code.
	Digits int
	// GroupSize inserts a visual dash separator after every GroupSize
	// digit cells (for example 3 for "123 – 456" or 4 for "1234 – 5678").
	// Zero renders a flat row of cells.
	GroupSize int
	// Value is an optional initial code value (digits only are kept).
	Value string
	// EnterKeyHint labels the on-screen keyboard's enter key.
	// Default "done".
	EnterKeyHint string
	// Placeholder hints the expected digit format, e.g. "000000".
	Placeholder string
	// Disabled renders the code input disabled.
	Disabled bool
	// Autofocus puts the cursor in the first cell when the page opens, after a
	// client navigation too. It takes focus from nothing the reader is using.
	Autofocus bool
	// Class appends an extra class to the root wrapper.
	Class string
	// Ctx resolves the digit cell labels; nil reads English.
	Ctx context.Context
	// ExtraAttrs forwards additional attributes (data-* test hooks) to
	// the canonical input, under headless.Safe's rules; the code
	// attributes above are the component's own and win.
	ExtraAttrs html.Attrs
}

// OneTimeCode renders a segmented one-time code control (separate,
// tabbable, pasteable per-digit cells) backed by a canonical text input
// carrying autocomplete="one-time-code", inputmode="numeric", a
// digits-only pattern with matching minlength and maxlength, and no
// spell check or auto-capitalisation. With JavaScript enabled, the
// headless-otp behavior syncs typing, paste, SMS autofill, and keyboard
// navigation across cells into the single submitted field value; without
// JavaScript, the canonical text input submits the code directly.
//
// Build it inside a FormField, whose label names it:
//
//	ui.FormField(ui.FormFieldConfig{Label: i18nui.AuthOneTimeCode.Text(ctx), For: "otp", Required: true,
//	    Input: func(c headless.FieldControl) render.HTML {
//	        return ui.OneTimeCode(ui.OneTimeCodeConfig{Field: c, GroupSize: 3})
//	    }})
//
// The type stays text, not number: a code keeps its leading zeros and
// gets no spinner.
func OneTimeCode(cfg OneTimeCodeConfig) render.HTML {
	if cfg.Field.ID == "" {
		panic("ui: OneTimeCode requires Field.ID")
	}
	name := cfg.Name
	if name == "" {
		name = "code"
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return oneTimeCodeStyle.WrapHTML(headless.OneTimeCode(headless.OneTimeCodeProps{
		Name:         name,
		Digits:       cfg.Digits,
		GroupSize:    cfg.GroupSize,
		Value:        cfg.Value,
		Placeholder:  cfg.Placeholder,
		EnterKeyHint: cfg.EnterKeyHint,
		Required:     cfg.Field.Required,
		Disabled:     cfg.Disabled,
		Autofocus:    cfg.Autofocus,
		Invalid:      cfg.Field.Invalid,
		ID:           cfg.Field.ID,
		DescribedBy:  cfg.Field.DescribedBy,
		Extra: html.SafeExtraAttrs(cfg.ExtraAttrs,
			"type", "name", "value", "autocomplete", "inputmode", "pattern",
			"minlength", "maxlength", "spellcheck", "autocapitalize", "enterkeyhint",
			"required", "disabled", "aria-invalid", "aria-describedby", "placeholder"),
		Strings: StringsFor(ctx),
	}, withRootClass(oneTimeCodeClasses, cfg.Class)))
}

var oneTimeCodeStyle = registry.RegisterStyle("ui-onetimecode", oneTimeCodeCSS)

func oneTimeCodeCSS(_ style.Theme) string {
	return `.fui-otp {
  position: relative;
  display: inline-flex;
  flex-direction: column;
  max-inline-size: 100%;
}
.fui-otp__input {
  direction: ltr;
  width: 100%;
  box-sizing: border-box;
  min-block-size: var(--fui-density-control-h);
  padding: var(--ui-control-padding-y, 10px) calc(var(--spacing-sm, 4px) * 3);
  border: var(--stroke-thin, 1px) solid var(--ui-control-border, var(--color-text-subtle));
  border-radius: var(--fui-field-radius);
  background: var(--color-surface);
  color: var(--color-text);
  box-shadow: var(--shadow-xs);
  font-family: var(--font-mono, ui-monospace, monospace);
  font-variant-numeric: tabular-nums;
  font-size: ` + style.TouchFloor("var(--text-base, 1rem)") + `;
  letter-spacing: var(--tracking-wider, 0.08em);
  transition: border-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease);
}
.fui-otp__input::placeholder { color: var(--color-text-subtle); }
.fui-otp__input:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
.fui-otp__input:is(:user-invalid, [aria-invalid="true"]) {
  border-color: var(--color-danger, #B91C1C);
  box-shadow: inset 0 0 0 var(--stroke-thin, 1px) var(--color-danger, #B91C1C);
}
.fui-otp__input:disabled {
  background: var(--color-surface-soft, #F4F4F5);
  color: var(--color-text-muted, #52525B);
  opacity: var(--opacity-muted, 0.6);
  cursor: not-allowed;
}
.fui-otp__cells {
  direction: ltr;
  display: none;
  align-items: center;
  gap: var(--spacing-sm, 4px);
  max-inline-size: 100%;
}
.fui-otp[data-hui-otp-ready] .fui-otp__cells {
  display: inline-flex;
}
.fui-otp[data-hui-otp-ready] .fui-otp__input {
  position: absolute;
  inset-block-start: 0;
  inset-inline-start: 0;
  inline-size: 1px;
  block-size: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip-path: inset(50%);
  white-space: nowrap;
  border: 0;
  opacity: 0;
  pointer-events: none;
}
.fui-otp__cell {
  /* The cells narrow together, so a code never breaks over two lines. */
  flex: 0 1 var(--fui-density-control-h);
  inline-size: var(--fui-density-control-h);
  min-inline-size: 0;
  block-size: var(--fui-density-control-h);
  box-sizing: border-box;
  padding: 0;
  text-align: center;
  border: var(--stroke-thin, 1px) solid var(--ui-control-border, var(--color-text-subtle));
  border-radius: var(--fui-field-radius);
  background: var(--color-surface);
  color: var(--color-text);
  box-shadow: var(--shadow-xs);
  font-family: var(--font-mono, ui-monospace, monospace);
  font-variant-numeric: tabular-nums;
  font-size: ` + style.TouchFloor("var(--text-lg, 1.125rem)") + `;
  font-weight: var(--font-weight-semibold, 600);
  caret-color: var(--color-primary);
  transition: border-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), box-shadow var(--duration-fast, 150ms) var(--easing-ease-in-out, ease);
}
.fui-otp__cell::placeholder {
  color: var(--color-text-subtle);
  font-weight: var(--font-weight-normal, 400);
}
.fui-otp__cell:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
  border-color: var(--color-text-subtle);
}
.fui-otp__cell:is(:user-invalid, [aria-invalid="true"]) {
  border-color: var(--color-danger, #B91C1C);
  box-shadow: inset 0 0 0 var(--stroke-thin, 1px) var(--color-danger, #B91C1C);
}
.fui-otp__cell:disabled {
  background: var(--color-surface-soft, #F4F4F5);
  color: var(--color-text-muted, #52525B);
  opacity: var(--opacity-muted, 0.6);
  cursor: not-allowed;
}
.fui-otp__sep {
  color: var(--color-text-muted);
  font-weight: var(--font-weight-semibold, 600);
  user-select: none;
  padding-inline: var(--spacing-xs, 2px);
}
@media (forced-colors: active) {
  .fui-otp__cell,
  .fui-otp__input {
    border-color: ButtonText;
  }
  .fui-otp__cell:focus-visible,
  .fui-otp__input:focus-visible {
    outline-color: Highlight;
    border-color: Highlight;
  }
  .fui-otp__cell:disabled,
  .fui-otp__input:disabled {
    border-color: GrayText;
    color: GrayText;
  }
}`
}
