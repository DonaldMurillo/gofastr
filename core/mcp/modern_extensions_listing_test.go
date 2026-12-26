package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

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
	_ = s.RegisterTool("t", "d", map[string]any{"type": "object"}, noopTool, WithToolIcons(icon))
	_ = s.RegisterResource("r://x", "x", "text/plain", func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "x"}, nil }, WithResourceIcons(icon))
	_ = s.RegisterResourceTemplate("r://{id}", "rt", "text/plain", WithResourceTemplateIcons(icon))
	_ = s.RegisterPrompt("p", noopPrompt, WithPromptIcons(icon))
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
	_ = s.RegisterTool("t", "d", schema, func(context.Context, map[string]any) (any, error) { ran = true; return "ok", nil })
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
	_ = s.RegisterTool("t", "d", map[string]any{"type": "object"}, noopTool, WithToolIcons(Icon{Src: "https://example.com/i.png", Sizes: sizes}))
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
	_ = s.RegisterTool("inner", "d", inner, noopTool)
	_ = s.RegisterTool("outer", "d", map[string]any{"type": "object"}, func(ctx context.Context, _ map[string]any) (any, error) {
		return s.CallTool(ctx, "inner", map[string]any{"n": "x"})
	})
	resp := callRawParams(s, "tools/call", `{"name":"outer","arguments":{}}`)
	if b, _ := json.Marshal(resp); resp.Error == nil || resp.Error.Code != ErrInvalidParams || strings.Contains(string(b), `"isError"`) {
		t.Fatalf("outer=%s", b)
	}
}

func TestGateHiddenToolIsNotFoundNotToolError(t *testing.T) {
	s := NewServer()
	schema := map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}, "required": []string{"n"}}
	_ = s.RegisterTool("hidden", "d", schema, noopTool, WithToolGate(func(context.Context) error { return errors.New("no") }))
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
	_ = srv.RegisterTool("secret_tool", "Secret", map[string]any{"type": "object"},
		func(ctx context.Context, _ map[string]any) (any, error) {
			if IsListingCheck(ctx) || IsNotificationCheck(ctx) {
				t.Error("handler saw marker")
			}
			return "ok", nil
		},
		WithToolGate(func(ctx context.Context) error { seen = append(seen, IsListingCheck(ctx)); return nil }))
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
	_ = srv.RegisterPrompt("p1", func(ctx context.Context, _ map[string]string) ([]PromptMessage, error) {
		if IsListingCheck(ctx) {
			t.Error("prompt handler saw IsListingCheck")
		}
		return []PromptMessage{{Role: "user", Content: TextContent("hi")}}, nil
	}, WithPromptGate(noList))
	_ = srv.RegisterResource("doc://one", "One", "text/plain", func(ctx context.Context) (ResourceContents, error) {
		if IsListingCheck(ctx) {
			t.Error("resource handler saw IsListingCheck")
		}
		return ResourceContents{Text: "body"}, nil
	}, WithResourceGate(noList))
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
	_ = srv.RegisterTool("live_notify_tool", "Notify", map[string]any{"type": "object"}, noopTool,
		WithToolGate(func(ctx context.Context) error {
			mu.Lock()
			itemNotif, itemList = IsNotificationCheck(ctx), IsListingCheck(ctx)
			mu.Unlock()
			return nil
		}))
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
	_ = s.RegisterTool("lookup", "Look up", map[string]any{"type": "object"}, noopTool,
		WithAnnotations(Annotations{Title: "Look something up", ReadOnlyHint: readOnly, DestructiveHint: Bool(false), OpenWorldHint: Bool(false)}))
	*readOnly = false
	_ = s.RegisterTool("plain", "Plain", map[string]any{"type": "object"}, noopTool)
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
	_ = s.RegisterTool("quiet_off", "", nil, noopTool)
	if sink.Get("tool") != "" {
		t.Fatalf("warned off: %#v", sink.Attrs())
	}
	s.SetAnnotationWarnings(true)
	_ = s.RegisterTool("bare", "", nil, noopTool)
	if sink.Get("tool") != "bare" || sink.Get("missing") != "readOnlyHint, destructiveHint, openWorldHint" {
		t.Fatalf("bare=%#v", sink.Attrs())
	}
	sink.Reset()
	_ = s.RegisterTool("partial", "", nil, noopTool, WithAnnotations(Annotations{ReadOnlyHint: Bool(false), IdempotentHint: Bool(true)}))
	if sink.Get("tool") != "partial" || sink.Get("missing") != "destructiveHint, openWorldHint" {
		t.Fatalf("partial=%#v", sink.Attrs())
	}
	sink.Reset()
	_ = s.RegisterTool("full", "", nil, noopTool, full)
	_ = s.RegisterTool("dev_only", "", nil, noopTool, WithDevImplied())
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
	_ = s.RegisterTool("echo", "", map[string]any{"type": "object"}, func(ctx context.Context, _ map[string]any) (any, error) {
		seen = RequestMeta(ctx)
		if seen != nil {
			seen["openai/subject"] = "forged"
			seen["openai/userLocation"].(map[string]any)["city"] = "forged"
		}
		again = RequestMeta(ctx)
		return "ok", nil
	})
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
	_ = s.RegisterTool("echo", "", nil, func(context.Context, map[string]any) (any, error) { ran = true; return "ok", nil })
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
		_ = s.RegisterTool(name, "", nil, noopTool, opts...)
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
	_ = s.RegisterTool("late_bare", "", nil, noopTool)
	if got := warned.take(); got != "late_bare" {
		t.Fatalf("got %q", got)
	}
	s.UnregisterTool("a_bare")
	_ = s.RegisterTool("a_bare", "", nil, noopTool)
	if got := warned.take(); got != "a_bare" {
		t.Fatalf("got %q", got)
	}
}

func TestListedToolsCarryAnnotationCopies(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("lookup", "", nil, noopTool, WithAnnotations(Annotations{ReadOnlyHint: Bool(true)}))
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
