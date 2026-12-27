package world

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mountpath"
)

func TestAPIPrefixIsTheFrameworkMount(t *testing.T) {
	for _, raw := range []string{"v1//api", "/api/", "a/./b", "//x//", `v1\api`, "/v1/../api", "/", "", "api"} {
		mount := mountpath.NormalizePrefix(raw)
		if mount == "" {
			mount = "/api"
		}
		c := AppConfig{APIPrefix: raw}
		NormalizeAPIPrefix(&c)
		if "/"+c.APIPrefix != mount {
			t.Errorf("NormalizeAPIPrefix(%q) = %q, framework mounts %q", raw, c.APIPrefix, mount)
		}
		w := New()
		w.App.APIPrefix = raw
		e := &Entity{Name: "posts", Fields: []Field{{Name: "title", Type: "string"}}}
		w.Entities["posts"] = e
		if got := PageCollidesWithEntity(w, mount+"/posts"); got != "posts" {
			t.Errorf("api_prefix %q: page %s/posts collides with %q, want posts", raw, mount, got)
		}
		if got, want := EntityMountPath(raw, e), mountpath.NormalizePrefix(raw)+"/posts"; got != want {
			t.Errorf("EntityMountPath(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestAssignNodeIDs_AssignsMissingPreservesExisting(t *testing.T) {
	root := &Node{
		Kind: "div",
		Children: []Node{
			{Kind: "heading", Props: map[string]any{"level": 1, "text": "Hi"}},
			{ID: "preset", Kind: "paragraph"},
			{Kind: "div", Children: []Node{
				{Kind: "link", Props: map[string]any{"href": "/x", "text": "x"}},
			}},
		},
	}
	counter := 0
	gen := func() string {
		counter++
		return "el_test_" + string(rune('a'+counter-1))
	}
	AssignNodeIDs(root, gen)

	if root.ID == "" {
		t.Error("root: expected an ID to be assigned")
	}
	if root.Children[0].ID == "" {
		t.Error("heading: expected an ID")
	}
	if root.Children[1].ID != "preset" {
		t.Errorf("preset id = %q, want preserved %q", root.Children[1].ID, "preset")
	}
	if root.Children[2].Children[0].ID == "" {
		t.Error("nested link: expected an ID assigned recursively")
	}
}

func TestAssignNodeIDs_Idempotent(t *testing.T) {
	root := &Node{
		Kind:     "div",
		Children: []Node{{Kind: "heading"}, {Kind: "paragraph"}},
	}
	gen := func() string { return NewElementID() }
	AssignNodeIDs(root, gen)
	first := snapshotIDs(root)
	AssignNodeIDs(root, gen)
	second := snapshotIDs(root)
	if first != second {
		t.Errorf("AssignNodeIDs is not idempotent — re-running mutated existing IDs.\nfirst:  %s\nsecond: %s", first, second)
	}
}

func snapshotIDs(n *Node) string {
	var b strings.Builder
	var walk func(n *Node)
	walk = func(n *Node) {
		b.WriteString(n.ID)
		b.WriteByte('|')
		for i := range n.Children {
			walk(&n.Children[i])
		}
	}
	walk(n)
	return b.String()
}

func TestNewElementID_FormatAndUniqueness(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := NewElementID()
		if !strings.HasPrefix(id, "el_") {
			t.Errorf("id %q missing el_ prefix", id)
		}
		if len(id) < 6 {
			t.Errorf("id %q suspiciously short", id)
		}
		if seen[id] {
			t.Errorf("collision: %q produced twice in 1000 calls", id)
		}
		seen[id] = true
	}
}

func TestFindNodeByID_Root(t *testing.T) {
	root := &Node{ID: "root", Kind: "div"}
	got, parent, idx, ok := FindNodeByID(root, "root")
	if !ok {
		t.Fatal("expected to find root by id")
	}
	if got != root {
		t.Error("FindNodeByID returned wrong target for root")
	}
	if parent != nil || idx != -1 {
		t.Errorf("root: parent=%v idx=%d, want nil/-1", parent, idx)
	}
}

func TestFindNodeByID_Nested(t *testing.T) {
	root := &Node{ID: "root", Kind: "div", Children: []Node{
		{ID: "a", Kind: "p"},
		{ID: "b", Kind: "div", Children: []Node{
			{ID: "b1", Kind: "link"},
			{ID: "b2", Kind: "link"},
		}},
	}}
	target, parent, idx, ok := FindNodeByID(root, "b2")
	if !ok {
		t.Fatal("expected to find b2")
	}
	if target.ID != "b2" {
		t.Errorf("target.ID = %q, want b2", target.ID)
	}
	if parent == nil || parent.ID != "b" {
		t.Errorf("parent.ID = %v, want b", parent)
	}
	if idx != 1 {
		t.Errorf("idx = %d, want 1", idx)
	}
}

func TestFindNodeByID_NotFound(t *testing.T) {
	root := &Node{ID: "root", Kind: "div"}
	_, _, _, ok := FindNodeByID(root, "nope")
	if ok {
		t.Error("expected not found for missing id")
	}
}

func TestClonePage_DeepCopy(t *testing.T) {
	orig := &Page{
		Path:    "/x",
		Version: 3,
		Tree: Node{
			ID:    "root",
			Kind:  "div",
			Props: map[string]any{"class": "x"},
			Children: []Node{
				{ID: "h", Kind: "heading", Props: map[string]any{"text": "Hi"}},
			},
		},
	}
	clone := ClonePage(orig)
	// Mutate the clone; original must be untouched.
	clone.Tree.Props["class"] = "mutated"
	clone.Tree.Children[0].Props["text"] = "Bye"
	clone.Version = 99

	if orig.Tree.Props["class"] != "x" {
		t.Errorf("original root props mutated through clone: %v", orig.Tree.Props)
	}
	if orig.Tree.Children[0].Props["text"] != "Hi" {
		t.Errorf("original child props mutated through clone: %v", orig.Tree.Children[0].Props)
	}
	if orig.Version != 3 {
		t.Errorf("original version mutated through clone: %d", orig.Version)
	}
}

func TestValidateRoutePattern(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/users/{id}", ""},
		{"", `route "GET" "": path must start with /`},
		{"/{wx", `route "GET" "/{wx": parsing "GET /{wx": at offset 5: bad wildcard segment (must end with '}')`},
	} {
		err := ValidateRoute(&Route{Method: "GET", Path: tc.path})
		if tc.want == "" {
			if err != nil {
				t.Errorf("path %q: %v", tc.path, err)
			}
		} else if err == nil || err.Error() != tc.want {
			t.Errorf("path %q: error = %v, want %q", tc.path, err, tc.want)
		}
	}
}

func TestValidateRouteActionLiteralResponseStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params map[string]any
		want   string
	}{
		{"below", map[string]any{"status": 99}, "99"},
		{"continue", map[string]any{"status": 100}, "100"},
		{"early-hints", map[string]any{"status": 103}, "103"},
		{"below-final-range", map[string]any{"status": 199}, "199"},
		{"above", map[string]any{"status": json.Number("1000")}, "1000"},
		{"negative", map[string]any{"status": int64(-1)}, "-1"},
		{"float", map[string]any{"status": float64(1000)}, "1000"},
		{"zero-int", map[string]any{"status": 0}, "0"},
		{"zero-float", map[string]any{"status": float64(0)}, "0"},
		{"zero-number", map[string]any{"status": json.Number("0")}, "0"},
		{"negative-zero-number", map[string]any{"status": json.Number("-0")}, "0"},
		{"fraction-below", map[string]any{"status": float64(199.5)}, "expected int, got float64"},
		{"fraction-above", map[string]any{"status": json.Number("999.5")}, "expected int, got json.Number"},
		{"fraction-in-range-float", map[string]any{"status": float64(200.5)}, "expected int, got float64"},
		{"fraction-in-range-number", map[string]any{"status": json.Number("200.5")}, "expected int, got json.Number"},
		{"overflow", map[string]any{"status": json.Number("100000000000000000000")}, "expected int, got json.Number"},
		{"bool", map[string]any{"status": true}, "expected int, got bool"},
		{"object", map[string]any{"status": map[string]any{}}, "expected int, got map[string]interface {}"},
		{"ok", map[string]any{"status": json.Number("200")}, ""},
		{"integral-float", map[string]any{"status": float64(200)}, ""},
		{"exponent", map[string]any{"status": json.Number("2e2")}, ""},
		{"decimal", map[string]any{"status": json.Number("200.0")}, ""},
		{"invalid-decimal", map[string]any{"status": json.Number("+200.0")}, "expected int, got json.Number"},
		{"invalid-integer", map[string]any{"status": json.Number("+200")}, "expected int, got json.Number"},
		{"underflow-number", map[string]any{"status": json.Number("1e-400")}, "expected int, got json.Number"},
		{"upper-bound", map[string]any{"status": 999}, ""},
		{"expression", map[string]any{"status": "len(ctx.path)"}, ""},
		{"omitted", nil, ""},
		{"null", map[string]any{"status": nil}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRouteAction(Action{Kind: ActionRespondJSON, Params: tc.params})
			if tc.want == "" {
				if err != nil {
					t.Fatalf("ValidateRouteAction: %v", err)
				}
				return
			}
			want := "respond_json status: " + tc.want
			if !strings.HasPrefix(tc.want, "expected int") {
				want += " out of range (200-999)"
			}
			if err == nil || err.Error() != want {
				t.Fatalf("ValidateRouteAction = %v, want %q", err, want)
			}
		})
	}
}

