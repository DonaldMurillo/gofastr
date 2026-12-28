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

// SliderConfig configures a Slider.
type SliderConfig struct {
	// Ctx resolves the output and edge labels. Nil means English.
	Ctx context.Context

	// Name and Label are required.
	Name  string
	Label string
	// Min and Max default to 0 and 100, Step to 1.
	Min  int
	Max  int
	Step int
	// Value is clamped into Min..Max.
	Value int
	// ShowValue renders the value output beside the label, spoken on
	// the thumb as aria-valuetext.
	ShowValue bool
	// ShowEdgeLabels renders Min and Max under the track.
	ShowEdgeLabels bool
	Disabled       bool
	ID             string
	Class          string
	// ExtraAttrs forwards attributes to the root; keys the component
	// owns are dropped.
	ExtraAttrs html.Attrs
}

var sliderClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:         "fui-slider",
		headless.PartLabel:        "fui-slider__label",
		headless.PartControl:      "fui-slider__input",
		headless.PartSliderOutput: "fui-slider__value",
		headless.PartSliderEdges:  "fui-slider__edges",
		headless.PartSliderEdge:   "fui-slider__edge",
	}
}}

// Slider renders a labelled range input.
func Slider(cfg SliderConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: Slider requires Name")
	}
	if cfg.Label == "" {
		panic("ui: Slider requires Label")
	}
	parts := headless.Parts{}
	if rootClass := strings.TrimSpace(modifierClass("is-disabled", cfg.Disabled) +
		" " + cfg.Class); rootClass != "" {
		parts.Attrs = headless.PartAttrs{headless.PartRoot: {"class": strings.TrimSpace(rootClass)}}
	}
	return sliderStyle.WrapHTML(headless.Slider(headless.SliderProps{
		Name:           cfg.Name,
		Label:          cfg.Label,
		Min:            cfg.Min,
		Max:            cfg.Max,
		Step:           cfg.Step,
		Value:          cfg.Value,
		ShowValue:      cfg.ShowValue,
		ShowEdgeLabels: cfg.ShowEdgeLabels,
		Disabled:       cfg.Disabled,
		ID:             cfg.ID,
		ExtraAttrs:     headless.Safe(cfg.ExtraAttrs, "class", "id"),
		Parts:          parts,
		Strings:        stringsForReadOnly(cfg.Ctx),
		Ctx:            cfg.Ctx,
	}, sliderClasses.get()))
}

var sliderStyle = registry.LazyStyle{Name: "ui-slider", CSS: sliderCSS}

func sliderCSS(_ style.Theme) string {
	return staticCSS("slider.css")
}
