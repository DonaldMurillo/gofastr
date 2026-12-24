package world

import (
	"fmt"
	"strconv"
	"strings"
)

// BlockPropNames maps each design-system kind to the props the preview draws and the names each answers to, the first set winning.
var BlockPropNames = map[string]map[string][]string{
	"page_header": {
		"title": {"title", "text"}, "subtitle": {"subtitle", "description"}, "eyebrow": {"eyebrow"},
		"heading_level": {"heading_level", "level"}, "id": {"id"},
	},
	"hero": {"title": {"title", "text"}, "subtitle": {"subtitle", "description"}, "eyebrow": {"eyebrow"}},
	"section": {
		"heading": {"heading", "title"}, "description": {"description", "subtitle"},
		"eyebrow": {"eyebrow"}, "label": {"label"}, "id": {"id"},
	},
	"card": {
		"heading": {"heading", "title"}, "description": {"description", "subtitle"}, "text": {"text"},
		"heading_level": {"heading_level", "level"}, "href": {"href"}, "variant": {"variant"}, "id": {"id"},
	},
	"link_button": {
		"label": {"label", "text"}, "href": {"href"}, "variant": {"variant"}, "size": {"size"},
		"external": {"external"}, "id": {"id"},
	},
	"callout": {
		"title": {"title"}, "text": {"text", "description"}, "variant": {"variant", "status"}, "id": {"id"},
	},
	"stat_card": {
		"label": {"label"}, "value": {"value"}, "trend": {"trend"}, "direction": {"direction"}, "id": {"id"},
	},
	"stat_row":  {"gap": {"gap"}, "id": {"id"}},
	"stat_grid": {"gap": {"gap"}, "id": {"id"}},
	"stack":     {"gap": {"gap"}, "align": {"align"}, "justify": {"justify"}, "id": {"id"}},
	"cluster": {
		"gap": {"gap"}, "align": {"align"}, "justify": {"justify"}, "no_wrap": {"no_wrap"}, "id": {"id"},
	},
	"grid":    {"min": {"min"}, "gap": {"gap"}, "id": {"id"}},
	"divider": {"label": {"label", "text"}, "orientation": {"orientation"}, "id": {"id"}},
}

// BlockKind is the spelling of kind that BlockPropNames is keyed by.
func BlockKind(kind string) string { return strings.ToLower(strings.TrimSpace(kind)) }

// PropText is v as a block shows it: a number in digits, never as 1e+06.
func PropText(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// BlockProps returns n's set props under their BlockPropNames keys; it is empty for any other kind.
func BlockProps(n Node) map[string]any {
	out := map[string]any{}
	for prop, names := range BlockPropNames[BlockKind(n.Kind)] {
		for _, name := range names {
			if v := n.Props[name]; v != nil && v != "" {
				out[prop] = v
				break
			}
		}
	}
	return out
}
