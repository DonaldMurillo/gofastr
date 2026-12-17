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

var rangeSliderClasses = headless.Classes{
	headless.PartRoot:        "fui-range-slider",
	headless.PartLabel:       "fui-range-slider__label",
	headless.PartRangeLow:    "fui-range-slider__input",
	headless.PartRangeHigh:   "fui-range-slider__input",
	headless.PartRangeOutput: "fui-range-slider__value",
	headless.PartRangeTrack:  "fui-range-slider__track",
}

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
		Strings:    StringsFor(cfg.Ctx),
		Ctx:        cfg.Ctx,
	}, rangeSliderClasses))
}

var rangeSliderStyle = registry.RegisterStyle("ui-range-slider", rangeSliderCSS)

func rangeSliderCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-range-slider"] {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: baseline;
  gap: var(--spacing-xs, 2px) var(--spacing-md, 8px);
}
[data-cui-comp="ui-range-slider"] .fui-range-slider__label {
  grid-column: 1 / -1;
  font-weight: var(--font-weight-medium);
  font-size: var(--text-sm, 0.875rem);
  color: var(--color-text, #09090B);
}
[data-cui-comp="ui-range-slider"]:has(.fui-range-slider__value) .fui-range-slider__label {
  grid-column: 1;
}
[data-cui-comp="ui-range-slider"] .fui-range-slider__label + .fui-range-slider__value {
  grid-column: 2;
  justify-self: end;
}
[data-cui-comp="ui-range-slider"] .fui-range-slider__value {
  font-variant-numeric: tabular-nums;
  font-weight: var(--font-weight-semibold);
  font-size: var(--text-sm, 0.875rem);
  color: var(--color-primary, #18181B);
}
/* The track is the positioning context the two thumbs overlay; its
   own bar is drawn behind them. */
[data-cui-comp="ui-range-slider"] .fui-range-slider__track {
  grid-column: 1 / -1;
  position: relative;
  block-size: var(--spacing-touch-target, 44px);
  padding-block: calc((var(--spacing-touch-target, 44px) - var(--ui-range-slider-track-height, 6px)) / 2);
}
[data-cui-comp="ui-range-slider"] .fui-range-slider__track::before {
  content: "";
  position: absolute;
  inset-inline: 0;
  inset-block-start: calc(50% - var(--ui-range-slider-track-height, 6px) / 2);
  block-size: var(--ui-range-slider-track-height, 6px);
  background: var(--color-border, #E4E4E7);
  border-radius: var(--radii-full, 9999px);
}
[data-cui-comp="ui-range-slider"] .fui-range-slider__input {
  position: absolute;
  inset-inline: 0;
  inset-block: 0;
  inline-size: 100%;
  block-size: 100%;
  appearance: none;
  -webkit-appearance: none;
  background: transparent;
  pointer-events: none;
}
[data-cui-comp="ui-range-slider"] .fui-range-slider__input[data-hui-range-slider-top] {
  z-index: 1;
}
/* The thumbs ARE clickable (pointer-events:auto on the thumb only). */
[data-cui-comp="ui-range-slider"] .fui-range-slider__input::-webkit-slider-thumb {
  appearance: none;
  -webkit-appearance: none;
  width: var(--ui-range-slider-thumb-size, 20px); height: var(--ui-range-slider-thumb-size, 20px);
  border-radius: var(--radii-full, 9999px);
  background: var(--color-surface, #FFFFFF);
  border: var(--stroke-thick, 2px) solid var(--color-primary, #18181B);
  box-shadow: var(--shadow-sm);
  /* Centre the 20px thumb on the 6px runnable track, as Slider does;
     WebKit aligns the thumb's top edge to the track otherwise. */
  margin-top: calc((var(--ui-range-slider-track-height, 6px) - var(--ui-range-slider-thumb-size, 20px)) / 2);
  cursor: pointer;
  pointer-events: auto;
}
[data-cui-comp="ui-range-slider"] .fui-range-slider__input::-moz-range-thumb {
  width: var(--ui-range-slider-thumb-size-moz, 18px); height: var(--ui-range-slider-thumb-size-moz, 18px);
  border-radius: var(--radii-full, 9999px);
  background: var(--color-surface, #FFFFFF);
  border: var(--stroke-thick, 2px) solid var(--color-primary, #18181B);
  box-shadow: var(--shadow-sm);
  cursor: pointer;
  pointer-events: auto;
}
[data-cui-comp="ui-range-slider"] .fui-range-slider__input::-webkit-slider-runnable-track {
  background: transparent;
  height: var(--ui-range-slider-track-height, 6px);
}
[data-cui-comp="ui-range-slider"] .fui-range-slider__input::-moz-range-track {
  background: transparent;
  height: var(--ui-range-slider-track-height, 6px);
}
/* The thumb carries the ring; the input's own outline would box the
   whole track. */
[data-cui-comp="ui-range-slider"] .fui-range-slider__input:focus { outline: none; }
[data-cui-comp="ui-range-slider"] .fui-range-slider__input:focus-visible::-webkit-slider-thumb {
  box-shadow: 0 0 0 var(--stroke-focus-offset, 2px) var(--color-surface, #fff), 0 0 0 calc(var(--stroke-focus-offset, 2px) + var(--stroke-focus, 2px)) var(--color-text-subtle);
}
[data-cui-comp="ui-range-slider"] .fui-range-slider__input:focus-visible::-moz-range-thumb {
  box-shadow: 0 0 0 var(--stroke-focus-offset, 2px) var(--color-surface, #fff), 0 0 0 calc(var(--stroke-focus-offset, 2px) + var(--stroke-focus, 2px)) var(--color-text-subtle);
}
[data-cui-comp="ui-range-slider"].is-disabled .fui-range-slider__input {
  opacity: var(--opacity-muted, 0.6);
  cursor: not-allowed;
}`
}
