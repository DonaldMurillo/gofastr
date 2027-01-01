package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// ProgressConfig configures one bar.
type ProgressConfig struct {
	// Value is the progress, clamped to Max; a negative one is indeterminate.
	Value float64
	// Max is the ceiling. 0 takes 100.
	Max float64

	// Label names the bar, as text with ShowLabel, else aria-label. Required.
	Label     string
	ShowLabel bool

	// Description is an optional line beside the bar ("73 of 100").
	Description string

	ID    string
	Class string
	// ExtraAttrs go on the root, less class and id.
	ExtraAttrs html.Attrs
}

// Progress renders a native <progress> bar for one quantity.
func Progress(cfg ProgressConfig) render.HTML {
	classes := headless.Classes{
		headless.PartRoot: "fui-progress", headless.PartLabel: "fui-progress__label",
		headless.PartProgressValue: "fui-progress__bar", headless.PartDesc: "fui-progress__desc",
	}
	if cfg.Class != "" {
		classes[headless.PartRoot] += " " + cfg.Class
	}
	out := headless.Progress(headless.ProgressProps{
		Value:        cfg.Value,
		Max:          cfg.Max,
		Label:        cfg.Label,
		LabelVisible: cfg.ShowLabel,
		Description:  cfg.Description,
		ID:           cfg.ID,
		ExtraAttrs:   headless.Safe(cfg.ExtraAttrs, "class", "id"),
	}, classes)
	return progressStyle.WrapHTML(out)
}

// progressWithBarAttrs composes the ui.Progress stylesheet and structure while
// placing trusted internal hooks (such as upload progress markers) directly on
// the native <progress> element.
func progressWithBarAttrs(label string, barAttrs html.Attrs) render.HTML {
	attrs := make(html.Attrs, len(barAttrs)+2)
	for k, v := range barAttrs {
		attrs[k] = v
	}
	attrs["class"] = "fui-progress__bar"
	if label != "" {
		attrs["aria-label"] = label
	}
	return progressStyle.WrapHTML(render.Tag("div", html.Attrs{"class": "fui-progress", "data-cui-internal": ""},
		render.Tag("progress", attrs),
	))
}

var progressStyle = registerStaticCSS("ui-progress", "progress.css")
