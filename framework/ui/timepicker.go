package ui

import (
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// TimePickerConfig configures a TimePicker.
type TimePickerConfig struct {
	// Name and Label are required.
	Name  string
	Label string
	// Value, Min and Max are HH:MM (24-hour); empty leaves them unset.
	Value    string
	Min      string
	Max      string
	Step     int // step in seconds (default = 60). 1 → seconds visible.
	Required bool
	Disabled bool
	Help     string
	// Error shows below Help (which stays visible), marks the input
	// invalid, and leads its aria-describedby: "<id>-error <id>-hint".
	Error string
	ID    string
	Class string

	// ExtraAttrs forwards attributes to the field's root; keys the
	// component owns are dropped.
	ExtraAttrs html.Attrs
}

var timePickerClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:  "fui-time-picker",
		headless.PartLabel: "fui-time-picker__label",
		headless.PartHint:  "fui-time-picker__help",
		headless.PartError: "fui-time-picker__error",
	}
}}

var timePickerInputClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot: "fui-time-picker__input",
	}
}}

// TimePicker renders a styled native time input with a label.
func TimePicker(cfg TimePickerConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: TimePicker requires Name")
	}
	if cfg.Label == "" {
		panic("ui: TimePicker requires Label")
	}
	id := cfg.ID
	if id == "" {
		id = cfg.Name
	}
	parts := headless.Parts{}
	if rootClass := strings.TrimSpace(modifierClass("is-error", cfg.Error != "") +
		" " + modifierClass("is-disabled", cfg.Disabled) + " " + cfg.Class); rootClass != "" {
		parts.Attrs = headless.PartAttrs{headless.PartRoot: {"class": strings.TrimSpace(rootClass)}}
	}

	owned := html.Attrs{}
	if cfg.Min != "" {
		owned["min"] = cfg.Min
	}
	if cfg.Max != "" {
		owned["max"] = cfg.Max
	}
	if cfg.Step > 0 {
		owned["step"] = strconv.Itoa(cfg.Step)
	}

	return timePickerStyle.WrapHTML(headless.Field(headless.FieldProps{
		Label:      cfg.Label,
		For:        id,
		Hint:       cfg.Help,
		Error:      cfg.Error,
		Required:   cfg.Required,
		Parts:      parts,
		ExtraAttrs: headless.Safe(cfg.ExtraAttrs, "class", "id"),
	}, timePickerClasses.get(), func(c headless.FieldControl) render.HTML {
		return headless.Own(headless.Input(headless.InputProps{
			Type:        "time",
			Name:        cfg.Name,
			ID:          c.ID,
			Value:       cfg.Value,
			Required:    c.Required,
			Disabled:    cfg.Disabled,
			Invalid:     c.Invalid,
			DescribedBy: c.DescribedBy,
			AriaLabel:   cfg.Label,
			Owned:       owned,
		}, timePickerInputClasses.get()))
	}))
}

var timePickerStyle = registry.LazyStyle{Name: "ui-time-picker", CSS: timePickerCSS}

func timePickerCSS(theme style.Theme) string {
	return staticCSS("timePicker.css") + style.TextControlCSS(`[data-cui-comp="ui-time-picker"] .fui-time-picker__input`, theme) + staticCSS("timePicker_2.css")
}
