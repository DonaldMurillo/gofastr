package openai

import (
	"context"
	"fmt"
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
	for _, uri := range []string{"", "relative/path", "javascript:alert(1)", "JavaScript:alert(1)", "data:text/html,x", "vbscript:msgbox(1)", "blob:https://a.example/x", "file:///etc/passwd", "search-ms:query=x", "ms-settings:privacy"} {
		if _, err := mentionResult([]Mention{{URI: uri, Name: "test"}}); err == nil {
			t.Fatalf("invalid resource URI accepted: %q", uri)
		}
	}
	for _, uri := range []string{"cad://parts/hex-bolt", "https://example.com/doc"} {
		if _, err := mentionResult([]Mention{{URI: uri, Name: "test"}}); err != nil {
			t.Fatalf("valid resource URI refused: %q: %v", uri, err)
		}
	}
}

func mentionsFixture(tool string) MentionsConfig {
	return MentionsConfig{
		SearchTool: tool, Gate: callerGate,
		Search: func(context.Context, string) ([]Mention, error) { return nil, nil },
	}
}

func TestMentionsRefuseInvalidRegistration(t *testing.T) {
	s := mcp.NewServer()
	noGate := mentionsFixture("parts.mentions")
	noGate.Gate = nil
	if RegisterMentions(s, noGate) == nil {
		t.Fatal("mentions without a gate accepted")
	}
	noSearch := mentionsFixture("parts.mentions")
	noSearch.Search = nil
	if RegisterMentions(s, noSearch) == nil {
		t.Fatal("mentions without a search callback accepted")
	}
	padded := mentionsFixture(" parts.mentions")
	if RegisterMentions(s, padded) == nil {
		t.Fatal("padded search tool name accepted")
	}
	if s.HasTool("parts.mentions") || s.HasTool(" parts.mentions") {
		t.Fatal("refused registration left the tool registered")
	}
}

func TestMentionsRollBackOnDuplicateCapability(t *testing.T) {
	s := mcp.NewServer()
	if err := RegisterMentions(s, mentionsFixture("first.mentions")); err != nil {
		t.Fatal(err)
	}
	if RegisterMentions(s, mentionsFixture("second.mentions")) == nil {
		t.Fatal("second mentions capability accepted")
	}
	if s.HasTool("second.mentions") || !s.HasTool("first.mentions") {
		t.Fatal("duplicate capability did not roll back its search tool")
	}
}

func TestMentionResultBounds(t *testing.T) {
	valid := func(n int) []Mention {
		out := make([]Mention, n)
		for i := range out {
			out[i] = Mention{URI: fmt.Sprintf("parts://item/%d", i), Name: fmt.Sprintf("Part %d", i)}
		}
		return out
	}
	if _, err := mentionResult(valid(100)); err != nil {
		t.Fatalf("100 valid links refused: %v", err)
	}
	if _, err := mentionResult(valid(101)); err == nil {
		t.Fatal("101 valid links accepted")
	}
	for _, name := range []string{"", " ", " Bolt", "Bolt "} {
		if _, err := mentionResult([]Mention{{URI: "parts://item/bolt", Name: name}}); err == nil {
			t.Fatalf("blank or padded mention name accepted: %q", name)
		}
	}
}
