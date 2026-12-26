package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type testKey struct{}

func noopPrompt(context.Context, map[string]string) ([]PromptMessage, error) { return nil, nil }

func mustRegisterPrompt(t *testing.T, s *Server, name string, h PromptHandler, opts ...PromptOption) {
	t.Helper()
	if err := s.RegisterPrompt(name, h, opts...); err != nil {
		t.Fatalf("register prompt %s: %v", name, err)
	}
}

func mustRegisterResource(t *testing.T, s *Server, uri, name string) {
	t.Helper()
	if err := s.RegisterResource(uri, name, "text/plain", func(context.Context) (ResourceContents, error) { return ResourceContents{}, nil }); err != nil {
		t.Fatalf("register resource %s: %v", uri, err)
	}
}

func mustRegisterTemplate(t *testing.T, s *Server, uriTemplate, name string, opts ...ResourceTemplateOption) {
	t.Helper()
	if err := s.RegisterResourceTemplate(uriTemplate, name, "text/markdown", opts...); err != nil {
		t.Fatalf("register template %s: %v", uriTemplate, err)
	}
}

func listPromptNames(t *testing.T, s *Server, ctx context.Context) []string {
	t.Helper()
	return listField(t, s, ctx, "prompts/list", func(r promptsListResult) []Prompt { return r.Prompts }, func(p Prompt) string { return p.Name })
}

func listTemplateURIs(t *testing.T, s *Server, ctx context.Context) []string {
	t.Helper()
	return listField(t, s, ctx, "resources/templates/list", func(r resourceTemplatesListResult) []ResourceTemplate { return r.ResourceTemplates }, func(tpl ResourceTemplate) string { return tpl.URITemplate })
}

func callPromptsGet(t *testing.T, s *Server, ctx context.Context, params string) Response {
	t.Helper()
	return s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: "prompts/get", Params: json.RawMessage(params)})
}

func wireJSON(t *testing.T, resp Response) string {
	t.Helper()
	b, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func walkList(t *testing.T, s *Server, ctx context.Context, method string) []map[string]any {
	t.Helper()
	var pages []map[string]any
	cursor := ""
	for range 64 {
		req := Request{JSONRPC: "2.0", ID: 1, Method: method}
		if cursor != "" {
			req.Params, _ = json.Marshal(map[string]string{"cursor": cursor})
		}
		resp := s.HandleRequest(ctx, req)
		if resp.Error != nil {
			t.Fatalf("%s page %d: %v", method, len(pages)+1, resp.Error)
		}
		m := wireResult(t, resp)
		pages = append(pages, m)
		next, _ := m["nextCursor"].(string)
		if next == "" {
			return pages
		}
		cursor = next
	}
	t.Fatalf("%s did not terminate", method)
	return nil
}

func pageFieldNames(m map[string]any, key, field string) []string {
	items, _ := m[key].([]any)
	names := make([]string, 0, len(items))
	for _, it := range items {
		if im, ok := it.(map[string]any); ok {
			if s, ok := im[field].(string); ok {
				names = append(names, s)
			}
		}
	}
	return names
}

func sweepCall(t *testing.T, s *Server, method string, params any) Response {
	t.Helper()
	raw, _ := json.Marshal(params)
	return s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: method, Params: raw})
}

func sweepQuiet(t *testing.T) {
	t.Helper()
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
}

func checkListPages(t *testing.T, s *Server, method, key, field string, wantFn func(string) string) {
	t.Helper()
	pages := walkList(t, s, context.Background(), method)
	if len(pages) != 4 {
		t.Fatalf("pages=%d want 4", len(pages))
	}
	var all []string
	for i, p := range pages {
		_, hasCur := p["nextCursor"]
		wantSize, last := 3, i == len(pages)-1
		if last {
			wantSize = 1
		}
		if hasCur == last {
			t.Errorf("page %d nextCursor=%v", i, p["nextCursor"])
		}
		names := pageFieldNames(p, key, field)
		if len(names) != wantSize {
			t.Errorf("page %d len=%d want %d", i, len(names), wantSize)
		}
		all = append(all, names...)
	}
	wantAll := make([]string, 10)
	for i := range 10 {
		wantAll[i] = wantFn(fmt.Sprintf("item_%02d", i))
	}
	if !slices.IsSorted(all) || !slices.Equal(all, wantAll) {
		t.Errorf("got %v want %v", all, wantAll)
	}
}

