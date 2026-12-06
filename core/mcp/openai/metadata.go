// Package openai provides opt-in metadata helpers for OpenAI MCP Extensions.
package openai

import (
	"fmt"
	"strings"
	"unicode"
)

const uiKey = "openai/ui"

// Entrypoint is an OpenAI MCP App entrypoint declaration.
type Entrypoint struct {
	Type       string   `json:"type"`
	Extensions []string `json:"extensions,omitempty"`
}

// Global declares an entrypoint in the primary navigation.
func Global() Entrypoint { return Entrypoint{Type: "global"} }

// Thread declares a content tab within a conversation.
func Thread() Entrypoint { return Entrypoint{Type: "thread"} }

// File declares a handler for the specified file extensions.
func File(extensions ...string) Entrypoint {
	return Entrypoint{Type: "file", Extensions: append([]string(nil), extensions...)}
}

// Entrypoints returns tool metadata for one or more distinct entrypoint types.
func Entrypoints(entries ...Entrypoint) (map[string]any, error) {
	if len(entries) == 0 || len(entries) > 3 {
		return nil, fmt.Errorf("openai: expected one to three entrypoints")
	}
	seen := make(map[string]bool, len(entries))
	out := make([]Entrypoint, 0, len(entries))
	for _, entry := range entries {
		if seen[entry.Type] {
			return nil, fmt.Errorf("openai: duplicate entrypoint type %q", entry.Type)
		}
		if err := validateEntrypoint(entry); err != nil {
			return nil, err
		}
		seen[entry.Type] = true
		out = append(out, Entrypoint{Type: entry.Type, Extensions: append([]string(nil), entry.Extensions...)})
	}
	return map[string]any{uiKey: map[string]any{"entrypoints": out}}, nil
}

func validateEntrypoint(entry Entrypoint) error {
	switch entry.Type {
	case "global", "thread":
		if len(entry.Extensions) != 0 {
			return fmt.Errorf("openai: %s cannot declare file extensions", entry.Type)
		}
	case "file":
		return validateExtensions(entry.Extensions)
	default:
		return fmt.Errorf("openai: unknown entrypoint type %q", entry.Type)
	}
	return nil
}

func validateExtensions(extensions []string) error {
	if len(extensions) == 0 {
		return fmt.Errorf("openai: file entrypoint needs an extension")
	}
	seen := make(map[string]bool, len(extensions))
	for _, ext := range extensions {
		if !validExtension(ext) || seen[strings.ToLower(ext)] {
			return fmt.Errorf("openai: invalid or duplicate file extension %q", ext)
		}
		seen[strings.ToLower(ext)] = true
	}
	return nil
}

func validExtension(ext string) bool {
	if len(ext) < 2 || !strings.HasPrefix(ext, ".") || strings.ContainsAny(ext, "/\\,*?") {
		return false
	}
	return strings.IndexFunc(ext, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) == -1
}

// DisplayMode is a display mode supported by ChatGPT.
type DisplayMode string

const (
	Inline     DisplayMode = "inline"
	Fullscreen DisplayMode = "fullscreen"
)

// DisplayMetadata returns metadata for a UI resource content item.
// A zero preferred mode or empty available list omits that field.
func DisplayMetadata(available []DisplayMode, preferred DisplayMode) (map[string]any, error) {
	seen := make(map[DisplayMode]bool, len(available))
	for _, mode := range available {
		if !validMode(mode) || seen[mode] {
			return nil, fmt.Errorf("openai: invalid or duplicate display mode %q", mode)
		}
		seen[mode] = true
	}
	if preferred != "" && (!validMode(preferred) || (len(available) != 0 && !seen[preferred])) {
		return nil, fmt.Errorf("openai: unsupported preferred display mode %q", preferred)
	}
	if len(available) == 0 && preferred == "" {
		return nil, nil
	}
	ui := make(map[string]any)
	if len(available) != 0 {
		ui["availableDisplayModes"] = append([]DisplayMode(nil), available...)
	}
	if preferred != "" {
		ui["preferredDisplayMode"] = preferred
	}
	return map[string]any{uiKey: ui}, nil
}

func validMode(mode DisplayMode) bool { return mode == Inline || mode == Fullscreen }
