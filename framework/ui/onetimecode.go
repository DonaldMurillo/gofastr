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
	// Autofocus puts the cursor in the first cell when the page opens, unless the reader is using something.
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
		Strings: stringsForReadOnly(ctx),
	}, withRootClass(oneTimeCodeClasses.get(), cfg.Class)))
}

var oneTimeCodeStyle = registry.LazyStyle{Name: "ui-onetimecode", CSS: oneTimeCodeCSS}

func oneTimeCodeCSS(_ style.Theme) string {
	return staticCSS("oneTimeCode.css") + style.TouchFloor("var(--text-base, 1rem)") + staticCSS("oneTimeCode_2.css") + style.TouchFloor("var(--text-lg, 1.125rem)") + staticCSS("oneTimeCode_3.css")
}
