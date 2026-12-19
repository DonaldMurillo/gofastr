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

var resizableClasses = headless.Classes{
	headless.PartRoot:               "fui-resizable",
	headless.PartResizableBar:       "fui-resizable__bar",
	headless.PartResizablePreset:    "fui-resizable__preset",
	headless.PartResizableSize:      "fui-resizable__size",
	headless.PartResizableStage:     "fui-resizable__stage",
	headless.PartResizablePane:      "fui-resizable__pane",
	headless.PartResizableSecondary: "fui-resizable__secondary",
	headless.PartResizableHandle:    "fui-resizable__handle",
}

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
		Strings:       StringsFor(ctx),
	}, resizableClasses, children...))
}

var resizableStyle = registry.RegisterStyle("ui-resizable", resizableCSS)

func resizableCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-resizable"] {
  display: flex;
  flex-direction: column;
  gap: var(--spacing-sm, 4px);
  inline-size: 100%;
  min-inline-size: 0;
}
[data-cui-comp="ui-resizable"] .fui-resizable__bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--spacing-xs, 2px);
}
[data-cui-comp="ui-resizable"] .fui-resizable__preset {
  appearance: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-block-size: var(--ui-resizable-preset-height, 30px);
  padding: 0 var(--spacing-sm, 4px);
  border: var(--stroke-thin, 1px) solid var(--color-border);
  border-radius: var(--radii-md, 8px);
  background: var(--color-surface);
  color: var(--color-text-muted);
  font-family: inherit;
  font-size: var(--text-xs, 0.75rem);
  font-weight: var(--font-weight-medium, 500);
  line-height: 1;
  cursor: pointer;
  transition: background var(--duration-fast, 150ms) var(--easing-ease-in-out, cubic-bezier(0.4, 0, 0.2, 1)), color var(--duration-fast, 150ms) var(--easing-ease-in-out, cubic-bezier(0.4, 0, 0.2, 1)), border-color var(--duration-fast, 150ms) var(--easing-ease-in-out, cubic-bezier(0.4, 0, 0.2, 1));
}
[data-cui-comp="ui-resizable"] .fui-resizable__preset:hover {
  border-color: var(--color-text-subtle);
  color: var(--color-text);
}
[data-cui-comp="ui-resizable"] .fui-resizable__preset[aria-pressed="true"] {
  background: var(--color-primary);
  border-color: var(--color-primary);
  color: var(--color-primary-fg);
}
[data-cui-comp="ui-resizable"] .fui-resizable__preset:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
[data-cui-comp="ui-resizable"] .fui-resizable__size {
  margin-inline-start: auto;
  font-family: var(--font-mono, monospace);
  font-size: var(--text-xs, 0.75rem);
  font-variant-numeric: tabular-nums;
  color: var(--color-text-muted);
}
[data-cui-comp="ui-resizable"] .fui-resizable__stage {
  display: flex;
  align-items: stretch;
  inline-size: 100%;
  max-inline-size: 100%;
  min-inline-size: 0;
  border: var(--stroke-thin, 1px) dashed var(--color-border);
  border-radius: var(--radii-lg, 10px);
  background: color-mix(in oklab, var(--color-surface-soft, var(--color-surface)) 55%, transparent);
  box-sizing: border-box;
  overflow: hidden;
}
[data-cui-comp="ui-resizable"].fui-resizable--split .fui-resizable__stage {
  border-style: solid;
  background: var(--color-surface);
}
[data-cui-comp="ui-resizable"].fui-resizable--vertical .fui-resizable__stage {
  flex-direction: column;
}
[data-cui-comp="ui-resizable"].fui-resizable--vertical.fui-resizable--split .fui-resizable__stage {
  block-size: var(--ui-resizable-height, 24rem);
}
[data-cui-comp="ui-resizable"] .fui-resizable__pane {
  flex: 0 1 auto;
  inline-size: min(var(--hui-resizable-size, 100%), 100%);
  max-inline-size: 100%;
  min-inline-size: 0;
  container-type: inline-size;
  background: var(--color-surface);
  border-inline-end: var(--stroke-thin, 1px) solid var(--color-border);
  padding: var(--spacing-md, 8px);
  box-sizing: border-box;
}
[data-cui-comp="ui-resizable"].fui-resizable--split:not(.fui-resizable--vertical) .fui-resizable__pane {
  flex: 0 0 auto;
  inline-size: var(--hui-resizable-size, 50%);
  overflow: auto;
}
[data-cui-comp="ui-resizable"].fui-resizable--vertical .fui-resizable__pane {
  inline-size: 100%;
  block-size: var(--hui-resizable-size, auto);
  min-block-size: var(--ui-resizable-min-height, 120px);
  border-inline-end: 0;
  border-block-end: var(--stroke-thin, 1px) solid var(--color-border);
  overflow: auto;
}
[data-cui-comp="ui-resizable"].fui-resizable--vertical.fui-resizable--split .fui-resizable__pane {
  flex: 0 0 auto;
  block-size: var(--hui-resizable-size, 50%);
  min-block-size: 0;
}
[data-cui-comp="ui-resizable"] .fui-resizable__secondary {
  flex: 1 1 0;
  min-inline-size: 0;
  min-block-size: 0;
  container-type: inline-size;
  background: var(--color-surface);
  padding: var(--spacing-md, 8px);
  box-sizing: border-box;
  overflow: auto;
}
[data-cui-comp="ui-resizable"] .fui-resizable__handle {
  flex: 0 0 auto;
  inline-size: var(--ui-resizable-handle-size, 20px);
  display: flex;
  align-items: center;
  justify-content: center;
  color: var(--color-text-subtle);
  cursor: col-resize;
  touch-action: none;
  user-select: none;
  background: var(--color-surface-soft, var(--color-surface));
  transition: background var(--duration-fast, 150ms) var(--easing-ease-in-out, cubic-bezier(0.4, 0, 0.2, 1)), color var(--duration-fast, 150ms) var(--easing-ease-in-out, cubic-bezier(0.4, 0, 0.2, 1));
}
[data-cui-comp="ui-resizable"].fui-resizable--split:not(.fui-resizable--vertical) .fui-resizable__handle {
  border-inline-end: var(--stroke-thin, 1px) solid var(--color-border);
}
[data-cui-comp="ui-resizable"].fui-resizable--vertical .fui-resizable__handle {
  inline-size: 100%;
  block-size: var(--ui-resizable-handle-size, 20px);
  cursor: row-resize;
}
[data-cui-comp="ui-resizable"].fui-resizable--vertical.fui-resizable--split .fui-resizable__handle {
  border-block-end: var(--stroke-thin, 1px) solid var(--color-border);
}
[data-cui-comp="ui-resizable"] .fui-resizable__handle::before {
  content: "";
  display: block;
  inline-size: var(--ui-resizable-grip-thickness, 4px);
  block-size: var(--ui-resizable-grip-length, 36px);
  max-block-size: 60%;
  border-radius: var(--radii-full, 9999px);
  background: var(--color-text-subtle);
  transition: background var(--duration-fast, 150ms) var(--easing-ease-in-out, cubic-bezier(0.4, 0, 0.2, 1));
}
[data-cui-comp="ui-resizable"].fui-resizable--vertical .fui-resizable__handle::before {
  inline-size: var(--ui-resizable-grip-length, 36px);
  max-inline-size: 40%;
  block-size: var(--ui-resizable-grip-thickness, 4px);
  max-block-size: none;
}
[data-cui-comp="ui-resizable"] .fui-resizable__handle:not(:empty)::before {
  display: none;
}
[data-cui-comp="ui-resizable"] .fui-resizable__handle:hover,
[data-cui-comp="ui-resizable"][data-hui-resizable-dragging] .fui-resizable__handle {
  background: color-mix(in oklab, var(--color-primary) 12%, var(--color-surface));
  color: var(--color-primary);
}
[data-cui-comp="ui-resizable"] .fui-resizable__handle:hover::before,
[data-cui-comp="ui-resizable"] .fui-resizable__handle:focus-visible::before,
[data-cui-comp="ui-resizable"][data-hui-resizable-dragging] .fui-resizable__handle::before {
  background: var(--color-primary);
}
[data-cui-comp="ui-resizable"] .fui-resizable__handle:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: calc(-1 * var(--stroke-focus-offset, 2px));
  color: var(--color-primary);
}
@media (pointer: coarse) {
  [data-cui-comp="ui-resizable"] .fui-resizable__preset {
    min-block-size: var(--spacing-touch-target, 44px);
    padding-inline: var(--spacing-md, 8px);
  }
  [data-cui-comp="ui-resizable"] .fui-resizable__handle {
    inline-size: var(--ui-resizable-handle-coarse-size, 28px);
  }
  [data-cui-comp="ui-resizable"].fui-resizable--vertical .fui-resizable__handle {
    inline-size: 100%;
    block-size: var(--ui-resizable-handle-coarse-size, 28px);
  }
}
@media (forced-colors: active) {
  [data-cui-comp="ui-resizable"] .fui-resizable__preset[aria-pressed="true"] {
    background: Highlight;
    border-color: Highlight;
    color: HighlightText;
  }
  [data-cui-comp="ui-resizable"] .fui-resizable__handle::before {
    background: ButtonText;
  }
  [data-cui-comp="ui-resizable"] .fui-resizable__handle:hover::before,
  [data-cui-comp="ui-resizable"] .fui-resizable__handle:focus-visible::before,
  [data-cui-comp="ui-resizable"][data-hui-resizable-dragging] .fui-resizable__handle::before {
    background: Highlight;
  }
}`
}
