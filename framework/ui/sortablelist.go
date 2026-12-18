package ui

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// SortableItem is one row: Key orders it on the server, Label names it.
type SortableItem = headless.SortableItem

// SortableListConfig configures one list.
type SortableListConfig struct {
	// Items are the rows in order; an empty list stays a drop target.
	Items []SortableItem
	// Label is the list's accessible name. Required.
	Label string
	Name  string
	// RPCPath is POSTed the new key order after a move.
	RPCPath string
	// Group links columns of one board; Container names this column.
	Group     string
	Container string
	// Version is the optimistic-concurrency token the rows were read
	// at; a 409 then fetches ConflictRPC instead of rolling back.
	Version string
	// ConflictRPC answers fresh rows (SortableListItems) on a 409.
	ConflictRPC string
	// InteractiveItems is for rows that hold links, buttons or fields:
	// the list keeps plain list semantics and each row's grip is a named
	// button that alone moves the row. Set it on the ConflictRPC's
	// SortableListItems too, so the refreshed rows match.
	InteractiveItems bool
	ID               string
	Class            string
	// ExtraAttrs land on the wrapper, minus class, id and aria-label.
	ExtraAttrs html.Attrs
	Ctx        context.Context
}

// sortableListParts is the props and part classes both sortable render
// entry points share. The caller that renders the wrapper appends cfg.Class.
func sortableListParts(cfg SortableListConfig) (headless.SortableListProps, headless.Classes) {
	classes := headless.Classes{
		headless.PartRoot:         "fui-sortablelist",
		headless.PartSortableItem: "fui-sortablelist__item",
		headless.PartSortableGrip: "fui-sortablelist__grip",
		headless.PartLabel:        "fui-sortablelist__label",
	}
	if cfg.InteractiveItems {
		classes[headless.PartRoot] += " fui-sortablelist--interactive"
	}
	return headless.SortableListProps{
		InteractiveItems: cfg.InteractiveItems,
		Items:            cfg.Items,
		Label:            cfg.Label,
		Name:             cfg.Name,
		RPCPath:          cfg.RPCPath,
		Group:            cfg.Group,
		Container:        cfg.Container,
		Version:          cfg.Version,
		ConflictRPC:      cfg.ConflictRPC,
		ID:               cfg.ID,
		ExtraAttrs:       headless.Safe(cfg.ExtraAttrs, "class", "id", "aria-label"),
		Strings:          StringsFor(cfg.Ctx),
	}, classes
}

// SortableList renders headless.SortableList: an <ol> reordered by drag
// or keyboard, kept locally, submitted with a form (Name) or saved on drop (RPCPath).
func SortableList(cfg SortableListConfig) render.HTML {
	props, classes := sortableListParts(cfg)
	if cfg.Class != "" {
		classes[headless.PartRoot] += " " + cfg.Class
	}
	out := headless.SortableList(props, classes)
	return sortablelistStyle.WrapHTML(out)
}

// SortableListItems renders the rows alone, for a ConflictRPC response.
func SortableListItems(cfg SortableListConfig) render.HTML {
	props, classes := sortableListParts(cfg)
	return headless.SortableItems(props, classes)
}

// RenewSortableVersion sends a versioned list the server's current
// version; call it on a move's 2xx and on the ConflictRPC response.
func RenewSortableVersion(w http.ResponseWriter, version string) {
	headless.RenewSortableVersion(w, version)
}

var sortablelistStyle = registry.RegisterStyle("ui-sortablelist", sortablelistCSS)

