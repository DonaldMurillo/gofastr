package mcpserver

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

type parityAnswer struct {
	Status   int
	Code     int
	Message  string
	Revision string
}

func TestMCPProtocolParity(t *testing.T) {
	s, _, _ := newTestServer(t)
	h, bearer := newAuthedHandler(t, s)
	harness := httptest.NewServer(h)
	defer harness.Close()
	coreSrv := mcp.NewServer()
	core := httptest.NewServer(coreSrv)
	defer core.Close()
	coreSSE := httptest.NewServer(coreSrv.ServeSSE("/mcp"))
	defer coreSSE.Close()

	answer := func(t *testing.T, resp *http.Response) parityAnswer {
		t.Helper()
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		var body struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		got := parityAnswer{Status: resp.StatusCode}
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") && json.Unmarshal(raw, &body) == nil {
			got.Revision = body.Result.ProtocolVersion
			if body.Error != nil {
				got.Code, got.Message = body.Error.Code, body.Error.Message
			}
		}
		return got
	}
	do := func(t *testing.T, srv *httptest.Server, method, url, body string, header []string, authed bool) parityAnswer {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, url, rd)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if authed {
			req.Header.Set("Authorization", bearer)
		}
		for _, v := range header {
			req.Header.Add(mcp.ProtocolVersionHeader, v)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if method == http.MethodGet && resp.StatusCode == http.StatusOK {
			resp.Body.Close()
			return parityAnswer{Status: http.StatusOK}
		}
		return answer(t, resp)
	}

	for _, tc := range []struct {
		name, body string
		header     []string
	}{
		{"initialize asks a negotiated revision", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, nil},
		{"initialize asks an unknown revision", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`, nil},
		{"initialize asks nothing", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, nil},
		{"initialize ignores the header", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`, []string{"1999-01-01"}},
		{"unknown tool", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"no.such.tool","arguments":{}}}`, nil},
		{"unsupported header", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"no.such.tool"}}`, []string{"1999-01-01"}},
		{"repeated header", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"no.such.tool"}}`, []string{"2025-06-18", "2025-06-18"}},
		{"supported header", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"no.such.tool"}}`, []string{"2025-06-18"}},
		{"duplicate envelope key", `{"jsonrpc":"1.0","jsonrpc":"2.0","id":4,"method":"tools/list"}`, nil},
		{"case-folded envelope key", `{"JSONRPC":"2.0","id":4,"method":"tools/list"}`, nil},
		{"duplicate key deep in params", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"x","arguments":{"m":{"k":1,"k":2}}}}`, nil},
		{"not JSON", `{nope`, nil},
		{"wrong jsonrpc version", `{"jsonrpc":"1.0","id":5,"method":"tools/list"}`, nil},
		{"missing jsonrpc", `{"id":5,"method":"tools/list"}`, nil},
		{"object id", `{"jsonrpc":"2.0","id":{"a":1},"method":"tools/list"}`, nil},
		{"array id", `{"jsonrpc":"2.0","id":[1],"method":"tools/list"}`, nil},
		{"wrong jsonrpc and an unsupported header", `{"jsonrpc":"1.0","id":5,"method":"tools/list"}`, []string{"1999-01-01"}},
		{"missing method", `{"jsonrpc":"2.0","id":5}`, nil},
		{"notification without jsonrpc", `{"method":"notifications/cancelled","params":{"requestId":1}}`, nil},
		{"ping", `{"jsonrpc":"2.0","id":6,"method":"ping"}`, nil},
		{"batch", `[{"jsonrpc":"2.0","id":7,"method":"tools/list"}]`, nil},
		{"per-request revision header without _meta", `{"jsonrpc":"2.0","id":8,"method":"tools/list"}`, []string{"2026-07-28"}},
		{"pretty-printed request", "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 10,\n  \"method\": \"tools/list\"\n}", nil},
		{"two messages in one POST", "{\"jsonrpc\":\"2.0\",\"id\":11,\"method\":\"ping\"}\n{\"jsonrpc\":\"2.0\",\"id\":12,\"method\":\"ping\"}", nil},
		{"_meta revision without headers", `{"jsonrpc":"2.0","id":9,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := do(t, harness, http.MethodPost, harness.URL+"/mcp", tc.body, tc.header, true)
			want := do(t, core, http.MethodPost, core.URL, tc.body, tc.header, false)
			if got != want {
				t.Errorf("harness answered %+v, core/mcp %+v", got, want)
			}
		})
	}
	for _, header := range [][]string{{"1999-01-01"}, {"2025-06-18", "2025-11-25"}} {
		got := do(t, harness, http.MethodGet, harness.URL+"/mcp", "", header, true)
		want := do(t, coreSSE, http.MethodGet, coreSSE.URL+"/mcp", "", header, false)
		if got != want {
			t.Errorf("GET with %s %q: harness answered %+v, core/mcp %+v", mcp.ProtocolVersionHeader, header, got, want)
		}
	}
}
