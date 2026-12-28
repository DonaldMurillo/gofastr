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
	props.Strings = stringsForReadOnly(ctx)
	classes[headless.PartToolbarOverflow] = "fui-toolbar__overflow"
	classes[headless.PartToolbarOverflowTrigger] = "fui-toolbar__overflow-trigger"
	classes[headless.PartToolbarOverflowPanel] = "fui-toolbar__overflow-panel"
}

var toolbarStyle = registry.LazyStyle{Name: "ui-toolbar", CSS: toolbarCSS}

func toolbarCSS(_ style.Theme) string {
	return staticCSS("toolbar.css")
}
