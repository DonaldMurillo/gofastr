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

// ResizablePreset is one quick-size preset button in a Resizable bar.
type ResizablePreset = headless.ResizablePreset

// ResizableAxis picks the direction a Resizable handle drags along.
type ResizableAxis string

const (
	ResizableHorizontal ResizableAxis = ""
	ResizableVertical   ResizableAxis = "vertical"
)

// ResizableConfig configures an interactive resizable container.
type ResizableConfig struct {
	ID           string
	Axis         ResizableAxis
	Label        string
	Min          int
	MinSecondary int
	Max          int
	Initial      int
	Step         int
	Secondary    render.HTML
	HandleIcon   string
	Handle       render.HTML
	Presets      []ResizablePreset
	ShowSize     bool

	Class      string
	ExtraAttrs html.Attrs
	Ctx        context.Context
}

var resizableClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:               "fui-resizable",
		headless.PartResizableBar:       "fui-resizable__bar",
		headless.PartResizablePreset:    "fui-resizable__preset",
		headless.PartResizableSize:      "fui-resizable__size",
		headless.PartResizableStage:     "fui-resizable__stage",
		headless.PartResizablePane:      "fui-resizable__pane",
		headless.PartResizableSecondary: "fui-resizable__secondary",
		headless.PartResizableHandle:    "fui-resizable__handle",
	}
}}

// Resizable renders a container that users can drag horizontally or vertically
// (mouse, touch, or keyboard arrows on the separator handle), either as a single
// container-query pane or as a two-pane split view when Secondary is set.
func Resizable(cfg ResizableConfig, children ...render.HTML) render.HTML {
	if cfg.HandleIcon != "" && cfg.Handle != "" {
		panic("ui: Resizable cannot set both HandleIcon and Handle")
	}
	axis := ""
	switch cfg.Axis {
	case ResizableHorizontal, "horizontal":
		axis = "horizontal"
	case ResizableVertical:
		axis = "vertical"
	default:
		panic("ui: Resizable unknown Axis " + string(cfg.Axis) + ` — use ResizableHorizontal or ResizableVertical`)
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	var handleContent render.HTML
	if cfg.HandleIcon != "" {
		handleContent = headless.Own(Icon(cfg.HandleIcon, IconConfig{Size: "14"}))
	} else if cfg.Handle != "" {
		handleContent = cfg.Handle
	}

	mod := strings.TrimSpace(cfg.Class)
	if cfg.Secondary != "" {
		mod = strings.TrimSpace("fui-resizable--split " + mod)
	}
	if axis == "vertical" {
		mod = strings.TrimSpace("fui-resizable--vertical " + mod)
	}

	partAttrs := headless.PartAttrs{}
	if mod != "" {
		partAttrs[headless.PartRoot] = html.Attrs{"class": mod}
	}
	if axis == "vertical" || cfg.Secondary != "" {
		partAttrs[headless.PartResizablePane] = html.Attrs{"tabindex": "0"}
	}
	if cfg.Secondary != "" {
		partAttrs[headless.PartResizableSecondary] = html.Attrs{"tabindex": "0"}
	}

	return resizableStyle.WrapHTML(headless.Resizable(headless.ResizableProps{
		ID:            cfg.ID,
		Axis:          axis,
		Label:         cfg.Label,
		Min:           cfg.Min,
		MinSecondary:  cfg.MinSecondary,
		Max:           cfg.Max,
		Initial:       cfg.Initial,
		Step:          cfg.Step,
		Secondary:     cfg.Secondary,
		HandleContent: handleContent,
		Presets:       cfg.Presets,
		ShowSize:      cfg.ShowSize,
		ExtraAttrs:    headless.Safe(cfg.ExtraAttrs, "class", "id"),
		Parts:         headless.Parts{Attrs: partAttrs},
		Strings:       stringsForReadOnly(ctx),
	}, resizableClasses.get(), children...))
}

var resizableStyle = registry.LazyStyle{Name: "ui-resizable", CSS: resizableCSS}

func resizableCSS(_ style.Theme) string {
	return staticCSS("resizable.css")
}
