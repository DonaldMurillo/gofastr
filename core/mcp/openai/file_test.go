package openai

import "testing"

func TestFileInputOpaque(t *testing.T) {
	input := map[string]any{"file": map[string]any{"name": "notes.md", "resourceUri": "host-resource://opaque%2Ftoken"}}
	got, err := ParseFileInput(input)
	if err != nil || got.Name != "notes.md" || got.ResourceURI != "host-resource://opaque%2Ftoken" {
		t.Fatalf("file input changed: %+v, %v", got, err)
	}
	for _, bad := range []map[string]any{
		nil,
		{"file": map[string]any{"name": "../notes.md", "resourceUri": "opaque"}},
		{"file": map[string]any{"name": "notes.md", "resourceUri": ""}},
		{"file": map[string]any{"name": "notes.md", "resourceUri": "opaque\n"}},
		{"file": map[string]any{"name": "notes.md", "resourceUri": "opaque", "path": "/etc/passwd"}},
	} {
		if _, err := ParseFileInput(bad); err == nil {
			t.Fatalf("accepted invalid input: %v", bad)
		}
	}
}
