package mcp

import (
	"bufio"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

const modernMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`

func noopTool(context.Context, map[string]any) (any, error) { return "ok", nil }

func modernServer(t *testing.T) *Server {
	t.Helper()
	s := NewServer()
	s.SetServerInfo("acme", "3.1.0")
	s.SetInstructions("Use orders_* for orders.")
	if err := s.RegisterTool("echo", "d", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) {
		return ToolResult{Content: []Content{TextContent("hi")}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterResource("r://a", "a", "text/plain", func(context.Context) (ResourceContents, error) {
		return ResourceContents{Text: "a"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func handleJSON(t *testing.T, s *Server, raw string) map[string]any {
	t.Helper()
	var req Request
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(s.HandleRequest(context.Background(), req))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func errCode(m map[string]any) float64 {
	e, _ := m["error"].(map[string]any)
	c, _ := e["code"].(float64)
	return c
}

func modernPOST(t *testing.T, h http.Handler, body string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(w.Body.Bytes()), &out); err != nil {
		t.Fatalf("body %q: %v", w.Body, err)
	}
	return w.Code, out
}

func listJSON(t *testing.T, s *Server, method string) string {
	t.Helper()
	resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: method})
	if resp.Error != nil {
		t.Fatalf("%s: %v", method, resp.Error)
	}
	return wireJSON(t, resp)
}

func listedTools(t *testing.T, s *Server) map[string]map[string]any {
	t.Helper()
	var out struct {
		Tools []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal([]byte(listJSON(t, s, "tools/list")), &out); err != nil {
		t.Fatal(err)
	}
	byName := map[string]map[string]any{}
	for _, tool := range out.Tools {
		byName[tool["name"].(string)] = tool
	}
	return byName
}

func TestExtensionCapabilities(t *testing.T) {
	s, ctx := NewServer(), context.Background()
	before := map[string]map[string]any{}
	for _, method := range []string{"initialize", "server/discover"} {
		before[method] = wireResult(t, s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: method}))["capabilities"].(map[string]any)
		if _, exists := before[method]["extensions"]; exists {
			t.Fatalf("%s advertised unregistered extensions", method)
		}
	}
	nested := map[string]any{"readTool": "settings.read"}
	if err := s.RegisterExtension("openai/settings", nested); err != nil {
		t.Fatal(err)
	}
	nested["readTool"] = "changed"
	for _, method := range []string{"initialize", "server/discover"} {
		caps := wireResult(t, s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: method}))["capabilities"].(map[string]any)
		if ext := caps["extensions"].(map[string]any)["openai/settings"].(map[string]any); ext["readTool"] != "settings.read" {
			t.Fatalf("%s: %v", method, ext)
		}
		delete(caps, "extensions")
		if !reflect.DeepEqual(caps, before[method]) {
			t.Fatalf("%s: capabilities changed: %v", method, caps)
		}
	}
}

func TestExtensionRejectsInvalidRegistration(t *testing.T) {
	s := NewServer()
	for _, name := range []string{"", " leading", "trailing ", "unprefixed", "bad-.prefix/name", "bad_prefix/name", "test/name with space", "test/name\u00a0space", "test/-name", "test/name-", "test/\x00", "test/\xff", strings.Repeat("x", 257), "test/" + strings.Repeat("x", 252)} {
		if err := s.RegisterExtension(name, map[string]any{}); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	if longest := "test/" + strings.Repeat("x", 251); len(longest) != 256 || s.RegisterExtension(longest, map[string]any{}) != nil {
		t.Fatal("refused 256-byte name")
	}
	for _, bad := range []map[string]any{{"large": strings.Repeat("x", 64*1024)}, nil, {"bad": func() {}}} {
		if s.RegisterExtension("test/bad", bad) == nil {
			t.Fatalf("accepted invalid capability %#v", bad)
		}
	}
	if s.RegisterExtension("test/ext", map[string]any{}) != nil || s.RegisterExtension("test/ext", map[string]any{}) == nil {
		t.Fatal("duplicate check failed")
	}
}

func TestIconsAppearInListings(t *testing.T) {
	icon := Icon{Src: "https://example.com/i.png", MimeType: "image/png", Sizes: []string{"48x48"}, Theme: "dark"}
	const want = `"icons":[{"src":"https://example.com/i.png","mimeType":"image/png","sizes":["48x48"],"theme":"dark"}]`
	s := NewServer()
	mustOK(t, s.RegisterTool("t", "d", map[string]any{"type": "object"}, noopTool, WithToolIcons(icon)))
	mustOK(t, s.RegisterResource("r://x", "x", "text/plain", func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "x"}, nil }, WithResourceIcons(icon)))
	_ = s.RegisterResourceTemplate("r://{id}", "rt", "text/plain", WithResourceTemplateIcons(icon))
	mustOK(t, s.RegisterPrompt("p", noopPrompt, WithPromptIcons(icon)))
	for _, m := range []string{"tools/list", "resources/list", "resources/templates/list", "prompts/list"} {
		if got := listJSON(t, s, m); !strings.Contains(got, want) {
			t.Errorf("%s=%s", m, got)
		}
	}
	if got := listJSON(t, NewServer(), "tools/list"); strings.Contains(got, "icons") {
		t.Errorf("unexpected icons: %s", got)
	}
}

func TestIconOptionsRefuseUnsafeSrc(t *testing.T) {
	for _, ic := range []Icon{
		{Src: "http://example.com/i.png"}, {Src: "javascript:alert(1)"}, {Src: "file:///etc/passwd"},
		{Src: "//example.com/i.png"}, {Src: "data:image/png;base64"}, {Src: "https://example.com/i.png", Theme: "sepia"},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("WithToolIcons(%+v) did not panic", ic)
				}
			}()
			WithToolIcons(ic)
		}()
	}
	WithToolIcons(Icon{Src: "data:image/svg+xml;base64,PHN2Zy8+"}, Icon{Src: "https://example.com/i.svg", Theme: "light"})
}

func TestServerDetailsInInitialize(t *testing.T) {
	s := NewServer()
	s.SetServerInfo("acme", "2.0.0")
	if s.SetServerDetails(ServerDetails{WebsiteURL: "http://acme.example"}) == nil || s.SetServerDetails(ServerDetails{Icons: []Icon{{Src: "ftp://x/y"}}}) == nil {
		t.Fatal("unsafe server details accepted")
	}
	if got := listJSON(t, s, "initialize"); strings.Contains(got, "websiteUrl") || strings.Contains(got, "icons") {
		t.Fatalf("refused SetServerDetails mutated serverInfo: %s", got)
	}
	if err := s.SetServerDetails(ServerDetails{Title: "Acme", Description: "Orders and refunds", WebsiteURL: "https://acme.example", Icons: []Icon{{Src: "https://acme.example/i.png"}}}); err != nil {
		t.Fatal(err)
	}
	got := listJSON(t, s, "initialize")
	for _, want := range []string{`"name":"acme"`, `"version":"2.0.0"`, `"title":"Acme"`, `"description":"Orders and refunds"`, `"websiteUrl":"https://acme.example"`, `"icons":[{"src":"https://acme.example/i.png"}]`} {
		if !strings.Contains(got, want) {
			t.Errorf("initialize=%s missing %s", got, want)
		}
	}
}

func TestArgsRefusalIsToolExecutionError(t *testing.T) {
	s, ran := NewServer(), false
	schema := map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}, "required": []string{"n"}}
	mustOK(t, s.RegisterTool("t", "d", schema, func(context.Context, map[string]any) (any, error) { ran = true; return "ok", nil }))
	resp := callRawParams(s, "tools/call", `{"name":"t","arguments":{"n":"x"}}`)
	if b, _ := json.Marshal(resp); resp.Error != nil || !strings.Contains(string(b), `"isError":true`) || !strings.Contains(string(b), "arguments.n") || ran {
		t.Fatalf("tools/call=%s ran=%v", b, ran)
	}
	_, err := s.CallTool(context.Background(), "t", map[string]any{"n": "x"})
	var rpc *RPCError
	if !errors.As(err, &rpc) || rpc.Code != ErrInvalidParams || ran {
		t.Fatalf("CallTool err=%v ran=%v", err, ran)
	}
}

func TestNotFoundCodes(t *testing.T) {
	s := NewServer()
	if tool := callRawParams(s, "tools/call", `{"name":"nope"}`); tool.Error == nil || tool.Error.Code != ErrInvalidParams {
		t.Errorf("unknown tool=%+v", tool.Error)
	}
	if res := callRawParams(s, "resources/read", `{"uri":"r://nope"}`); res.Error == nil || res.Error.Code != ErrResourceNotFound {
		t.Errorf("unknown resource=%+v", res.Error)
	}
}

func TestIconSizesAreCopied(t *testing.T) {
	sizes, s := []string{"48x48"}, NewServer()
	mustOK(t, s.RegisterTool("t", "d", map[string]any{"type": "object"}, noopTool, WithToolIcons(Icon{Src: "https://example.com/i.png", Sizes: sizes})))
	server := []Icon{{Src: "https://example.com/s.png", Sizes: []string{"16x16"}}}
	_ = s.SetServerDetails(ServerDetails{Icons: server})
	sizes[0], server[0].Sizes[0] = "1x1", "1x1"
	if !strings.Contains(listJSON(t, s, "tools/list"), `"sizes":["48x48"]`) || !strings.Contains(listJSON(t, s, "initialize"), `"sizes":["16x16"]`) {
		t.Fatal("mutating caller slices changed listed icons")
	}
}

func TestNestedArgsRefusalIsNotTheCallersToolError(t *testing.T) {
	s := NewServer()
	inner := map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}, "required": []string{"n"}}
	mustOK(t, s.RegisterTool("inner", "d", inner, noopTool))
	mustOK(t, s.RegisterTool("outer", "d", map[string]any{"type": "object"}, func(ctx context.Context, _ map[string]any) (any, error) {
		return s.CallTool(ctx, "inner", map[string]any{"n": "x"})
	}))
	resp := callRawParams(s, "tools/call", `{"name":"outer","arguments":{}}`)
	if b, _ := json.Marshal(resp); resp.Error == nil || resp.Error.Code != ErrInvalidParams || strings.Contains(string(b), `"isError"`) {
		t.Fatalf("outer=%s", b)
	}
}

func TestGateHiddenToolIsNotFoundNotToolError(t *testing.T) {
	s := NewServer()
	schema := map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}, "required": []string{"n"}}
	mustOK(t, s.RegisterTool("hidden", "d", schema, noopTool, WithToolGate(func(context.Context) error { return errors.New("no") })))
	resp := callRawParams(s, "tools/call", `{"name":"hidden","arguments":{"n":"x"}}`)
	if b, _ := json.Marshal(resp); resp.Error == nil || resp.Error.Code != ErrInvalidParams || !strings.Contains(resp.Error.Message, "not found") || strings.Contains(string(b), `"isError"`) {
		t.Fatalf("hidden=%s", b)
	}
}

type sseNotifyRecorder struct {
	mu               sync.Mutex
	rec              *httptest.ResponseRecorder
	ready, notif     chan struct{}
	readyFn, notifFn sync.Once
}

func (r *sseNotifyRecorder) Header() http.Header { return r.rec.Header() }
func (r *sseNotifyRecorder) WriteHeader(code int) {
	r.mu.Lock()
	r.rec.WriteHeader(code)
	r.mu.Unlock()
}
func (r *sseNotifyRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	n, err := r.rec.Write(p)
	body := r.rec.Body.String()
	r.mu.Unlock()
	if strings.Contains(body, "notifications/tools/list_changed") {
		r.notifFn.Do(func() { close(r.notif) })
	}
	return n, err
}
func (r *sseNotifyRecorder) Flush() {
	r.mu.Lock()
	r.rec.Flush()
	r.mu.Unlock()
	r.readyFn.Do(func() { close(r.ready) })
}

func TestIsListingCheckDistinguishesListFromCall(t *testing.T) {
	if IsListingCheck(nil) || IsNotificationCheck(nil) || IsListingCheck(context.Background()) || IsNotificationCheck(context.Background()) {
		t.Fatal("nil/Background reported true")
	}
	srv, seen := NewServer(), []bool(nil)
	mustOK(t, srv.RegisterTool("secret_tool", "Secret", map[string]any{"type": "object"},
		func(ctx context.Context, _ map[string]any) (any, error) {
			if IsListingCheck(ctx) || IsNotificationCheck(ctx) {
				t.Error("handler saw marker")
			}
			return "ok", nil
		},
		WithToolGate(func(ctx context.Context) error { seen = append(seen, IsListingCheck(ctx)); return nil })))
	_ = srv.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	_ = callRawParams(srv, "tools/call", `{"name":"secret_tool","arguments":{}}`)
	_, _ = srv.CallTool(withListingCheck(context.Background()), "secret_tool", nil)
	if !slices.Equal(seen, []bool{true, false, false}) {
		t.Fatalf("tool gate saw %v", seen)
	}
	assertServerGateListingCheck(t, srv)
	assertDirectPromptAndResourceClearMarker(t)
	assertNotificationCheckMarker(t)
}

func assertServerGateListingCheck(t *testing.T, srv *Server) {
	t.Helper()
	var seen []bool
	srv.SetGate(func(ctx context.Context) error { seen = append(seen, IsListingCheck(ctx)); return nil })
	_ = srv.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 3, Method: "tools/list"})
	_, _ = srv.ListToolsFor(context.Background())
	_ = callRawParams(srv, "tools/call", `{"name":"secret_tool","arguments":{}}`)
	_, _ = srv.CallToolFor(withListingCheck(context.Background()), "secret_tool", nil)
	if !slices.Equal(seen, []bool{true, true, false, false}) {
		t.Fatalf("SetGate saw %v", seen)
	}
}

func assertDirectPromptAndResourceClearMarker(t *testing.T) {
	t.Helper()
	srv, noList := NewServer(), func(ctx context.Context) error {
		if IsListingCheck(ctx) {
			t.Error("gate saw IsListingCheck")
		}
		return nil
	}
	mustOK(t, srv.RegisterPrompt("p1", func(ctx context.Context, _ map[string]string) ([]PromptMessage, error) {
		if IsListingCheck(ctx) {
			t.Error("prompt handler saw IsListingCheck")
		}
		return []PromptMessage{{Role: "user", Content: TextContent("hi")}}, nil
	}, WithPromptGate(noList)))
	mustOK(t, srv.RegisterResource("doc://one", "One", "text/plain", func(ctx context.Context) (ResourceContents, error) {
		if IsListingCheck(ctx) {
			t.Error("resource handler saw IsListingCheck")
		}
		return ResourceContents{Text: "body"}, nil
	}, WithResourceGate(noList)))
	marked := withListingCheck(context.Background())
	if r := srv.HandleRequest(marked, Request{JSONRPC: "2.0", ID: 1, Method: "prompts/get", Params: []byte(`{"name":"p1"}`)}); r.Error != nil {
		t.Fatal(r.Error)
	}
	if r := srv.HandleRequest(marked, Request{JSONRPC: "2.0", ID: 2, Method: "resources/read", Params: []byte(`{"uri":"doc://one"}`)}); r.Error != nil {
		t.Fatal(r.Error)
	}
}

func assertNotificationCheckMarker(t *testing.T) {
	t.Helper()
	srv := NewServer()
	var mu sync.Mutex
	var srvNotif, itemNotif, srvList, itemList bool
	srv.SetGate(func(ctx context.Context) error {
		if IsNotificationCheck(ctx) {
			mu.Lock()
			srvNotif, srvList = true, IsListingCheck(ctx)
			mu.Unlock()
		}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(ctx)
	req.Header.Set("Accept", "text/event-stream")
	rec := &sseNotifyRecorder{rec: httptest.NewRecorder(), ready: make(chan struct{}), notif: make(chan struct{})}
	done := make(chan struct{})
	go func() { defer close(done); srv.ServeSSE("/mcp").ServeHTTP(rec, req) }()
	<-rec.ready
	mustOK(t, srv.RegisterTool("live_notify_tool", "Notify", map[string]any{"type": "object"}, noopTool,
		WithToolGate(func(ctx context.Context) error {
			mu.Lock()
			itemNotif, itemList = IsNotificationCheck(ctx), IsListingCheck(ctx)
			mu.Unlock()
			return nil
		})))
	<-rec.notif
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if !srvNotif || !itemNotif || srvList || itemList {
		t.Fatalf("markers=(%v %v %v %v)", srvNotif, itemNotif, srvList, itemList)
	}
}

func TestToolAnnotationsServedInToolsList(t *testing.T) {
	s, readOnly := NewServer(), Bool(true)
	mustOK(t, s.RegisterTool("lookup", "Look up", map[string]any{"type": "object"}, noopTool,
		WithAnnotations(Annotations{Title: "Look something up", ReadOnlyHint: readOnly, DestructiveHint: Bool(false), OpenWorldHint: Bool(false)})))
	*readOnly = false
	mustOK(t, s.RegisterTool("plain", "Plain", map[string]any{"type": "object"}, noopTool))
	_ = s.RegisterApp(AppConfig{Name: "widget", Description: "Widget", InputSchema: map[string]any{"type": "object"}, Handler: noopTool, ResourceURI: "ui://w/app.html", HTML: "<p>hi</p>", Annotations: &Annotations{ReadOnlyHint: Bool(true)}})
	tools := listedTools(t, s)
	want := map[string]any{"title": "Look something up", "readOnlyHint": true, "destructiveHint": false, "openWorldHint": false}
	if !reflect.DeepEqual(tools["lookup"]["annotations"], want) {
		t.Errorf("annotations=%#v want %#v", tools["lookup"]["annotations"], want)
	}
	if _, ok := tools["plain"]["annotations"]; ok {
		t.Errorf("plain had annotations: %#v", tools["plain"]["annotations"])
	}
	if app, _ := tools["widget"]["annotations"].(map[string]any); app["readOnlyHint"] != true {
		t.Errorf("widget annotations=%#v", tools["widget"])
	}
}

func TestAnnotationWarningsNameMissingHints(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	full := WithAnnotations(Annotations{ReadOnlyHint: Bool(true), DestructiveHint: Bool(false), OpenWorldHint: Bool(false)})
	s := NewServer()
	mustOK(t, s.RegisterTool("quiet_off", "", nil, noopTool))
	if sink.Get("tool") != "" {
		t.Fatalf("warned off: %#v", sink.Attrs())
	}
	s.SetAnnotationWarnings(true)
	mustOK(t, s.RegisterTool("bare", "", nil, noopTool))
	if sink.Get("tool") != "bare" || sink.Get("missing") != "readOnlyHint, destructiveHint, openWorldHint" {
		t.Fatalf("bare=%#v", sink.Attrs())
	}
	sink.Reset()
	mustOK(t, s.RegisterTool("partial", "", nil, noopTool, WithAnnotations(Annotations{ReadOnlyHint: Bool(false), IdempotentHint: Bool(true)})))
	if sink.Get("tool") != "partial" || sink.Get("missing") != "destructiveHint, openWorldHint" {
		t.Fatalf("partial=%#v", sink.Attrs())
	}
	sink.Reset()
	mustOK(t, s.RegisterTool("full", "", nil, noopTool, full))
	mustOK(t, s.RegisterTool("dev_only", "", nil, noopTool, WithDevImplied()))
	if sink.Get("tool") != "" {
		t.Fatalf("warned hinted/dev: %#v", sink.Attrs())
	}
}

func TestInitializeServesInstructions(t *testing.T) {
	s := NewServer()
	init := func() map[string]any {
		return s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "initialize"}).Result.(map[string]any)
	}
	if _, ok := init()["instructions"]; ok {
		t.Fatal("unset instructions served")
	}
	s.SetInstructions("Generate barcodes.")
	if init()["instructions"] != "Generate barcodes." || s.Instructions() != "Generate barcodes." {
		t.Fatal("instructions missing")
	}
	s.SetInstructions("")
	if _, ok := init()["instructions"]; ok {
		t.Fatal("cleared instructions still served")
	}
}

func TestRequestMetaReachesHandlerAsCopy(t *testing.T) {
	s := NewServer()
	var seen, again map[string]any
	mustOK(t, s.RegisterTool("echo", "", map[string]any{"type": "object"}, func(ctx context.Context, _ map[string]any) (any, error) {
		seen = RequestMeta(ctx)
		if seen != nil {
			seen["openai/subject"] = "forged"
			seen["openai/userLocation"].(map[string]any)["city"] = "forged"
		}
		again = RequestMeta(ctx)
		return "ok", nil
	}))
	if r := callRawParams(s, "tools/call", `{"name":"echo","arguments":{},"_meta":{"openai/subject":"anon-1","openai/locale":"fr-FR","openai/userLocation":{"city":"Lyon"},"n":3}}`); r.Error != nil {
		t.Fatal(r.Error)
	}
	if again["openai/subject"] != "anon-1" || again["openai/locale"] != "fr-FR" || again["openai/userLocation"].(map[string]any)["city"] != "Lyon" || again["n"] != float64(3) {
		t.Fatalf("again=%#v", again)
	}
	outer := ContextWithRequestMeta(context.Background(), map[string]any{"openai/subject": "outer"})
	for _, params := range []string{`{"name":"echo"}`, `{"name":"echo","_meta":null}`} {
		seen, again = map[string]any{}, map[string]any{}
		if r := s.HandleRequest(outer, Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: json.RawMessage(params)}); r.Error != nil || seen != nil || again != nil {
			t.Fatalf("%s: err=%v seen=%#v again=%#v", params, r.Error, seen, again)
		}
	}
}

func TestRequestMetaRefusals(t *testing.T) {
	s, ran := NewServer(), false
	mustOK(t, s.RegisterTool("echo", "", nil, func(context.Context, map[string]any) (any, error) { ran = true; return "ok", nil }))
	for name, params := range map[string]string{
		"string": `{"name":"echo","_meta":"x"}`,
		"array":  `{"name":"echo","_meta":[1]}`,
		"number": `{"name":"echo","_meta":1}`,
		"huge":   `{"name":"echo","_meta":{"k":"` + strings.Repeat("a", maxRequestMetaBytes) + `"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			ran = false
			if resp := callRawParams(s, "tools/call", params); resp.Error == nil || resp.Error.Code != ErrInvalidParams || !strings.Contains(resp.Error.Message, "_meta") || ran {
				t.Fatalf("resp=%+v ran=%v", resp.Error, ran)
			}
		})
	}
}

