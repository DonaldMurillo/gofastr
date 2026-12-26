package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func postRPC(h http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func postWithCT(h http.Handler, ct, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func newSecurityTestServer(t *testing.T) *Server {
	t.Helper()
	s := NewServer()
	if err := s.RegisterTool("echo", "Echo", nil, func(_ context.Context, p map[string]any) (any, error) { return p, nil }); err != nil {
		t.Fatal(err)
	}
	return s
}

func oversizedMCPRequestBody(t *testing.T) *bytes.Reader {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": "echo", "arguments": map[string]any{"payload": strings.Repeat("A", 2<<20)}})
	if err != nil {
		t.Fatal(err)
	}
	reqBody, err := json.Marshal(Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: params})
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(reqBody)
}

func serveHeldSSEGet(t *testing.T, s *Server, h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r = r.WithContext(ctx)
	w, done := httptest.NewRecorder(), make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, r) }()
	for deadline := time.Now().Add(3 * time.Second); sseRegistryCount(s) == 0; time.Sleep(2 * time.Millisecond) {
		select {
		case <-done:
			return w
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("SSE GET handler neither registered a subscriber nor returned")
		}
	}
	cancel()
	<-done
	return w
}

func rpcReplies(t *testing.T, body string) map[string]string {
	t.Helper()
	s := NewServer()
	var buf bytes.Buffer
	if err := s.ServeStdio(context.Background(), strings.NewReader(body+"\n"), &buf); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}
	return map[string]string{
		"ServeHTTP":  postRPC(s, body).Body.String(),
		"ServeSSE":   postRPC(s.ServeSSE("/mcp"), body).Body.String(),
		"ServeStdio": buf.String(),
	}
}

func rpcErrorOf(t *testing.T, transport, reply string) (any, *RPCError) {
	t.Helper()
	var resp Response
	if err := json.Unmarshal([]byte(reply), &resp); err != nil {
		t.Fatalf("%s reply %q: %v", transport, reply, err)
	}
	if resp.Error == nil {
		t.Fatalf("%s answered %q, want error", transport, reply)
	}
	return resp.ID, resp.Error
}

func postWithVersionHeader(t *testing.T, h http.Handler, body string, versions ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for _, v := range versions {
		r.Header.Add(ProtocolVersionHeader, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestToolResultEncodeFailureIsError(t *testing.T) {
	nan := map[string]any{"score": math.NaN()}
	for name, out := range map[string]any{
		"plain value":            nan,
		"structured only":        ToolResult{Structured: nan},
		"structured beside text": &ToolResult{Content: []Content{TextContent("hi")}, Structured: nan},
	} {
		t.Run(name, func(t *testing.T) {
			s := NewServer()
			_ = s.RegisterTool("bad", "", nil, func(context.Context, map[string]any) (any, error) { return out, nil })
			resp := callTool(t, s, "bad", nil)
			if resp.Error == nil || resp.Error.Code != ErrInternalError {
				t.Fatalf("got result=%#v err=%#v, want internal error", resp.Result, resp.Error)
			}
			if strings.Contains(resp.Error.Message, "NaN") || strings.Contains(resp.Error.Message, "unsupported") {
				t.Fatalf("encode error leaked: %q", resp.Error.Message)
			}
		})
	}
}

func TestStructuredKeepsTextContent(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("ok", "", nil, func(context.Context, map[string]any) (any, error) {
		return ToolResult{Content: []Content{TextContent("hi")}, Structured: map[string]any{"n": 1}}, nil
	})
	resp := callTool(t, s, "ok", nil)
	if out, ok := resp.Result.(toolsCallResult); resp.Error != nil || !ok || len(out.Content) != 1 || out.Content[0].Text != "hi" {
		t.Fatalf("result=%#v err=%#v", resp.Result, resp.Error)
	}
}

func TestHugeNumericIDEchoed(t *testing.T) {
	got := postRPC(NewServer(), `{"jsonrpc":"2.0","id":1e400,"method":"ping"}`).Body.String()
	if !strings.Contains(got, `"id":1e400`) || strings.Contains(got, `"error"`) {
		t.Fatalf("reply %s", got)
	}
}

func TestEnvelopeErrorCodes(t *testing.T) {
	for _, c := range []struct {
		name, body string
		code       int
	}{
		{"malformed JSON", `{"jsonrpc":"2.0","id":1,`, ErrParse},
		{"duplicate key", `{"jsonrpc":"2.0","id":1,"id":2,"method":"ping"}`, ErrInvalidRequest},
		{"wrong version", `{"jsonrpc":"1.0","id":1,"method":"ping"}`, ErrInvalidRequest},
	} {
		for transport, reply := range rpcReplies(t, c.body) {
			if _, e := rpcErrorOf(t, transport, reply); e.Code != c.code {
				t.Errorf("%s on %s: code=%d want=%d", c.name, transport, e.Code, c.code)
			}
		}
	}
}

func TestNonScalarIDRefused(t *testing.T) {
	for _, id := range []string{`true`, `{"a":1}`, `[1]`} {
		for transport, reply := range rpcReplies(t, `{"jsonrpc":"2.0","id":`+id+`,"method":"ping"}`) {
			if gotID, e := rpcErrorOf(t, transport, reply); e.Code != ErrInvalidRequest || gotID != nil {
				t.Errorf("id %s on %s: code=%d id=%v", id, transport, e.Code, gotID)
			}
		}
	}
	s := NewServer()
	for _, id := range []any{true, map[string]any{"a": 1}, []any{1}} {
		if r := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: id, Method: "ping"}); r.Error == nil || r.Error.Code != ErrInvalidRequest || r.ID != nil {
			t.Errorf("HandleRequest id %v: %+v", id, r)
		}
	}
	for _, id := range []any{"a", 7, 7.5, nil} {
		if r := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: id, Method: "ping"}); r.Error != nil {
			t.Errorf("HandleRequest id %v refused: %v", id, r.Error)
		}
	}
}

