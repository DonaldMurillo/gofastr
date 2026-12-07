package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

type testCaller struct{}

func callerGate(ctx context.Context) error {
	if ctx.Value(testCaller{}) != "alice" {
		return errors.New("not authorized")
	}
	return nil
}

func wire(t *testing.T, s *mcp.Server, ctx context.Context, method string, params any) map[string]any {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	resp := s.HandleRequest(ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: method, Params: b})
	if resp.Error != nil {
		t.Fatal(resp.Error)
	}
	b, err = json.Marshal(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func call(t *testing.T, s *mcp.Server, ctx context.Context, name string, args map[string]any) map[string]any {
	t.Helper()
	return wire(t, s, ctx, "tools/call", map[string]any{"name": name, "arguments": args})
}

func settingsFixture() SettingsConfig {
	return SettingsConfig{
		ReadTool: "settings.read", UpdateTool: "settings.update",
		Fields: map[string]Setting{
			"units": {Title: "Units", Type: "string", Enum: []string{"mm", "in"}},
			"grid":  {Title: "Show grid", Type: "boolean"},
		},
		ReadGate: callerGate, UpdateGate: callerGate,
		Read: func(context.Context) (map[string]any, error) {
			return map[string]any{"units": "mm", "grid": false}, nil
		},
		Update: func(_ context.Context, patch map[string]any) (map[string]any, error) {
			values := map[string]any{"units": "mm", "grid": false}
			for k, v := range patch {
				values[k] = v
			}
			return values, nil
		},
	}
}

func TestSettingsWire(t *testing.T) {
	s := mcp.NewServer()
	cfg := settingsFixture()
	if err := RegisterSettings(s, cfg); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), testCaller{}, "alice")
	discovery := wire(t, s, ctx, "server/discover", map[string]any{})
	ext := discovery["capabilities"].(map[string]any)["extensions"].(map[string]any)["openai/settings"]
	assertJSON(t, ext, `{"readTool":"settings.read","updateTool":"settings.update"}`)
	read := call(t, s, ctx, cfg.ReadTool, map[string]any{})["structuredContent"].(map[string]any)
	assertJSON(t, read["values"], `{"grid":false,"units":"mm"}`)
	if read["schema"].(map[string]any)["properties"].(map[string]any)["units"] == nil {
		t.Fatal("settings schema missing")
	}
	update := call(t, s, ctx, cfg.UpdateTool, map[string]any{"set": map[string]any{"grid": true}})
	assertJSON(t, update["structuredContent"], `{"values":{"grid":true,"units":"mm"}}`)
	for _, args := range []map[string]any{
		{"set": map[string]any{}},
		{"set": map[string]any{"units": "cm"}},
		{"set": map[string]any{"unknown": true}},
		{"set": map[string]any{"grid": "yes"}},
	} {
		if got := call(t, s, ctx, cfg.UpdateTool, args); got["isError"] != true {
			t.Fatalf("invalid settings accepted: %v", args)
		}
	}
}

