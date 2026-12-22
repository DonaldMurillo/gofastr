package render

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// A block the design system would refuse degrades on its own; the page it
// sits on still answers 200 with its other blocks.
func TestRefusedBlockKeepsThePage(t *testing.T) {
	for name, tc := range map[string]struct {
		node world.Node
		want string
	}{
		"card level":           {world.Node{Kind: "card", Props: map[string]any{"heading": "Sales", "level": float64(7)}}, "Sales"},
		"card control byte":    {world.Node{Kind: "card", Props: map[string]any{"heading": "Sales", "href": "/a\u000bb"}}, "Sales"},
		"card other host":      {world.Node{Kind: "card", Props: map[string]any{"heading": "Sales", "href": "//evil.example"}}, "Sales"},
		"callout empty":        {world.Node{Kind: "callout", Props: map[string]any{"heading": "Sales"}}, `unknown kind "callout"`},
		"callout empty child":  {world.Node{Kind: "callout", Children: []world.Node{{Kind: "text"}}}, `unknown kind "callout"`},
		"button other host":    {world.Node{Kind: "link_button", Props: map[string]any{"label": "Sales", "href": "//evil.example"}}, `unknown kind "link_button"`},
		"button split slashes": {world.Node{Kind: "link_button", Props: map[string]any{"label": "Sales", "href": "/ /evil.example"}}, `unknown kind "link_button"`},
	} {
		t.Run(name, func(t *testing.T) {
			w := world.New()
			w.Pages["/p"] = &world.Page{Path: "/p", Name: "p", Tree: world.Node{Kind: "div", Children: []world.Node{
				tc.node, {Kind: "paragraph", Props: map[string]any{"text": "still here"}},
			}}}
			app := framework.NewApp()
			if err := Apply(app, w); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			app.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p", nil))
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, "still here") || !strings.Contains(body, tc.want) {
				t.Fatalf("status %d, want 200 with %q and the next block", rec.Code, tc.want)
			}
			if strings.Contains(body, "evil.example") {
				t.Fatal("a refused href reached the page")
			}
		})
	}
}

// No typed kind may panic, whatever one prop an agent gets wrong.
func TestTypedKindsNeverPanic(t *testing.T) {
	needed := map[string]map[string]any{
		"page_header": {"title": "t"}, "hero": {"title": "t"}, "section": {"heading": "t"},
		"card": {"heading": "t"}, "link_button": {"label": "t", "href": "/x"},
		"callout": {"title": "t"}, "stat_card": {"label": "t", "value": "1"},
		"stat_row": nil, "stat_grid": nil, "stack": nil, "cluster": nil, "grid": nil, "divider": nil,
	}
	keys := []string{"title", "text", "subtitle", "description", "eyebrow", "heading", "heading_level", "level",
		"id", "href", "variant", "status", "size", "external", "label", "value", "trend", "direction", "gap",
		"align", "justify", "no_wrap", "min", "orientation"}
	values := []any{"", " ", "x", "\u000b", "//e", "/ /e", `/a\b`, "javascript:x", "/%0a", float64(7), float64(-1), float64(1e30), true, nil, []any{"a"}, map[string]any{"a": nil}}
	children := [][]world.Node{nil, {{Kind: "text"}}, {{Kind: "text", Props: map[string]any{"value": "x"}}}}
	for kind, base := range needed {
		for _, key := range keys {
			for _, value := range values {
				for _, kids := range children {
					checkRenders(t, world.Node{Kind: kind, Props: map[string]any{key: value}, Children: kids})
					props := maps.Clone(base)
					if props == nil {
						props = map[string]any{}
					}
					props[key] = value
					checkRenders(t, world.Node{Kind: kind, Props: props, Children: kids})
				}
			}
		}
	}
}

func checkRenders(t *testing.T, n world.Node) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s %q panicked: %v", n.Kind, n.Props, r)
		}
	}()
	RenderNode(n)
}
