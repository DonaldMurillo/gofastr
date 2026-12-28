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
	// InteractiveItems lets rows hold controls; only a row's grip moves it.
	// Set it on the ConflictRPC's SortableListItems too.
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
		Strings:          stringsForReadOnly(cfg.Ctx),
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

var sortablelistStyle = registry.LazyStyle{Name: "ui-sortablelist", CSS: sortablelistCSS}

func sortablelistCSS(theme style.Theme) string {
	return staticCSS("sortablelist.css") + style.BelowMD(theme) + staticCSS("sortablelist_2.css")
}
