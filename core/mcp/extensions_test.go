package mcp

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestExtensionCapabilities(t *testing.T) {
	s := NewServer()
	ctx := context.Background()
	before := map[string]map[string]any{}
	for _, method := range []string{"initialize", "server/discover"} {
		m := wireResult(t, s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: method}))
		before[method] = m["capabilities"].(map[string]any)
		if _, exists := before[method]["extensions"]; exists {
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
		delete(caps, "extensions")
		if !reflect.DeepEqual(caps, before[method]) {
			t.Fatalf("%s: standard capabilities changed: %v", method, caps)
		}
	}
}

func TestExtensionRejectsInvalidRegistration(t *testing.T) {
	s := NewServer()
	for _, name := range []string{"", " leading", "trailing ", "unprefixed", "bad-.prefix/name", "bad_prefix/name", "test/name with space", "test/name\u00a0space", "test/-name", "test/name-", "test/\x00", "test/\xff", strings.Repeat("x", 257), "test/" + strings.Repeat("x", 252)} {
		if err := s.RegisterExtension(name, map[string]any{}); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	if longest := "test/" + strings.Repeat("x", 251); len(longest) != 256 {
		t.Fatalf("longest name is %d bytes", len(longest))
	} else if err := s.RegisterExtension(longest, map[string]any{}); err != nil {
		t.Fatalf("refused a 256-byte name: %v", err)
	}
	if err := s.RegisterExtension("test/large", map[string]any{"large": strings.Repeat("x", 64*1024)}); err == nil {
		t.Fatal("accepted oversized capability")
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
