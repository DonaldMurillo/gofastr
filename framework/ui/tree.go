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

var treeStyle = registry.RegisterStyle("ui-tree", treeCSS)

func treeCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-tree"], [data-cui-comp="ui-tree"] .fui-tree__group {
  list-style: none;
  margin: 0;
  padding: 0;
}
[data-cui-comp="ui-tree"] {
  --fui-tree-row-px: var(--ui-tree-row-padding-x, var(--spacing-md, 8px));
  --fui-tree-row-py: var(--ui-tree-row-padding-y, var(--spacing-xs, 2px));
  --fui-tree-gap: var(--ui-tree-gap, calc(var(--spacing-sm, 4px) * 1.5));
  --fui-tree-toggle: var(--ui-tree-toggle-size, 1.25rem);
  --fui-tree-icon: var(--ui-tree-icon-size, 1rem);
  font-size: var(--text-sm, 0.875rem);
}
[data-cui-comp="ui-tree"].fui-tree--compact {
  --ui-tree-row-height: 1.75rem;
  --ui-tree-row-padding-x: var(--spacing-sm, 4px);
  --ui-tree-row-padding-y: 0px;
  --ui-tree-indent: var(--spacing-sm, 4px);
  --ui-tree-gap: var(--spacing-sm, 4px);
}
/* Nested groups align their subtle vertical guide straight below their
   parent branch's caret center, and indent children cleanly to the right. */
[data-cui-comp="ui-tree"] .fui-tree__group {
  margin-inline-start: calc(var(--fui-tree-row-px) + var(--fui-tree-toggle) / 2);
  padding-inline-start: var(--ui-tree-indent, var(--spacing-md, 8px));
  border-inline-start: var(--stroke-thin, 1px) solid var(--ui-tree-guide-color, var(--color-border, #E4E4E7));
}
[data-cui-comp="ui-tree"] .fui-tree__group[hidden] { display: none; }
[data-cui-comp="ui-tree"] .fui-tree__item { display: block; }
[data-cui-comp="ui-tree"] .fui-tree__row {
  display: flex;
  align-items: center;
  gap: var(--fui-tree-gap);
  min-block-size: var(--ui-tree-row-height, 2rem);
  padding: var(--fui-tree-row-py) var(--fui-tree-row-px);
  border-radius: var(--radii-sm, 6px);
}
/* Leaf rows have no caret toggle; reserve the caret slot so sibling folders
   and files align on the exact same vertical column at every depth. */
[data-cui-comp="ui-tree"] .fui-tree__item:not([aria-expanded]) > .fui-tree__row {
  padding-inline-start: calc(var(--fui-tree-row-px) + var(--fui-tree-toggle) + var(--fui-tree-gap));
}
/* Focus ring only on keyboard focus — the roving tabindex means one item
   ALWAYS carries tabindex="0", and pointer clicks on a row or toggle should
   not leave a persistent focus ring. */
[data-cui-comp="ui-tree"] .fui-tree__item:focus-visible > .fui-tree__row,
[data-cui-comp="ui-tree"] .fui-tree__item > .fui-tree__row:has(:focus-visible) {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: calc(-1 * var(--stroke-focus-offset, 2px));
}
[data-cui-comp="ui-tree"] .fui-tree__item[aria-expanded] > .fui-tree__row {
  cursor: pointer;
}
[data-cui-comp="ui-tree"] .fui-tree__item[aria-selected="true"] > .fui-tree__row {
  background: var(--color-surface-soft, #F4F4F5);
  font-weight: var(--font-weight-semibold);
}
@media (forced-colors: active) {
  [data-cui-comp="ui-tree"] .fui-tree__item[aria-selected="true"] > .fui-tree__row {
    outline: var(--stroke-thick, 2px) solid Highlight;
    outline-offset: calc(-1 * var(--stroke-thick, 2px));
  }
}
[data-cui-comp="ui-tree"] .fui-tree__toggle {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: 0 0 var(--fui-tree-toggle);
  inline-size: var(--fui-tree-toggle);
  block-size: var(--fui-tree-toggle);
  overflow: hidden;
  padding: 0;
  border: none;
  background: transparent;
  color: var(--color-text-muted, #52525B);
  font: inherit;
  font-size: var(--text-xs, 0.75rem);
  cursor: pointer;
  transition: transform var(--duration-fast, 150ms) var(--easing-ease-out, ease);
}
[data-cui-comp="ui-tree"] .fui-tree__toggle :where(svg, img) {
  inline-size: var(--ui-tree-toggle-icon-size, 0.875rem);
  block-size: var(--ui-tree-toggle-icon-size, 0.875rem);
  max-inline-size: 100%;
  max-block-size: 100%;
  display: block;
  object-fit: contain;
  flex-shrink: 0;
  pointer-events: none;
}
[data-cui-comp="ui-tree"]:dir(rtl) .fui-tree__item[aria-expanded="false"] > .fui-tree__row > .fui-tree__toggle {
  transform: rotate(180deg);
}
[data-cui-comp="ui-tree"] .fui-tree__item[aria-expanded="true"] > .fui-tree__row > .fui-tree__toggle {
  transform: rotate(90deg);
}
/* Node icon box: fixed dimensions + SVG/img normalization ensure raw,
   unsized, or external SVGs/images reserve their exact box on first paint
   without pop-in, layout shift, or row blow-up. */
[data-cui-comp="ui-tree"] .fui-tree__icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: 0 0 var(--fui-tree-icon);
  inline-size: var(--fui-tree-icon);
  block-size: var(--fui-tree-icon);
  overflow: hidden;
  color: var(--color-text-muted, #52525B);
  pointer-events: none;
}
[data-cui-comp="ui-tree"] .fui-tree__icon :where(svg, img) {
  inline-size: 100%;
  block-size: 100%;
  max-inline-size: 100%;
  max-block-size: 100%;
  display: block;
  object-fit: contain;
  flex-shrink: 0;
}
[data-cui-comp="ui-tree"] .fui-tree__label {
  color: var(--color-text, #09090B);
  text-decoration: none;
  flex: 1 1 auto;
  min-inline-size: 0;
  /* The label is a flex item (blockified), so axe's target-size rule
     measures it — unlike inline links, which the rule skips. Give it the
     WCAG 2.2 24px floor; align-content centers it in the row while
     keeping text-overflow ellipsis intact. */
  min-block-size: var(--spacing-xl, 24px);
  align-content: center;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
@media (pointer: coarse) {
  [data-cui-comp="ui-tree"] .fui-tree__row {
    min-block-size: max(var(--ui-tree-row-height, 0px), var(--spacing-touch-target, 44px));
    padding-block: 0;
  }
  [data-cui-comp="ui-tree"] .fui-tree__toggle {
    align-self: stretch;
    block-size: auto;
  }
  [data-cui-comp="ui-tree"] a.fui-tree__label {
    align-self: stretch;
    min-block-size: max(var(--ui-tree-row-height, 0px), var(--spacing-touch-target, 44px));
  }
}
@media (hover: hover) {
  [data-cui-comp="ui-tree"] .fui-tree__row:hover {
    background: var(--color-surface-soft, #F4F4F5);
  }
  [data-cui-comp="ui-tree"] a.fui-tree__label:hover { text-decoration: underline; }
}
`
}