func TestContextWithRequestMetaCopies(t *testing.T) {
	meta := map[string]any{"openai/locale": "en-US", "list": []any{"a"}}
	ctx := ContextWithRequestMeta(context.Background(), meta)
	meta["openai/locale"], meta["list"].([]any)[0] = "changed", "changed"
	if got := RequestMeta(ctx); got["openai/locale"] != "en-US" || got["list"].([]any)[0] != "a" || RequestMeta(context.Background()) != nil {
		t.Fatalf("RequestMeta=%#v", got)
	}
}

type warnedTools struct {
	mu    sync.Mutex
	names []string
}

func (w *warnedTools) Enabled(context.Context, slog.Level) bool { return true }
func (w *warnedTools) WithAttrs([]slog.Attr) slog.Handler       { return w }
func (w *warnedTools) WithGroup(string) slog.Handler            { return w }
func (w *warnedTools) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "tool" {
			w.mu.Lock()
			w.names = append(w.names, a.Value.String())
			w.mu.Unlock()
		}
		return true
	})
	return nil
}
func (w *warnedTools) take() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := strings.Join(w.names, ",")
	w.names = nil
	return out
}

func TestAnnotationWarningsCoverEarlierTools(t *testing.T) {
	warned, prev := &warnedTools{}, slog.Default()
	slog.SetDefault(slog.New(warned))
	t.Cleanup(func() { slog.SetDefault(prev) })
	full := WithAnnotations(Annotations{ReadOnlyHint: Bool(true), DestructiveHint: Bool(false), OpenWorldHint: Bool(false)})
	s := NewServer()
	for name, opts := range map[string][]ToolOption{"b_bare": nil, "a_bare": nil, "full": {full}, "dev_only": {WithDevImplied()}} {
		mustOK(t, s.RegisterTool(name, "", nil, noopTool, opts...))
	}
	if warned.take() != "" {
		t.Fatal("warned early")
	}
	s.SetAnnotationWarnings(true)
	if got := warned.take(); got != "a_bare,b_bare" {
		t.Fatalf("got %q", got)
	}
	s.SetAnnotationWarnings(false)
	s.SetAnnotationWarnings(true)
	mustOK(t, s.RegisterTool("late_bare", "", nil, noopTool))
	if got := warned.take(); got != "late_bare" {
		t.Fatalf("got %q", got)
	}
	s.UnregisterTool("a_bare")
	mustOK(t, s.RegisterTool("a_bare", "", nil, noopTool))
	if got := warned.take(); got != "a_bare" {
		t.Fatalf("got %q", got)
	}
}

