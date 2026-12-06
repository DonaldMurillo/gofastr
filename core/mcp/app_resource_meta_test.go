package mcp

import (
	"context"
	"encoding/json"
	"testing"
)

func TestAppResourceMetadata(t *testing.T) {
	s := NewServer()
	ui := map[string]any{"prefersBorder": true}
	meta := map[string]any{"ui": ui, "openai/ui": map[string]any{"preferredDisplayMode": "inline"}}
	cfg := AppConfig{
		Name: "metadata", ResourceURI: "ui://lab/meta", HTML: "<p>ok</p>",
		Handler: func(context.Context, map[string]any) (any, error) { return "ok", nil },
		ResourceMeta: meta, CSP: AppCSP{ConnectDomains: []string{"https://example.com"}},
	}
	if err := s.RegisterApp(cfg); err != nil {
		t.Fatal(err)
	}
	if _, exists := ui["csp"]; exists {
		t.Fatal("mutated caller's ui metadata")
	}
	p, err := json.Marshal(map[string]any{"uri": cfg.ResourceURI})
	if err != nil {
		t.Fatal(err)
	}
	m := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "resources/read", Params: p}))
	item := m["contents"].([]any)[0].(map[string]any)
	got := item["_meta"].(map[string]any)
	if got["openai/ui"].(map[string]any)["preferredDisplayMode"] != "inline" {
		t.Fatal("extension metadata lost")
	}
	if got["ui"].(map[string]any)["csp"] == nil {
		t.Fatal("CSP lost")
	}
}

func TestAppResourceMetadataRefusesReservedPolicy(t *testing.T) {
	for _, key := range []string{"csp", "permissions"} {
		s := NewServer()
		cfg := AppConfig{
			Name: "metadata", ResourceURI: "ui://lab/meta", HTML: "<p>ok</p>",
			Handler: func(context.Context, map[string]any) (any, error) { return "ok", nil },
			ResourceMeta: map[string]any{"ui": map[string]any{key: map[string]any{}}},
		}
		if err := s.RegisterApp(cfg); err == nil {
			t.Fatalf("accepted raw %s", key)
		}
		if len(s.tools) != 0 || len(s.resources) != 0 {
			t.Fatal("partial registration")
		}
	}
}