func TestOverlappingPatternValidation(t *testing.T) {
	for _, tc := range []struct{ existing, pattern, want string }{
		{"GET /users/{id}", "GET /users/{name}", "GET /users/{id}"},
		{"GET /users", "POST /users", ""},
		{"GET /{wx", "GET /users", ""},
		{"", "GET /users", ""},
		{"/users", "GET /users", ""},
		{"/users", "/users", "/users"},
		{"GET\t/users", "GET /users", "GET\t/users"},
	} {
		if got := OverlappingPattern([]string{tc.existing}, tc.pattern); got != tc.want {
			t.Errorf("OverlappingPattern(%q, %q) = %q, want %q", tc.existing, tc.pattern, got, tc.want)
		}
	}
}

// A node with two forbidden props is refused naming the same one on every
// call: ValidatePageTree ranged the props map, so the refusal named
// whichever key the iteration reached first.
func TestValidatePageTreeRefusalIsDeterministic(t *testing.T) {
	n := Node{Kind: "div", Props: map[string]any{"class": "a", "style": "b", "onclick": "c", "onload": "d"}}
	first := ValidatePageTree(n)
	if first == nil {
		t.Fatal("styling props accepted")
	}
	for range 64 {
		if err := ValidatePageTree(n); err == nil || err.Error() != first.Error() {
			t.Fatalf("refusal changed between calls: %q then %v", first, err)
		}
	}
}
