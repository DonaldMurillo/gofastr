package headless

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Tree parts. The row holds the toggle, optional icon, and label; the group is a branch's child list.
const (
	PartTreeItem   Part = "tree-item"
	PartTreeRow    Part = "tree-row"
	PartTreeToggle Part = "tree-toggle"
	PartTreeIcon   Part = "tree-icon"
	PartTreeGroup  Part = "tree-group"
)

// TreeNode is one entry in the tree.
type TreeNode struct {
	ID       string      // required, unique in the tree; letters, digits, - and _ only
	Label    string      // required: the row's text
	Icon     render.HTML // optional leading icon or inline SVG (decorative, aria-hidden)
	Href     string      // makes the label a link; an unsafe one renders a plain label
	Children []TreeNode  // statically known descendants
	LazyPath string      // with no Children, the children load from here on first expand
	Expanded bool        // open on first paint; a lazy branch ignores it
	Selected bool        // aria-selected="true"
}

// TreeProps configures a tree.
type TreeProps struct {
	Label            string      // required: the tree's aria-label
	Nodes            []TreeNode  // required, at least one
	ToggleIcon       render.HTML // optional branch expand/collapse icon; empty renders "▶"
	LazySignalPrefix string      // required when a node uses LazyPath: groups bind "<prefix>-<node-id>"

	ID         string // required
	ExtraAttrs html.Attrs

	Parts Parts // nothing is fillable
}

// Tree renders the treeview.
func Tree(p TreeProps, s Classes) render.HTML {
	ensureTreeBehavior()
	if p.ID == "" {
		panic("headless: Tree requires ID — the treeitem ids and the lazy signal names hang off the tree's own identity; pass one")
	}
	checkLabel("Tree", "Label", p.Label)
	if len(p.Nodes) == 0 {
		panic("headless: Tree requires at least one Node — an empty tree is a landmark that names nothing; render nothing at all instead")
	}
	if treeNeedsSignals(p.Nodes) && p.LazySignalPrefix == "" {
		panic("headless: Tree requires LazySignalPrefix when any Node uses LazyPath — the lazily loaded group has to be bound to a signal the RPC response can swap")
	}
	ids := make([]string, 0, 8)
	treeCheckNodes("Tree", p.Nodes, &ids)
	checkNoDuplicateIDs("Tree", ids)
	b := p.Parts.Box(s)
	own := Merge(Safe(p.ExtraAttrs, "aria-label", "id"), Attrs(map[string]string{
		"id":         p.ID,
		"aria-label": p.Label,
		"role":       "tree",
	}))
	Mark(own, "data-hui-tree")

	rendered := make([]render.HTML, len(p.Nodes))
	for i, n := range p.Nodes {
		rendered[i] = treeNode(b, n, 1, i+1, len(p.Nodes), p.LazySignalPrefix, p.ToggleIcon, i == 0, true)
	}
	return b.El("ul", PartRoot, own, rendered...)
}

func treeNodesAllOwn(nodes []TreeNode, toggleIcon render.HTML) bool {
	for _, c := range nodes {
		if !treeSubtreeAllOwn(c, toggleIcon) {
			return false
		}
	}
	return true
}

func treeSubtreeAllOwn(n TreeNode, toggleIcon render.HTML) bool {
	if n.Icon != "" && !ownedSlot(n.Icon) {
		return false
	}
	if (len(n.Children) > 0 || n.LazyPath != "") && toggleIcon != "" && !ownedSlot(toggleIcon) {
		return false
	}
	return treeNodesAllOwn(n.Children, toggleIcon)
}

func treeCheckNodes(component string, nodes []TreeNode, ids *[]string) {
	for _, n := range nodes {
		checkFragmentID(component+" node", "ID", n.ID)
		checkLabel(component+" node "+n.ID, "Label", n.Label)
		*ids = append(*ids, n.ID)
		treeCheckNodes(component, n.Children, ids)
	}
}

func treeNeedsSignals(nodes []TreeNode) bool {
	for _, n := range nodes {
		if n.LazyPath != "" {
			return true
		}
		if treeNeedsSignals(n.Children) {
			return true
		}
	}
	return false
}