func TestListedToolsCarryAnnotationCopies(t *testing.T) {
	s := NewServer()
	mustOK(t, s.RegisterTool("lookup", "", nil, noopTool, WithAnnotations(Annotations{ReadOnlyHint: Bool(true)})))
	*s.ListTools()[0].Annotations.ReadOnlyHint = false
	listed, err := s.ListToolsFor(context.Background())
	if err != nil || !*listed[0].Annotations.ReadOnlyHint {
		t.Fatalf("ListTools mutated stored tool: err=%v", err)
	}
	*listed[0].Annotations.ReadOnlyHint = false
	if listedTools(t, s)["lookup"]["annotations"].(map[string]any)["readOnlyHint"] != true {
		t.Fatal("ListToolsFor mutated stored tool")
	}
}

func TestModernResultFields(t *testing.T) {
	s := modernServer(t)
	for _, tc := range []struct {
		method, params string
		cacheable      bool
	}{
		{"tools/list", `{` + modernMeta + `}`, true},
		{"resources/list", `{` + modernMeta + `}`, true},
		{"resources/templates/list", `{` + modernMeta + `}`, true},
		{"resources/read", `{"uri":"r://a",` + modernMeta + `}`, true},
		{"tools/call", `{"name":"echo",` + modernMeta + `}`, false},
	} {
		t.Run(tc.method, func(t *testing.T) {
			r, _ := handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"`+tc.method+`","params":`+tc.params+`}`)["result"].(map[string]any)
			meta, _ := r["_meta"].(map[string]any)
			info, _ := meta[MetaServerInfo].(map[string]any)
			_, hasTTL := r["ttlMs"]
			if r == nil || r["resultType"] != "complete" || info["name"] != "acme" || info["version"] != "3.1.0" ||
				hasTTL != tc.cacheable || (tc.cacheable && (r["ttlMs"] != float64(0) || r["cacheScope"] != "private")) {
				t.Fatalf("result=%v", r)
			}
		})
	}
	if r, _ := handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)["result"].(map[string]any); r == nil || r["resultType"] != nil || r["_meta"] != nil {
		t.Fatalf("legacy=%v", r)
	}
}

func TestModernUnsupportedVersion(t *testing.T) {
	s := modernServer(t)
	out := handleJSON(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2099-01-01"}}}`)
	data, _ := out["error"].(map[string]any)["data"].(map[string]any)
	sup, _ := data["supported"].([]any)
	if errCode(out) != ErrUnsupportedProtocolVersion || data["requested"] != "2099-01-01" || len(sup) != 1 || sup[0] != LatestProtocolVersion {
		t.Fatalf("unsupported=%v", out)
	}
	hs := handleJSON(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2025-11-25"}}}`)
	he, _ := hs["error"].(map[string]any)
	hsup, _ := he["data"].(map[string]any)["supported"].([]any)
	if msg, _ := he["message"].(string); errCode(hs) != ErrUnsupportedProtocolVersion || !strings.Contains(msg, "initialize") || len(hsup) != 1 || hsup[0] != LatestProtocolVersion {
		t.Fatalf("handshake=%v", hs)
	}
	if bad := handleJSON(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":20260728}}}`); errCode(bad) != ErrInvalidParams {
		t.Fatalf("numeric=%v", bad)
	}
}

func TestServerDiscover(t *testing.T) {
	s := modernServer(t)
	for _, params := range []string{`{` + modernMeta + `}`, `{}`} {
		r, _ := handleJSON(t, s, `{"jsonrpc":"2.0","id":"d","method":"server/discover","params":`+params+`}`)["result"].(map[string]any)
		versions, _ := r["supportedVersions"].([]any)
		caps, _ := r["capabilities"].(map[string]any)
		meta, _ := r["_meta"].(map[string]any)
		if r == nil || len(versions) != len(SupportedProtocolVersions()) || versions[0] != LatestProtocolVersion ||
			caps["tools"] == nil || caps["resources"] == nil || caps["prompts"] != nil ||
			r["instructions"] != "Use orders_* for orders." || meta[MetaServerInfo] == nil ||
			r["resultType"] != "complete" || r["cacheScope"] != "private" {
			t.Fatalf("discover=%v", r)
		}
	}
}

func TestModernRemovedMethodsAndCodes(t *testing.T) {
	s := modernServer(t)
	for _, m := range []string{"initialize", "ping", "resources/subscribe", "resources/unsubscribe", "logging/setLevel"} {
		if out := handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"`+m+`","params":{"uri":"r://a",`+modernMeta+`}}`); errCode(out) != ErrMethodNotFound {
			t.Errorf("modern %s=%v", m, out)
		}
	}
	if errCode(handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"r://none",`+modernMeta+`}}`)) != ErrInvalidParams {
		t.Error("modern unknown resource != -32602")
	}
	if errCode(handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"r://none"}}`)) != ErrResourceNotFound {
		t.Error("legacy unknown resource != -32002")
	}
}

func TestModernHTTPHeaders(t *testing.T) {
	s := modernServer(t)
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo",` + modernMeta + `}}`
	full := map[string]string{ProtocolVersionHeader: "2026-07-28", MethodHeader: "tools/call", NameHeader: "echo"}
	with := func(k, v string) map[string]string {
		h := map[string]string{}
		for a, b := range full {
			h[a] = b
		}
		if v == "" {
			delete(h, k)
		} else {
			h[k] = v
		}
		return h
	}
	cases := []struct {
		name    string
		headers map[string]string
		status  int
		code    float64
	}{
		{"all headers", full, http.StatusOK, 0},
		{"base64 name", with(NameHeader, "=?base64?"+base64.StdEncoding.EncodeToString([]byte("echo"))+"?="), http.StatusOK, 0},
		{"missing version", with(ProtocolVersionHeader, ""), http.StatusBadRequest, ErrHeaderMismatch},
		{"missing method", with(MethodHeader, ""), http.StatusBadRequest, ErrHeaderMismatch},
		{"wrong method", with(MethodHeader, "tools/list"), http.StatusBadRequest, ErrHeaderMismatch},
		{"missing name", with(NameHeader, ""), http.StatusBadRequest, ErrHeaderMismatch},
		{"wrong name", with(NameHeader, "other"), http.StatusBadRequest, ErrHeaderMismatch},
		{"bad base64 name", with(NameHeader, "=?base64?***?="), http.StatusBadRequest, ErrHeaderMismatch},
		{"base64 of another name", with(NameHeader, "=?base64?"+base64.StdEncoding.EncodeToString([]byte("other"))+"?="), http.StatusBadRequest, ErrHeaderMismatch},
	}
	for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": s.ServeSSE("/mcp")} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					if status, out := modernPOST(t, h, call, tc.headers); status != tc.status || errCode(out) != tc.code {
						t.Fatalf("=%d %v, want %d %v", status, out, tc.status, tc.code)
					}
				})
			}
		})
	}
}

