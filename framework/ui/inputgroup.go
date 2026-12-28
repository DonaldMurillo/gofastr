package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// InputGroupConfig configures an InputGroup.
type InputGroupConfig struct {
	// Prepend is decoration drawn before the input, hidden from assistive tech.
	Prepend render.HTML
	// Input is the control. Required; inside a FormField builder, build
	// it from the wiring the field hands the closure.
	Input render.HTML
	// Append is decoration drawn after the input, hidden from assistive tech.
	Append     render.HTML
	Class      string
	ExtraAttrs html.Attrs
}

// InputGroup renders an input with optional prepend and append addons.
func InputGroup(cfg InputGroupConfig) render.HTML {
	if cfg.Input == "" {
		panic("ui: InputGroup requires Input")
	}

	children := []render.HTML{}

	if cfg.Prepend != "" {
		children = append(children,
			render.Tag("span", map[string]string{
				"class":       "fui-input-group__prepend",
				"aria-hidden": "true",
			}, cfg.Prepend))
	}

	children = append(children, cfg.Input)

	if cfg.Append != "" {
		children = append(children,
			render.Tag("span", map[string]string{
				"class":       "fui-input-group__append",
				"aria-hidden": "true",
			}, cfg.Append))
	}

	return inputGroupStyle.WrapHTML(headless.InputGroup(headless.InputGroupProps{
		ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs),
	}, withRootClass(inputGroupClasses.get(), cfg.Class), children...))
}

var inputGroupStyle = registry.LazyStyle{Name: "ui-input-group", CSS: inputGroupCSS}

func inputGroupCSS(theme style.Theme) string {
	return staticCSS("inputGroup.css") + style.TextControlCSS(".fui-input-group > input, .fui-input-group > select", theme) + staticCSS("inputGroup_2.css")
}