// treeNode renders one treeitem; only the first root row takes tabindex 0, and only root rows whose subtree holds no caller HTML carry the internal mark.
func treeNode(b Box, n TreeNode, level, pos, setSize int, signalPrefix string, toggleIcon render.HTML, firstFocusable, mark bool) render.HTML {
	isBranch := len(n.Children) > 0 || n.LazyPath != ""
	lazy := n.LazyPath != "" && len(n.Children) == 0
	expanded := n.Expanded && !lazy

	itemAttrs := treeItemAttrs(n, level, pos, setSize, isBranch, expanded, firstFocusable)
	itemOwn := mark && treeSubtreeAllOwn(n, toggleIcon)
	markKids := mark && !itemOwn
	body := []render.HTML{treeRowEl(b, n, isBranch, lazy, signalPrefix, toggleIcon, markKids)}
	if isBranch {
		body = append(body, treeGroupEl(b, n, level, expanded, lazy, signalPrefix, toggleIcon, markKids))
	}
	return b.El("li", PartTreeItem, internalIf(itemOwn, itemAttrs), body...)
}

func treeItemAttrs(n TreeNode, level, pos, setSize int, isBranch, expanded, firstFocusable bool) html.Attrs {
	attrs := Attrs(map[string]string{
		"id":            n.ID,
		"role":          "treeitem",
		"aria-level":    strconv.Itoa(level),
		"aria-posinset": strconv.Itoa(pos),
		"aria-setsize":  strconv.Itoa(setSize),
		"tabindex":      "-1",
	})
	if firstFocusable {
		attrs["tabindex"] = "0"
	}
	if isBranch {
		attrs["aria-expanded"] = strconv.FormatBool(expanded)
	}
	if n.Selected {
		attrs["aria-selected"] = "true"
	}
	return attrs
}

func treeRowEl(b Box, n TreeNode, isBranch, lazy bool, signalPrefix string, toggleIcon render.HTML, markKids bool) render.HTML {
	toggleOwn := !isBranch || toggleIcon == "" || ownedSlot(toggleIcon)
	iconOwn := n.Icon == "" || ownedSlot(n.Icon)
	rowOwn := markKids && toggleOwn && iconOwn
	markRowKids := markKids && !rowOwn

	var row []render.HTML
	if isBranch {
		row = append(row, treeToggleEl(b, n, lazy, signalPrefix, toggleIcon, markRowKids && toggleOwn))
	}
	if n.Icon != "" {
		iconAttrs := internalIf(markRowKids && iconOwn, Attrs(map[string]string{"aria-hidden": "true"}))
		row = append(row, b.El("span", PartTreeIcon, iconAttrs, n.Icon))
	}
	row = append(row, treeLabelEl(b, n, markRowKids))
	return b.El("div", PartTreeRow, internalIf(rowOwn, nil), row...)
}

func treeToggleEl(b Box, n TreeNode, lazy bool, signalPrefix string, toggleIcon render.HTML, markInternal bool) render.HTML {
	toggleAttrs := Attrs(map[string]string{
		"type":        "button",
		"aria-hidden": "true",
		"tabindex":    "-1",
	})
	Mark(toggleAttrs, "data-hui-tree-toggle")
	if lazy {
		checkSameOrigin("Tree node "+strconv.Quote(n.ID), "LazyPath", n.LazyPath)
		Mark(toggleAttrs, "data-cui-rpc")
		toggleAttrs["data-cui-rpc-method"] = "POST"
		toggleAttrs["data-cui-rpc-signal"] = signalPrefix + "-" + n.ID
		toggleAttrs["data-cui-rpc"] = n.LazyPath
	}
	glyph := toggleIcon
	if glyph == "" {
		glyph = render.Text("▶")
	}
	return b.El("button", PartTreeToggle, internalIf(markInternal, toggleAttrs), glyph)
}

func treeLabelEl(b Box, n TreeNode, markInternal bool) render.HTML {
	text := render.Text(scrubControlBytes(n.Label))
	if href := urlsafe.CleanAnchor(n.Href); href != "" {
		return b.El("a", PartLabel, internalIf(markInternal, Attrs(map[string]string{"href": href, "tabindex": "-1"})), text)
	}
	return b.El("span", PartLabel, internalIf(markInternal, nil), text)
}

