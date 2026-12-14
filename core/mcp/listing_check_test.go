package mcp

import (
	"context"
	"testing"
)

func TestIsListingCheckDistinguishesListFromCall(t *testing.T) {
	if IsListingCheck(nil) {
		t.Fatal("IsListingCheck(nil) = true, want false")
	}
	if IsListingCheck(context.Background()) {
		t.Fatal("IsListingCheck(Background) = true, want false")
	}

	srv := NewServer()
	var seen []bool
	err := srv.RegisterTool(
		"secret_tool",
		"Secret",
		map[string]any{"type": "object"},
		func(ctx context.Context, _ map[string]any) (any, error) {
			if IsListingCheck(ctx) {
				t.Error("handler observed IsListingCheck=true")
			}
			return "ok", nil
		},
		WithToolGate(func(ctx context.Context) error {
			seen = append(seen, IsListingCheck(ctx))
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}

	resp := srv.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	if resp.Error != nil {
		t.Fatalf("tools/list: %v", resp.Error)
	}
	if len(seen) != 1 || !seen[0] {
		t.Fatalf("tools/list gate observed %v, want [true]", seen)
	}

	callResp := srv.HandleRequest(context.Background(), Request{
		JSONRPC: "2.0",
		ID:      2,
		Method:  "tools/call",
		Params:  []byte(`{"name":"secret_tool","arguments":{}}`),
	})
	if callResp.Error != nil {
		t.Fatalf("tools/call: %v", callResp.Error)
	}
	if len(seen) != 2 || seen[1] {
		t.Fatalf("tools/call gate observed %v, want [true false]", seen)
	}

	// Even if a caller passes a listing-marked context into CallTool, the
	// tool gate must see IsListingCheck == false.
	if _, err := srv.CallTool(withListingCheck(context.Background()), "secret_tool", nil); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if len(seen) != 3 || seen[2] {
		t.Fatalf("CallTool gate observed %v, want [true false false]", seen)
	}

	assertServerGateListingCheck(t, srv)
}

func assertServerGateListingCheck(t *testing.T, srv *Server) {
	t.Helper()
	var seen []bool
	srv.SetGate(func(ctx context.Context) error {
		seen = append(seen, IsListingCheck(ctx))
		return nil
	})
	if resp := srv.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 3, Method: "tools/list"}); resp.Error != nil {
		t.Fatalf("tools/list with SetGate: %v", resp.Error)
	}
	if _, err := srv.ListToolsFor(context.Background()); err != nil {
		t.Fatalf("ListToolsFor with SetGate: %v", err)
	}
	if resp := srv.HandleRequest(context.Background(), Request{
		JSONRPC: "2.0", ID: 4, Method: "tools/call", Params: []byte(`{"name":"secret_tool","arguments":{}}`),
	}); resp.Error != nil {
		t.Fatalf("tools/call with SetGate: %v", resp.Error)
	}
	if _, err := srv.CallToolFor(withListingCheck(context.Background()), "secret_tool", nil); err != nil {
		t.Fatalf("CallToolFor with SetGate: %v", err)
	}
	want := []bool{true, true, false, false}
	if !slicesEqualBool(seen, want) {
		t.Fatalf("SetGate observed %v, want %v", seen, want)
	}
}

func slicesEqualBool(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
