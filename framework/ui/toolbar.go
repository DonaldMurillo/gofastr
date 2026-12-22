package ui

import (
	"context"
	"maps"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// ToolbarGroup is one group of controls, separated from the next.
type ToolbarGroup struct {
	// Label, when set, makes the group a labelled role="group".
	Label string
	// Children are the group's controls.
	Children []render.HTML
	// Pin keeps this group on the bar when ToolbarConfig.Collapsible moves
	// overflowing groups into the overflow panel. Put pinned groups first,
	// so the bar keeps its order when the groups before them collapse.
	Pin bool
}

// ToolbarConfig configures a Toolbar.
type ToolbarConfig struct {
	// Label is the toolbar's aria-label. Required.
	Label string
	// Groups render in order; a group with no children is skipped.
	Groups []ToolbarGroup
	// Align is "start" (default), "center", "end" or "between".
	Align string
	ID    string
	Class string
	// Plain removes the frame and padding when placed in existing chrome.
	Plain bool
	// Collapsible moves trailing unpinned groups into an overflow disclosure
	// popover whenever the bar is narrower than its controls, restoring them
	// as the bar widens. Without script, groups wrap normally.
	Collapsible bool
	// OverflowLabel names the overflow trigger; defaults to the localized
	// "More actions" phrase.
	OverflowLabel string
	// Ctx localizes OverflowLabel when set.
	Ctx context.Context
	// ExtraAttrs land on the root; class, id, data-cui-*, role and aria-label are dropped.
	ExtraAttrs html.Attrs
}

// Toolbar renders a labelled group of controls in a horizontal strip.
func Toolbar(cfg ToolbarConfig) render.HTML {
	validateToolbarConfig(cfg)
	attrs := html.Attrs{
		"role":       "group",
		"aria-label": cfg.Label,
	}
	maps.Copy(attrs, html.SafeExtraAttrs(cfg.ExtraAttrs, "role", "aria-label"))

	props := headless.ToolbarProps{
		ID:         cfg.ID,
		ExtraAttrs: attrs,
	}
	classes := headless.Classes{headless.PartRoot: toolbarRootClass(cfg)}
	if cfg.Collapsible {
		applyToolbarOverflow(&props, classes, cfg)
	}
	return toolbarStyle.WrapHTML(headless.Toolbar(props, classes, toolbarGroupNodes(cfg.Groups)...))
}

func validateToolbarConfig(cfg ToolbarConfig) {
	if cfg.Label == "" {
		panic("ui: Toolbar requires Label")
	}
	if len(cfg.Groups) == 0 {
		panic("ui: Toolbar requires ≥1 Group")
	}
	switch cfg.Align {
	case "", "start", "center", "end", "between":
	default:
		panic("ui: Toolbar unknown Align " + cfg.Align +
			`. Pick one of: "" (start), start, center, end, between`)
	}
}

func toolbarRootClass(cfg ToolbarConfig) string {
	cls := "fui-toolbar"
	if cfg.Plain {
		cls += " fui-toolbar--plain"
	}
	if cfg.Align != "" && cfg.Align != "start" {
		cls += " fui-toolbar--" + cfg.Align
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	return cls
}

func toolbarGroupNodes(groups []ToolbarGroup) []render.HTML {
	parts := make([]render.HTML, 0, len(groups))
	for _, g := range groups {
		if len(g.Children) == 0 {
			continue
		}
		groupAttrs := html.Attrs{"class": "fui-toolbar__group"}
		if g.Label != "" {
			groupAttrs["role"] = "group"
			groupAttrs["aria-label"] = g.Label
		}
		if g.Pin {
			maps.Copy(groupAttrs, headless.ToolbarPinHooks())
		}
		parts = append(parts, render.Tag("div", groupAttrs, g.Children...))
	}
	return parts
}

func applyToolbarOverflow(props *headless.ToolbarProps, classes headless.Classes, cfg ToolbarConfig) {
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	props.Overflow = true
	props.OverflowLabel = cfg.OverflowLabel
	props.OverflowTrigger = headless.Own(Icon("more-horizontal", IconConfig{Size: "18"}))
	props.Strings = StringsFor(ctx)
	classes[headless.PartToolbarOverflow] = "fui-toolbar__overflow"
	classes[headless.PartToolbarOverflowTrigger] = "fui-toolbar__overflow-trigger"
	classes[headless.PartToolbarOverflowPanel] = "fui-toolbar__overflow-panel"
}

var toolbarStyle = registry.RegisterStyle("ui-toolbar", toolbarCSS)

func toolbarCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-toolbar"] {
  display: flex;
  align-items: center;
  gap: var(--spacing-md, 8px);
  padding: var(--spacing-sm, 4px);
  background: var(--color-surface, #FFFFFF);
  border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
  border-radius: var(--radii-md, 8px);
  flex-wrap: wrap;
}
[data-cui-comp="ui-toolbar"].fui-toolbar--plain { padding: 0; border: 0; border-radius: 0; background: transparent; }
[data-cui-comp="ui-toolbar"].fui-toolbar--center { justify-content: center; }
[data-cui-comp="ui-toolbar"].fui-toolbar--end    { justify-content: flex-end; }
[data-cui-comp="ui-toolbar"].fui-toolbar--between { justify-content: space-between; }
[data-cui-comp="ui-toolbar"][data-hui-toolbar-ready] { flex-wrap: nowrap; }

[data-cui-comp="ui-toolbar"] .fui-toolbar__group {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--spacing-md, 8px);
}
[data-cui-comp="ui-toolbar"][data-hui-toolbar-ready] > .fui-toolbar__group {
  flex-wrap: nowrap;
  flex-shrink: 0;
}
/* Visual separator between adjacent groups — drawn only between two
   direct sibling groups (never before the overflow trigger, never inside
   the overflow panel, and hidden under space-between). */
[data-cui-comp="ui-toolbar"] > .fui-toolbar__group:has(+ .fui-toolbar__group)::after {
  content: "";
  display: inline-block;
  inline-size: 0;
  block-size: var(--ui-toolbar-separator-height, 20px);
  border-inline-start: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
  margin-inline: var(--spacing-sm, 4px);
}
[data-cui-comp="ui-toolbar"].fui-toolbar--between > .fui-toolbar__group:has(+ .fui-toolbar__group)::after {
  display: none;
}

/* Responsive overflow disclosure (Collapsible: true). */
[data-cui-comp="ui-toolbar"] .fui-toolbar__overflow {
  position: relative;
  flex-shrink: 0;
}
[data-cui-comp="ui-toolbar"]:not(.fui-toolbar--between) .fui-toolbar__overflow {
  margin-inline-start: auto;
}
[data-cui-comp="ui-toolbar"] .fui-toolbar__overflow-trigger {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-inline-size: var(--spacing-touch-target, 44px);
  min-block-size: var(--spacing-touch-target, 44px);
  padding: var(--spacing-sm, 4px);
  border: var(--stroke-thin, 1px) solid transparent;
  border-radius: var(--radii-md, 8px);
  background: transparent;
  color: var(--color-text, #09090B);
  cursor: pointer;
  list-style: none;
  transition: background-color var(--duration-fast, 150ms) var(--easing-ease-out, ease-out);
}
[data-cui-comp="ui-toolbar"] .fui-toolbar__overflow-trigger::-webkit-details-marker { display: none; }
[data-cui-comp="ui-toolbar"] .fui-toolbar__overflow-trigger:hover {
  background: var(--color-surface-soft, #F4F4F5);
}
[data-cui-comp="ui-toolbar"] .fui-toolbar__overflow-trigger:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle, #71717A);
  outline-offset: var(--stroke-focus-offset, 2px);
}
[data-cui-comp="ui-toolbar"] .fui-toolbar__overflow[open] > .fui-toolbar__overflow-trigger {
  background: var(--color-surface-soft, #F4F4F5);
}
[data-cui-comp="ui-toolbar"] .fui-toolbar__overflow-panel {
  position: absolute;
  inset-block-start: calc(100% + var(--spacing-sm, 4px));
  inset-inline-end: 0;
  z-index: var(--z-dropdown, 100);
  display: flex;
  flex-direction: column;
  gap: var(--spacing-sm, 4px);
  min-inline-size: max-content;
  max-inline-size: min(var(--ui-toolbar-overflow-max-width, 22rem), calc(100vi - var(--spacing-2xl, 32px)));
  padding: var(--spacing-sm, 4px);
  background: var(--color-surface, #FFFFFF);
  border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
  border-radius: var(--radii-lg, 10px);
  box-shadow: var(--shadow-md, 0 8px 24px rgba(0, 0, 0, 0.12));
  translate: var(--hui-panel-shift, 0px) 0;
}
[data-cui-comp="ui-toolbar"] .fui-toolbar__overflow:not([open]) > .fui-toolbar__overflow-panel {
  display: none;
}
[data-cui-comp="ui-toolbar"] .fui-toolbar__overflow-panel > .fui-toolbar__group {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--spacing-md, 8px);
}
[data-cui-comp="ui-toolbar"] .fui-toolbar__overflow-panel > .fui-toolbar__group:has(+ .fui-toolbar__group) {
  padding-block-end: var(--spacing-sm, 4px);
  border-block-end: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
}
@supports (anchor-name: --a) and (position-area: block-end span-inline-start) {
  [data-cui-comp="ui-toolbar"] .fui-toolbar__overflow { anchor-scope: --hui-disclosure; }
  [data-cui-comp="ui-toolbar"] .fui-toolbar__overflow > .fui-toolbar__overflow-trigger { anchor-name: --hui-disclosure; }
  [data-cui-comp="ui-toolbar"] .fui-toolbar__overflow > .fui-toolbar__overflow-panel[popover] {
    position-anchor: --hui-disclosure;
    position: fixed;
    inset: auto;
    margin: var(--spacing-sm, 4px) 0;
    overflow: visible;
    color: inherit;
    translate: none;
    position-area: block-end span-inline-start;
    position-try-fallbacks: flip-block, flip-inline, flip-block flip-inline;
  }
}`
}