func TestSettingsAuthorizationAndRegistration(t *testing.T) {
	s := mcp.NewServer()
	cfg := settingsFixture()
	cfg.ReadGate = nil
	if RegisterSettings(s, cfg) == nil {
		t.Fatal("missing gate accepted")
	}
	cfg = settingsFixture()
	cfg.UpdateGate = nil
	if RegisterSettings(s, cfg) == nil {
		t.Fatal("missing update gate accepted")
	}
	cfg = settingsFixture()
	cfg.UpdateGate = func(context.Context) error { return errors.New("read only caller") }
	if err := RegisterSettings(s, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CallToolFor(context.Background(), cfg.ReadTool, map[string]any{}); err == nil {
		t.Fatal("unauthorized read")
	}
	if _, err := s.CallToolFor(context.Background(), cfg.UpdateTool, map[string]any{"set": map[string]any{"grid": true}}); err == nil {
		t.Fatal("unauthorized update")
	}
	alice := context.WithValue(context.Background(), testCaller{}, "alice")
	if _, err := s.CallToolFor(alice, cfg.ReadTool, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CallToolFor(alice, cfg.UpdateTool, map[string]any{"set": map[string]any{"grid": true}}); err == nil {
		t.Fatal("read-only caller could update")
	}
	collision := settingsFixture()
	collision.ReadTool = "collision.read"
	if RegisterSettings(s, collision) == nil || s.HasTool(collision.ReadTool) || !s.HasTool(cfg.UpdateTool) {
		t.Fatal("update name collision failed rollback")
	}
	duplicate := settingsFixture()
	duplicate.ReadTool, duplicate.UpdateTool = "other.read", "other.update"
	if RegisterSettings(s, duplicate) == nil || s.HasTool(duplicate.ReadTool) || s.HasTool(duplicate.UpdateTool) {
		t.Fatal("duplicate capability left tools registered")
	}
}

func TestSettingsRejectsIncompleteValues(t *testing.T) {
	s := mcp.NewServer()
	cfg := settingsFixture()
	cfg.Read = func(context.Context) (map[string]any, error) { return map[string]any{"grid": false}, nil }
	if err := RegisterSettings(s, cfg); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), testCaller{}, "alice")
	if _, err := s.CallToolFor(ctx, cfg.ReadTool, map[string]any{}); err == nil {
		t.Fatal("missing effective setting accepted")
	}
}

func TestSettingsRefusesInvalidRegistration(t *testing.T) {
	tooMany := make(map[string]Setting, 101)
	for i := range 101 {
		tooMany[fmt.Sprintf("f%03d", i)] = Setting{Title: "Flag", Type: "boolean"}
	}
	cases := map[string]func(*SettingsConfig){
		"nil read":           func(c *SettingsConfig) { c.Read = nil },
		"nil update":         func(c *SettingsConfig) { c.Update = nil },
		"padded read tool":   func(c *SettingsConfig) { c.ReadTool = " settings.read" },
		"padded update tool": func(c *SettingsConfig) { c.UpdateTool = "settings.update " },
		"no fields":          func(c *SettingsConfig) { c.Fields = map[string]Setting{} },
		"101 fields":         func(c *SettingsConfig) { c.Fields = tooMany },
		"blank name":         func(c *SettingsConfig) { c.Fields[""] = Setting{Title: "Blank", Type: "boolean"} },
		"padded name":        func(c *SettingsConfig) { c.Fields[" pad"] = Setting{Title: "Pad", Type: "boolean"} },
		"blank title":        func(c *SettingsConfig) { c.Fields["dark"] = Setting{Title: "", Type: "boolean"} },
		"unsupported type":   func(c *SettingsConfig) { c.Fields["layout"] = Setting{Title: "Layout", Type: "object"} },
		"enum on boolean type": func(c *SettingsConfig) {
			c.Fields["dark"] = Setting{Title: "Dark", Type: "boolean", Enum: []string{"on"}}
		},
		"enum on number type": func(c *SettingsConfig) {
			c.Fields["zoom"] = Setting{Title: "Zoom", Type: "number", Enum: []string{"1"}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := mcp.NewServer()
			cfg := settingsFixture()
			mutate(&cfg)
			if RegisterSettings(s, cfg) == nil {
				t.Fatalf("%s accepted", name)
			}
			if s.HasTool(cfg.ReadTool) || s.HasTool(cfg.UpdateTool) {
				t.Fatalf("%s left tools registered", name)
			}
		})
	}
	s := mcp.NewServer()
	cfg := settingsFixture()
	cfg.Fields = maps.Clone(tooMany)
	delete(cfg.Fields, "f100")
	if err := RegisterSettings(s, cfg); err != nil {
		t.Fatalf("100 fields refused: %v", err)
	}
}

func TestSettingsRefusesOneToolForReadAndUpdate(t *testing.T) {
	s := mcp.NewServer()
	cfg := settingsFixture()
	cfg.UpdateTool = cfg.ReadTool
	err := RegisterSettings(s, cfg)
	if err == nil || !strings.Contains(err.Error(), "openai: invalid settings registration") {
		t.Fatalf("one tool for read and update not refused before registering: %v", err)
	}
	if s.HasTool(cfg.ReadTool) {
		t.Fatal("refused registration left the tool registered")
	}
}