func sortablelistCSS(theme style.Theme) string {
	return `[data-cui-comp="ui-sortablelist"] {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  align-content: start;
  gap: var(--spacing-sm, 4px);
  /* An empty column keeps a row's height, so a pointer can drop on it. */
  min-block-size: var(--spacing-touch-target, 44px);
  border-radius: var(--radii-md, 8px);
}
/* The drag marks where the row would land: a line in the gap above or
   below a row, or an outline round a list with no other row. Borders
   and outlines, so the marks survive forced colours. */
[data-cui-comp="ui-sortablelist"].is-drop-target {
  outline: var(--stroke-thick, 2px) dashed var(--color-primary, #18181B);
  outline-offset: var(--stroke-focus-offset, 2px);
}
:where([data-cui-comp="ui-sortablelist"]) .fui-sortablelist__item {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm, 4px);
  padding: var(--spacing-sm, 4px) var(--spacing-md, 8px);
  background: var(--color-surface, #FFFFFF);
  border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
  border-radius: var(--radii-md, 8px);
  box-shadow: var(--shadow-xs);
  font-size: var(--text-sm, 0.875rem);
  cursor: default;
  user-select: none;
  min-block-size: var(--spacing-touch-target, 44px);
  position: relative;
}
[data-cui-comp="ui-sortablelist"] .fui-sortablelist__item:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
[data-cui-comp="ui-sortablelist"] .fui-sortablelist__item.is-grabbed {
  background: color-mix(in oklab, var(--color-primary, #18181B) 12%, transparent);
  border-color: var(--color-primary, #18181B);
  cursor: grabbing;
}
[data-cui-comp="ui-sortablelist"] .fui-sortablelist__item.is-dragging {
  border-style: dashed;
  box-shadow: none;
  opacity: var(--opacity-disabled, 0.5);
}
.hui-sortable-preview[popover] {
  position: fixed;
  inset-block: 0 auto;
  inset-inline: 0 auto;
  margin: 0;
  box-sizing: border-box;
  pointer-events: none;
  user-select: none;
  max-inline-size: min(var(--ui-sortablelist-preview-width, 24rem), 100vw - var(--spacing-lg, 16px));
  max-block-size: 40dvh;
  overflow: hidden;
  overflow-wrap: anywhere;
  padding: calc(var(--spacing-sm, 4px) + var(--spacing-md, 8px)) var(--spacing-lg, 16px);
  border: var(--stroke-thin, 1px) solid color-mix(in oklab, var(--color-info) 32%, var(--color-border));
  border-inline-start: var(--spacing-sm, 4px) solid var(--color-info);
  border-radius: var(--radii-lg, 10px);
  background: color-mix(in oklab, var(--color-info) 4%, var(--color-surface));
  color: var(--color-text);
  font-size: var(--text-sm, 0.875rem);
  font-weight: var(--font-weight-medium);
  box-shadow: var(--shadow-lg), var(--shadow-sm);
}
@media (prefers-reduced-motion: no-preference) {
  .hui-sortable-preview[popover] {
    transition: opacity var(--duration-fast, 150ms) var(--easing-ease-out, ease-out);
    @starting-style { opacity: 0; }
  }
}
[data-cui-comp="ui-sortablelist"] .fui-sortablelist__item:is(.is-drop-before, .is-drop-after)::before {
  content: "";
  position: absolute;
  inset-inline: 0;
  inset-block-start: calc(-1 * (var(--spacing-sm, 4px) + var(--stroke-thick, 2px)) / 2 - var(--stroke-thin, 1px));
  border-block-start: var(--stroke-thick, 2px) solid var(--color-info);
  pointer-events: none;
}
[data-cui-comp="ui-sortablelist"] .fui-sortablelist__item.is-drop-after::before {
  inset-block-start: auto;
  inset-block-end: calc(-1 * (var(--spacing-sm, 4px) + var(--stroke-thick, 2px)) / 2 - var(--stroke-thin, 1px));
}
[data-cui-comp="ui-sortablelist"] .fui-sortablelist__grip {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: var(--ui-sortablelist-grip-size, 28px);
  height: var(--ui-sortablelist-grip-size, 28px);
  padding: 0;
  background: transparent;
  border: 0;
  color: var(--color-text-muted, #52525B);
  cursor: grab;
  /* The grip alone is the drag handle: a touch there drags, a touch on
     the rest of the row scrolls the page. */
  touch-action: none;
}
[data-cui-comp="ui-sortablelist"] .fui-sortablelist__item:active .fui-sortablelist__grip {
  cursor: grabbing;
}
/* Interactive rows: the row's text stays selectable for the links and
   fields in it, and the grip is a button as tall as the touch floor,
   with a hover fill and a focus ring. */
[data-cui-comp="ui-sortablelist"].fui-sortablelist--interactive .fui-sortablelist__item {
  user-select: auto;
}
[data-cui-comp="ui-sortablelist"] button.fui-sortablelist__grip {
  flex: none;
  min-block-size: var(--spacing-touch-target, 44px);
  min-inline-size: var(--ui-sortablelist-grip-size, 28px);
  border-radius: var(--radii-sm, 6px);
  font: inherit;
}
[data-cui-comp="ui-sortablelist"] button.fui-sortablelist__grip:hover {
  background: var(--color-surface-soft, #F4F4F5);
  color: var(--color-text, #09090B);
}
[data-cui-comp="ui-sortablelist"] button.fui-sortablelist__grip:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
@media ` + style.BelowMD(theme) + `, (pointer: coarse) {
  [data-cui-comp="ui-sortablelist"] .fui-sortablelist__grip {
    --ui-sortablelist-grip-size: var(--spacing-touch-target, 44px);
    flex-shrink: 0;
  }
}
[data-cui-comp="ui-sortablelist"] .fui-sortablelist__label {
  font-weight: var(--font-weight-medium);
  color: var(--color-text, #09090B);
}
/* The live region the module mints carries its own hook: clip it out
   of the view here rather than with an inline style, which the CSP
   posture drops. */
[data-hui-sortable-live] {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: clip;
  clip-path: inset(50%);
  white-space: nowrap;
}`
}
