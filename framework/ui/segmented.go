package ui

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// SegmentedOption is one selectable segment.
type SegmentedOption struct {
	// Label and Value are required; Value is unique within the control.
	Label    string
	Value    string
	Disabled bool
}

// SegmentedControlConfig configures a segmented radiogroup.
type SegmentedControlConfig struct {
	// Name is shared by every radio. Required.
	Name string
	// Options holds at least two segments.
	Options []SegmentedOption
	// Selected is the checked Value: empty checks the first segment,
	// and a value no option lists checks none.
	Selected string
	// Label names the radiogroup when nothing around it does.
	Label string
	// RPCPath POSTs the radio's form on change; outside a form the
	// body carries no selection.
	RPCPath string
	// RPCSignal broadcasts the RPC response under this signal name.
	RPCSignal string

	ID    string
	Class string
	// ExtraAttrs forwards attributes to the root; keys the component
	// owns are dropped.
	ExtraAttrs html.Attrs
}

// SegmentedControl renders native radios as a pill toggle bar whose
// indicator slides to the checked segment in CSS alone.
func SegmentedControl(cfg SegmentedControlConfig) render.HTML {
	if cfg.RPCPath != "" {
		checkRPCPath("SegmentedControl", "RPCPath", cfg.RPCPath)
	}
	if cfg.Name == "" {
		panic("ui: SegmentedControl requires Name")
	}
	if len(cfg.Options) < 2 {
		panic("ui: SegmentedControl requires at least 2 Options")
	}
	for _, o := range cfg.Options {
		if o.Label == "" || o.Value == "" {
			panic("ui: SegmentedControl option requires Label and Value")
		}
	}
	selected := cfg.Selected
	if selected == "" {
		selected = cfg.Options[0].Value
	}

	cls := "fui-segmented"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}

	wrapAttrs := html.SafeExtraAttrs(cfg.ExtraAttrs, "role", "data-count", "aria-label")
	if wrapAttrs == nil {
		wrapAttrs = html.Attrs{}
	}
	wrapAttrs["class"] = cls
	wrapAttrs["role"] = "radiogroup"
	wrapAttrs["data-count"] = strconv.Itoa(len(cfg.Options))
	if cfg.ID != "" {
		wrapAttrs["id"] = cfg.ID
	}
	if cfg.Label != "" {
		wrapAttrs["aria-label"] = cfg.Label
	}

	items := make([]render.HTML, 0, len(cfg.Options)+1)
	for i, o := range cfg.Options {
		inputAttrs := html.Attrs{
			"type":  "radio",
			"name":  cfg.Name,
			"value": o.Value,
			"class": "fui-segmented__input",
			"id":    cfg.Name + "--" + strconv.Itoa(i),
		}
		if o.Value == selected {
			inputAttrs["checked"] = ""
		}
		if o.Disabled {
			inputAttrs["disabled"] = ""
		}
		if cfg.RPCPath != "" {
			inputAttrs["data-cui-rpc"] = cfg.RPCPath
			inputAttrs["data-cui-rpc-method"] = "POST"
			if cfg.RPCSignal != "" {
				inputAttrs["data-cui-rpc-signal"] = cfg.RPCSignal
			}
		}
		input := render.Tag("input", flattenAttrs(inputAttrs))
		labelHTML := html.Span(html.TextConfig{Class: "fui-segmented__label", ExtraAttrs: html.Attrs{"data-label": o.Label}}, render.Text(o.Label))
		labelAttrs := html.Attrs{
			"class":             "fui-segmented__option",
			"for":               cfg.Name + "--" + strconv.Itoa(i),
			"data-cui-internal": "",
		}
		items = append(items, render.Tag("label", flattenAttrs(labelAttrs), input, labelHTML))
	}
	items = append(items, html.Span(html.TextConfig{
		Class:      "fui-segmented__indicator",
		ExtraAttrs: html.Attrs{"aria-hidden": "true", "data-cui-internal": ""},
	}))

	return segmentedStyle.WrapHTML(render.Tag("div", flattenAttrs(wrapAttrs), items...))
}

var segmentedStyle = registry.LazyStyle{Name: "ui-segmented", CSS: segmentedCSS}

func segmentedCSS(_ style.Theme) string {
	return staticCSS("segmented.css")
}
