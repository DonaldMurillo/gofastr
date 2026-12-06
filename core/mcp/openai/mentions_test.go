package openai

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

func TestMentionsWireAndGate(t *testing.T) {
	s := mcp.NewServer()
	cfg := MentionsConfig{
		SearchTool: "parts.mentions", Gate: callerGate,
		Search: func(_ context.Context, query string) ([]Mention, error) {
			if query == "empty" {
				return nil, nil
			}
			return []Mention{{URI: "parts://item/bolt", Name: "Bolt", Title: "Hex bolt"}}, nil
		},
	}
	if err := RegisterMentions(s, cfg); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), testCaller{}, "alice")
	discovery := wire(t, s, ctx, "server/discover", map[string]any{})
	assertJSON(t, discovery["capabilities"].(map[string]any)["extensions"].(map[string]any)["openai/mentions"], `{"searchTool":"parts.mentions"}`)
	got := call(t, s, ctx, cfg.SearchTool, map[string]any{"query": ""})
	assertJSON(t, got["structuredContent"], `{"items":[{"name":"Bolt","title":"Hex bolt","type":"resource_link","uri":"parts://item/bolt"}]}`)
	got = call(t, s, ctx, cfg.SearchTool, map[string]any{"query": "empty"})
	assertJSON(t, got["structuredContent"], `{"items":[]}`)
	list := wire(t, s, ctx, "tools/list", map[string]any{})
	tool := list["tools"].([]any)[0].(map[string]any)
	assertJSON(t, tool["_meta"], `{"ui":{"visibility":["app"]}}`)
	if tool["annotations"].(map[string]any)["readOnlyHint"] != true {
		t.Fatal("mention tool must be read-only")
	}
	if _, err := s.CallToolFor(context.Background(), cfg.SearchTool, map[string]any{"query": ""}); err == nil {
		t.Fatal("unauthorized search")
	}
	if _, err := s.CallToolFor(ctx, cfg.SearchTool, map[string]any{"query": strings.Repeat("x", 513)}); err == nil {
		t.Fatal("oversized query accepted")
	}
}

func TestMentionRejectsInvalidLinks(t *testing.T) {
	for _, uri := range []string{"", "relative/path", "javascript:alert(1)", "data:text/html,x"} {
		if _, err := mentionResult([]Mention{{URI: uri, Name: "test"}}); err == nil {
			t.Fatalf("invalid resource URI accepted: %q", uri)
		}
	}
	if _, err := mentionResult(make([]Mention, 101)); err == nil {
		t.Fatal("oversized result accepted")
	}
}