func TestModernHTTPStatusMapping(t *testing.T) {
	s := modernServer(t)
	list := func(v string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"` + v + `"}}}`
	}
	hdr := func(v, m string) map[string]string {
		return map[string]string{ProtocolVersionHeader: v, MethodHeader: m}
	}
	for _, tc := range []struct {
		name, body string
		headers    map[string]string
		status     int
		code       float64
	}{
		{"header disagrees with _meta", list("2026-07-28"), hdr("2025-11-25", "tools/list"), http.StatusBadRequest, ErrHeaderMismatch},
		{"unsupported modern version", list("2099-01-01"), hdr("2099-01-01", "tools/list"), http.StatusBadRequest, ErrUnsupportedProtocolVersion},
		{"unknown modern method", `{"jsonrpc":"2.0","id":1,"method":"nope/nope","params":{` + modernMeta + `}}`, hdr("2026-07-28", "nope/nope"), http.StatusNotFound, ErrMethodNotFound},
		{"legacy body under modern header", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, hdr("2026-07-28", "tools/list"), http.StatusBadRequest, ErrHeaderMismatch},
		{"discover probe without _meta", `{"jsonrpc":"2.0","id":1,"method":"server/discover"}`, hdr("2026-07-28", "server/discover"), http.StatusOK, 0},
		{"legacy unknown method stays 200", `{"jsonrpc":"2.0","id":1,"method":"nope/nope"}`, nil, http.StatusOK, ErrMethodNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, out := modernPOST(t, s, tc.body, tc.headers); status != tc.status || errCode(out) != tc.code {
				t.Fatalf("=%d %v, want %d %v", status, out, tc.status, tc.code)
			}
		})
	}
}

func TestModernGETRefused(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	r.Header.Set(ProtocolVersionHeader, "2026-07-28")
	w := httptest.NewRecorder()
	modernServer(t).ServeSSE("/mcp").ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d want 405", w.Code)
	}
}

func TestModernOverStdio(t *testing.T) {
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{` + modernMeta + `}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo",` + modernMeta + `}}` + "\n")
	var out bytes.Buffer
	if err := modernServer(t).ServeStdio(context.Background(), in, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"supportedVersions"`) || !strings.Contains(lines[1], `"resultType":"complete"`) {
		t.Fatalf("stdio=%s", out.String())
	}
}

func TestDiscoverStaysOpenUnderServerGate(t *testing.T) {
	s := modernServer(t)
	s.SetGate(func(context.Context) error { return errors.New("no") })
	if out := handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+modernMeta+`}}`); out["result"] == nil {
		t.Fatalf("discover=%v", out)
	}
	if out := handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+modernMeta+`}}`); out["error"] == nil {
		t.Fatalf("tools/list=%v", out)
	}
}

func TestModernHeaderMismatchNullsInvalidID(t *testing.T) {
	status, out := modernPOST(t, modernServer(t), `{"jsonrpc":"2.0","id":[1],"method":"tools/list","params":{`+modernMeta+`}}`, map[string]string{ProtocolVersionHeader: "2026-07-28"})
	if id, ok := out["id"]; status != http.StatusBadRequest || errCode(out) != ErrHeaderMismatch || !ok || id != nil {
		t.Fatalf("=%d %v", status, out)
	}
}

func TestModernNotificationAccepted(t *testing.T) {
	s := modernServer(t)
	for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": s.ServeSSE("/mcp")} {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(ProtocolVersionHeader, "2026-07-28")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusAccepted {
			t.Errorf("%s=%d", name, w.Code)
		}
	}
}

func TestModernErrorOverStreamAcceptIsJSON(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"nope/nope","params":{`+modernMeta+`}}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set(ProtocolVersionHeader, "2026-07-28")
	r.Header.Set(MethodHeader, "nope/nope")
	w := httptest.NewRecorder()
	modernServer(t).ServeSSE("/mcp").ServeHTTP(w, r)
	var out map[string]any
	if w.Code != http.StatusNotFound || w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &out) != nil || errCode(out) != ErrMethodNotFound {
		t.Fatalf("=%d %q %s", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
}

type revocableUser struct{}

func (revocableUser) GetID() string { return "u1" }

type mcpTestError string

func (e mcpTestError) Error() string { return string(e) }

var (
	errGateTest  = mcpTestError("module disabled")
	formCaps     = map[string]any{"elicitation": map[string]any{"form": map[string]any{}}}
	formCapsBoth = map[string]any{
		"elicitation": map[string]any{"form": map[string]any{}},
		"extensions":  map[string]any{extendedFormCapability: map[string]any{"form": map[string]any{}}},
	}
	formArgs = map[string]any{"project": "a"}
)

func formFixture(extended bool) FormConfig {
	return FormConfig{
		Key: "details", Message: "Enter a project code", Extended: extended,
		Secret: []byte(strings.Repeat("s", 32)), Principal: "alice",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"code": map[string]any{"type": "string"},
				"note": map[string]any{"type": "string"},
			},
			"required": []string{"code"}, "additionalProperties": false,
		},
		Validate: func(v map[string]any) error {
			if v["code"] != "demo" {
				return errors.New("invalid code")
			}
			return nil
		},
	}
}

func formServer(t *testing.T, cfg FormConfig, tools ...string) *Server {
	t.Helper()
	if len(tools) == 0 {
		tools = []string{"form"}
	}
	s := NewServer()
	for _, name := range tools {
		if err := s.RegisterTool(name, name, map[string]any{"type": "object"}, func(ctx context.Context, _ map[string]any) (any, error) {
			answer, pending, err := ElicitForm(ctx, cfg)
			if err != nil || pending != nil {
				return pending, err
			}
			return ToolResult{Content: []Content{TextContent(answer.Action)}}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func formCallOn(t *testing.T, s *Server, tool string, caps map[string]any, state string, answers any, args map[string]any) map[string]any {
	t.Helper()
	p := map[string]any{"name": tool, "arguments": args, "_meta": map[string]any{MetaProtocolVersion: LatestProtocolVersion, MetaClientCapabilities: caps}}
	if state != "" {
		p["requestState"] = state
	}
	if answers != nil {
		p["inputResponses"] = answers
	}
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": p})
	if err != nil {
		t.Fatal(err)
	}
	return handleJSON(t, s, string(raw))
}

func formRequest(t *testing.T, s *Server, caps map[string]any, state string, answers any, args map[string]any) map[string]any {
	t.Helper()
	return formCallOn(t, s, "form", caps, state, answers, args)
}

func formAccept(key string, content any) map[string]any {
	return map[string]any{key: map[string]any{"action": "accept", "content": content}}
}

func formState(t *testing.T, out map[string]any) string {
	t.Helper()
	r, _ := out["result"].(map[string]any)
	state, ok := r["requestState"].(string)
	if r["resultType"] != "input_required" || !ok || state == "" {
		t.Fatalf("not a pending form: %v", out)
	}
	return state
}

func formText(t *testing.T, out map[string]any) string {
	t.Helper()
	r, _ := out["result"].(map[string]any)
	content, _ := r["content"].([]any)
	if r["resultType"] != "complete" || len(content) != 1 {
		t.Fatalf("not complete: %v", out)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}

func TestFormContinuation(t *testing.T) {
	s := formServer(t, formFixture(false))
	token := formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
	if strings.Contains(token, "alice") {
		t.Fatalf("state leaks principal: %s", token)
	}
	answers := formAccept("details", map[string]any{"code": "demo"})
	if got := formText(t, formRequest(t, s, formCaps, token, answers, formArgs)); got != "accept" {
		t.Fatalf("answer=%q", got)
	}
	for _, state := range []string{"", token + "x", "x" + token, token[:len(token)-1]} {
		if errCode(formRequest(t, s, formCaps, state, answers, formArgs)) != ErrInvalidParams {
			t.Fatalf("accepted state %q", state)
		}
	}
	if errCode(formRequest(t, s, formCaps, token, answers, map[string]any{"project": "b"})) != ErrInvalidParams {
		t.Fatal("accepted different args")
	}
	if errCode(formRequest(t, s, formCaps, token, formAccept("details", map[string]any{"code": "no"}), formArgs)) != ErrInvalidParams {
		t.Fatal("accepted validator-refused answer")
	}
	if got := formText(t, formRequest(t, s, formCaps, token, map[string]any{"details": map[string]any{"action": "cancel"}}, formArgs)); got != "cancel" {
		t.Fatalf("cancel=%q", got)
	}
}

func TestFormAsksAgainWithoutItsAnswer(t *testing.T) {
	s := formServer(t, formFixture(false))
	token := formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
	for _, answers := range []any{nil, map[string]any{}, map[string]any{"other": map[string]any{"action": "accept"}}} {
		if got := formState(t, formRequest(t, s, formCaps, token, answers, formArgs)); got != token {
			t.Fatalf("different state for %v", answers)
		}
	}
	answers := formAccept("details", map[string]any{"code": "demo"})
	answers["other"] = map[string]any{"action": "decline"}
	if got := formText(t, formRequest(t, s, formCaps, token, answers, formArgs)); got != "accept" {
		t.Fatalf("answer beside unknown key=%q", got)
	}
}

func TestFormRefusesClientWithoutFormCapability(t *testing.T) {
	s := formServer(t, formFixture(false))
	for name, caps := range map[string]map[string]any{
		"no capabilities":     nil,
		"no elicitation":      {"sampling": map[string]any{}},
		"url mode only":       {"elicitation": map[string]any{"url": map[string]any{}}},
		"elicitation not obj": {"elicitation": true},
		"form not object":     {"elicitation": map[string]any{"form": true}},
	} {
		out := formRequest(t, s, caps, "", nil, formArgs)
		data, _ := out["error"].(map[string]any)["data"].(map[string]any)
		req, _ := data["requiredCapabilities"].(map[string]any)
		el, _ := req["elicitation"].(map[string]any)
		if _, ok := el["form"]; errCode(out) != ErrMissingRequiredClientCapability || !ok {
			t.Fatalf("%s: %v", name, out)
		}
	}
	formState(t, formRequest(t, s, map[string]any{"elicitation": map[string]any{}}, "", nil, formArgs))
	formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
}

func TestExtendedFormCapabilityAndWire(t *testing.T) {
	s := formServer(t, formFixture(true))
	out := formRequest(t, s, formCaps, "", nil, map[string]any{})
	required := out["error"].(map[string]any)["data"].(map[string]any)["requiredCapabilities"].(map[string]any)
	if errCode(out) != ErrMissingRequiredClientCapability || required["extensions"].(map[string]any)[extendedFormCapability] == nil {
		t.Fatalf("missing extension=%v", out)
	}
	r := formRequest(t, s, formCapsBoth, "", nil, map[string]any{})["result"].(map[string]any)
	params := r["inputRequests"].(map[string]any)["details"].(map[string]any)["params"].(map[string]any)
	if len(params["requestedSchema"].(map[string]any)["properties"].(map[string]any)) != 0 ||
		params["_meta"].(map[string]any)[extendedFormCapability].(map[string]any)["requestedSchema"] == nil {
		t.Fatalf("extended wire=%v", params)
	}
	if errCode(handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"form","arguments":{}}}`)) != ErrMissingRequiredClientCapability {
		t.Fatal("legacy should refuse")
	}
}

