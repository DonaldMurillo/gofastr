package ui

import (
	"context"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// NumberInputConfig configures a NumberInput.
type NumberInputConfig struct {
	// Name is the form-field name. Required.
	Name string
	// Label is the accessible label. Required.
	Label string
	// Min and Max bound the value: both zero is unbounded, otherwise Min
	// is a floor even at zero and Max applies only when non-zero.
	Min int
	Max int
	// Step is the buttons' granularity; zero is 1.
	Step     int
	Value    int
	Disabled bool
	Required bool
	Help     string
	Error    string
	ID       string
	Class    string
	// ExtraAttrs lands on the root; keys the component owns are dropped.
	ExtraAttrs html.Attrs
	// Ctx resolves the buttons' labels; nil reads English.
	Ctx context.Context
}

var numberInputClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot: "fui-number-input", headless.PartLabel: "fui-number-input__label",
		headless.PartFieldRow: "fui-number-input__row", headless.PartControl: "fui-number-input__input",
		headless.PartNumberDecrement: "fui-number-input__decrement",
		headless.PartNumberIncrement: "fui-number-input__increment", headless.PartHint: "fui-number-input__help",
		headless.PartError: "fui-number-input__error",
	}
}}

// NumberInput renders a number field with explicit +/- buttons.
func NumberInput(cfg NumberInputConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: NumberInput requires Name")
	}
	if cfg.Label == "" {
		panic("ui: NumberInput requires Label")
	}
	var min, max *int
	if cfg.Min != 0 || cfg.Max != 0 {
		m := cfg.Min
		min = &m
	}
	if cfg.Max != 0 {
		m := cfg.Max
		max = &m
	}

	parts := fieldStateParts(cfg.Error != "", cfg.Disabled, cfg.Class)

	return numberInputStyle.WrapHTML(headless.NumberInput(headless.NumberInputProps{
		Name:     cfg.Name,
		Label:    cfg.Label,
		Value:    strconv.Itoa(cfg.Value),
		Min:      min,
		Max:      max,
		Step:     cfg.Step,
		Required: cfg.Required,
		Disabled: cfg.Disabled,
		Help:     cfg.Help,
		Error:    cfg.Error,
		ID:       cfg.ID,
		ExtraAttrs: headless.Safe(cfg.ExtraAttrs, "class", "id", "role", "aria-label",
			"type", "name", "step", "value", "min", "max", "disabled", "required",
			"aria-invalid", "aria-describedby"),
		Parts:   parts,
		Strings: stringsForReadOnly(cfg.Ctx),
		Ctx:     cfg.Ctx,
	}, numberInputClasses.get()))
}

func modifierClass(name string, on bool) string {
	if !on {
		return ""
	}
	return name
}

func fieldStateParts(hasErr, disabled bool, class string) headless.Parts {
	parts := headless.Parts{}
	if rootClass := strings.TrimSpace(modifierClass("is-error", hasErr) +
		" " + modifierClass("is-disabled", disabled) + " " + class); rootClass != "" {
		parts.Attrs = headless.PartAttrs{headless.PartRoot: {"class": rootClass}}
	}
	return parts
}

var numberInputStyle = registry.LazyStyle{Name: "ui-number-input", CSS: numberInputCSS}

func numberInputCSS(theme style.Theme) string {
	return staticCSS("numberInput.css") + style.TextControlCSS(`[data-cui-comp="ui-number-input"] .fui-number-input__input`, theme) + staticCSS("numberInput_2.css")
}
