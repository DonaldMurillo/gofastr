package mcp

import (
	"context"
	"testing"
)

func TestExtensionCapabilities(t *testing.T) {
	s := NewServer()
	ctx := context.Background()
	for _, method := range []string{"initialize", "server/discover"} {
		m := wireResult(t, s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: method}))
		if _, exists := m["capabilities"].(map[string]any)["extensions"]; exists {
			t.Fatalf("%s advertised unregistered extensions", method)
		}
	}
	nested := map[string]any{"readTool": "settings.read"}
	if err := s.RegisterExtension("openai/settings", nested); err != nil {
		t.Fatal(err)
	}
	nested["readTool"] = "changed"
	for _, method := range []string{"initialize", "server/discover"} {
		m := wireResult(t, s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: method}))
		caps := m["capabilities"].(map[string]any)
		ext := caps["extensions"].(map[string]any)["openai/settings"].(map[string]any)
		if ext["readTool"] != "settings.read" {
			t.Fatalf("%s: %v", method, ext)
		}
		if caps["tools"] == nil {
			t.Fatal("standard capabilities missing")
		}
	}
}

func TestExtensionRejectsInvalidRegistration(t *testing.T) {
	s := NewServer()
	for _, name := range []string{"", " leading", "trailing "} {
		if err := s.RegisterExtension(name, map[string]any{}); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	if err := s.RegisterExtension("test/ext", nil); err == nil {
		t.Fatal("accepted nil capability")
	}
	if err := s.RegisterExtension("test/ext", map[string]any{"bad": func() {}}); err == nil {
		t.Fatal("accepted non-JSON capability")
	}
	if err := s.RegisterExtension("test/ext", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterExtension("test/ext", map[string]any{}); err == nil {
		t.Fatal("accepted duplicate")
	}
}