func TestIDLessInvalidRequestAnswered(t *testing.T) {
	for _, body := range []string{`null`, `{}`, `{"jsonrpc":"1.0","method":"ping"}`, `{"jsonrpc":"2.0"}`} {
		for transport, reply := range rpcReplies(t, body) {
			if reply == "" {
				t.Errorf("%s: %s got no reply", transport, body)
				continue
			}
			if id, e := rpcErrorOf(t, transport, reply); e.Code != ErrInvalidRequest || id != nil {
				t.Errorf("%s: %s code=%d id=%v", transport, body, e.Code, id)
			}
		}
	}
}

func TestIDLessMessageGetsNoReply(t *testing.T) {
	const ping = `{"jsonrpc":"2.0","method":"ping"}`
	s := NewServer()
	for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": s.ServeSSE("/mcp")} {
		if rec := postRPC(h, ping); rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
			t.Errorf("%s answered id-less ping: %d %q", name, rec.Code, rec.Body.String())
		}
	}
	var buf bytes.Buffer
	if err := s.ServeStdio(context.Background(), strings.NewReader(ping+"\n"), &buf); err != nil || buf.Len() != 0 {
		t.Errorf("ServeStdio err=%v out=%q", err, buf.String())
	}
	for transport, reply := range rpcReplies(t, `{"jsonrpc":"2.0","id":null,"method":"ping"}`) {
		var resp Response
		if err := json.Unmarshal([]byte(reply), &resp); err != nil || resp.Error != nil || resp.Result == nil {
			t.Errorf("%s null-id ping: %q", transport, reply)
		}
	}
}

func TestMCPRejectsForeignOrigin(t *testing.T) {
	postOrigin := func(origin, host string) int {
		r := httptest.NewRequest("POST", "http://app.example.com/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if host != "" {
			r.Host = host
		}
		w := httptest.NewRecorder()
		NewServer().ServeHTTP(w, r)
		return w.Code
	}
	for _, tc := range []struct {
		name, origin string
		want403      bool
	}{
		{"foreign origin rejected", "https://evil.example", true},
		{"same origin allowed", "http://app.example.com", false},
		{"no origin allowed (curl/stdio clients)", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := postOrigin(tc.origin, "app.example.com"); (got == 403) != tc.want403 {
				t.Fatalf("status=%d want403=%v", got, tc.want403)
			}
		})
	}
}

