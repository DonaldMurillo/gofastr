package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

func request(t *testing.T, srv *mcp.Server, method string, params any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	resp := srv.HandleRequest(context.Background(), mcp.Request{JSONRPC: "2.0", ID: 1, Method: method, Params: raw})
	if resp.Error != nil {
		t.Fatalf("%s: %v", method, resp.Error)
	}
	out, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestLabEntrypoints(t *testing.T) {
	srv, err := newLab()
	if err != nil {
		t.Fatal(err)
	}
	result := request(t, srv, "tools/list", map[string]any{})
	for _, raw := range result["tools"].([]any) {
		tool := raw.(map[string]any)
		if tool["name"] != "lab_open" {
			continue
		}
		meta := tool["_meta"].(map[string]any)
		if meta["ui"].(map[string]any)["resourceUri"] != resourceURI {
			t.Fatal("standard resource link missing")
		}
		entrypoints := meta["openai/ui"].(map[string]any)["entrypoints"].([]any)
		if len(entrypoints) != 2 || entrypoints[0].(map[string]any)["type"] != "global" || entrypoints[1].(map[string]any)["type"] != "thread" {
			t.Fatalf("unexpected entrypoints: %v", entrypoints)
		}
		return
	}
	t.Fatal("lab_open not listed")
}

func TestLabRoundTrip(t *testing.T) {
	srv, err := newLab()
	if err != nil {
		t.Fatal(err)
	}
	open := request(t, srv, "tools/call", map[string]any{"name": "lab_open", "arguments": map[string]any{}})
	if open["structuredContent"].(map[string]any)["note"] != "" {
		t.Fatal("entrypoint must open with no note")
	}
	for _, pair := range [][2]string{{" hello ", "hello"}, {"", ""}} {
		result := request(t, srv, "tools/call", map[string]any{"name": "lab_validate_note", "arguments": map[string]any{"note": pair[0]}})
		if result["structuredContent"].(map[string]any)["note"] != pair[1] {
			t.Fatalf("unexpected note: %v", result)
		}
	}
}

func TestLabRejectsInvalidInput(t *testing.T) {
	srv, err := newLab()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{{}, {"note": 12}, {"note": "valid", "extra": true}} {
		got := request(t, srv, "tools/call", map[string]any{"name": "lab_validate_note", "arguments": args})
		if got["isError"] != true {
			t.Fatalf("accepted invalid note: %v", args)
		}
	}
}

func TestLabOversizedNote(t *testing.T) {
	srv, err := newLab()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"name": "lab_validate_note", "arguments": map[string]any{"note": strings.Repeat("é", 241)}})
	if err != nil {
		t.Fatal(err)
	}
	resp := srv.HandleRequest(context.Background(), mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: raw})
	if resp.Error == nil || resp.Error.Code != mcp.ErrInvalidParams || !strings.Contains(resp.Error.Message, "240") {
		t.Fatalf("expected caller-facing length error, got %v", resp.Error)
	}
}