func TestListPaginationCoversAllItems(t *testing.T) {
	s := NewServer()
	s.listPageSize = 3
	for i := range 10 {
		name := fmt.Sprintf("item_%02d", i)
		mustRegisterOpen(t, s, name)
		mustRegisterPrompt(t, s, name, noopPrompt)
		mustRegisterResource(t, s, "ui://"+name, name)
		mustRegisterTemplate(t, s, "ui://"+name+"/{id}", name)
	}
	for _, tc := range []struct {
		method, key, field string
		want               func(string) string
	}{
		{"tools/list", "tools", "name", func(n string) string { return n }},
		{"resources/list", "resources", "uri", func(n string) string { return "ui://" + n }},
		{"resources/templates/list", "resourceTemplates", "uriTemplate", func(n string) string { return "ui://" + n + "/{id}" }},
		{"prompts/list", "prompts", "name", func(n string) string { return n }},
	} {
		t.Run(tc.method, func(t *testing.T) { checkListPages(t, s, tc.method, tc.key, tc.field, tc.want) })
	}
}

func TestListShortSetOmitsNextCursor(t *testing.T) {
	s := NewServer()
	mustRegisterOpen(t, s, "solo")
	if got := listJSON(t, s, "tools/list"); got != `{"tools":[{"name":"solo","description":"d","inputSchema":{"type":"object"}}]}` {
		t.Errorf("tools/list=%s", got)
	}
	mustRegisterPrompt(t, s, "solo_p", noopPrompt)
	mustRegisterResource(t, s, "ui://solo", "solo")
	mustRegisterTemplate(t, s, "ui://solo/{id}", "solo")
	for _, method := range []string{"resources/list", "resources/templates/list", "prompts/list"} {
		if blob := listJSON(t, s, method); strings.Contains(blob, "nextCursor") {
			t.Errorf("%s carried nextCursor: %s", method, blob)
		}
	}
}

func TestForgedCursorIsRejected(t *testing.T) {
	s := NewServer()
	s.listPageSize = 1
	mustRegisterOpen(t, s, "t0")
	mustRegisterOpen(t, s, "t1")
	mustRegisterPrompt(t, s, "p0", noopPrompt)
	mustRegisterPrompt(t, s, "p1", noopPrompt)
	real, _ := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}))["nextCursor"].(string)
	parts := strings.Split(real, ".")
	if len(parts) != 3 {
		t.Fatalf("cursor=%q", real)
	}
	badPayload, _ := json.Marshal(cursorPayload{Method: "tools/list", Offset: 99})
	promptCur, _ := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "prompts/list"}))["nextCursor"].(string)
	for name, cursor := range map[string]string{
		"garbage":            "nonsense",
		"empty":              "",
		"wrong version":      "v2." + parts[1] + "." + parts[2],
		"tampered payload":   parts[0] + "." + base64.RawURLEncoding.EncodeToString(badPayload) + "." + parts[2],
		"tampered mac":       real[:len(real)-3] + "AAA",
		"foreign method":     promptCur,
		"bad base64 payload": "v1.!!!." + parts[2],
	} {
		resp := sweepCall(t, s, "tools/list", map[string]string{"cursor": cursor})
		if name == "empty" {
			if resp.Error != nil {
				t.Errorf("empty cursor errored: %v", resp.Error)
			}
			continue
		}
		if resp.Error == nil || resp.Error.Code != ErrInvalidParams {
			t.Errorf("%s: resp=%+v", name, resp)
		}
	}
	if _, err := s.decodeListCursor("tools/list", s.encodeListCursor("tools/list", -1)); err == nil {
		t.Error("negative offset accepted")
	}
}

