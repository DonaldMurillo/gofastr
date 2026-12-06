package openai

import (
	"context"
	"encoding/json"
	"errors"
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
	if RegisterSettings(s, cfg) == nil { t.Fatal("missing update gate accepted") }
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
	if _, err := s.CallToolFor(alice, cfg.ReadTool, map[string]any{}); err != nil { t.Fatal(err) }
	if _, err := s.CallToolFor(alice, cfg.UpdateTool, map[string]any{"set":map[string]any{"grid":true}}); err == nil { t.Fatal("read-only caller could update") }
	collision := settingsFixture()
	collision.ReadTool = "collision.read"
	if RegisterSettings(s, collision) == nil || s.HasTool(collision.ReadTool) || !s.HasTool(cfg.UpdateTool) { t.Fatal("update name collision failed rollback") }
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
