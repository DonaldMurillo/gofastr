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

	words := stringsForReadOnly(ctx)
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
	}, withRootClass(passwordClasses.get(), cfg.Class)))
}

var passwordInputStyle = registry.LazyStyle{Name: "ui-password-input", CSS: passwordInputCSS}

func passwordInputCSS(theme style.Theme) string {
	return staticCSS("passwordInput.css") + style.TextControlCSS(".fui-password__input", theme) + staticCSS("passwordInput_2.css")
}