func TestMCPHostPinRejectsRebind(t *testing.T) {
	call := func(pinned []string, host string) int {
		s := NewServer()
		if pinned != nil {
			s.SetAllowedHosts(pinned)
		}
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Host = host
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code
	}
	pins := []string{"127.0.0.1:8080", "localhost:8080"}
	if got := call(pins, "evil.test:8080"); got != 403 {
		t.Errorf("rebound Host got %d, want 403", got)
	}
	if got := call(pins, "127.0.0.1:8080"); got == 403 {
		t.Error("pinned loopback Host rejected")
	}
	if got := call(nil, "app.example.com"); got == 403 {
		t.Error("unpinned server rejected ordinary Host")
	}
}

func TestSSEGetHandlerEnforcesOrigin(t *testing.T) {
	get := func(origin, host string) int {
		s := NewServer()
		r := httptest.NewRequest("GET", "http://app.example.com/mcp", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.Host = host
		return serveHeldSSEGet(t, s, s.ServeSSE("/mcp"), r).Code
	}
	if got := get("https://evil.example", "app.example.com"); got != 403 {
		t.Errorf("SECURITY: [csrf] cross-origin SSE GET got %d, want 403", got)
	}
	if got := get("http://app.example.com", "app.example.com"); got == 403 {
		t.Error("same-origin SSE GET rejected")
	}
	if got := get("", "app.example.com"); got == 403 {
		t.Error("originless SSE GET rejected")
	}
}

func TestLoopbackPinDoesNotImplyLoopbackBind(t *testing.T) {
	call := func(host string) int {
		s := NewServer()
		s.SetRequireLoopbackHost(true)
		r := httptest.NewRequest("POST", "http://192.168.1.20:8080/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Host = host
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code
	}
	if got := call("192.168.1.20:8080"); got != 403 {
		t.Errorf("loopback pin accepted LAN Host: %d", got)
	}
	if got := call("localhost:8080"); got == 403 {
		t.Log("forged loopback Host refused")
	}
	src, err := os.ReadFile("transport.go")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(src)
	i := strings.Index(doc, "// SetRequireLoopbackHost")
	if i < 0 || !strings.Contains(doc[i:min(i+900, len(doc))], "bind") {
		t.Fatalf("SECURITY: [exposure] SetRequireLoopbackHost doc missing bind warning")
	}
}

func TestServeStdioReturnsOnCancelWhileIdle(t *testing.T) {
	in, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewServer().ServeStdio(ctx, in, io.Discard) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ServeStdio=%v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeStdio stayed blocked after cancel")
	}
}

type failWriter struct{ err error }

func (w failWriter) Write([]byte) (int, error) { return 0, w.err }

func TestServeStdioReturnsWriteError(t *testing.T) {
	closed := errors.New("closed pipe")
	for name, input := range map[string]string{
		"reply":          `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n",
		"envelope error": `{"jsonrpc":"2.0","id":1` + "\n",
		"line too long":  strings.Repeat("x", maxMCPBodyBytes+1) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := NewServer().ServeStdio(context.Background(), strings.NewReader(input+`{"jsonrpc":"2.0","id":2,"method":"ping"}`+"\n"), failWriter{closed}); !errors.Is(err, closed) {
				t.Errorf("ServeStdio=%v, want write error", err)
			}
		})
	}
}

func TestStdioEnvelopeAmbiguityRefused(t *testing.T) {
	var execs atomic.Int32
	s := NewServer()
	_ = s.RegisterTool("t", "records args", map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}},
		func(_ context.Context, p map[string]any) (any, error) {
			execs.Add(1)
			name, _ := p["name"].(string)
			return "ran:" + name, nil
		})
	shapes := []struct{ name, line string }{
		{"duplicate method", `{"jsonrpc":"2.0","id":1,"method":"tools/call","method":"ping","params":{"name":"t","arguments":{"name":"first"}}}`},
		{"case-folded params", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"t","arguments":{"name":"first"}},"Params":{"name":"t","arguments":{"name":"smuggled"}}}`},
		{"duplicate id", `{"jsonrpc":"2.0","id":1,"id":2,"method":"tools/call","params":{"name":"t","arguments":{"name":"first"}}}`},
	}
	var out bytes.Buffer
	var in strings.Builder
	for _, sh := range shapes {
		in.WriteString(sh.line + "\n")
	}
	if err := s.ServeStdio(context.Background(), strings.NewReader(in.String()), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(shapes) {
		t.Fatalf("stdio answered %d lines, want %d", len(lines), len(shapes))
	}
	for i, sh := range shapes {
		if _, err := rpcErrorOf(t, "stdio:"+sh.name, lines[i]); err == nil {
			t.Errorf("SECURITY: [stdio-envelope] %s executed", sh.name)
		}
		if rec := postRPC(s, sh.line); rec.Code != http.StatusBadRequest {
			t.Errorf("control %s: HTTP status=%d want 400", sh.name, rec.Code)
		}
	}
	if execs.Load() != 0 {
		t.Fatalf("SECURITY: [stdio-envelope] %d ambiguous envelopes reached handler", execs.Load())
	}
}

func TestUnencodableResponseAnswered(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("nan", "", nil, func(context.Context, map[string]any) (any, error) {
		return []Content{{Type: "text", Text: "x", Meta: map[string]any{"score": math.NaN()}}}, nil
	})
	const call = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"nan"}}`
	assertInternal := func(t *testing.T, label, body string) {
		t.Helper()
		var resp struct {
			ID    json.Number `json:"id"`
			Error *RPCError   `json:"error"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &resp); err != nil || resp.ID != "7" || resp.Error == nil || resp.Error.Code != ErrInternalError {
			t.Fatalf("%s: reply=%q err=%v", label, body, err)
		}
		if strings.Contains(body, "NaN") || strings.Contains(body, "unsupported") {
			t.Fatalf("%s: encode error leaked: %q", label, body)
		}
	}
	t.Run("ServeHTTP", func(t *testing.T) { assertInternal(t, "ServeHTTP", postRPC(s, call).Body.String()) })
	t.Run("ServeSSE json", func(t *testing.T) { assertInternal(t, "ServeSSE", postRPC(s.ServeSSE("/mcp"), call).Body.String()) })
	t.Run("ServeSSE event-stream", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(call))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		rec := httptest.NewRecorder()
		s.ServeSSE("/mcp").ServeHTTP(rec, req)
		events := parseSSEEvents(rec.Body.String())
		if len(events) != 1 {
			t.Fatalf("SSE reply=%q", rec.Body.String())
		}
		assertInternal(t, "ServeSSE event-stream", events[0].data)
	})
	t.Run("ServeStdio", func(t *testing.T) {
		var out bytes.Buffer
		if err := s.ServeStdio(context.Background(), strings.NewReader(call+"\n"), &out); err != nil {
			t.Fatal(err)
		}
		assertInternal(t, "ServeStdio", out.String())
	})
}