func TestStaleCursorPastEndEmptyPage(t *testing.T) {
	s := NewServer()
	mustRegisterOpen(t, s, "only")
	for _, offset := range []int{1, 5} {
		resp := sweepCall(t, s, "tools/list", map[string]string{"cursor": s.encodeListCursor("tools/list", offset)})
		m := wireResult(t, resp)
		if resp.Error != nil || len(m["tools"].([]any)) != 0 || m["nextCursor"] != nil {
			t.Fatalf("offset %d: resp=%+v m=%v", offset, resp, m)
		}
	}
}

func TestPromptArgNullRefused(t *testing.T) {
	s, ran := NewServer(), false
	mustRegisterPrompt(t, s, "code_review", func(context.Context, map[string]string) ([]PromptMessage, error) { ran = true; return nil, nil },
		WithPromptArguments(PromptArgument{Name: "code", Required: true}, PromptArgument{Name: "style"}))
	for _, args := range []string{`{"code":null}`, `{"code":"x","style":null}`, `{"code":5}`, `{"code":["x"]}`} {
		ran = false
		if resp := callPromptsGet(t, s, context.Background(), `{"name":"code_review","arguments":`+args+`}`); resp.Error == nil || resp.Error.Code != ErrInvalidParams || ran {
			t.Errorf("%s: err=%v ran=%v", args, resp.Error, ran)
		}
	}
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"code_review","arguments":{"code":""}}`); resp.Error != nil {
		t.Errorf("empty string refused: %v", resp.Error)
	}
}

func TestPromptsListReturnsArguments(t *testing.T) {
	s := NewServer()
	mustRegisterPrompt(t, s, "code_review", noopPrompt, WithPromptDescription("Review code"),
		WithPromptArguments(PromptArgument{Name: "code", Description: "The code", Required: true}, PromptArgument{Name: "style", Description: "Review style"}))
	want := `{"prompts":[{"name":"code_review","description":"Review code","arguments":[{"name":"code","description":"The code","required":true},{"name":"style","description":"Review style"}]}]}`
	if got := listJSON(t, s, "prompts/list"); got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestPromptsGetReturnsMessages(t *testing.T) {
	s := NewServer()
	mustRegisterPrompt(t, s, "code_review", func(_ context.Context, args map[string]string) ([]PromptMessage, error) {
		return []PromptMessage{{Role: "user", Content: TextContent("Review this: " + args["code"])}, {Role: "assistant", Content: TextContent("Ready.")}}, nil
	}, WithPromptDescription("Code review"), WithPromptArguments(PromptArgument{Name: "code", Required: true}))
	resp := callPromptsGet(t, s, context.Background(), `{"name":"code_review","arguments":{"code":"x=1"}}`)
	var got any
	if resp.Error != nil || json.Unmarshal([]byte(wireJSON(t, resp)), &got) != nil {
		t.Fatalf("resp=%+v", resp)
	}
	want := map[string]any{"description": "Code review", "messages": []any{
		map[string]any{"role": "user", "content": map[string]any{"type": "text", "text": "Review this: x=1"}},
		map[string]any{"role": "assistant", "content": map[string]any{"type": "text", "text": "Ready."}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v want %#v", got, want)
	}
}

func TestPromptsGetUnknownNameErrors(t *testing.T) {
	s := NewServer()
	mustRegisterPrompt(t, s, "known", noopPrompt)
	resp := callPromptsGet(t, s, context.Background(), `{"name":"missing","arguments":{}}`)
	if resp.Error == nil || resp.Error.Code != ErrInvalidParams || !strings.Contains(resp.Error.Message, "missing") || resp.ID != 1 {
		t.Fatalf("resp=%+v", resp)
	}
}

func TestPromptsGetMissingRequiredArgErrors(t *testing.T) {
	s, ran := NewServer(), false
	mustRegisterPrompt(t, s, "code_review", func(context.Context, map[string]string) ([]PromptMessage, error) { ran = true; return nil, nil },
		WithPromptArguments(PromptArgument{Name: "code", Required: true}))
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"code_review","arguments":{}}`); resp.Error == nil || resp.Error.Code != ErrInvalidParams || ran {
		t.Fatalf("missing arg: err=%v ran=%v", resp.Error, ran)
	}
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"code_review","arguments":{"code":"x"}}`); resp.Error != nil {
		t.Fatal(resp.Error)
	}
}

func TestPromptGateRefusesGet(t *testing.T) {
	s, ran := NewServer(), false
	mustRegisterPrompt(t, s, "secret_prompt", func(context.Context, map[string]string) ([]PromptMessage, error) { ran = true; return nil, nil }, WithPromptGate(requireUser))
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"secret_prompt"}`); resp.Error == nil || ran {
		t.Fatalf("SECURITY: [authz] unauthed prompt: err=%v ran=%v", resp.Error, ran)
	}
	if resp := callPromptsGet(t, s, authed(context.Background()), `{"name":"secret_prompt"}`); resp.Error != nil {
		t.Fatal(resp.Error)
	}
}

