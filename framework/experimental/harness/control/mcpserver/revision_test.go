package mcpserver

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

// A request whose headers and _meta agree on the 2026-07-28 per-request
// revision passes core/mcp's header checks, but the harness serves only
// initialize-negotiated revisions, so it refuses rather than answer it as
// one of those.
func TestHTTPRefusesPerRequestRevision(t *testing.T) {
	s, _, _ := newTestServer(t)
	h, bearer := newAuthedHandler(t, s)
	srv := httptest.NewServer(h)
	defer srv.Close()
	req := authedReq(t, http.MethodPost, srv.URL+"/mcp", bearer, "application/json",
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)
	req.Header.Set(mcp.ProtocolVersionHeader, "2026-07-28")
	req.Header.Set(mcp.MethodHeader, "tools/list")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var body struct {
		ID    json.RawMessage `json:"id"`
		Error *struct {
			Code int `json:"code"`
			Data struct {
				Supported []string `json:"supported"`
			} `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || body.Error == nil {
		t.Fatalf("status %d, body %s: want a refusal", resp.StatusCode, raw)
	}
	if resp.StatusCode != http.StatusBadRequest || body.Error.Code != mcp.ErrUnsupportedProtocolVersion || string(body.ID) != "1" {
		t.Fatalf("status %d, body %s: want 400 and %d under id 1", resp.StatusCode, raw, mcp.ErrUnsupportedProtocolVersion)
	}
	if !slices.Equal(body.Error.Data.Supported, mcp.HandshakeProtocolVersions()) {
		t.Fatalf("data.supported %v, want only the handshake revisions %v", body.Error.Data.Supported, mcp.HandshakeProtocolVersions())
	}
}