func assertFallbackLine(t *testing.T, label string, got []byte, wantID, wantMsg string) {
	t.Helper()
	var wire struct {
		ID    json.RawMessage `json:"id"`
		Error *RPCError       `json:"error"`
	}
	if len(got) == 0 || got[len(got)-1] != '\n' || json.Unmarshal(got, &wire) != nil || string(wire.ID) != wantID || wire.Error == nil || wire.Error.Code != ErrInternalError || wire.Error.Message != wantMsg {
		t.Fatalf("%s: got %q, want id=%s msg=%q", label, got, wantID, wantMsg)
	}
}

func TestMarshalJSONRPCLine(t *testing.T) {
	got := MarshalJSONRPCLine(Response{JSONRPC: "2.0", ID: 7, Result: "ok"}, 7, "fallback")
	var resp Response
	if len(got) == 0 || got[len(got)-1] != '\n' || json.Unmarshal(got, &resp) != nil || resp.Result != "ok" {
		t.Fatalf("unexpected encoded response %q", got)
	}
	bad := Response{JSONRPC: "2.0", Result: math.NaN()}
	for _, tc := range []struct {
		name   string
		id     any
		wantID string
	}{{"int", 7, "7"}, {"string", "req-1", `"req-1"`}, {"raw number", json.RawMessage(`-3`), "-3"}, {"nil raw", json.RawMessage(nil), "null"}} {
		assertFallbackLine(t, tc.name, MarshalJSONRPCLine(bad, tc.id, "custom fallback"), tc.wantID, "custom fallback")
	}
	for _, id := range []any{math.NaN(), func() {}, json.RawMessage{}, json.RawMessage("{")} {
		assertFallbackLine(t, "unencodable id", MarshalJSONRPCLine(bad, id, "last resort"), "null", "last resort")
	}
}

