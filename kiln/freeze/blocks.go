package freeze

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/kiln/world"
)

var specProps = map[string]map[string]string{
	"page_header": {"title": "title", "subtitle": "subtitle", "eyebrow": "eyebrow"},
	"hero":        {"title": "title", "subtitle": "subtitle", "eyebrow": "eyebrow"},
	"section": {
		"heading": "heading", "description": "description", "eyebrow": "eyebrow", "label": "label", "id": "id",
	},
	"card":        {"heading": "heading", "description": "text", "text": "text"},
	"link_button": {"label": "label", "href": "href"},
	"callout":     {"title": "title"},
	"stat_card":   {"label": "label", "value": "value"},
	"stat_row":    {"gap": "gap"},
	"stat_grid":   {"gap": "gap"},
	"stack":       {"gap": "gap", "align": "align", "justify": "justify"},
	"cluster":     {"gap": "gap", "align": "align", "justify": "justify", "no_wrap": "no_wrap"},
	"grid":        {"min": "min", "gap": "gap"},
}

var sameInBoth = map[string][]string{
	"page_header.heading_level": {"1"},
	"card.variant":              {"elevated"},
	"link_button.variant":       {"primary", "secondary", "ghost"},
	"link_button.size":          {"default"},
	"link_button.external":      {"false"},
	"callout.variant":           {"info"},
	"stat_card.direction":       {"flat"},
	"divider.orientation":       {"horizontal"},
}

func freezeNode(n world.Node, inElement bool) (block map[string]any, leftOut []string) {
	kind := world.BlockKind(n.Kind)
	_, designed := world.BlockPropNames[kind]
	block = map[string]any{"kind": n.Kind}
	label := nodeLabel(kind, n)
	var missing []string
	childrenDrawn := true
	if designed {
		n.Props = maps.Clone(n.Props)
		drawn := world.BlockProps(n)
		childrenDrawn = arrangeBlock(kind, &n, drawn, block)
		missing = spellProps(kind, n, drawn, inElement)
	}
	if !childrenDrawn {
		missing = append(missing, "children")
	}
	if len(n.Actions) > 0 {
		missing = append(missing, "actions")
	}
	if len(n.Bindings) > 0 {
		missing = append(missing, "bindings")
	}
	if len(missing) > 0 {
		leftOut = append(leftOut, fmt.Sprintf("the generated app does not draw the %s of %s: gofastr.yml cannot hold that, so add it in Go (world.json keeps it)",
			strings.Join(missing, ", "), label))
	}
	var children []any
	for _, child := range n.Children {
		c, left := freezeNode(child, inElement || !designed)
		children = append(children, c)
		if childrenDrawn {
			leftOut = append(leftOut, left...)
		}
	}
	block["props"], block["children"] = n.Props, children
	return compact(block), leftOut
}

func nodeLabel(kind string, n world.Node) string {
	kind = strings.Trim(strconv.Quote(kind), `"`)
	for _, key := range []string{"heading", "title", "label"} {
		if v := n.Props[key]; v != nil && v != "" {
			return fmt.Sprintf("%s %q", kind, world.PropText(v))
		}
	}
	return kind
}

func arrangeBlock(kind string, n *world.Node, drawn map[string]any, block map[string]any) (childrenDrawn bool) {
	switch kind {
	case "card":
		if text := drawn["text"]; text != nil && drawn["description"] != nil {
			delete(drawn, "text")
			if len(n.Children) == 0 {
				n.Children = []world.Node{{Kind: "text", Props: map[string]any{"text": world.PropText(text)}}}
			}
		}
	case "stat_row":
		if gap, _ := drawn["gap"].(string); slices.Contains([]string{"none", "xs", "sm", "lg", "xl", "2xl"}, gap) {
			block["kind"] = "stat_grid"
		}
	case "callout":
		arrangeCallout(n, drawn, block)
		return len(n.Children) == 0
	case "hero":
		arrangeHero(n)
		return len(n.Children) == 0
	case "page_header":
		return len(n.Children) == 0
	}
	return true
}

func arrangeCallout(n *world.Node, drawn map[string]any, block map[string]any) {
	if len(n.Children) == 1 {
		if text, ok := plainText(n.Children[0]); ok {
			drawn["text"], n.Children = text, nil
		}
	}
	if text := drawn["text"]; text != nil {
		block["text"] = world.PropText(text)
		for _, name := range world.BlockPropNames["callout"]["text"] {
			delete(n.Props, name)
		}
		delete(drawn, "text")
	}
}

func plainText(n world.Node) (string, bool) {
	keys := []string{"text"}
	switch n.Kind {
	case "text":
		keys = []string{"value", "text", "content"}
	case "paragraph", "p", "span":
	default:
		return "", false
	}
	if len(n.Props) != 1 || len(n.Children)+len(n.Actions)+len(n.Bindings) > 0 {
		return "", false
	}
	for _, key := range keys {
		if s, ok := n.Props[key].(string); ok && s != "" {
			return s, true
		}
	}
	return "", false
}

func arrangeHero(n *world.Node) {
	type slot struct{ variant, key string }
	slots := []slot{{"primary", "cta"}, {"secondary", "secondary"}}
	var rest []world.Node
	for _, child := range n.Children {
		label, href, variant := heroButton(child)
		at := slices.IndexFunc(slots, func(s slot) bool {
			return s.variant == variant && n.Props[s.key+"_text"] == nil
		})
		if at < 0 {
			rest = append(rest, child)
			continue
		}
		if n.Props == nil {
			n.Props = map[string]any{}
		}
		n.Props[slots[at].key+"_text"], n.Props[slots[at].key+"_href"] = label, href
		slots = slots[at+1:]
	}
	n.Children = rest
}

func heroButton(n world.Node) (label, href, variant string) {
	if world.BlockKind(n.Kind) != "link_button" || len(n.Actions)+len(n.Bindings) > 0 {
		return "", "", ""
	}
	drawn := world.BlockProps(n)
	for prop, v := range drawn {
		switch prop {
		case "label":
			label = world.PropText(v)
		case "href":
			href = world.PropText(v)
		case "variant":
			variant = world.PropText(v)
		default:
			return "", "", ""
		}
	}
	if label == "" || href == "" {
		return "", "", ""
	}
	return label, href, cmp.Or(variant, "primary")
}

func spellProps(kind string, n world.Node, drawn map[string]any, inElement bool) (missing []string) {
	held := specProps[kind]
	if kind == "section" && inElement {
		held = map[string]string{"label": "label", "id": "id"}
	}
	for _, prop := range slices.Sorted(maps.Keys(drawn)) {
		key, ok := held[prop]
		if !ok {
			if !slices.Contains(sameInBoth[kind+"."+prop], world.PropText(drawn[prop])) {
				missing = append(missing, prop)
			}
			continue
		}
		for _, name := range world.BlockPropNames[kind][prop] {
			delete(n.Props, name)
		}
		n.Props[key] = specValue(drawn[prop])
	}
	return missing
}

func specValue(v any) any {
	if _, ok := v.(bool); ok {
		return v
	}
	return world.PropText(v)
}
