package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// StepRailItem is one numbered step.
type StepRailItem struct {
	// Number is the displayed ordinal, formatted by the caller ("01").
	Number string
	// Anchor is the in-page id this entry jumps to, without "#".
	Anchor string
	// Label is the visible step name.
	Label string
}

// StepRailConfig configures a StepRail.
type StepRailConfig struct {
	// Ctx is the default label's and step words' language; nil is English.
	Ctx context.Context
	// Title labels the rail and names its landmark. Optional.
	Title string
	// Items are the numbered steps, in order.
	Items []StepRailItem
	// ActiveIndex is the current step, or -1 for none; outside that range it panics.
	ActiveIndex int
	// ObserveSelector is the container headless-rail watches so clicking or
	// scrolling updates the active step live; empty leaves the rail static.
	ObserveSelector string
	// TargetSelector overrides the observed targets, .fui-section[id] by default.
	TargetSelector string
	// Meta is optional small text below the list.
	Meta string
	// MetaHref makes Meta a link.
	MetaHref string
	// Class is appended to the fui-step-rail wrapper.
	Class string
	// ExtraAttrs land on the aside; class, data-cui-*, role and aria-label are dropped.
	ExtraAttrs html.Attrs
}

var stepRailClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:    "fui-step-rail__list",
		headless.PartStep:    "fui-step-rail__item",
		headless.PartStepRow: "fui-step-rail__link",
		headless.PartMarker:  "fui-step-rail__num",
		headless.PartLabel:   "fui-step-rail__label",
	}
}}

func buildStepRailSteps(items []StepRailItem, activeIndex int) []headless.Step {
	steps := make([]headless.Step, len(items))
	for i, item := range items {
		state := ""
		if i == activeIndex {
			state = "current"
		}
		steps[i] = headless.Step{
			Label:  item.Label,
			Href:   "#" + fragmentEscape(item.Anchor),
			Marker: render.Text(item.Number),
			State:  state,
		}
	}
	return steps
}

// StepRail renders a sticky numbered nav of in-page anchors for a multi-step page.
func StepRail(cfg StepRailConfig) render.HTML {
	if len(cfg.Items) == 0 {
		panic("ui: StepRail requires at least one Item")
	}
	if cfg.ActiveIndex < -1 || cfg.ActiveIndex >= len(cfg.Items) {
		panic("ui: StepRail ActiveIndex out of range")
	}
	aria := cfg.Title
	if aria == "" {
		aria = i18nui.StepRailLabel.Text(cfg.Ctx)
	}

	list, err := registry.InjectAttribute(
		headless.Steps(headless.StepsProps{Steps: buildStepRailSteps(cfg.Items, cfg.ActiveIndex), Strings: stringsForReadOnly(cfg.Ctx)}, stepRailClasses.get()),
		"data-cui-internal", "")
	if err != nil {
		panic(err)
	}

	body := []render.HTML{}
	if cfg.Title != "" {
		body = append(body, html.Div(
			html.DivConfig{Class: "fui-step-rail__title", ExtraAttrs: html.Attrs{"data-cui-internal": ""}},
			render.Text(cfg.Title)))
	}
	body = append(body, list)
	if cfg.Meta != "" {
		var meta render.HTML = render.Text(cfg.Meta)
		if cfg.MetaHref != "" {
			meta = html.Link(html.LinkConfig{Href: cfg.MetaHref, Text: cfg.Meta})
		}
		body = append(body, html.Div(
			html.DivConfig{Class: "fui-step-rail__meta", ExtraAttrs: html.Attrs{"data-cui-internal": ""}}, meta))
	}

	attrs := headless.Safe(cfg.ExtraAttrs, "class", "role", "aria-label")
	if attrs == nil {
		attrs = html.Attrs{}
	}
	attrs["class"] = joinNonEmpty("fui-step-rail", cfg.Class)
	attrs["role"] = "complementary"
	attrs["aria-label"] = aria
	if cfg.ObserveSelector != "" {
		headless.EnsureRailRegistered()
		target := cfg.TargetSelector
		if target == "" {
			target = ".fui-section[id]"
		}
		attrs["data-hui-rail"] = ""
		attrs["data-hui-rail-observe"] = cfg.ObserveSelector
		attrs["data-hui-rail-target"] = target
	}
	return stepRailStyle.WrapHTML(render.Tag("aside", attrs, body...))
}

var stepRailStyle = registry.LazyStyle{Name: "ui-step-rail", CSS: stepRailCSS}

func stepRailCSS(_ style.Theme) string {
	return staticCSS("stepRail.css")
}
