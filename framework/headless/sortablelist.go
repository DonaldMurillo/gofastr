package headless

import (
	"net/http"
	"net/url"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// sortableGripIcon is the six-dot grip: a sized svg, aria-hidden as decoration.
const sortableGripIcon render.HTML = `<svg width="14" height="14" viewBox="0 0 14 14" fill="currentColor" aria-hidden="true" xmlns="http://www.w3.org/2000/svg"><circle cx="5" cy="3" r="1.2"/><circle cx="5" cy="7" r="1.2"/><circle cx="5" cy="11" r="1.2"/><circle cx="9" cy="3" r="1.2"/><circle cx="9" cy="7" r="1.2"/><circle cx="9" cy="11" r="1.2"/></svg>`

// SortableList parts.
const (
	PartSortableItem Part = "sortable-item"
	PartSortableGrip Part = "sortable-grip"
)

// SortableItem is one row.
type SortableItem struct {
	Key     string      // required: the server applies the order by it; data, rendered escaped and scrubbed
	Label   string      // required: the row's text and its drag name
	Content render.HTML // replaces the label as the row's body; the grip and announcements keep Label
	Preview render.HTML
}

// SortableListProps configures one list.
type SortableListProps struct {
	Name        string
	Items       []SortableItem // in initial order; may be empty, and an empty list stays a drop target
	Label       string         // required: the list's accessible name
	RPCPath     string         // POSTed after every reorder: order, container, version and moved
	Group       string         // the board id linked lists share; rows move between lists of one Group
	Container   string         // this column's id, sent as the container field
	Version     string         // the concurrency token the rows rendered at; a 409 takes the conflict path
	ConflictRPC string         // GET on a 409: its rows replace the list's and its version the token
	// InteractiveItems lets rows hold controls; only a row's grip button moves it.
	InteractiveItems bool

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts // nothing is fillable
	Strings *Strings
}

// sortableVersionHeader carries a renewed version, percent-encoded because header values are Latin-1.
const sortableVersionHeader = "X-Gofastr-Sortable-Version"

// RenewSortableVersion sets the version the server holds now on w: call it on the 2xx
// that accepts a move and on the ConflictRPC response. An empty version sets nothing.
func RenewSortableVersion(w http.ResponseWriter, version string) {
	if version == "" {
		return
	}
	w.Header().Set(sortableVersionHeader, url.PathEscape(version))
}

// SortableList renders the list.
func SortableList(p SortableListProps, s Classes) render.HTML {
	ensureSortableListBehavior()
	ensureSortableDragBehavior()
	b := p.Parts.Box(s)
	return b.El("ol", PartRoot, sortableRootAttrs(p), sortableRows(p, b, false)...)
}

// SortableItems renders the rows without the <ol>, the fragment a ConflictRPC answers with.
func SortableItems(p SortableListProps, s Classes) render.HTML {
	return render.Join(sortableRows(p, p.Parts.Box(s), true)...)
}

func sortableRootAttrs(p SortableListProps) html.Attrs {
	checkLabel("SortableList", "Label", p.Label)
	role := "listbox"
	if p.InteractiveItems {
		role = ""
	}
	if p.Name != "" && p.RPCPath != "" {
		panic("headless: SortableList accepts Name or RPCPath, not both")
	}
	if p.RPCPath != "" {
		checkSameOrigin("SortableList", "RPCPath", p.RPCPath)
	}
	if p.ConflictRPC != "" {
		checkSameOrigin("SortableList", "ConflictRPC", p.ConflictRPC)
	}
	w := p.Strings.readOnly()
	return Mark(putKV(rootAttrs(p.ExtraAttrs, p.ID, "aria-label", "id", "role"),
		"aria-label", p.Label, "role", role,
		"data-hui-sortable-name", p.Name, "data-hui-sortable-rpc", p.RPCPath,
		"data-hui-sortable-group", p.Group, "data-hui-sortable-container", p.Container,
		"data-hui-sortable-version", p.Version, "data-hui-sortable-conflict", p.ConflictRPC,
		"data-hui-sortable-s-grabbed", w.SortableGrabbed, "data-hui-sortable-s-position", w.SortablePosition,
		"data-hui-sortable-s-moved", w.SortableMoved, "data-hui-sortable-s-saved", w.SortableSaved,
		"data-hui-sortable-s-reverted", w.SortableReverted, "data-hui-sortable-s-cancelled", w.SortableCancelled,
		"data-hui-sortable-s-conflict-reverted", w.SortableConflictReverted, "data-hui-sortable-s-conflict-refreshed", w.SortableConflictRefreshed,
	), "data-hui-sortable")
}

func sortablePreview(item SortableItem, attrs html.Attrs) render.HTML {
	if item.Preview != "" {
		return html.Template(html.TemplateConfig{ExtraAttrs: Mark(nil, "data-hui-sortable-preview")}, item.Preview)
	}
	if item.Content != "" {
		attrs["data-hui-sortable-preview"] = scrubControlBytes(item.Label)
	}
	return ""
}

func sortableRowBody(b Box, it SortableItem, fragment bool, liOwn, gripOwn html.Attrs) (html.Attrs, html.Attrs, render.HTML) {
	body := it.Content
	switch {
	case body != "":
		gripOwn = Internal(gripOwn)
	case fragment || it.Preview != "":
		gripOwn = Internal(gripOwn)
		body = b.El("span", PartLabel, Internal(nil), render.Text(scrubControlBytes(it.Label)))
	default:
		liOwn = Internal(liOwn)
		body = b.El("span", PartLabel, nil, render.Text(scrubControlBytes(it.Label)))
	}
	return liOwn, gripOwn, body
}

// sortableRows renders the rows; fragment is true when they have no wrapping <ol>.
func sortableRows(p SortableListProps, b Box, fragment bool) []render.HTML {
	w := p.Strings.readOnly()
	rows := make([]render.HTML, 0, len(p.Items))
	for _, it := range p.Items {
		if it.Key == "" {
			panic("headless: SortableList item Key is required — the server applies the new order by these keys; an empty key orders nothing")
		}
		checkLabel("SortableList item "+it.Key, "Label", it.Label)
		dragLabel := w.fill(w.SortableDragLabel, "label", scrubControlBytes(it.Label))
		if p.InteractiveItems {
			liOwn := Mark(kv("data-hui-sort-key", scrubControlBytes(it.Key)), "data-hui-sortable-item")
			gripOwn := Mark(kv("type", "button", "aria-label", dragLabel, "aria-pressed", "false"), "data-hui-sortable-grip")
			liOwn, gripOwn, body := sortableRowBody(b, it, fragment, liOwn, gripOwn)
			rows = append(rows, b.El("li", PartSortableItem, liOwn, b.El("button", PartSortableGrip, gripOwn, sortableGripIcon), body, sortablePreview(it, liOwn), sortableField(p, liOwn)))
			continue
		}
		liOwn := Mark(kv("role", "option", "aria-roledescription", w.SortableItemRole, "aria-label", dragLabel, "data-hui-sort-key", scrubControlBytes(it.Key), "tabindex", "0"), "data-hui-sortable-item")
		gripOwn := Mark(kv("aria-hidden", "true"), "data-hui-sortable-grip")
		liOwn, gripOwn, body := sortableRowBody(b, it, fragment, liOwn, gripOwn)
		rows = append(rows, b.El("li", PartSortableItem, liOwn, b.El("span", PartSortableGrip, gripOwn, sortableGripIcon), body, sortablePreview(it, liOwn), sortableField(p, liOwn)))
	}
	return rows
}

// sortableField closes the row, where the module renames it on a crossing.
func sortableField(p SortableListProps, liOwn html.Attrs) render.HTML {
	if p.Name == "" {
		return ""
	}
	return html.Input(html.InputConfig{Type: "hidden", Name: p.Name, Value: liOwn["data-hui-sort-key"], ExtraAttrs: Internal(nil)})
}

func registerSpec_sortablelist_1() {
	registerBuiltin(Spec{
		Name:    "SortableList",
		Anatomy: []Part{PartRoot, PartSortableItem, PartSortableGrip, PartLabel},
		Hooks: []string{
			"data-hui-sortable", "data-hui-sortable-item", "data-hui-sortable-grip", "data-hui-sort-key",
			"data-hui-sortable-rpc", "data-hui-sortable-group", "data-hui-sortable-name",
			"data-hui-sortable-container", "data-hui-sortable-version", "data-hui-sortable-conflict", "data-hui-sortable-preview",
			"data-hui-sortable-s-grabbed", "data-hui-sortable-s-position", "data-hui-sortable-s-moved", "data-hui-sortable-s-saved",
			"data-hui-sortable-s-reverted", "data-hui-sortable-s-cancelled",
			"data-hui-sortable-s-conflict-reverted", "data-hui-sortable-s-conflict-refreshed",
		},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return SortableList(SortableListProps{Label: "Priorities", RPCPath: "/api/reorder", Items: []SortableItem{{Key: "a", Label: "First"}, {Key: "b", Label: "Second"}}, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("a single list",
					"the rows are a plain ordered list a reader without script sees whole; the row is the keyboard control and its grip the pointer handle, and the modules own the moves, the announcements and the commit the server stays authoritative over",
					SortableList(SortableListProps{Label: "Priorities", RPCPath: "/api/reorder", Items: []SortableItem{{Key: "a", Label: "First"}, {Key: "b", Label: "Second"}}}, s)),
				specCase("a draft in a form", "each row submits its own key in document order without splitting keys on commas",
					SortableList(SortableListProps{Label: "Priorities", Name: "rank", Items: []SortableItem{{Key: "a,b", Label: "First"}, {Key: "c", Label: "Second"}}}, s)),
				specCase("a linked column on a kanban board",
					"one column of a board: the shared Group lets rows cross between lists, the Container routes the write, and Version plus the conflict endpoint reconcile a 409 with the server's own rows instead of a rollback",
					SortableList(SortableListProps{Label: "To do", Group: "board-1", Container: "todo", RPCPath: "/api/move", Version: "v1", ConflictRPC: "/api/conflict?col=todo", Items: []SortableItem{{Key: "k1", Label: "Design API", Preview: render.Tag("strong", nil, render.Text("API design"))}}}, s)),
				specCase("an empty column", "a list with no rows is still a valid drop target: the kanban's empty column accepts a dragged row, so the wrapper renders and the rows are simply absent",
					SortableList(SortableListProps{Label: "Done", Group: "board-1", Container: "done", RPCPath: "/api/move"}, s)),
				specCase("a list of interactive cards",
					"rows that hold links and buttons cannot be listbox options, so the list keeps its native list semantics and each row's grip is a named button that alone moves it; the card's own controls keep their tab stops and keys",
					SortableList(SortableListProps{Label: "Backlog", RPCPath: "/api/reorder", InteractiveItems: true, Items: []SortableItem{
						{Key: "a", Label: "First", Content: render.Join(render.Text("First "), Button(ButtonProps{Label: "Assign", Variant: "secondary"}, k.For("Button")))},
						{Key: "b", Label: "Second"},
					}}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name:    "SortableItems",
		Anatomy: []Part{PartSortableItem, PartSortableGrip, PartLabel},
		Hooks:   []string{"data-hui-sortable-item", "data-hui-sortable-grip", "data-hui-sort-key", "data-hui-sortable-preview"},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("the reconciliation fragment",
					"a versioned 409 replaces the list's rows with the server's own — this is that fragment, the rows without the wrapper (empty items render it empty, a column honestly emptied)",
					SortableItems(SortableListProps{Label: "To do", Items: []SortableItem{{Key: "k1", Label: "Design API", Preview: render.Tag("strong", nil, render.Text("API design"))}, {Key: "k2", Label: "Write tests"}}}, s)),
				specCase("the reconciliation fragment of interactive cards",
					"an InteractiveItems list's conflict refresh answers rows of the same shape, each with its grip button",
					SortableItems(SortableListProps{Label: "To do", InteractiveItems: true, Items: []SortableItem{{Key: "k1", Label: "Design API"}}}, s)),
			}
		},
	})
}
