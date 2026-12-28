package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// ColorPickerConfig configures a ColorPicker.
type ColorPickerConfig struct {
	// Name and Label are required.
	Name  string
	Label string
	// Value is the initial hex colour; empty leaves the browser's black.
	Value    string
	Disabled bool
	ID       string
	Class    string

	// ExtraAttrs forwards attributes to the wrapper div; keys the
	// component owns are dropped.
	ExtraAttrs html.Attrs
}

// ColorPicker renders a styled native color input with a label.
func ColorPicker(cfg ColorPickerConfig) render.HTML {
	if cfg.Name == "" {
		panic("ui: ColorPicker requires Name")
	}
	if cfg.Label == "" {
		panic("ui: ColorPicker requires Label")
	}
	id := cfg.ID
	if id == "" {
		id = cfg.Name
	}
	cls := "fui-color-picker"
	if cfg.Disabled {
		cls += " is-disabled"
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}

	inputAttrs := map[string]string{
		"type":  "color",
		"name":  cfg.Name,
		"id":    id,
		"class": "fui-color-picker__input",
	}
	if cfg.Value != "" {
		inputAttrs["value"] = cfg.Value
	}
	if cfg.Disabled {
		inputAttrs["disabled"] = ""
	}

	row := []render.HTML{
		render.Tag("input", inputAttrs),
		render.Tag("label", map[string]string{
			"for":   id,
			"class": "fui-color-picker__label",
		}, render.Text(cfg.Label)),
	}

	rootAttrs := html.SafeExtraAttrs(cfg.ExtraAttrs)
	if rootAttrs == nil {
		rootAttrs = map[string]string{}
	}
	rootAttrs["class"] = cls
	rootAttrs["id"] = id + "-wrap"
	return colorPickerStyle.WrapHTML(render.Tag("div",
		rootAttrs,
		render.Tag("div", map[string]string{"class": "fui-color-picker__row", "data-cui-internal": ""}, row...),
	))
}

var colorPickerStyle = registry.LazyStyle{Name: "ui-color-picker", CSS: colorPickerCSS}

func colorPickerCSS(_ style.Theme) string {
	return staticCSS("colorPicker.css")
}
