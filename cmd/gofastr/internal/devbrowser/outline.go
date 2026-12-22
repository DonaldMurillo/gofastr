package devbrowser

import (
	"context"
	"fmt"
	"strings"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

const (
	outlineBytes = 24 << 10
	outlineName  = 200
)

// outline is the page's accessibility tree as an indented list, one element a line, each with the reference that
// Act and Screenshot take. It is what a screen reader is told, so a control missing here is missing for it too.
func outline(tab context.Context, origin string) (string, error) {
	tree, err := chromedp.Call(tab, accessibility.GetFullAXTree, accessibility.GetFullAXTreeParams{})
	if err != nil {
		return "", err
	}
	w := outliner{origin: origin, nodes: map[accessibility.NodeID]*accessibility.Node{}}
	for _, n := range tree.Nodes {
		w.nodes[n.NodeID] = n
	}
	if len(tree.Nodes) > 0 {
		w.walk(tree.Nodes[0], 0, "")
	}
	return w.text.String(), nil
}

type outliner struct {
	origin string
	nodes  map[accessibility.NodeID]*accessibility.Node
	text   strings.Builder
	full   bool
}

// skippedRoles say nothing a reader needs; their children are listed in their place.
var skippedRoles = map[string]bool{
	"": true, "none": true, "generic": true, "RootWebArea": true, "InlineTextBox": true, "LineBreak": true, "ListMarker": true,
	"paragraph": true, "LabelText": true,
}

func (w *outliner) walk(n *accessibility.Node, depth int, parentName string) {
	if w.full {
		return
	}
	role, name := axText(n.Role), strings.Join(strings.Fields(axText(n.Name)), " ")
	// Text that only repeats its parent's name is the parent's label.
	shown := !n.Ignored && !skippedRoles[role] && !(role == "StaticText" && (name == "" || strings.Contains(parentName, name)))
	if shown {
		w.line(n, role, name, depth)
		depth++
		parentName = name
	}
	if role == "StaticText" {
		return
	}
	for _, id := range n.ChildIDs {
		if child := w.nodes[id]; child != nil {
			w.walk(child, depth, parentName)
		}
	}
}

func (w *outliner) line(n *accessibility.Node, role, name string, depth int) {
	if w.text.Len() > outlineBytes {
		w.full = true
		w.text.WriteString("… the page goes on; read one part with browser_page and a target\n")
		return
	}
	w.text.WriteString(strings.Repeat("  ", depth))
	name = textsafe.Truncate(name, outlineName)
	if role == "StaticText" {
		fmt.Fprintf(&w.text, "- %q\n", name)
		return
	}
	fmt.Fprintf(&w.text, "- %s", role)
	if name != "" {
		fmt.Fprintf(&w.text, " %q", name)
	}
	if n.BackendDOMNodeID != 0 {
		fmt.Fprintf(&w.text, " [e%d]", n.BackendDOMNodeID)
	}
	if v := axText(n.Value); v != "" {
		fmt.Fprintf(&w.text, " value=%q", textsafe.Truncate(v, outlineName))
	}
	for _, p := range n.Properties {
		w.text.WriteString(axState(string(p.Name), strings.TrimPrefix(axText(p.Value), w.origin)))
	}
	w.text.WriteString("\n")
}

// axState is how a property reads in a line, empty for one that is off or says nothing new.
func axState(name, value string) string {
	switch name {
	case "disabled", "required", "readonly", "selected", "focused", "modal", "busy":
		if value == "true" {
			return " " + name
		}
	case "checked", "expanded", "pressed", "level", "url":
		return fmt.Sprintf(" %s=%s", name, value)
	case "invalid":
		if value != "false" {
			return " invalid"
		}
	}
	return ""
}

func axText(v *accessibility.Value) string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var out any
	if jsonexact.Unmarshal(v.Value, &out) != nil || out == nil {
		return ""
	}
	return fmt.Sprint(out)
}