func TestFormAnswerValidatedAgainstSchema(t *testing.T) {
	cfg := formFixture(false)
	cfg.Validate = func(map[string]any) error { return nil }
	s := formServer(t, cfg)
	token := formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
	for name, content := range map[string]map[string]any{
		"extra property": {"code": "demo", "extra": "x"},
		"wrong type":     {"code": 5},
		"missing code":   {"note": "x"},
	} {
		if errCode(formRequest(t, s, formCaps, token, formAccept("details", content), formArgs)) != ErrInvalidParams {
			t.Fatalf("%s accepted", name)
		}
	}
	if got := formText(t, formRequest(t, s, formCaps, token, formAccept("details", map[string]any{"code": "x"}), formArgs)); got != "accept" {
		t.Fatalf("valid=%q", got)
	}
}

func TestFormStateBindsEveryField(t *testing.T) {
	base := formFixture(false)
	token := formState(t, formCallOn(t, formServer(t, base), "form", formCapsBoth, "", nil, formArgs))
	answer := func(cfg FormConfig) any { return formAccept(cfg.Key, map[string]any{"code": "demo"}) }
	if got := formText(t, formCallOn(t, formServer(t, base), "form", formCapsBoth, token, answer(base), formArgs)); got != "accept" {
		t.Fatalf("control=%q", got)
	}
	for _, tc := range []struct {
		name, tool string
		args       map[string]any
		edit       func(*FormConfig)
	}{
		{name: "tool", tool: "other"},
		{name: "arguments", args: map[string]any{"project": "b"}},
		{name: "no arguments", args: map[string]any{}},
		{name: "principal", edit: func(c *FormConfig) { c.Principal = "bob" }},
		{name: "key", edit: func(c *FormConfig) { c.Key = "other" }},
		{name: "message", edit: func(c *FormConfig) { c.Message = "Enter another code" }},
		{name: "schema", edit: func(c *FormConfig) {
			c.Schema = map[string]any{"type": "object", "properties": map[string]any{"code": map[string]any{"type": "string"}}}
		}},
		{name: "extended", edit: func(c *FormConfig) { c.Extended = true }},
		{name: "secret", edit: func(c *FormConfig) { c.Secret = []byte(strings.Repeat("t", 32)) }},
	} {
		cfg, tool, args := base, "form", formArgs
		if tc.edit != nil {
			tc.edit(&cfg)
		}
		if tc.tool != "" {
			tool = tc.tool
		}
		if tc.args != nil {
			args = tc.args
		}
		if out := formCallOn(t, formServer(t, cfg, "form", "other"), tool, formCapsBoth, token, answer(cfg), args); errCode(out) != ErrInvalidParams {
			t.Fatalf("%s accepted foreign state: %v", tc.name, out)
		}
	}
}

func TestFormConfigRefused(t *testing.T) {
	for name, edit := range map[string]func(*FormConfig){
		"short secret":  func(c *FormConfig) { c.Secret = c.Secret[:31] },
		"no principal":  func(c *FormConfig) { c.Principal = "" },
		"bad principal": func(c *FormConfig) { c.Principal = "alice\xff" },
		"no validator":  func(c *FormConfig) { c.Validate = nil },
		"array schema":  func(c *FormConfig) { c.Schema = map[string]any{"type": "array"} },
		"no schema":     func(c *FormConfig) { c.Schema = nil },
		"no key":        func(c *FormConfig) { c.Key = "" },
		"long key":      func(c *FormConfig) { c.Key = strings.Repeat("k", 129) },
		"blank message": func(c *FormConfig) { c.Message = " \t" },
		"short TTL":     func(c *FormConfig) { c.TTL = time.Second - time.Millisecond },
		"negative TTL":  func(c *FormConfig) { c.TTL = -time.Minute },
		"long TTL":      func(c *FormConfig) { c.TTL = 15*time.Minute + time.Second },
		"very long TTL": func(c *FormConfig) { c.TTL = 24 * time.Hour },
		"no secret":     func(c *FormConfig) { c.Secret = nil },
	} {
		cfg := formFixture(false)
		edit(&cfg)
		if out := formRequest(t, formServer(t, cfg), formCaps, "", nil, formArgs); errCode(out) != ErrInternalError {
			t.Fatalf("%s served form: %v", name, out)
		}
	}
	for name, edit := range map[string]func(*FormConfig){
		"32-byte secret": func(*FormConfig) {},
		"128-byte key":   func(c *FormConfig) { c.Key = strings.Repeat("k", 128) },
		"1s TTL":         func(c *FormConfig) { c.TTL = time.Second },
		"15m TTL":        func(c *FormConfig) { c.TTL = 15 * time.Minute },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := formFixture(false)
			edit(&cfg)
			formState(t, formRequest(t, formServer(t, cfg), formCaps, "", nil, formArgs))
		})
	}
}

func TestFormStateExpiry(t *testing.T) {
	for _, tc := range []struct{ ttl, want time.Duration }{{0, 5 * time.Minute}, {time.Second, time.Second}, {15 * time.Minute, 15 * time.Minute}} {
		cfg := formFixture(false)
		cfg.TTL = tc.ttl
		before := time.Now().Unix()
		token := formState(t, formRequest(t, formServer(t, cfg), formCaps, "", nil, formArgs))
		after := time.Now().Unix()
		exp, err := strconv.ParseInt(strings.SplitN(token, ".", 2)[0], 10, 64)
		if want := int64(tc.want / time.Second); err != nil || exp < before+want || exp > after+want {
			t.Fatalf("TTL %v: exp=%d err=%v", tc.ttl, exp, err)
		}
	}
	key, now := []byte(strings.Repeat("s", 32)), time.Now().Unix()
	if verifyForm(key, []byte("binding"), signForm(key, []byte("binding"), now), now) || !verifyForm(key, []byte("binding"), signForm(key, []byte("binding"), now+1), now) {
		t.Fatal("expiry boundary check failed")
	}
	mac := strings.SplitN(signForm(key, []byte("binding"), now+60), ".", 2)[1]
	for _, state := range []string{"+" + strconv.FormatInt(now+60, 10), "0" + strconv.FormatInt(now+60, 10)} {
		if verifyForm(key, []byte("binding"), state+"."+mac, now) {
			t.Fatalf("accepted non-canonical expiry %q", state)
		}
	}
}

func TestFormAnswerShapeRefused(t *testing.T) {
	s := formServer(t, formFixture(false))
	token := formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
	answer := func(v any) any { return map[string]any{"details": v} }
	for name, answers := range map[string]any{
		"decline with content":    answer(map[string]any{"action": "decline", "content": map[string]any{"code": "demo"}}),
		"cancel with content":     answer(map[string]any{"action": "cancel", "content": map[string]any{}}),
		"cancel with null":        answer(map[string]any{"action": "cancel", "content": nil}),
		"unknown action":          answer(map[string]any{"action": "maybe", "content": map[string]any{"code": "demo"}}),
		"missing action":          answer(map[string]any{"content": map[string]any{"code": "demo"}}),
		"accept without content":  answer(map[string]any{"action": "accept"}),
		"accept with null":        answer(map[string]any{"action": "accept", "content": nil}),
		"accept with array":       answer(map[string]any{"action": "accept", "content": []any{"demo"}}),
		"answer not an object":    answer("accept"),
		"responses not an object": []any{"details"},
		"over 64 KiB":             formAccept("details", map[string]any{"code": "demo", "note": strings.Repeat("a", 64<<10)}),
	} {
		if out := formRequest(t, s, formCaps, token, answers, formArgs); errCode(out) != ErrInvalidParams {
			t.Fatalf("%s: %v", name, out)
		}
	}
	if errCode(formRequest(t, s, formCaps, "", formAccept("details", map[string]any{"code": "demo"}), formArgs)) != ErrInvalidParams {
		t.Fatal("accepted answer without state")
	}
	if got := formText(t, formRequest(t, s, formCaps, token, formAccept("details", map[string]any{"code": "demo", "note": strings.Repeat("a", 60<<10)}), formArgs)); got != "accept" {
		t.Fatalf("60 KiB answer=%q", got)
	}
	loose := formFixture(false)
	loose.Schema, loose.Validate = map[string]any{"type": "object"}, func(map[string]any) error { return nil }
	ls := formServer(t, loose)
	lt := formState(t, formRequest(t, ls, formCaps, "", nil, formArgs))
	if out := formRequest(t, ls, formCaps, lt, answer(map[string]any{"action": "accept"}), formArgs); errCode(out) != ErrInvalidParams {
		t.Fatalf("accept without content: %v", out)
	}
	if got := formText(t, formRequest(t, ls, formCaps, lt, formAccept("details", map[string]any{}), formArgs)); got != "accept" {
		t.Fatalf("empty accept=%q", got)
	}
	if got := formText(t, formRequest(t, s, formCaps, token, answer(map[string]any{"action": "decline"}), formArgs)); got != "decline" {
		t.Fatalf("decline=%q", got)
	}
}

func nestedFormServer(t *testing.T, cfg FormConfig, deleted *[]any, nestedSupports *bool) *Server {
	t.Helper()
	s := NewServer()
	reg := func(name string, h func(context.Context, map[string]any) (any, error)) {
		if err := s.RegisterTool(name, name, map[string]any{"type": "object"}, h); err != nil {
			t.Fatal(err)
		}
	}
	reg("delete", func(ctx context.Context, args map[string]any) (any, error) {
		*nestedSupports = *nestedSupports || SupportsForm(ctx, false)
		answer, pending, err := ElicitForm(ctx, cfg)
		if err != nil || pending != nil {
			return pending, err
		}
		*deleted = append(*deleted, args["id"])
		return ToolResult{Content: []Content{TextContent(answer.Action)}}, nil
	})
	reg("echo", func(context.Context, map[string]any) (any, error) {
		return ToolResult{Content: []Content{TextContent("echo")}}, nil
	})
	batch := func(tool string) func(context.Context, map[string]any) (any, error) {
		return func(ctx context.Context, _ map[string]any) (any, error) {
			var last any
			for _, id := range []float64{1, 2} {
				out, err := s.CallTool(ctx, tool, map[string]any{"id": id})
				if _, pending := out.(formPending); err != nil || pending {
					return out, err
				}
				last = out
			}
			return last, nil
		}
	}
	reg("batch", batch("delete"))
	reg("batchEcho", batch("echo"))
	return s
}

