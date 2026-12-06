package openai

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FileInput is the opaque host-owned resource passed to a file entrypoint.
// It is not a local path, and must not be used with filesystem APIs.
type FileInput struct {
	Name        string `json:"name"`
	ResourceURI string `json:"resourceUri"`
}

// FileInputSchema describes a file-only entrypoint's tool arguments.
func FileInputSchema() map[string]any {
	return objectSchema(map[string]any{"file": objectSchema(map[string]any{
		"name":        map[string]any{"type": "string", "minLength": 1},
		"resourceUri": map[string]any{"type": "string", "minLength": 1},
	}, "name", "resourceUri")}, "file")
}

// ParseFileInput validates the host's arguments without resolving the URI.
func ParseFileInput(args map[string]any) (FileInput, error) {
	f, ok := args["file"].(map[string]any)
	if !ok || len(args) != 1 || len(f) != 2 {
		return FileInput{}, fmt.Errorf("openai: expected a file argument")
	}
	name, _ := f["name"].(string)
	uri, _ := f["resourceUri"].(string)
	if !validFileName(name) || !validOpaqueURI(uri) {
		return FileInput{}, fmt.Errorf("openai: invalid host file input")
	}
	return FileInput{Name: name, ResourceURI: uri}, nil
}

func validFileName(name string) bool {
	return nonblank(name) && len(name) <= 1024 && utf8.ValidString(name) &&
		name != "." && name != ".." && !strings.ContainsAny(name, "/\\") &&
		strings.IndexFunc(name, unicode.IsControl) < 0
}

func validOpaqueURI(uri string) bool {
	return nonblank(uri) && len(uri) <= 8192 && utf8.ValidString(uri) &&
		strings.IndexFunc(uri, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) < 0
}
