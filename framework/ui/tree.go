package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// TreeItem is one entry in the tree.
type TreeItem = headless.TreeNode

// TreeConfig configures a tree.
type TreeConfig struct {
	// Label names the role="tree" wrapper. Required.
	Label string
	// Items are the root entries. Required.
	Items []TreeItem
	// ToggleIcon replaces the default chevron-right branch caret with any ui.Icon or custom SVG.
	ToggleIcon render.HTML
	// Compact tightens row height and padding for dense navigation or inspector trees.
	Compact bool
	// LazySignalPrefix is required when an item uses LazyPath.
	LazySignalPrefix string
	ID               string
	Class            string
	// ExtraAttrs land on the wrapper, minus class, id and aria-label.
	ExtraAttrs html.Attrs
}

// Tree renders headless.Tree, a WAI-ARIA treeview whose leaf links and
// static branches work without script.
func Tree(cfg TreeConfig) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:       "fui-tree",
		headless.PartTreeItem:   "fui-tree__item",
		headless.PartTreeRow:    "fui-tree__row",
		headless.PartTreeToggle: "fui-tree__toggle",
		headless.PartTreeIcon:   "fui-tree__icon",
		headless.PartTreeGroup:  "fui-tree__group",
		headless.PartLabel:      "fui-tree__label",
	}
	if cfg.Compact {
		classes[headless.PartRoot] += " fui-tree--compact"
	}
	if cfg.Class != "" {
		classes[headless.PartRoot] += " " + cfg.Class
	}
	toggleIcon := cfg.ToggleIcon
	if toggleIcon == "" {
		toggleIcon = headless.Own(Icon("chevron-right", IconConfig{Size: "14"}))
	}
	out := headless.Tree(headless.TreeProps{
		Label:            cfg.Label,
		Nodes:            cfg.Items,
		ToggleIcon:       toggleIcon,
		LazySignalPrefix: cfg.LazySignalPrefix,
		ID:               cfg.ID,
		ExtraAttrs:       headless.Safe(cfg.ExtraAttrs, "class", "id", "aria-label"),
	}, classes)
	return treeStyle.WrapHTML(out)
}

var treeStyle = registry.LazyStyle{Name: "ui-tree", CSS: treeCSS}

func treeCSS(_ style.Theme) string {
	return staticCSS("tree.css")
}
