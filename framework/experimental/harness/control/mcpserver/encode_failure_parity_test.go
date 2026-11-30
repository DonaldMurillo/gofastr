package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

func TestUnencodableResultParity(t *testing.T) {
	core := mcp.NewServer()
	if err := core.RegisterTool("nan", "", nil, func(context.Context, map[string]any) (any, error) {
		return []mcp.Content{{Type: "text", Text: "x", Meta: map[string]any{"score": math.NaN()}}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{`7`, `"req-1"`, `-3`} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":`+id+`,"method":"tools/call","params":{"name":"nan"}}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		core.ServeHTTP(rec, req)

		var out bytes.Buffer
		New(nil, nil).WithIO(nil, &out).write(rpcResponse{ID: json.RawMessage(id), Result: map[string]any{"score": math.NaN()}})

		for site, body := range map[string]string{"core/mcp": rec.Body.String(), "harness": out.String()} {
			var got struct {
				ID    json.RawMessage `json:"id"`
				Error *struct {
					Code int `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(bytes.TrimSpace([]byte(body)), &got); err != nil {
				t.Fatalf("%s, id %s: reply %q is not one JSON-RPC response: %v", site, id, body, err)
			}
			if string(got.ID) != id || got.Error == nil || got.Error.Code != -32603 {
				t.Errorf("%s, id %s: reply %q, want -32603 under the request id", site, id, body)
			}
		}
	}
}