func TestGatedPromptHidesArgNames(t *testing.T) {
	s := NewServer()
	mustRegisterPrompt(t, s, "secret_prompt", noopPrompt, WithPromptGate(requireUser), WithPromptArguments(PromptArgument{Name: "code", Required: true}))
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"secret_prompt"}`); resp.Error == nil || strings.Contains(resp.Error.Message, "code") {
		t.Fatalf("SECURITY: [disclosure] unauthed=%+v", resp.Error)
	}
	if resp := callPromptsGet(t, s, authed(context.Background()), `{"name":"secret_prompt"}`); resp.Error == nil || !strings.Contains(resp.Error.Message, "code") {
		t.Fatalf("authed=%+v", resp.Error)
	}
}

func TestPromptsGetPanicBecomesError(t *testing.T) {
	s := NewServer()
	mustRegisterPrompt(t, s, "boom", func(context.Context, map[string]string) ([]PromptMessage, error) { panic("kaboom") })
	mustRegisterPrompt(t, s, "boom_gate", noopPrompt, WithPromptGate(func(context.Context) error { panic("gate boom") }))
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"boom"}`); resp.Error == nil || resp.Error.Code != ErrInternalError || resp.Error.Message != "internal prompt error" {
		t.Errorf("boom=%+v", resp.Error)
	}
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"boom_gate"}`); resp.Error == nil || resp.Error.Code != ErrInvalidParams || resp.Error.Message != `prompt "boom_gate" not found` {
		t.Errorf("boom_gate=%+v", resp.Error)
	}
}

func TestInitializeAdvertisesPrompts(t *testing.T) {
	s := NewServer()
	mustRegisterPrompt(t, s, "p", noopPrompt)
	if !strings.Contains(listJSON(t, s, "initialize"), `"prompts"`) {
		t.Fatal("prompts capability missing")
	}
}

func TestInitializeOmitsPromptsWhenEmpty(t *testing.T) {
	s := NewServer()
	mustRegisterResource(t, s, "ui://x", "X")
	if strings.Contains(listJSON(t, s, "initialize"), `"prompts"`) {
		t.Fatal("empty prompts advertised")
	}
}

func TestRegisterPrompt_Validation(t *testing.T) {
	s := NewServer()
	if s.RegisterPrompt("", noopPrompt) == nil || s.RegisterPrompt("p", nil) == nil || s.RegisterPrompt("p", noopPrompt) != nil || s.RegisterPrompt("p", noopPrompt) == nil {
		t.Fatal("prompt registration validation failed")
	}
}

func TestTemplatesListWireShape(t *testing.T) {
	s := NewServer()
	mustRegisterTemplate(t, s, "help://docs/{topic}", "Docs", WithResourceTemplateDescription("Per-topic docs"))
	want := `{"resourceTemplates":[{"uriTemplate":"help://docs/{topic}","name":"Docs","description":"Per-topic docs","mimeType":"text/markdown"}]}`
	if got := listJSON(t, s, "resources/templates/list"); got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestRegisterTemplateValidation(t *testing.T) {
	s := NewServer()
	if s.RegisterResourceTemplate("", "T", "text/markdown") == nil || s.RegisterResourceTemplate("ui://x/{id}", "", "text/markdown") == nil ||
		s.RegisterResourceTemplate("ui://x/{id}", "T", "text/markdown") != nil || s.RegisterResourceTemplate("ui://x/{id}", "T2", "text/markdown") == nil {
		t.Fatal("template registration validation failed")
	}
}

func TestTemplatesAdvertiseResources(t *testing.T) {
	s := NewServer()
	mustRegisterTemplate(t, s, "ui://apps/{appId}/manifest", "App manifests")
	if !strings.Contains(listJSON(t, s, "initialize"), `"resources"`) {
		t.Fatal("templates-only server missing resources capability")
	}
}

func TestResourceReadCarriesMeta(t *testing.T) {
	s := NewServer()
	if err := s.RegisterApp(sampleApp()); err != nil {
		t.Fatal(err)
	}
	mustRegisterResource(t, s, "doc://plain", "plain")
	read := func(uri string) map[string]any {
		return wireResult(t, sweepCall(t, s, "resources/read", map[string]any{"uri": uri}))["contents"].([]any)[0].(map[string]any)
	}
	csp := read("ui://app/studio.html")["_meta"].(map[string]any)["ui"].(map[string]any)["csp"].(map[string]any)
	if got, _ := csp["connectDomains"].([]any); len(got) != 1 || got[0] != "https://api.example.com" {
		t.Fatalf("csp=%v", csp)
	}
	if _, ok := read("doc://plain")["_meta"]; ok {
		t.Error("plain resource carried _meta")
	}
}

func TestResourcesReadURINeverNormalizes(t *testing.T) {
	s := NewServer()
	_ = staticResource(s, "ui://app/x.html", "X", "text/html", "<h1>contents</h1>")
	for _, uri := range []string{
		"file:///etc/passwd", "/etc/passwd", "../../etc/passwd", "ui://app/../../etc/passwd",
		"ui://app/x/../x.html", "ui://app/%2e%2e/x.html", "ui://app/%2E%2E/x.html", "ui://app/%78.html",
		"ui://APP/X.HTML", "ui://app/x.html/", "ui://app/x.html ", " ui://app/x.html",
		"ui://app/x.html\x00", "ui://app/./x.html", "ui://app//x.html",
	} {
		if resp := sweepCall(t, s, "resources/read", map[string]any{"uri": uri}); resp.Error == nil || resp.Error.Code != ErrResourceNotFound {
			t.Errorf("SECURITY: [traversal] uri %q resolved: %+v", uri, resp)
		}
	}
	if resp := sweepCall(t, s, "resources/read", map[string]any{"uri": "ui://app/x.html"}); resp.Error != nil {
		t.Fatalf("exact uri failed: %v", resp.Error)
	}
}

func TestRegisterTool_AppearsInList(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("greet", "Say hello", map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}, noopTool)
	resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	res, ok := resp.Result.(toolsListResult)
	if resp.Error != nil || !ok || len(res.Tools) != 1 || res.Tools[0].Name != "greet" || res.Tools[0].Description != "Say hello" || res.Tools[0].InputSchema == nil {
		t.Fatalf("resp=%+v", resp)
	}
}

func TestCallTool_ValidParams(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("add", "Add numbers", map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "integer"}, "b": map[string]any{"type": "integer"}}},
		func(_ context.Context, p map[string]any) (any, error) {
			return map[string]any{"sum": p["a"].(float64) + p["b"].(float64)}, nil
		})
	resp := sweepCall(t, s, "tools/call", map[string]any{"name": "add", "arguments": map[string]any{"a": 3, "b": 4}})
	res, ok := resp.Result.(toolsCallResult)
	var parsed map[string]any
	if resp.Error != nil || !ok || len(res.Content) != 1 || res.Content[0].Type != "text" || json.Unmarshal([]byte(res.Content[0].Text), &parsed) != nil || parsed["sum"] != float64(7) {
		t.Fatalf("resp=%+v parsed=%v", resp, parsed)
	}
}

func TestCallTool_UnknownTool(t *testing.T) {
	if resp := sweepCall(t, NewServer(), "tools/call", map[string]any{"name": "nonexistent"}); resp.Error == nil || resp.Error.Code != ErrInvalidParams {
		t.Fatalf("resp=%+v", resp)
	}
}

func TestCallTool_InvalidParams(t *testing.T) {
	s := NewServer()
	for _, params := range []json.RawMessage{nil, json.RawMessage(`not-json`), json.RawMessage(`{"name":""}`)} {
		if resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 4, Method: "tools/call", Params: params}); resp.Error == nil || resp.Error.Code != ErrInvalidParams {
			t.Errorf("params %q: %+v", params, resp)
		}
	}
}

func TestUnknownMethod(t *testing.T) {
	if resp := NewServer().HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 7, Method: "unknown/method"}); resp.Error == nil || resp.Error.Code != ErrMethodNotFound {
		t.Fatalf("resp=%+v", resp)
	}
}

func TestInvalidJSONRPCVersion(t *testing.T) {
	if resp := NewServer().HandleRequest(context.Background(), Request{JSONRPC: "1.0", ID: 8, Method: "tools/list"}); resp.Error == nil || resp.Error.Code != ErrInvalidRequest {
		t.Fatalf("resp=%+v", resp)
	}
}

func TestHTTPTransport_Post(t *testing.T) {
	s := NewServer()
	w := postRPC(s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var resp Response
	if w.Code != http.StatusOK || json.NewDecoder(w.Body).Decode(&resp) != nil || resp.Error != nil {
		t.Fatalf("POST=%d %+v", w.Code, resp)
	}
	w2 := httptest.NewRecorder()
	s.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/", nil))
	if w2.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET=%d want 405", w2.Code)
	}
}

func TestHTTPTransport_ToolsCall(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("echo", "Echo", nil, func(_ context.Context, p map[string]any) (any, error) { return p["msg"], nil })
	w := postRPC(s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"msg":"hello"}}}`)
	var resp Response
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil || resp.Error != nil {
		t.Fatalf("err=%v resp=%+v", err, resp)
	}
	if first := resp.Result.(map[string]any)["content"].([]any)[0].(map[string]any); first["text"] != "hello" {
		t.Errorf("text=%v", first["text"])
	}
}

