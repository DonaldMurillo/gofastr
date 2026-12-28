package ui

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// RangeSliderConfig configures a RangeSlider.
type RangeSliderConfig struct {
	// Ctx resolves the thumbs' names. Nil means English.
	Ctx context.Context

	// Name is required; the thumbs submit Name+"-min" and Name+"-max".
	Name string
	// Label names the group and each thumb. Required.
	Label string
	// Min and Max default to 0 and 100, Step to 1.
	Min  int
	Max  int
	Step int
	// ValueLow and ValueHigh are the initial values; nil sits on Min or
	// Max, and a set value is clamped and ordered.
	ValueLow  *int
	ValueHigh *int
	// ShowValue renders the live "lo to hi" sentence beside the label.
	ShowValue bool
	Disabled  bool
	ID        string
	Class     string
	// ExtraAttrs forwards attributes to the root; keys the component
	// owns are dropped.
	ExtraAttrs html.Attrs
}

var rangeSliderClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:        "fui-range-slider",
		headless.PartLabel:       "fui-range-slider__label",
		headless.PartRangeLow:    "fui-range-slider__input",
		headless.PartRangeHigh:   "fui-range-slider__input",
		headless.PartRangeOutput: "fui-range-slider__value",
		headless.PartRangeTrack:  "fui-range-slider__track",
	}
}}

// RangeSlider renders a dual-thumb range input.
func RangeSlider(cfg RangeSliderConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: RangeSlider requires Name")
	}
	if cfg.Label == "" {
		panic("ui: RangeSlider requires Label")
	}
	parts := headless.Parts{}
	if rootClass := strings.TrimSpace(modifierClass("is-disabled", cfg.Disabled) +
		" " + cfg.Class); rootClass != "" {
		parts.Attrs = headless.PartAttrs{headless.PartRoot: {"class": strings.TrimSpace(rootClass)}}
	}
	return rangeSliderStyle.WrapHTML(headless.RangeSlider(headless.RangeSliderProps{
		Name:       cfg.Name,
		Label:      cfg.Label,
		Min:        cfg.Min,
		Max:        cfg.Max,
		Step:       cfg.Step,
		ValueLow:   cfg.ValueLow,
		ValueHigh:  cfg.ValueHigh,
		ShowValue:  cfg.ShowValue,
		Disabled:   cfg.Disabled,
		ID:         cfg.ID,
		ExtraAttrs: headless.Safe(cfg.ExtraAttrs, "class", "id", "role", "aria-label"),
		Parts:      parts,
		Strings:    stringsForReadOnly(cfg.Ctx),
		Ctx:        cfg.Ctx,
	}, rangeSliderClasses.get()))
}

var rangeSliderStyle = registry.LazyStyle{Name: "ui-range-slider", CSS: rangeSliderCSS}

func rangeSliderCSS(_ style.Theme) string {
	return staticCSS("rangeSlider.css")
}
