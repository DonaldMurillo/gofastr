package registry

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

// TestAttrNameMatchesRender runs one table of names through render.Attr
// and the registry's splice and read: each takes exactly the names
// render.Attr writes.
func TestAttrNameMatchesRender(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"data-cui-scope", true}, {"aria-label", true}, {"xlink:href", true}, {"_x", true}, {"9a", true},
		{"", false}, {"onclick", false}, {"OnLoad", false}, {"a.b", false}, {`a"b`, false}, {"a b", false}, {"a=b", false}, {"é", false},
	} {
		_, injectErr := InjectAttribute(`<div></div>`, tc.name, "v")
		_, _, readErr := Attribute(`<div></div>`, tc.name)
		got := []bool{render.Attr(tc.name, "v") != "", injectErr == nil, readErr == nil}
		for i, site := range []string{"render.Attr", "InjectAttribute", "Attribute"} {
			if got[i] != tc.ok {
				t.Errorf("%s(%q) accepted=%v, want %v", site, tc.name, got[i], tc.ok)
			}
		}
	}
}
