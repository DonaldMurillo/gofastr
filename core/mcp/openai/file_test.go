package openai

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// fileInputCase is one row of testdata/file_inputs.json, which
// core/mcp.TestOpenAIFileBridgeGuards also runs through filebridge.js.
type fileInputCase struct {
	Label string `json:"label"`
	OK    bool   `json:"ok"`
	Args  any    `json:"args"`
}

func fileArgs(name, uri string) map[string]any {
	return map[string]any{"file": map[string]any{"name": name, "resourceUri": uri}}
}

func TestFileInputOpaque(t *testing.T) {
	raw, err := os.ReadFile("testdata/file_inputs.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []fileInputCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	const uri = "host-resource://opaque%2Ftoken"
	cases = append(cases,
		fileInputCase{"1024-byte name", true, fileArgs(strings.Repeat("a", 1024), uri)},
		fileInputCase{"1025-byte name", false, fileArgs(strings.Repeat("a", 1025), uri)},
		fileInputCase{"8192-byte URI", true, fileArgs("notes.md", "xy:"+strings.Repeat("a", 8189))},
		fileInputCase{"8193-byte URI", false, fileArgs("notes.md", "xy:"+strings.Repeat("a", 8190))},
		fileInputCase{"invalid UTF-8 name", false, fileArgs("notes\xff.md", uri)},
		fileInputCase{"invalid UTF-8 URI", false, fileArgs("notes.md", "host-resource://\xff")},
	)
	for _, c := range cases {
		args, _ := c.Args.(map[string]any)
		got, err := ParseFileInput(args)
		if (err == nil) != c.OK {
			t.Fatalf("%s: ok = %v, want %v", c.Label, err == nil, c.OK)
		}
		f, _ := args["file"].(map[string]any)
		if c.OK && (got.Name != f["name"] || got.ResourceURI != f["resourceUri"]) {
			t.Fatalf("%s: file input changed: %+v", c.Label, got)
		}
	}
}