func TestToolHandler_ReceivesContext(t *testing.T) {
	s := NewServer()
	var gotCtx context.Context
	_ = s.RegisterTool("check_ctx", "Check context", nil, func(ctx context.Context, _ map[string]any) (any, error) { gotCtx = ctx; return "ok", nil })
	ctx := context.WithValue(context.Background(), testKey{}, "test-value")
	if resp := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 10, Method: "tools/call", Params: json.RawMessage(`{"name":"check_ctx"}`)}); resp.Error != nil || gotCtx == nil || gotCtx.Value(testKey{}) != "test-value" {
		t.Fatalf("err=%v ctx=%v", resp.Error, gotCtx)
	}
}

func TestStdioTransport(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("ping", "Ping", nil, func(context.Context, map[string]any) (any, error) { return "pong", nil })
	var out bytes.Buffer
	in := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ping"}}` + "\n"
	if err := s.ServeStdio(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines=%d", len(lines))
	}
	for i, line := range lines {
		var resp Response
		if err := json.Unmarshal([]byte(line), &resp); err != nil || resp.Error != nil {
			t.Fatalf("line %d: %v %+v", i, err, resp)
		}
	}
}

func TestStdioLineLimit(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("echo", "Echo", nil, func(_ context.Context, p map[string]any) (any, error) { return len(p["text"].(string)), nil })
	call := func(n int) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"` + strings.Repeat("x", n) + `"}}}` + "\n"
	}
	var out bytes.Buffer
	if err := s.ServeStdio(context.Background(), strings.NewReader(call(200<<10)), &out); err != nil {
		t.Fatal(err)
	}
	var resp Response
	if json.Unmarshal(out.Bytes(), &resp) != nil || resp.Error != nil || resp.ID != float64(1) {
		t.Fatalf("200 KiB: %.200s", out.String())
	}
	pad := maxMCPBodyBytes - (len(call(0)) - 1)
	for _, ending := range []string{"\n", "\r\n"} {
		out.Reset()
		line := strings.TrimSuffix(call(pad), "\n") + ending
		if err := s.ServeStdio(context.Background(), strings.NewReader(line), &out); err != nil {
			t.Fatalf("ending %q: %v", ending, err)
		}
		resp = Response{}
		if json.Unmarshal(out.Bytes(), &resp) != nil || resp.Error != nil {
			t.Fatalf("ending %q: %.200s", ending, out.String())
		}
	}
	for _, n := range []int{pad + 1, maxMCPBodyBytes} {
		out.Reset()
		if err := s.ServeStdio(context.Background(), strings.NewReader(call(n)), &out); err == nil || !strings.Contains(out.String(), "request line exceeds") {
			t.Fatalf("over by %d: err=%v out=%.200s", n-pad, err, out.String())
		}
	}
}

func TestStdioNotificationGetsNoReply(t *testing.T) {
	in := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"ping"}` + "\n" +
		`{"jsonrpc":"2.0","id":3,"method":"notifications/initialized"}` + "\n"
	var out bytes.Buffer
	if err := NewServer().ServeStdio(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines=%d out=%s", len(lines), out.String())
	}
	for i, line := range lines {
		var resp Response
		if json.Unmarshal([]byte(line), &resp) != nil || resp.ID != float64(i+1) || (i < 2 && resp.Error != nil) {
			t.Fatalf("line %d=%s", i, line)
		}
	}
}

