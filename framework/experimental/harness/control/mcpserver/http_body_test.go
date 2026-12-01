package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/gate"
)

func bodyTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	s, _, _ := newTestServer(t)
	enc := auth.NewEncoder(mustTestSecret(t))
	srv := httptest.NewServer(NewHTTPHandler(s, enc, auth.NewRevocationList()))
	t.Cleanup(srv.Close)
	return srv, mintHTTPScopeToken(t, enc, nil)
}

func paddedToolsList(n int) string {
	const head, tail = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"pad":"`, `"}}`
	return head + strings.Repeat("x", n-len(head)-len(tail)) + tail
}

func TestHTTPPOSTBodyAtTheCapIsServed(t *testing.T) {
	srv, tok := bodyTestServer(t)
	code, raw := postRawMCP(t, srv, tok, paddedToolsList(gate.MaxCommandBytes))
	if code != http.StatusOK || !strings.Contains(raw, `"tools"`) {
		t.Fatalf("a body of exactly MaxCommandBytes: status %d, body %.200s; want 200 and the tool list", code, raw)
	}
	if code, _ = postRawMCP(t, srv, tok, paddedToolsList(gate.MaxCommandBytes+1)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a body one byte over MaxCommandBytes: status %d, want 413", code)
	}
}

func TestHTTPPOSTBodyIsOneJSONValue(t *testing.T) {
	srv, tok := bodyTestServer(t)
	pretty := "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"method\": \"tools/list\"\n}\n"
	code, raw := postRawMCP(t, srv, tok, pretty)
	var one map[string]any
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &one) != nil || one["result"] == nil {
		t.Fatalf("a pretty-printed request: status %d, body %s; want 200 and one result", code, raw)
	}
	two := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	_, raw = postRawMCP(t, srv, tok, two)
	if json.Unmarshal([]byte(raw), &one) != nil || one["error"] == nil {
		t.Fatalf("two messages in one POST answered %q; want one JSON-RPC error", raw)
	}
}
