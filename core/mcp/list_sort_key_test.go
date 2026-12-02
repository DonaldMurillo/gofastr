package mcp

import (
	"context"
	"slices"
	"testing"
)

// Each gated list sorts by its own key, not by display name: prompts by
// name, resources by URI, templates by uriTemplate.
func TestGatedListsSortByTheirKey(t *testing.T) {
	s := NewServer()
	for i, name := range []string{"c", "a", "b"} {
		uri := []string{"ui://x", "ui://z", "ui://y"}[i]
		mustRegisterPrompt(t, s, name, noopPrompt)
		mustRegisterResource(t, s, uri, name)
		mustRegisterTemplate(t, s, uri+"/{id}", name)
	}
	for _, tc := range []struct {
		method, key, field string
		want               []string
	}{
		{"prompts/list", "prompts", "name", []string{"a", "b", "c"}},
		{"resources/list", "resources", "uri", []string{"ui://x", "ui://y", "ui://z"}},
		{"resources/templates/list", "resourceTemplates", "uriTemplate", []string{"ui://x/{id}", "ui://y/{id}", "ui://z/{id}"}},
	} {
		pages := walkList(t, s, context.Background(), tc.method)
		if got := pageFieldNames(pages[0], tc.key, tc.field); len(pages) != 1 || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %d pages, first %v, want %v", tc.method, len(pages), got, tc.want)
		}
	}
}