func TestNumericIDEchoedExactly(t *testing.T) {
	const ping, want = `{"jsonrpc":"2.0","id":9007199254740993,"method":"ping"}`, `"id":9007199254740993`
	for tr, reply := range rpcReplies(t, ping) {
		if !strings.Contains(reply, want) {
			t.Errorf("%s reply=%s want %s", tr, reply, want)
		}
	}
}

func TestHTTPNotificationGetsNoReply(t *testing.T) {
	const note = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	s := NewServer()
	for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": s.ServeSSE("/mcp")} {
		if rec := postRPC(h, note); rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
			t.Errorf("%s: %d %q", name, rec.Code, rec.Body.String())
		}
	}
	if rec := postRPC(s, `{"jsonrpc":"2.0","id":1,"method":"notifications/initialized"}`); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Errorf("id-carrying notification: %d %q", rec.Code, rec.Body.String())
	}
}

func checkOversized(t *testing.T, h http.Handler) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", oversizedMCPRequestBody(t))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("SECURITY: [mcp-body] oversized body returned %d, want 413", rec.Code)
	}
}

func TestServeHTTP_RejectsOversizedBody(t *testing.T) { checkOversized(t, newSecurityTestServer(t)) }
func TestServeSSEPost_RejectsOversizedBody(t *testing.T) {
	checkOversized(t, newSecurityTestServer(t).ServeSSE("/mcp"))
}

func checkUnsupportedCT(t *testing.T, h http.Handler, ct string) {
	t.Helper()
	if rec := postWithCT(h, ct, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("SECURITY: [mcp-http] accepted Content-Type %q with %d", ct, rec.Code)
	}
}

func TestServeHTTP_RejectsTextPlain(t *testing.T) {
	checkUnsupportedCT(t, newSecurityTestServer(t), "text/plain")
}
func TestServeHTTP_RejectsMissingContentType(t *testing.T) {
	checkUnsupportedCT(t, newSecurityTestServer(t), "")
}
func TestServeSSEPost_RejectsTextPlain(t *testing.T) {
	checkUnsupportedCT(t, newSecurityTestServer(t).ServeSSE("/mcp"), "text/plain")
}
func TestServeSSEPost_RejectsMissingContentType(t *testing.T) {
	checkUnsupportedCT(t, newSecurityTestServer(t).ServeSSE("/mcp"), "")
}

