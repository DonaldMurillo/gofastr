package openai

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

// Mention is a caller-visible resource link returned by typeahead search.
type Mention struct {
	URI         string
	Name        string
	Title       string
	Description string
	MimeType    string
}

// MentionsConfig delegates search and authorization to the application.
type MentionsConfig struct {
	SearchTool string
	Gate       func(context.Context) error
	Search     func(context.Context, string) ([]Mention, error)
}

// RegisterMentions installs a read-only, gated composer search tool. Search
// must return only resources that the same caller is authorized to access.
func RegisterMentions(s *mcp.Server, cfg MentionsConfig) error {
	if s == nil || !nonblank(cfg.SearchTool) || cfg.Gate == nil || cfg.Search == nil {
		return fmt.Errorf("openai: invalid mentions registration")
	}
	input := objectSchema(map[string]any{"query": map[string]any{"type": "string", "maxLength": 512}}, "query")
	item := objectSchema(map[string]any{
		"type": map[string]any{"type": "string", "enum": []string{"resource_link"}},
		"uri":  map[string]any{"type": "string"}, "name": map[string]any{"type": "string"},
		"title": map[string]any{"type": "string"}, "description": map[string]any{"type": "string"}, "mimeType": map[string]any{"type": "string"},
	}, "type", "uri", "name")
	output := objectSchema(map[string]any{"items": map[string]any{"type": "array", "items": item, "maxItems": 100}}, "items")
	meta := map[string]any{"ui": map[string]any{"visibility": []string{"app"}}}
	err := s.RegisterTool(cfg.SearchTool, "Search resources for composer mentions", input,
		mentionsHandler(cfg), mcp.WithToolGate(cfg.Gate), mcp.WithToolMeta(meta),
		mcp.WithAnnotations(settingsAnnotations("Search mentions", true)), mcp.WithOutputSchema(output))
	if err != nil {
		return err
	}
	err = s.RegisterExtension("openai/mentions", map[string]any{"searchTool": cfg.SearchTool})
	if err != nil {
		s.UnregisterTool(cfg.SearchTool)
	}
	return err
}

func mentionsHandler(cfg MentionsConfig) mcp.ToolHandler {
	return func(ctx context.Context, args map[string]any) (any, error) {
		query, ok := args["query"].(string)
		if !ok || !utf8.ValidString(query) || utf8.RuneCountInString(query) > 512 {
			return nil, &mcp.RPCError{Code: mcp.ErrInvalidParams, Message: "invalid mention query"}
		}
		found, err := cfg.Search(ctx, query)
		if err != nil {
			return nil, err
		}
		return mentionResult(found)
	}
}

func mentionResult(found []Mention) (mcp.ToolResult, error) {
	if len(found) > 100 {
		return mcp.ToolResult{}, fmt.Errorf("openai: too many mention results")
	}
	items := make([]map[string]any, 0, len(found))
	for _, m := range found {
		item, err := mentionLink(m)
		if err != nil {
			return mcp.ToolResult{}, err
		}
		items = append(items, item)
	}
	return mcp.ToolResult{Structured: map[string]any{"items": items}}, nil
}

// refusedScheme reports schemes that run code or reach local files when a
// host turns the link into something clickable. url.Parse lowercases the scheme.
func refusedScheme(scheme string) bool {
	switch scheme {
	case "javascript", "vbscript", "data", "blob", "file", "search-ms":
		return true
	}
	return strings.HasPrefix(scheme, "ms-")
}

func mentionLink(m Mention) (map[string]any, error) {
	uri, err := url.Parse(m.URI)
	if err != nil || !uri.IsAbs() || !nonblank(m.URI) || !nonblank(m.Name) || refusedScheme(uri.Scheme) {
		return nil, fmt.Errorf("openai: invalid mention resource link")
	}
	item := map[string]any{"type": "resource_link", "uri": m.URI, "name": m.Name}
	if m.Title != "" {
		item["title"] = m.Title
	}
	if m.Description != "" {
		item["description"] = m.Description
	}
	if m.MimeType != "" {
		item["mimeType"] = m.MimeType
	}
	return item, nil
}