func TestRegisterTool_Duplicate(t *testing.T) {
	s := NewServer()
	if s.RegisterTool("x", "first", nil, noopTool) != nil || s.RegisterTool("x", "dup", nil, noopTool) == nil {
		t.Fatal("duplicate check failed")
	}
}

func TestRegisterTool_EmptyName(t *testing.T) {
	if NewServer().RegisterTool("", "no name", nil, noopTool) == nil {
		t.Fatal("empty name accepted")
	}
}

func TestRegisterTool_NilHandler(t *testing.T) {
	if NewServer().RegisterTool("nil", "nil handler", nil, nil) == nil {
		t.Fatal("nil handler accepted")
	}
}

func TestCallTool_HandlerError(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("fail", "Always fails", nil, func(context.Context, map[string]any) (any, error) { return nil, fmt.Errorf("boom") })
	if resp := sweepCall(t, s, "tools/call", map[string]any{"name": "fail"}); resp.Error == nil || resp.Error.Code != ErrInternalError {
		t.Fatalf("resp=%+v", resp)
	}
}

func TestSweepPanickingGatesMaskAsUnknown(t *testing.T) {
	sweepQuiet(t)
	boom := func(context.Context) error { panic("boom") }
	s := NewServer()
	_ = s.RegisterTool("listed", "", nil, noopTool, WithToolGate(boom))
	_ = s.RegisterTool("wrapped", "", nil, Gated(boom, noopTool))
	mustRegisterPrompt(t, s, "p", noopPrompt, WithPromptGate(boom))
	if res, ok := sweepCall(t, s, "tools/list", map[string]any{}).Result.(toolsListResult); !ok || len(res.Tools) != 1 || res.Tools[0].Name != "wrapped" {
		t.Fatalf("tools/list=%+v", res)
	}
	if call := sweepCall(t, s, "tools/call", map[string]any{"name": "wrapped"}); call.Error == nil || call.Error.Code != ErrInvalidParams || call.Error.Message != `tool "wrapped" not found` {
		t.Fatalf("wrapped=%+v", call.Error)
	}
	inner := Gated(boom, noopTool)
	_ = s.RegisterTool("closure", "", nil, func(ctx context.Context, p map[string]any) (any, error) { return inner(ctx, p) })
	if call := sweepCall(t, s, "tools/call", map[string]any{"name": "closure"}); call.Error == nil || call.Error.Code != ErrInvalidParams || call.Error.Message != `tool "closure" not found` {
		t.Fatalf("closure=%+v", call.Error)
	}
	var get Response
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				t.Fatalf("prompt panic escaped: %v", rec)
			}
		}()
		get = sweepCall(t, s, "prompts/get", map[string]any{"name": "p"})
	}()
	if get.Error == nil || get.Error.Code != ErrInvalidParams || get.Error.Message != `prompt "p" not found` {
		t.Fatalf("prompt=%+v", get.Error)
	}
}

