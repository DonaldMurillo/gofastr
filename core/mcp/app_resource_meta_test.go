package mcp

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

func TestAppResourceMetadata(t *testing.T) {
	s := NewServer()
	ui := map[string]any{"prefersBorder": true}
	meta := map[string]any{"ui": ui, "openai/ui": map[string]any{"preferredDisplayMode": "inline"}}
	cfg := AppConfig{
		Name: "metadata", ResourceURI: "ui://lab/meta", HTML: "<p>ok</p>",
		Handler:      func(context.Context, map[string]any) (any, error) { return "ok", nil },
		ResourceMeta: meta, CSP: AppCSP{ConnectDomains: []string{"https://example.com"}},
		Permissions: map[string]any{"clipboardWrite": map[string]any{}},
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
	listed := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "resources/list"}))
	if !reflect.DeepEqual(got, listed["resources"].([]any)[0].(map[string]any)["_meta"]) {
		t.Fatal("metadata differs between read and list")
	}
	if got["openai/ui"].(map[string]any)["preferredDisplayMode"] != "inline" {
		t.Fatal("extension metadata lost")
	}
	gotUI := got["ui"].(map[string]any)
	if gotUI["csp"] == nil || gotUI["prefersBorder"] != true || !reflect.DeepEqual(gotUI["permissions"], cfg.Permissions) {
		t.Fatalf("resource UI metadata lost: %v", gotUI)
	}
}

func TestAppResourceMetadataRefusesReservedPolicy(t *testing.T) {
	for _, key := range []string{"csp", "permissions"} {
		s := NewServer()
		cfg := AppConfig{
			Name: "metadata", ResourceURI: "ui://lab/meta", HTML: "<p>ok</p>",
			Handler:      func(context.Context, map[string]any) (any, error) { return "ok", nil },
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

func TestAppResourceMetadataJSONObjects(t *testing.T) {
	for _, raw := range []any{nil, 7, []string{"x"}} {
		if _, err := appResourceOptions(AppConfig{ResourceMeta: map[string]any{"ui": raw}}); err == nil {
			t.Fatalf("accepted non-object UI metadata: %v", raw)
		}
	}
	if _, err := appResourceOptions(AppConfig{ResourceMeta: map[string]any{"ui": map[string]string{"description": "ok"}}}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"openai/widgetCSP", "openai/widgetDomain"} {
		if _, err := appResourceOptions(AppConfig{ResourceMeta: map[string]any{key: map[string]any{}}}); err == nil {
			t.Fatalf("accepted reserved legacy metadata: %s", key)
		}
	}
	meta, err := copyResourceMeta(map[string]any{"n": int64(1<<53 + 1)})
	if err != nil {
		t.Fatal(err)
	}
	if meta["n"] != json.Number("9007199254740993") {
		t.Fatalf("large integer lost precision: %#v", meta["n"])
	}
}
