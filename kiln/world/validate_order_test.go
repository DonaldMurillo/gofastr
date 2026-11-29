package world

import (
	"encoding/json"
	"testing"
)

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

func TestValidateRouteLiteralResponseStatus(t *testing.T) {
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
		{"fraction-below", map[string]any{"status": float64(199.5)}, "199.5"},
		{"fraction-above", map[string]any{"status": json.Number("999.5")}, "999.5"},
		{"overflow", map[string]any{"status": json.Number("100000000000000000000")}, "100000000000000000000"},
		{"ok", map[string]any{"status": json.Number("200")}, ""},
		{"exponent", map[string]any{"status": json.Number("2e2")}, ""},
		{"upper-bound", map[string]any{"status": 999}, ""},
		{"expression", map[string]any{"status": "len(ctx.path)"}, ""},
		{"zero", map[string]any{"status": 0}, ""},
		{"omitted", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &Route{Method: "GET", Path: "/status", Action: Action{Kind: ActionRespondJSON, Params: tc.params}}
			err := ValidateRoute(r)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("ValidateRoute: %v", err)
				}
			} else if err == nil || err.Error() != `route "GET" "/status": respond_json status: `+tc.want+" out of range (200-999)" {
				t.Fatalf("ValidateRoute = %v, want route and out-of-range error for %s", err, tc.want)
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