func TestSweepDevImpliedToolsWithdrawnAndBarred(t *testing.T) {
	sweepQuiet(t)
	s := NewServer()
	for _, name := range []string{"b-dev", "a-dev"} {
		_ = s.RegisterTool(name, "", nil, noopTool, WithDevImplied())
	}
	_ = s.RegisterTool("explicit", "", nil, noopTool)
	if got := s.UnregisterDevImpliedTools(); !slices.Equal(got, []string{"a-dev", "b-dev"}) || !s.HasTool("explicit") || s.HasTool("a-dev") {
		t.Fatalf("withdrawn=%v", got)
	}
	if err := s.RegisterTool("late-dev", "", nil, noopTool, WithDevImplied()); err != nil || s.HasTool("late-dev") {
		t.Fatalf("late-dev err=%v has=%v", err, s.HasTool("late-dev"))
	}
	if err := s.RegisterTool("late-explicit", "", nil, noopTool); err != nil || !s.HasTool("late-explicit") {
		t.Fatalf("late-explicit err=%v", err)
	}
}

func TestSweepHugeIntegerArgumentKeepsDigits(t *testing.T) {
	var got map[string]any
	s := NewServer()
	_ = s.RegisterTool("t", "", nil, func(_ context.Context, p map[string]any) (any, error) { got = p; return nil, nil })
	if resp := callRawParams(s, "tools/call", `{"name":"t","arguments":{"big":9007199254740993,"small":7,"frac":1.5}}`); resp.Error != nil {
		t.Fatal(resp.Error)
	}
	if n, ok := got["big"].(json.Number); !ok || n.String() != "9007199254740993" || got["small"] != float64(7) || got["frac"] != float64(1.5) {
		t.Fatalf("got=%#v", got)
	}
}