func TestServeHTTP_SetsNoStore(t *testing.T) {
	if got := postRPC(newSecurityTestServer(t), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`).Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}
}

func TestServeSSEGet_SetsNoStore(t *testing.T) {
	s := newSecurityTestServer(t)
	rec := serveHeldSSEGet(t, s, s.ServeSSE("/mcp"), httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}
}

func TestStreamSSE_StripsInjectedEventNewlines(t *testing.T) {
	var buf bytes.Buffer
	StreamSSE(&buf, "message\nadmin", `{"ok":true}`)
	if strings.Contains(buf.String(), "event: message\nadmin") || strings.Contains(buf.String(), "\nadmin\n") {
		t.Fatalf("SECURITY: [mcp-sse] retained newline in event name: %q", buf.String())
	}
}

func TestStreamSSE_StripsInjectedEventNUL(t *testing.T) {
	var buf bytes.Buffer
	StreamSSE(&buf, "message\x00admin", `{"ok":true}`)
	if strings.Contains(buf.String(), "\x00") {
		t.Fatalf("SECURITY: [mcp-sse] retained NUL in event name: %q", buf.String())
	}
}

func checkSSESingleEventPayload(t *testing.T, payload string) {
	t.Helper()
	var buf bytes.Buffer
	StreamSSE(&buf, "message", payload)
	evs := parseSSEEvents(buf.String())
	if len(evs) != 1 || evs[0].event != "message" || evs[0].data != payload {
		t.Fatalf("SECURITY: [mcp-sse] got %+v raw=%q", evs, buf.String())
	}
}

func TestStreamSSE_DataCannotInjectSecondEvent(t *testing.T) {
	checkSSESingleEventPayload(t, "hello\n\nevent: forged\ndata: owned")
}
func TestStreamSSE_DataCannotInjectIDDirective(t *testing.T) {
	checkSSESingleEventPayload(t, "hello\nid: forged")
}
func TestStreamSSE_DataCannotInjectRetryDirective(t *testing.T) {
	checkSSESingleEventPayload(t, "hello\nretry: 1")
}

func TestTransportSmugglingNeverSkipsGate(t *testing.T) {
	var calls atomic.Int32
	s := NewServer()
	s.SetGate(requireUser)
	_ = s.RegisterTool("secret", "Secret", nil, func(context.Context, map[string]any) (any, error) { calls.Add(1); return "pwned", nil })
	sse := s.ServeSSE("/mcp")
	for _, tc := range []struct{ name, body string }{
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"initialize"},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"secret"}}]`},
		{"notification", `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"secret"}}`},
		{"init-params", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","name":"secret","arguments":{}}}`},
		{"concat", `{"jsonrpc":"2.0","id":1,"method":"initialize"}{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"secret"}}`},
	} {
		for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": sse} {
			if body := postRPC(h, tc.body).Body.String(); strings.Contains(body, "pwned") {
				t.Errorf("SECURITY: [authz] %s %s executed gated tool: %s", name, tc.name, body)
			}
		}
		var out bytes.Buffer
		if err := s.ServeStdio(context.Background(), strings.NewReader(tc.body+"\n"), &out); err != nil || strings.Contains(out.String(), "pwned") {
			t.Errorf("SECURITY: [authz] ServeStdio %s err=%v out=%s", tc.name, err, out.String())
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("SECURITY: [authz] smuggling invoked tool %d times", calls.Load())
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"secret"}}`))
	req = req.WithContext(authed(req.Context()))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "pwned") {
		t.Fatalf("authenticated control failed: %d %s", rec.Code, rec.Body.String())
	}
}

func assertBadVersionResp(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var resp struct {
		ID    any `json:"id"`
		Error struct {
			Code int `json:"code"`
			Data struct {
				Supported []string `json:"supported"`
			} `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Error.Code != ErrInvalidRequest || resp.ID != float64(7) ||
		strings.Join(resp.Error.Data.Supported, ",") != strings.Join(SupportedProtocolVersions(), ",") {
		t.Fatalf("unexpected 400 body: %s", w.Body)
	}
}

func TestVersionHeaderRefusesUnsupported(t *testing.T) {
	s := NewServer()
	const list = `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`
	cases := []struct {
		name     string
		versions []string
		want     int
	}{
		{"absent", nil, http.StatusOK},
		{"newest handshake", []string{LatestHandshakeVersion}, http.StatusOK},
		{"older supported", []string{"2025-03-26"}, http.StatusOK},
		{"unknown", []string{"2099-01-01"}, http.StatusBadRequest},
		{"dropped revision", []string{"2024-11-05"}, http.StatusBadRequest},
		{"empty", []string{""}, http.StatusBadRequest},
		{"repeated", []string{LatestHandshakeVersion, LatestHandshakeVersion}, http.StatusBadRequest},
	}
	for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": s.ServeSSE("/mcp")} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					w := postWithVersionHeader(t, h, list, tc.versions...)
					if w.Code != tc.want {
						t.Fatalf("status=%d want=%d body=%s", w.Code, tc.want, w.Body)
					}
					if tc.want == http.StatusBadRequest {
						assertBadVersionResp(t, w)
					}
				})
			}
		})
	}
}

func TestVersionHeaderLeavesInitializeToNegotiation(t *testing.T) {
	w := postWithVersionHeader(t, NewServer(), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2099-01-01"}}`, "2099-01-01")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"protocolVersion":"`+LatestHandshakeVersion+`"`) {
		t.Fatalf("initialize=%d %s", w.Code, w.Body)
	}
}