func treeGroupEl(b Box, n TreeNode, level int, expanded, lazy bool, signalPrefix string, toggleIcon render.HTML, markKids bool) render.HTML {
	groupAttrs := Attrs(map[string]string{"role": "group"})
	if !expanded {
		Mark(groupAttrs, "hidden")
	}
	if lazy {
		groupAttrs["data-cui-signal"] = signalPrefix + "-" + n.ID
		groupAttrs["data-cui-signal-mode"] = "html"
	}
	groupOwn := markKids && treeNodesAllOwn(n.Children, toggleIcon)
	childMark := markKids && !groupOwn
	childRendered := make([]render.HTML, len(n.Children))
	for i, c := range n.Children {
		childRendered[i] = treeNode(b, c, level+1, i+1, len(n.Children), signalPrefix, toggleIcon, false, childMark)
	}
	return b.El("ul", PartTreeGroup, internalIf(groupOwn, groupAttrs), childRendered...)
}

func registerSpec_tree_1() {
	registerBuiltin(Spec{
		Name:    "Tree",
		Anatomy: []Part{PartRoot, PartTreeItem, PartTreeRow, PartTreeToggle, PartTreeIcon, PartTreeGroup, PartLabel},
		Hooks:   []string{"data-hui-tree", "data-hui-tree-toggle"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Tree(TreeProps{
				ID: "files", Label: "Project files",
				Nodes: []TreeNode{
					{ID: "src", Label: "src", Icon: Own(render.Text("•")), Expanded: true, Children: []TreeNode{
						{ID: "src-main", Label: "main.go", Href: "#main"},
						{ID: "src-util", Label: "util.go", Href: "#util"},
					}},
					{ID: "vendor", Label: "vendor", LazyPath: "/tree/vendor"},
				},
				LazySignalPrefix: "files-tree", Parts: parts,
			}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{{
				Name: "a tree with a selected leaf",
				Why:  "the roving tabindex puts the keyboard on the first row and aria-selected says which leaf is the current one — the whole keyboard contract is the module's, on hooks the markup carries",
				HTML: Tree(TreeProps{ID: "t", Label: "File system", Nodes: []TreeNode{
					{ID: "a", Label: "A", Href: "/a"},
					{ID: "b", Label: "B"},
					{ID: "c", Label: "C", Selected: true},
				}}, s),
			}, {
				Name: "an expanded branch",
				Why:  "children are real markup the server rendered, so a reader without script sees the whole branch — the module only moves focus and flips aria-expanded",
				HTML: Tree(TreeProps{ID: "fs", Label: "FS", Nodes: []TreeNode{
					{ID: "src", Label: "src", Expanded: true, Children: []TreeNode{
						{ID: "src-main", Label: "main.go", Href: "#main"},
						{ID: "src-util", Label: "util.go", Href: "#util"},
					}},
					{ID: "docs", Label: "docs", Children: []TreeNode{
						{ID: "docs-readme", Label: "README.md", Href: "#readme"},
					}},
				}}, s),
			}, {
				Name: "a lazy branch",
				Why:  "a branch whose children are not known at render keeps a hidden group the kernel's rpc primitive fills on first expand — the same contract the pattern shipped, on the framework's own wiring",
				HTML: Tree(TreeProps{ID: "lz", Label: "Lazy", LazySignalPrefix: "lz", Nodes: []TreeNode{
					{ID: "vendor", Label: "vendor", LazyPath: "/tree/vendor"},
				}}, s),
			}, {
				Name: "a node with an icon",
				Why:  "an optional leading icon wraps inside PartTreeIcon with aria-hidden so decorative artwork never alters the row's accessible label or type-ahead",
				HTML: Tree(TreeProps{ID: "ic", Label: "Icons", Nodes: []TreeNode{
					{ID: "dir", Label: "src", Icon: Own(render.Text("•")), Expanded: true, Children: []TreeNode{
						{ID: "file", Label: "main.go", Icon: Own(render.Text("·")), Href: "#main"},
					}},
				}}, s),
			}}
		},
	})
}