func TestSweepDistinctURICapAppliesAcrossCallers(t *testing.T) {
	s := NewServer()
	subscribe := func(caller, i int, uri string) Response {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.RemoteAddr = fmt.Sprintf("10.0.0.%d:4000", caller+1)
		return s.HandleRequest(WithRequest(context.Background(), r), Request{JSONRPC: "2.0", ID: i, Method: "resources/subscribe", Params: json.RawMessage(`{"uri":"` + uri + `"}`)})
	}
	for i := range maxResourceSubscriptions {
		if resp := subscribe(i%4, i, fmt.Sprintf("x://%d", i)); resp.Error != nil {
			t.Fatalf("subscribe %d: %v", i, resp.Error)
		}
	}
	if subscribe(9, 0, "x://fresh-caller").Error == nil || subscribe(9, 0, "x://5").Error != nil {
		t.Fatal("distinct-uri cap failed across callers")
	}
}

func TestSweepDefaultSeatCapIsSixteen(t *testing.T) {
	s := NewServer()
	for i := range 16 {
		if _, ok := s.addSSESubscriber(context.Background(), "peer:10.0.0.1"); !ok {
			t.Fatalf("stream %d refused", i+1)
		}
	}
	if _, ok := s.addSSESubscriber(context.Background(), "peer:10.0.0.1"); ok {
		t.Fatal("17th stream admitted")
	}
}

func TestSweepEmptyListingsAnswerArrays(t *testing.T) {
	refuse := func(context.Context) error { return errors.New("no") }
	s := NewServer()
	_ = s.RegisterTool("t", "", nil, noopTool, WithToolGate(refuse))
	mustRegisterPrompt(t, s, "p", noopPrompt, WithPromptGate(refuse))
	mustRegisterTemplate(t, s, "ui://t/{id}", "t", WithResourceTemplateGate(refuse))
	_ = staticResource(s, "ui://r", "r", "text/markdown", "x", WithResourceGate(refuse))
	for method, key := range map[string]string{
		"tools/list": "tools", "prompts/list": "prompts", "resources/list": "resources", "resources/templates/list": "resourceTemplates",
	} {
		m := wireResult(t, sweepCall(t, s, method, map[string]any{}))
		if arr, ok := m[key].([]any); !ok || len(arr) != 0 {
			t.Errorf("%s: %s=%#v", method, key, m[key])
		}
	}
}