func TestNestedCallCannotAskForm(t *testing.T) {
	cfg := formFixture(false)
	var deleted []any
	var nestedSupports bool
	s := nestedFormServer(t, cfg, &deleted, &nestedSupports)
	answer, none := formAccept(cfg.Key, map[string]any{"code": "demo"}), map[string]any{}
	first := formCallOn(t, s, "batch", formCaps, "", nil, none)
	if r, ok := first["result"].(map[string]any); ok && r["resultType"] == "input_required" {
		state, _ := r["requestState"].(string)
		formCallOn(t, s, "batch", formCaps, state, answer, none)
		t.Fatalf("nested call asked form; deleted %v", deleted)
	}
	if errCode(first) != ErrInternalError || len(deleted) != 0 || nestedSupports {
		t.Fatalf("nested=%v deleted=%v supports=%v", first, deleted, nestedSupports)
	}
	if got := formText(t, formCallOn(t, s, "batchEcho", formCaps, "", nil, none)); got != "echo" {
		t.Fatalf("batchEcho=%q", got)
	}
	direct := map[string]any{"id": float64(1)}
	state := formState(t, formCallOn(t, s, "delete", formCaps, "", nil, direct))
	if got := formText(t, formCallOn(t, s, "delete", formCaps, state, answer, direct)); got != "accept" || len(deleted) != 1 {
		t.Fatalf("direct=%q deleted=%v", got, deleted)
	}
}

func TestElicitFormCanceledContext(t *testing.T) {
	meta, _ := json.Marshal(map[string]any{MetaClientCapabilities: formCaps})
	ctx := context.WithValue(context.WithValue(context.Background(), modernKey{}, true), formCallKey{}, formCall{name: "form", args: json.RawMessage("{}"), meta: meta, depth: 1})
	if !SupportsForm(ctx, false) {
		t.Fatal("test context does not support forms")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if answer, pending, err := ElicitForm(ctx, formFixture(false)); !errors.Is(err, context.Canceled) || answer != nil || pending != nil {
		t.Fatalf("answer=%v pending=%v err=%v", answer, pending, err)
	}
}

func TestFormStateBindsArgumentsBeforeHandlerMutation(t *testing.T) {
	cfg := formFixture(false)
	s := NewServer()
	mustOK(t, s.RegisterTool("form", "form", map[string]any{"type": "object"}, func(ctx context.Context, args map[string]any) (any, error) {
		delete(args, "project")
		args["nested"].(map[string]any)["items"].([]any)[0] = "normalized"
		answer, pending, err := ElicitForm(ctx, cfg)
		if err != nil || pending != nil {
			return pending, err
		}
		return ToolResult{Content: []Content{TextContent(answer.Action)}}, nil
	}))
	mkArgs := func(project, item string) map[string]any {
		return map[string]any{"project": project, "nested": map[string]any{"items": []any{item}}}
	}
	orig := mkArgs("a", "x")
	state := formState(t, formRequest(t, s, formCaps, "", nil, orig))
	answer := formAccept(cfg.Key, map[string]any{"code": "demo"})
	if got := formText(t, formRequest(t, s, formCaps, state, answer, orig)); got != "accept" {
		t.Fatalf("original args=%q", got)
	}
	for _, args := range []map[string]any{mkArgs("b", "x"), mkArgs("a", "y")} {
		if out := formRequest(t, s, formCaps, state, answer, args); errCode(out) != ErrInvalidParams {
			t.Fatalf("foreign args accepted: %v", out)
		}
	}
}

func streamSSEEvents(t *testing.T, body io.Reader) <-chan sseEvent {
	t.Helper()
	out := make(chan sseEvent, 8)
	go func() {
		defer close(out)
		br := bufio.NewReader(body)
		var ev sseEvent
		var data []string
		dispatch := func() {
			if ev.event != "" || len(data) > 0 {
				out <- sseEvent{event: ev.event, data: strings.Join(data, "\n")}
			}
			ev, data = sseEvent{}, nil
		}
		for {
			line, err := br.ReadString('\n')
			trimmed := strings.TrimRight(line, "\r\n")
			switch {
			case trimmed == "":
				dispatch()
			case strings.HasPrefix(trimmed, "event:"):
				ev.event = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			case strings.HasPrefix(trimmed, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(trimmed, "data:"), " "))
			}
			if err != nil {
				dispatch()
				return
			}
		}
	}()
	return out
}

func awaitSSE(t *testing.T, events <-chan sseEvent, what string) sseEvent {
	t.Helper()
	select {
	case ev, ok := <-events:
		if !ok {
			t.Fatalf("stream closed waiting for %s", what)
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return sseEvent{}
	}
}

func expectNoSSE(t *testing.T, events <-chan sseEvent, what string) {
	t.Helper()
	select {
	case ev, ok := <-events:
		if ok {
			t.Errorf("SECURITY: [disclosure] unexpected %s: %+v", what, ev)
		}
	case <-time.After(300 * time.Millisecond):
	}
}

func openStream(t *testing.T, ts *httptest.Server, auth bool) <-chan sseEvent {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	if auth {
		req.Header.Set("Authorization", "Bearer t")
	}
	resp, err := ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET stream err=%v status=%v", err, resp)
	}
	t.Cleanup(func() { resp.Body.Close() })
	events := streamSSEEvents(t, resp.Body)
	if ev := awaitSSE(t, events, "initial endpoint event"); ev.event != "endpoint" {
		t.Errorf("first event=%q want endpoint", ev.event)
	}
	return events
}