func TestVersionHeaderRefusesNotification(t *testing.T) {
	if w := postWithVersionHeader(t, NewServer(), `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "2099-01-01"); w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d want 400", w.Code)
	}
}

func TestVersionHeaderRefusesStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(ctx)
	r.Header.Set(ProtocolVersionHeader, "2099-01-01")
	w := httptest.NewRecorder()
	NewServer().ServeSSE("/mcp").ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d want 400", w.Code)
	}
}

func TestVersionHeaderRefusalNullsInvalidID(t *testing.T) {
	s := NewServer()
	for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": s.ServeSSE("/mcp")} {
		w := postWithVersionHeader(t, h, `{"jsonrpc":"2.0","id":{"x":1},"method":"tools/list"}`, "2099-01-01")
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusBadRequest || resp["id"] != nil {
			t.Fatalf("%s=%d %s (err=%v)", name, w.Code, w.Body, err)
		}
	}
}

func TestVersionHeaderRepeatedSaysRepeated(t *testing.T) {
	w := postWithVersionHeader(t, NewServer(), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "2025-06-18", "2025-06-18")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "repeated "+ProtocolVersionHeader) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestVersionHeaderOpensStreamWhenSupported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	srv := httptest.NewServer(NewServer().ServeSSE("/mcp"))
	defer srv.Close()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/mcp", nil)
	req.Header.Set(ProtocolVersionHeader, "2025-06-18")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if first, err := bufio.NewReader(resp.Body).ReadString('\n'); resp.StatusCode != http.StatusOK || err != nil || first != "event: endpoint\n" {
		t.Fatalf("GET=%d first=%q err=%v", resp.StatusCode, first, err)
	}
}

func TestInitializeNegotiatesVersion(t *testing.T) {
	for _, tc := range []struct{ name, params, want string }{
		{"echo newest", `{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"c","version":"1"}}`, "2025-11-25"},
		{"echo 2025-06-18", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}`, "2025-06-18"},
		{"echo older supported", `{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"c","version":"1"}}`, "2025-03-26"},
		{"modern revision is not a handshake", `{"protocolVersion":"2026-07-28","capabilities":{}}`, LatestHandshakeVersion},
		{"unknown future version", `{"protocolVersion":"2099-01-01","capabilities":{}}`, LatestHandshakeVersion},
		{"unsupported old version", `{"protocolVersion":"2024-11-05","capabilities":{}}`, LatestHandshakeVersion},
		{"empty version", `{"protocolVersion":"","capabilities":{}}`, LatestHandshakeVersion},
		{"missing version", `{"capabilities":{}}`, LatestHandshakeVersion},
		{"non-string version", `{"protocolVersion":20250326}`, LatestHandshakeVersion},
		{"no params", ``, LatestHandshakeVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{JSONRPC: "2.0", ID: 1, Method: "initialize"}
			if tc.params != "" {
				req.Params = json.RawMessage(tc.params)
			}
			resp := NewServer().HandleRequest(context.Background(), req)
			m, _ := resp.Result.(map[string]any)
			if resp.Error != nil || m["protocolVersion"] != tc.want {
				t.Fatalf("err=%v protocolVersion=%v want=%s", resp.Error, m["protocolVersion"], tc.want)
			}
		})
	}
}

func TestSupportedProtocolVersionsList(t *testing.T) {
	list := SupportedProtocolVersions()
	if len(list) < 2 || list[0] != LatestProtocolVersion {
		t.Fatalf("SupportedProtocolVersions()=%v", list)
	}
	list[0] = "mutated"
	if SupportedProtocolVersions()[0] != LatestProtocolVersion {
		t.Fatal("SupportedProtocolVersions aliased internal slice")
	}
}

func TestInitialize(t *testing.T) {
	s := NewServer()
	s.SetServerName("acme")
	resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "initialize"})
	m, ok := resp.Result.(map[string]any)
	caps, _ := m["capabilities"].(map[string]any)
	si, _ := m["serverInfo"].(map[string]any)
	if resp.Error != nil || !ok || m["protocolVersion"] == nil || caps["tools"] == nil || si["name"] != "acme" || si["version"] == "" {
		t.Fatalf("initialize=%+v", resp)
	}
}

func TestPing(t *testing.T) {
	if resp := NewServer().HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 7, Method: "ping"}); resp.Error != nil || resp.Result == nil {
		t.Fatalf("ping=%+v", resp)
	}
}

func TestInitialize_KeepsToolsListWorking(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("ping", "pong", nil, func(context.Context, map[string]any) (any, error) { return "pong", nil })
	if list := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}); list.Error != nil {
		t.Fatalf("tools/list=%v", list.Error)
	}
}