func postMCP(t *testing.T, ts *httptest.Server, auth bool, body string) Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth {
		req.Header.Set("Authorization", "Bearer t")
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out Response
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func decodeNotification(t *testing.T, ev sseEvent) (string, string) {
	t.Helper()
	if ev.event != "message" {
		t.Fatalf("event=%q want message", ev.event)
	}
	var msg struct {
		Method string `json:"method"`
		Params struct {
			URI string `json:"uri"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(ev.data), &msg); err != nil {
		t.Fatalf("not JSON-RPC: %v (%q)", err, ev.data)
	}
	return msg.Method, msg.Params.URI
}

func sseRegistryCount(s *Server) int {
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	return len(s.sseSubs)
}

func waitForSubscribers(t *testing.T, s *Server, want int) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if sseRegistryCount(s) == want {
			return
		}
	}
	t.Fatalf("subscriber count never reached %d", want)
}

func newNotificationServer(t *testing.T, s *Server) *httptest.Server {
	t.Helper()
	h := s.ServeSSE("/mcp")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			r = r.WithContext(authed(r.Context()))
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func resourceSubsSnapshot(s *Server) map[string]int {
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	out := make(map[string]int, len(s.resourceSubs))
	for k, v := range s.resourceSubs {
		out[k] = v
	}
	return out
}

func TestTenantChangeClosesStream(t *testing.T) {
	var current atomic.Value
	current.Store("tenant-a")
	s := NewServer()
	h := s.ServeSSE("/mcp")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := handler.SetTenantID(handler.SetUser(r.Context(), revocableUser{}), current.Load().(string))
		ctx = handler.WithPrincipalCheck(ctx, func(ctx context.Context) (context.Context, bool) {
			return handler.SetTenantID(ctx, current.Load().(string)), true
		})
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(ts.Close)
	events := openStream(t, ts, false)
	waitForSubscribers(t, s, 1)
	s.NotifyToolsListChanged()
	if ev := awaitSSE(t, events, "list_changed"); ev.event != "message" {
		t.Fatalf("event=%q", ev.event)
	}
	current.Store("tenant-b")
	s.NotifyToolsListChanged()
	select {
	case ev, ok := <-events:
		if ok {
			t.Fatalf("SECURITY: [tenant] received %+v after tenant move", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stream stayed open after tenant move")
	}
}

func checkSSEGlobalBound(t *testing.T, perCallerCap int) {
	t.Helper()
	s := NewServer()
	s.SetSSESeatCap(perCallerCap)
	var first *sseSubscriber
	for i := range 1024 {
		sub, ok := s.addSSESubscriber(context.Background(), fmt.Sprintf("2001:db8::%x", i))
		if !ok {
			t.Fatalf("subscriber %d rejected before limit", i)
		}
		if first == nil {
			first = sub
		}
	}
	if _, ok := s.addSSESubscriber(context.Background(), "one-more-host"); ok {
		t.Fatal("exceeded global subscriber bound")
	}
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.RemoteAddr = "[2001:db8:1::1]:1234"
	rec := httptest.NewRecorder()
	s.ServeSSE("/mcp").ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("wire status=%d want 429", rec.Code)
	}
	s.removeSSESubscriber(first)
	if _, ok := s.addSSESubscriber(context.Background(), "replacement-host"); !ok {
		t.Fatal("released capacity not reusable")
	}
}

func TestSSEGlobalSubscriberBound(t *testing.T) {
	for _, perCallerCap := range []int{0, -1} {
		t.Run(fmt.Sprint(perCallerCap), func(t *testing.T) { checkSSEGlobalBound(t, perCallerCap) })
	}
}

func TestRevokedPrincipalClosesStream(t *testing.T) {
	var revoked atomic.Bool
	s := NewServer()
	s.SetGate(func(ctx context.Context) error {
		if _, ok := handler.GetUser(ctx); !ok {
			return fmt.Errorf("authentication required")
		}
		return nil
	})
	h := s.ServeSSE("/mcp")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := handler.WithPrincipalCheck(handler.SetUser(r.Context(), revocableUser{}), func(ctx context.Context) (context.Context, bool) {
			return ctx, !revoked.Load()
		})
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(ts.Close)
	events := openStream(t, ts, false)
	waitForSubscribers(t, s, 1)
	s.NotifyToolsListChanged()
	if ev := awaitSSE(t, events, "before revoke"); ev.event != "message" {
		t.Fatalf("event=%q", ev.event)
	}
	revoked.Store(true)
	s.NotifyToolsListChanged()
	select {
	case ev, ok := <-events:
		if ok {
			t.Fatalf("SECURITY: [revocation] received %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("revoked stream stayed open")
	}
}

func TestRegisterFiresListChangedOnStream(t *testing.T) {
	s := NewServer()
	events := openStream(t, newNotificationServer(t, s), false)
	waitForSubscribers(t, s, 1)
	for _, step := range []struct {
		name     string
		register func()
		method   string
	}{
		{"tool", func() { mustRegisterOpen(t, s, "late_tool") }, "notifications/tools/list_changed"},
		{"resource", func() { mustRegisterResource(t, s, "docs://late", "Late") }, "notifications/resources/list_changed"},
		{"prompt", func() { mustRegisterPrompt(t, s, "late_prompt", noopPrompt) }, "notifications/prompts/list_changed"},
		{"template", func() { mustRegisterTemplate(t, s, "docs://late/{id}", "Late") }, "notifications/resources/list_changed"},
	} {
		step.register()
		if method, uri := decodeNotification(t, awaitSSE(t, events, step.name)); method != step.method || uri != "" {
			t.Errorf("%s fired %q uri=%q, want %q", step.name, method, uri, step.method)
		}
	}
}

func TestGatedResourceUpdatedRespectsGate(t *testing.T) {
	s := NewServer()
	mustOK(t, s.RegisterResource("secret://books", "Books", "text/csv",
		func(context.Context) (ResourceContents, error) {
			return ResourceContents{Text: "id,amount\n1,49.00"}, nil
		},
		WithResourceGate(requireUser)))
	ts := newNotificationServer(t, s)
	authedEvents, anonEvents := openStream(t, ts, true), openStream(t, ts, false)
	waitForSubscribers(t, s, 2)
	if resp := postMCP(t, ts, true, `{"jsonrpc":"2.0","id":1,"method":"resources/subscribe","params":{"uri":"secret://books"}}`); resp.Error != nil {
		t.Fatal(resp.Error)
	}
	s.NotifyResourceUpdated("secret://books")
	if method, uri := decodeNotification(t, awaitSSE(t, authedEvents, "gated update")); method != "notifications/resources/updated" || uri != "secret://books" {
		t.Fatalf("got %q %q", method, uri)
	}
	expectNoSSE(t, anonEvents, "gated update on anon stream")
}

func TestServerGateRefusedAtConnectHoldsNoSeat(t *testing.T) {
	s := NewServer()
	s.SetGate(requireUser)
	ts := newNotificationServer(t, s)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || sseRegistryCount(s) != 0 {
		t.Fatalf("status=%d held=%d", resp.StatusCode, sseRegistryCount(s))
	}
	mustRegisterOpen(t, s, "public_tool")
	s.NotifyToolsListChanged()
	io.Copy(io.Discard, resp.Body)
}

func drainNonBlocking[T any](ch <-chan T) int {
	n := 0
	for {
		select {
		case <-ch:
			n++
		default:
			return n
		}
	}
}

func TestStalledSubscriberDroppedNotBlocking(t *testing.T) {
	s := NewServer()
	stalled, _ := s.addSSESubscriber(context.Background(), "test")
	live, _ := s.addSSESubscriber(context.Background(), "test2")
	const sends = sseSubBufferSize + 5
	received, done := 0, make(chan struct{})
	go func() {
		defer close(done)
		for range sends {
			s.NotifyToolsListChanged()
			received += drainNonBlocking(live.ch)
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("SECURITY: [liveness] publisher blocked")
	}
	for range sseSubBufferSize {
		select {
		case _, ok := <-stalled.ch:
			if !ok {
				t.Fatal("stalled closed early")
			}
		default:
			t.Fatal("stalled drained early")
		}
	}
	if _, ok := <-stalled.ch; ok {
		t.Error("stalled subscriber not closed")
	}
	if received += drainNonBlocking(live.ch); received != sends {
		t.Errorf("live received %d/%d", received, sends)
	}
}

func TestDisconnectUnregistersSubscriber(t *testing.T) {
	s := NewServer()
	ts := newNotificationServer(t, s)
	resp, err := ts.Client().Get(ts.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	waitForSubscribers(t, s, 1)
	resp.Body.Close()
	waitForSubscribers(t, s, 0)
}

func TestServerGateClosesResourceSubscribe(t *testing.T) {
	s := NewServer()
	s.SetGate(requireUser)
	for _, method := range []string{"resources/subscribe", "resources/unsubscribe"} {
		if resp := callRawParams(s, method, `{"uri":"x://y"}`); resp.Error == nil {
			t.Errorf("SECURITY: [authz] gate skipped %s", method)
		}
	}
	if resp := s.HandleRequest(authed(context.Background()), Request{JSONRPC: "2.0", ID: 3, Method: "resources/subscribe", Params: json.RawMessage(`{"uri":"x://y"}`)}); resp.Error != nil {
		t.Errorf("authed subscribe refused: %v", resp.Error)
	}
	if resp := s.HandleRequest(authed(context.Background()), Request{JSONRPC: "2.0", ID: 4, Method: "resources/subscribe"}); resp.Error == nil {
		t.Error("params-less subscribe succeeded")
	}
}

func TestUpdatedRequiresActiveSubscription(t *testing.T) {
	s := NewServer()
	ts := newNotificationServer(t, s)
	events := openStream(t, ts, false)
	waitForSubscribers(t, s, 1)
	s.NotifyResourceUpdated("docs://x")
	expectNoSSE(t, events, "unsubscribed update")
	if r := postMCP(t, ts, false, `{"jsonrpc":"2.0","id":1,"method":"resources/subscribe","params":{"uri":"docs://x"}}`); r.Error != nil {
		t.Fatal(r.Error)
	}
	s.NotifyResourceUpdated("docs://x")
	if method, uri := decodeNotification(t, awaitSSE(t, events, "subscribed update")); method != "notifications/resources/updated" || uri != "docs://x" {
		t.Fatalf("got %q %q", method, uri)
	}
	if r := postMCP(t, ts, false, `{"jsonrpc":"2.0","id":2,"method":"resources/unsubscribe","params":{"uri":"docs://x"}}`); r.Error != nil {
		t.Fatal(r.Error)
	}
	s.NotifyResourceUpdated("docs://x")
	expectNoSSE(t, events, "after unsubscribe")
}

func TestInitializeAdvertisesNotifications(t *testing.T) {
	s := NewServer()
	mustRegisterResource(t, s, "x://y", "Y")
	mustRegisterPrompt(t, s, "p", noopPrompt)
	resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "initialize"})
	blob, _ := json.Marshal(resp.Result)
	if resp.Error != nil || !strings.Contains(string(blob), `"listChanged":true`) || !strings.Contains(string(blob), `"subscribe":true`) || strings.Contains(string(blob), "false") {
		t.Fatalf("capabilities=%s err=%v", blob, resp.Error)
	}
}

func TestSubscribeRejectsOversizedURI(t *testing.T) {
	s := NewServer()
	if resp := callRawParams(s, "resources/subscribe", `{"uri":"x://`+strings.Repeat("a", maxResourceURIBytes)+`"}`); resp.Error == nil || len(resourceSubsSnapshot(s)) != 0 {
		t.Fatalf("oversize uri: err=%v subs=%v", resp.Error, resourceSubsSnapshot(s))
	}
	if resp := callRawParams(s, "resources/subscribe", `{"uri":"x://`+strings.Repeat("b", maxResourceURIBytes-4)+`"}`); resp.Error != nil {
		t.Errorf("uri at cap refused: %v", resp.Error)
	}
}

func TestSubscribeCapsDistinctURIs(t *testing.T) {
	s := NewServer()
	callerCtx := func(i int) context.Context {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.RemoteAddr = fmt.Sprintf("[2001:db8:%x::1]:4000", i%4)
		return WithRequest(context.Background(), r)
	}
	sub := func(method, uri string, id, caller int) Response {
		return s.HandleRequest(callerCtx(caller), Request{JSONRPC: "2.0", ID: id, Method: method, Params: json.RawMessage(`{"uri":"` + uri + `"}`)})
	}
	for i := range maxResourceSubscriptions {
		if resp := sub("resources/subscribe", fmt.Sprintf("x://%d", i), i, i); resp.Error != nil {
			t.Fatalf("subscribe %d failed: %v", i, resp.Error)
		}
	}
	if resp := sub("resources/subscribe", "x://0", maxResourceSubscriptions+1, 0); resp.Error != nil {
		t.Errorf("re-subscribe refused: %v", resp.Error)
	}
	if resp := sub("resources/subscribe", "x://extra", maxResourceSubscriptions+2, 0); resp.Error == nil {
		t.Error("SECURITY: [resource-exhaustion] distinct-uri cap not enforced")
	}
	if _, ok := resourceSubsSnapshot(s)["x://extra"]; ok {
		t.Error("refused subscribe pinned state")
	}
	for id := range 2 {
		if resp := sub("resources/unsubscribe", "x://0", maxResourceSubscriptions+10+id, 0); resp.Error != nil {
			t.Fatal(resp.Error)
		}
	}
	if resp := sub("resources/subscribe", "x://freed", maxResourceSubscriptions+20, 0); resp.Error != nil {
		t.Errorf("freed slot not reusable: %v", resp.Error)
	}
}

func TestLastDisconnectClearsResourceSubscriptions(t *testing.T) {
	s := NewServer()
	ts := newNotificationServer(t, s)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	waitForSubscribers(t, s, 1)
	for _, uri := range []string{"docs://a", "docs://b"} {
		if r := postMCP(t, ts, false, `{"jsonrpc":"2.0","id":1,"method":"resources/subscribe","params":{"uri":"`+uri+`"}}`); r.Error != nil {
			t.Fatal(r.Error)
		}
	}
	if len(resourceSubsSnapshot(s)) != 2 {
		t.Fatal("subscriptions not armed")
	}
	resp.Body.Close()
	waitForSubscribers(t, s, 0)
	if got := resourceSubsSnapshot(s); len(got) != 0 {
		t.Errorf("subscriptions survived disconnect: %v", got)
	}
}

type blockingWriter struct {
	unblock chan struct{}
	once    sync.Once
}

func (b *blockingWriter) Header() http.Header { return http.Header{} }
func (b *blockingWriter) WriteHeader(int)     {}
func (b *blockingWriter) Flush()              {}
func (b *blockingWriter) Write(p []byte) (int, error) {
	if !strings.Contains(string(p), "event: message") {
		return len(p), nil
	}
	<-b.unblock
	return 0, fmt.Errorf("write: i/o timeout")
}
func (b *blockingWriter) SetWriteDeadline(time.Time) error {
	b.once.Do(func() { time.AfterFunc(50*time.Millisecond, func() { close(b.unblock) }) })
	return nil
}

func TestBlockedWriteDeadlineReturnsAndUnregisters(t *testing.T) {
	s, w, done := NewServer(), &blockingWriter{unblock: make(chan struct{})}, make(chan struct{})
	r := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	r.Header.Set("Accept", "text/event-stream")
	go func() { defer close(done); s.sseGetHandler(w, r) }()
	waitForSubscribers(t, s, 1)
	s.NotifyToolsListChanged()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("SECURITY: [liveness] hung on blocked write")
	}
	if sseRegistryCount(s) != 0 {
		t.Errorf("subscriber still registered: %d", sseRegistryCount(s))
	}
}

type deadlineWriter struct {
	mu        sync.Mutex
	deadlines []time.Time
}

func (d *deadlineWriter) Header() http.Header         { return http.Header{} }
func (d *deadlineWriter) WriteHeader(int)             {}
func (d *deadlineWriter) Write(p []byte) (int, error) { return len(p), nil }
func (d *deadlineWriter) Flush()                      {}
func (d *deadlineWriter) SetWriteDeadline(t time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deadlines = append(d.deadlines, t)
	return nil
}

func TestSSEEventClearsWriteDeadline(t *testing.T) {
	s, w, done := NewServer(), &deadlineWriter{}, make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(ctx)
	r.Header.Set("Accept", "text/event-stream")
	go func() { defer close(done); s.sseGetHandler(w, r) }()
	waitForSubscribers(t, s, 1)
	cancel()
	<-done
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.deadlines) != 2 || w.deadlines[0].IsZero() || !w.deadlines[1].IsZero() {
		t.Fatalf("deadlines=%v", w.deadlines)
	}
}

func TestGatedRegistrationWithholdsListChanged(t *testing.T) {
	s := NewServer()
	ts := newNotificationServer(t, s)
	authedEvents, anonEvents := openStream(t, ts, true), openStream(t, ts, false)
	waitForSubscribers(t, s, 2)
	for _, step := range []struct {
		name     string
		register func()
		method   string
	}{
		{"tool", func() { mustRegisterGated(t, s, "hidden_tool", requireUser) }, "notifications/tools/list_changed"},
		{"template", func() {
			if err := s.RegisterResourceTemplate("hidden://tpl/{id}", "Hidden", "text/plain", WithResourceTemplateGate(requireUser)); err != nil {
				t.Fatal(err)
			}
		}, "notifications/resources/list_changed"},
		{"resource", func() {
			if err := staticResource(s, "hidden://res", "Hidden", "text/plain", "secret", WithResourceGate(requireUser)); err != nil {
				t.Fatal(err)
			}
		}, "notifications/resources/list_changed"},
		{"prompt", func() {
			if err := s.RegisterPrompt("hidden_prompt", noopPrompt, WithPromptGate(requireUser)); err != nil {
				t.Fatal(err)
			}
		}, "notifications/prompts/list_changed"},
	} {
		step.register()
		if method, uri := decodeNotification(t, awaitSSE(t, authedEvents, step.name)); method != step.method || uri != "" {
			t.Errorf("%s got %q uri=%q", step.name, method, uri)
		}
		expectNoSSE(t, anonEvents, "gated "+step.name+" list_changed")
	}
}

func TestSSEStreamLimitIsConfigurable(t *testing.T) {
	s := NewServer()
	s.SetSSEStreamLimit(2)
	for i := range 2 {
		if _, ok := s.addSSESubscriber(context.Background(), fmt.Sprintf("host-%d", i)); !ok {
			t.Fatalf("stream %d refused", i)
		}
	}
	if _, ok := s.addSSESubscriber(context.Background(), "host-2"); ok {
		t.Fatal("third caller seated")
	}
	lifted := NewServer()
	lifted.SetSSEStreamLimit(-1)
	for i := range 1025 {
		if _, ok := lifted.addSSESubscriber(context.Background(), fmt.Sprintf("host-%d", i)); !ok {
			t.Fatalf("lifted stream %d refused", i)
		}
	}
}

func TestLoweredSSELimitDoesNotEvictRefusedReplacement(t *testing.T) {
	s := NewServer()
	s.SetSSESeatCap(1)
	s.SetSSESeatOverflow(SeatOverflowEvictOldest)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := s.ServeSSE("/sse")
	original := startStream(t, h, ctx)
	waitForSubscribers(t, s, 1)
	other, ok := s.addSSESubscriber(ctx, "other-caller")
	if !ok {
		t.Fatal("second caller refused")
	}
	defer s.removeSSESubscriber(other)
	s.SetSSEStreamLimit(1)
	replacement := startStream(t, h, ctx)
	select {
	case <-replacement.done:
	case <-time.After(3 * time.Second):
		t.Fatal("replacement not refused")
	}
	if replacement.rec.Code != http.StatusTooManyRequests || sseRegistryCount(s) != 2 {
		t.Fatalf("status=%d count=%d", replacement.rec.Code, sseRegistryCount(s))
	}
	select {
	case <-original.done:
		t.Error("refused replacement evicted original")
	default:
	}
	cancel()
	select {
	case <-original.done:
	case <-time.After(3 * time.Second):
		t.Fatal("original did not stop")
	}
}

func TestRegisterHookFiredOnRegister(t *testing.T) {
	s, got := NewServer(), []string(nil)
	s.SetRegisterHook(func(name string) { got = append(got, name) })
	mustOK(t, s.RegisterTool("a", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil }))
	mustOK(t, s.RegisterTool("b", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil }))
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("got=%v", got)
	}
}

func TestRegisterHookNilIsNoop(t *testing.T) {
	s := NewServer()
	s.SetRegisterHook(nil)
	if err := s.RegisterTool("x", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
}

func TestCallGateBlocksDisabledTool(t *testing.T) {
	s := NewServer()
	s.SetCallGate(func(name string) error {
		if name == "blocked" {
			return errGateTest
		}
		return nil
	})
	mustOK(t, s.RegisterTool("blocked", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) {
		t.Fatal("handler should not run")
		return nil, nil
	}))
	mustOK(t, s.RegisterTool("open", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil }))
	if _, err := s.CallTool(context.Background(), "blocked", nil); err == nil {
		t.Fatal("expected error from gated tool")
	}
	if res, err := s.CallTool(context.Background(), "open", nil); err != nil || res != "ok" {
		t.Fatalf("open tool: res=%v err=%v", res, err)
	}
}

func TestCallGateNilIsNoop(t *testing.T) {
	s := NewServer()
	s.SetCallGate(nil)
	mustOK(t, s.RegisterTool("x", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ran", nil }))
	if res, err := s.CallTool(context.Background(), "x", nil); err != nil || res != "ran" {
		t.Fatalf("res=%v err=%v", res, err)
	}
}

func TestListToolsExcludesGated(t *testing.T) {
	s := NewServer()
	s.SetCallGate(func(name string) error {
		if name == "blocked" {
			return errGateTest
		}
		return nil
	})
	mustOK(t, s.RegisterTool("blocked", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil }))
	mustOK(t, s.RegisterTool("open", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil }))
	found := false
	for _, tool := range s.ListTools() {
		if tool.Name == "blocked" {
			t.Fatal("blocked appeared in ListTools")
		}
		found = found || tool.Name == "open"
	}
	if !found {
		t.Fatal("open missing from ListTools")
	}
}

func TestCallGateGenericRefusalMessage(t *testing.T) {
	s := NewServer()
	s.SetCallGate(func(name string) error {
		if name == "blocked" {
			return errGateTest
		}
		return nil
	})
	mustOK(t, s.RegisterTool("blocked", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil }))
	_, err := s.CallTool(context.Background(), "blocked", nil)
	rpcErr, ok := err.(*RPCError)
	if !ok || rpcErr.Code != ErrInvalidParams || rpcErr.Message != `tool "blocked" not found` {
		t.Fatalf("got %v", err)
	}
	for _, leak := range []string{"module", "disabled", "unavailable"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("refusal leaks %q: %q", leak, err.Error())
		}
	}
}

func TestCallGateConcurrentSafe(t *testing.T) {
	s := NewServer()
	s.SetCallGate(func(string) error { return nil })
	mustOK(t, s.RegisterTool("hot", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil }))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			s.SetCallGate(func(string) error { return nil })
		}
	}()
	for range 200 {
		s.CallTool(context.Background(), "hot", nil)
	}
	<-done
}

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
	mustOK(t, s.RegisterTool("greet", "Say hello", map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}, noopTool))
	resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	res, ok := resp.Result.(toolsListResult)
	if resp.Error != nil || !ok || len(res.Tools) != 1 || res.Tools[0].Name != "greet" || res.Tools[0].Description != "Say hello" || res.Tools[0].InputSchema == nil {
		t.Fatalf("resp=%+v", resp)
	}
}

func TestCallTool_ValidParams(t *testing.T) {
	s := NewServer()
	mustOK(t, s.RegisterTool("add", "Add numbers", map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "integer"}, "b": map[string]any{"type": "integer"}}},
		func(_ context.Context, p map[string]any) (any, error) {
			return map[string]any{"sum": p["a"].(float64) + p["b"].(float64)}, nil
		}))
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
	mustOK(t, s.RegisterTool("echo", "Echo", nil, func(_ context.Context, p map[string]any) (any, error) { return p["msg"], nil }))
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
	mustOK(t, s.RegisterTool("check_ctx", "Check context", nil, func(ctx context.Context, _ map[string]any) (any, error) { gotCtx = ctx; return "ok", nil }))
	ctx := context.WithValue(context.Background(), testKey{}, "test-value")
	if resp := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 10, Method: "tools/call", Params: json.RawMessage(`{"name":"check_ctx"}`)}); resp.Error != nil || gotCtx == nil || gotCtx.Value(testKey{}) != "test-value" {
		t.Fatalf("err=%v ctx=%v", resp.Error, gotCtx)
	}
}

func TestStdioTransport(t *testing.T) {
	s := NewServer()
	mustOK(t, s.RegisterTool("ping", "Ping", nil, func(context.Context, map[string]any) (any, error) { return "pong", nil }))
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
	mustOK(t, s.RegisterTool("echo", "Echo", nil, func(_ context.Context, p map[string]any) (any, error) { return len(p["text"].(string)), nil }))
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
	mustOK(t, s.RegisterTool("fail", "Always fails", nil, func(context.Context, map[string]any) (any, error) { return nil, fmt.Errorf("boom") }))
	if resp := sweepCall(t, s, "tools/call", map[string]any{"name": "fail"}); resp.Error == nil || resp.Error.Code != ErrInternalError {
		t.Fatalf("resp=%+v", resp)
	}
}

func TestSweepPanickingGatesMaskAsUnknown(t *testing.T) {
	sweepQuiet(t)
	boom := func(context.Context) error { panic("boom") }
	s := NewServer()
	mustOK(t, s.RegisterTool("listed", "", nil, noopTool, WithToolGate(boom)))
	mustOK(t, s.RegisterTool("wrapped", "", nil, Gated(boom, noopTool)))
	mustRegisterPrompt(t, s, "p", noopPrompt, WithPromptGate(boom))
	if res, ok := sweepCall(t, s, "tools/list", map[string]any{}).Result.(toolsListResult); !ok || len(res.Tools) != 0 {
		t.Fatalf("panicking WithToolGate and Gated gates must hide their tools from tools/list, got %+v", res)
	}
	if call := sweepCall(t, s, "tools/call", map[string]any{"name": "wrapped"}); call.Error == nil || call.Error.Code != ErrInvalidParams || call.Error.Message != `tool "wrapped" not found` {
		t.Fatalf("wrapped=%+v", call.Error)
	}
	inner := Gated(boom, noopTool)
	mustOK(t, s.RegisterTool("closure", "", nil, func(ctx context.Context, p map[string]any) (any, error) { return inner(ctx, p) }))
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
		mustOK(t, s.RegisterTool(name, "", nil, noopTool, WithDevImplied()))
	}
	mustOK(t, s.RegisterTool("explicit", "", nil, noopTool))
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
	mustOK(t, s.RegisterTool("t", "", nil, func(_ context.Context, p map[string]any) (any, error) { got = p; return nil, nil }))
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
	mustOK(t, s.RegisterTool("t", "", nil, noopTool, WithToolGate(refuse)))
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
