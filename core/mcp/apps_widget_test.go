package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/jstest"
)

// --- Shared app & widget helpers ---

var scriptSrcRE = regexp.MustCompile(`<script\b[^>]*\bsrc="([^"]*)"`)

func wireResult(t *testing.T, resp Response) map[string]any {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected RPC error: %v", resp.Error)
	}
	b, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	return m
}

func callTool(t *testing.T, s *Server, name string, args map[string]any) Response {
	t.Helper()
	call := map[string]any{"name": name}
	if args != nil {
		call["arguments"] = args
	}
	p, _ := json.Marshal(call)
	return s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: p})
}

func readResourceReq(t *testing.T, ctx context.Context, s *Server, uri string) Response {
	t.Helper()
	p, _ := json.Marshal(map[string]any{"uri": uri})
	return s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: "resources/read", Params: p})
}

func staticResource(s *Server, uri, name, mime, body string, opts ...ResourceOption) error {
	return s.RegisterResource(uri, name, mime, func(context.Context) (ResourceContents, error) {
		return ResourceContents{Text: body}, nil
	}, opts...)
}

func sampleApp() AppConfig {
	return AppConfig{
		Name:        "studio",
		Description: "open the studio",
		InputSchema: map[string]any{"type": "object"},
		Handler:     func(context.Context, map[string]any) (any, error) { return "ok", nil },
		ResourceURI: "ui://app/studio.html",
		HTML:        "<h1>studio</h1>",
		CSP:         AppCSP{ConnectDomains: []string{"https://api.example.com"}},
	}
}

func listResources(t *testing.T, s *Server) []any {
	t.Helper()
	rm := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "resources/list"}))
	res, ok := rm["resources"].([]any)
	if !ok || len(res) == 0 {
		t.Fatalf("no resources listed: %v", rm)
	}
	return res
}

func listAppUI(t *testing.T, app AppConfig) map[string]any {
	t.Helper()
	s := NewServer()
	if err := s.RegisterApp(app); err != nil {
		t.Fatal(err)
	}
	res := listResources(t, s)[0].(map[string]any)
	ui, ok := res["_meta"].(map[string]any)["ui"].(map[string]any)
	if !ok {
		t.Fatalf("resource _meta.ui missing: %#v", res["_meta"])
	}
	return ui
}

func jsBody(code, start, end string) string {
	si := strings.Index(code, start)
	if si < 0 {
		return ""
	}
	rest := code[si:]
	ei := strings.Index(rest[len(start):], end)
	if ei < 0 {
		return ""
	}
	return rest[:len(start)+ei]
}

func assertAllIn(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func assertNoneIn(t *testing.T, got string, banned ...string) {
	t.Helper()
	for _, b := range banned {
		if strings.Contains(got, b) {
			t.Errorf("unexpected %q in:\n%s", b, got)
		}
	}
}

// --- App resource metadata & security ---

func TestAppResourceMetadata(t *testing.T) {
	s := NewServer()
	ui := map[string]any{"prefersBorder": true}
	cfg := AppConfig{
		Name: "metadata", ResourceURI: "ui://lab/meta", HTML: "<p>ok</p>",
		Handler:      func(context.Context, map[string]any) (any, error) { return "ok", nil },
		ResourceMeta: map[string]any{"ui": ui, "openai/ui": map[string]any{"preferredDisplayMode": "inline"}},
		CSP:          AppCSP{ConnectDomains: []string{"https://example.com"}},
		Permissions:  map[string]any{"clipboardWrite": map[string]any{}},
	}
	if err := s.RegisterApp(cfg); err != nil {
		t.Fatal(err)
	}
	if _, exists := ui["csp"]; exists {
		t.Fatal("mutated caller's ui metadata")
	}
	got := wireResult(t, readResourceReq(t, context.Background(), s, cfg.ResourceURI))["contents"].([]any)[0].(map[string]any)["_meta"].(map[string]any)
	if !reflect.DeepEqual(got, listResources(t, s)[0].(map[string]any)["_meta"]) {
		t.Fatal("metadata differs between read and list")
	}
	if got["openai/ui"].(map[string]any)["preferredDisplayMode"] != "inline" {
		t.Fatal("extension metadata lost")
	}
	gotUI := got["ui"].(map[string]any)
	if gotUI["csp"] == nil || gotUI["prefersBorder"] != true || !reflect.DeepEqual(gotUI["permissions"], cfg.Permissions) {
		t.Fatalf("resource UI metadata lost: %v", gotUI)
	}
}

func TestAppResourceMetadataRefusesReservedPolicy(t *testing.T) {
	for _, key := range []string{"csp", "permissions"} {
		s := NewServer()
		cfg := AppConfig{
			Name: "metadata", ResourceURI: "ui://lab/meta", HTML: "<p>ok</p>",
			Handler:      func(context.Context, map[string]any) (any, error) { return "ok", nil },
			ResourceMeta: map[string]any{"ui": map[string]any{key: map[string]any{}}},
		}
		if err := s.RegisterApp(cfg); err == nil || len(s.tools) != 0 || len(s.resources) != 0 {
			t.Fatalf("key %s: err=%v tools=%d resources=%d", key, err, len(s.tools), len(s.resources))
		}
	}
}

func TestAppResourceMetadataJSONObjects(t *testing.T) {
	for _, raw := range []any{nil, 7, []string{"x"}} {
		if _, err := appResourceOptions(AppConfig{ResourceMeta: map[string]any{"ui": raw}}); err == nil {
			t.Fatalf("accepted non-object UI metadata: %v", raw)
		}
	}
	if _, err := appResourceOptions(AppConfig{ResourceMeta: map[string]any{"ui": map[string]string{"description": "ok"}}}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"openai/widgetCSP", "openai/widgetDomain"} {
		if _, err := appResourceOptions(AppConfig{ResourceMeta: map[string]any{key: map[string]any{}}}); err == nil {
			t.Fatalf("accepted reserved legacy metadata: %s", key)
		}
	}
	meta, err := copyResourceMeta(map[string]any{"n": int64(1<<53 + 1)})
	if err != nil || meta["n"] != json.Number("9007199254740993") {
		t.Fatalf("large integer precision: meta=%#v err=%v", meta, err)
	}
}

func TestRegisterAppDoesNotMutateCallerMeta(t *testing.T) {
	s := NewServer()
	sharedUI := map[string]any{"preferredSize": "large"}
	shared := map[string]any{"ui": sharedUI}
	for name, uri := range map[string]string{"app_one": "ui://app/one.html", "app_two": "ui://app/two.html"} {
		a := sampleApp()
		a.Name, a.ResourceURI, a.ToolMeta = name, uri, shared
		if err := s.RegisterApp(a); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := sharedUI["resourceUri"]; ok {
		t.Error("mutated caller ui map")
	}
	if _, ok := shared["openai/outputTemplate"]; ok {
		t.Error("mutated caller meta map")
	}
	want := map[string]string{"app_one": "ui://app/one.html", "app_two": "ui://app/two.html"}
	lm := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}))
	for _, raw := range lm["tools"].([]any) {
		tool := raw.(map[string]any)
		name := tool["name"].(string)
		meta := tool["_meta"].(map[string]any)
		ui := meta["ui"].(map[string]any)
		if ui["resourceUri"] != want[name] || meta["openai/outputTemplate"] != want[name] || ui["preferredSize"] != "large" {
			t.Errorf("tool %q meta = %v, want %v", name, meta, want[name])
		}
	}
}

func newGatedAppServer(t *testing.T, gate func(context.Context) error, wrap func(ToolHandler) ToolHandler) *Server {
	t.Helper()
	handler := Gated(gate, func(context.Context, map[string]any) (any, error) { return "admin-data", nil })
	if wrap != nil {
		handler = wrap(handler)
	}
	s := NewServer()
	if err := s.RegisterApp(AppConfig{
		Name: "admin_console", Description: "Admin console", InputSchema: map[string]any{"type": "object"},
		Handler: handler, ResourceURI: "ui://app/admin.html", HTML: "<h1>SECRET_ADMIN_WIDGET</h1>",
	}); err != nil {
		t.Fatalf("RegisterApp: %v", err)
	}
	return s
}

func assertGatedAppAllowed(t *testing.T, s *Server, ctx context.Context, gateRuns *int) {
	t.Helper()
	if !contains(listResourceURIs(t, s, ctx), "ui://app/admin.html") || !contains(listToolNames(t, s, ctx), "admin_console") {
		t.Fatal("admin cannot list gated app")
	}
	if resp := readResourceReq(t, ctx, s, "ui://app/admin.html"); resp.Error != nil {
		t.Fatalf("admin read failed: %v", resp.Error)
	}
	*gateRuns = 0
	if resp := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 2, Method: "tools/call", Params: json.RawMessage(`{"name":"admin_console","arguments":{}}`)}); resp.Error != nil || *gateRuns != 1 {
		t.Fatalf("admin call err=%v gateRuns=%d", resp.Error, *gateRuns)
	}
}

func assertGatedAppRefused(t *testing.T, s *Server, label string, ctx context.Context) {
	t.Helper()
	if uris := listResourceURIs(t, s, ctx); contains(uris, "ui://app/admin.html") {
		t.Errorf("SECURITY: %s resources/list exposed gated app: %v", label, uris)
	}
	if names := listToolNames(t, s, ctx); contains(names, "admin_console") {
		t.Errorf("SECURITY: %s tools/list exposed gated app: %v", label, names)
	}
	for _, tc := range []struct {
		era, params string
		code        int
	}{
		{"legacy", `{"uri":"ui://app/admin.html"}`, ErrResourceNotFound},
		{"modern", `{"uri":"ui://app/admin.html",` + modernMeta + `}`, ErrInvalidParams},
	} {
		resp := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 3, Method: "resources/read", Params: json.RawMessage(tc.params)})
		if resp.Error == nil || resp.Error.Code != tc.code || strings.Contains(resp.Error.Message, "admin required") {
			t.Errorf("%s %s read err=%v want code %d", label, tc.era, resp.Error, tc.code)
		}
	}
}

func TestGatedAppProtectsResourceAndList(t *testing.T) {
	adminCtx := context.WithValue(context.Background(), principalKey, "admin")
	memberCtx := context.WithValue(context.Background(), principalKey, "member")
	for _, v := range []struct {
		name string
		wrap func(ToolHandler) ToolHandler
	}{
		{"Gated", nil},
		{"Decorate(Gated)", func(h ToolHandler) ToolHandler {
			return Decorate(h, func(inner ToolHandler) ToolHandler { return inner })
		}},
	} {
		t.Run(v.name, func(t *testing.T) {
			gateRuns := 0
			adminOnly := func(ctx context.Context) error {
				gateRuns++
				if ctx.Value(principalKey) != "admin" {
					return errors.New("admin required")
				}
				return nil
			}
			s := newGatedAppServer(t, adminOnly, v.wrap)
			assertGatedAppAllowed(t, s, adminCtx, &gateRuns)
			assertGatedAppRefused(t, s, "anon", context.Background())
			assertGatedAppRefused(t, s, "member", memberCtx)
		})
	}
	t.Run("panicking gate", func(t *testing.T) {
		assertGatedAppRefused(t, newGatedAppServer(t, func(context.Context) error { panic("gate boom") }, nil), "panic", adminCtx)
	})
	t.Run("list_changed withheld", func(t *testing.T) {
		s := NewServer()
		anonEvents := openStream(t, newNotificationServer(t, s), false)
		waitForSubscribers(t, s, 1)
		if err := s.RegisterApp(AppConfig{
			Name: "admin_console", Description: "Admin console",
			Handler:     Gated(requireUser, func(context.Context, map[string]any) (any, error) { return "ok", nil }),
			ResourceURI: "ui://app/admin.html", HTML: "<h1>SECRET</h1>",
		}); err != nil {
			t.Fatal(err)
		}
		expectNoSSE(t, anonEvents, "gated app registration must not notify refused stream")
	})
}

// --- Rich tool results, resources & RegisterApp ---

func TestImageResult_EmitsImageBlock(t *testing.T) {
	s := NewServer()
	png := []byte{0x89, 0x50, 0x4e, 0x47}
	_ = s.RegisterTool("gen", "", nil, func(context.Context, map[string]any) (any, error) {
		return ImageResult{Data: png, MimeType: "image/png"}, nil
	})
	content := wireResult(t, callTool(t, s, "gen", nil))["content"].([]any)
	block := content[0].(map[string]any)
	if len(content) != 1 || block["type"] != "image" || block["mimeType"] != "image/png" || block["data"] != base64.StdEncoding.EncodeToString(png) {
		t.Fatalf("bad image block: %v", content)
	}
	if _, ok := block["text"]; ok {
		t.Errorf("image block leaked text: %v", block)
	}
}

func TestResult_StructuredContentAndTextMirror(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("stat", "", nil, func(context.Context, map[string]any) (any, error) {
		return ToolResult{Structured: map[string]any{"count": 3}}, nil
	})
	m := wireResult(t, callTool(t, s, "stat", nil))
	if sc, ok := m["structuredContent"].(map[string]any); !ok || sc["count"].(float64) != 3 {
		t.Fatalf("structuredContent = %v", m["structuredContent"])
	}
	if content := m["content"].([]any); len(content) != 1 || content[0].(map[string]any)["type"] != "text" {
		t.Fatalf("content = %v", content)
	}
}

type sampledCount int

func (n *sampledCount) MarshalJSON() ([]byte, error) { *n++; return json.Marshal(int(*n)) }

func TestStructuredResultAndMirrorUseSameSample(t *testing.T) {
	s := NewServer()
	if err := s.RegisterTool("stat", "", nil, func(context.Context, map[string]any) (any, error) {
		return ToolResult{Structured: map[string]any{"count": new(sampledCount)}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, params := range []string{`{"name":"stat"}`, `{"name":"stat",` + modernMeta + `}`} {
		result := handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+params+`}`)["result"].(map[string]any)
		if result["structuredContent"].(map[string]any)["count"] != float64(1) || result["content"].([]any)[0].(map[string]any)["text"] != `{"count":1}` {
			t.Errorf("params %s: mismatched sample %v", params, result)
		}
	}
}

func TestResult_ExplicitBlocks(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("multi", "", nil, func(context.Context, map[string]any) (any, error) {
		return ToolResult{Content: []Content{TextContent("hi"), ImageContent([]byte{1, 2}, "image/gif")}}, nil
	})
	content := wireResult(t, callTool(t, s, "multi", nil))["content"].([]any)
	if len(content) != 2 || content[0].(map[string]any)["text"] != "hi" || content[1].(map[string]any)["type"] != "image" {
		t.Fatalf("content = %v", content)
	}
}

func TestPlainValueStillText(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("legacy", "", nil, func(context.Context, map[string]any) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	block := wireResult(t, callTool(t, s, "legacy", nil))["content"].([]any)[0].(map[string]any)
	if block["type"] != "text" || block["text"] != `{"ok":true}` {
		t.Fatalf("block = %v", block)
	}
}

func TestOutputSchema_SerializedInList(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("typed", "", nil, func(context.Context, map[string]any) (any, error) { return nil, nil }, WithOutputSchema(map[string]any{"type": "object"}))
	tool := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}))["tools"].([]any)[0].(map[string]any)
	if tool["outputSchema"] == nil {
		t.Fatalf("outputSchema missing: %v", tool)
	}
}

func TestWithToolMeta_SerializedInList(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("widget", "", nil, func(context.Context, map[string]any) (any, error) { return nil, nil },
		WithToolMeta(map[string]any{"ui": map[string]any{"resourceUri": "ui://app/widget.html"}}))
	tool := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}))["tools"].([]any)[0].(map[string]any)
	if tool["_meta"].(map[string]any)["ui"].(map[string]any)["resourceUri"] != "ui://app/widget.html" {
		t.Errorf("bad _meta: %v", tool)
	}
}

func TestNoMeta_OmitsField(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("plain", "", nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
	tool := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}))["tools"].([]any)[0].(map[string]any)
	if _, ok := tool["_meta"]; ok {
		t.Errorf("leaked _meta: %v", tool)
	}
}

func TestResourcesList_ReturnsRegistered(t *testing.T) {
	s := NewServer()
	if err := staticResource(s, "ui://app/x.html", "X", "text/html", "<h1>x</h1>",
		WithResourceDescription("the x widget"), WithResourceMeta(map[string]any{"ui": map[string]any{"csp": "default-src 'self'"}})); err != nil {
		t.Fatal(err)
	}
	res := listResources(t, s)
	r := res[0].(map[string]any)
	if len(res) != 1 || r["uri"] != "ui://app/x.html" || r["name"] != "X" || r["mimeType"] != "text/html" || r["description"] != "the x widget" || r["_meta"] == nil {
		t.Errorf("bad resource: %v", r)
	}
}

func TestResourcesRead_Text(t *testing.T) {
	s := NewServer()
	_ = staticResource(s, "ui://app/x.html", "X", "text/html", "<h1>x</h1>")
	c := wireResult(t, readResourceReq(t, context.Background(), s, "ui://app/x.html"))["contents"].([]any)[0].(map[string]any)
	if c["uri"] != "ui://app/x.html" || c["text"] != "<h1>x</h1>" || c["mimeType"] != "text/html" {
		t.Errorf("bad text content: %v", c)
	}
	if _, ok := c["blob"]; ok {
		t.Errorf("leaked blob: %v", c)
	}
}

func TestResourcesRead_Blob(t *testing.T) {
	s := NewServer()
	raw := []byte{0x00, 0x01, 0x02, 0xff}
	_ = s.RegisterResource("blob://b", "B", "application/octet-stream", func(context.Context) (ResourceContents, error) {
		return ResourceContents{Blob: raw}, nil
	})
	c := wireResult(t, readResourceReq(t, context.Background(), s, "blob://b"))["contents"].([]any)[0].(map[string]any)
	if c["blob"] != base64.StdEncoding.EncodeToString(raw) {
		t.Errorf("blob = %v", c["blob"])
	}
	if _, ok := c["text"]; ok {
		t.Errorf("leaked text: %v", c)
	}
}

func TestResourcesRead_EmptyKeepsUnionKey(t *testing.T) {
	for _, tc := range []struct {
		name      string
		contents  ResourceContents
		want, not string
	}{
		{"empty text", ResourceContents{Text: ""}, "text", "blob"},
		{"empty blob", ResourceContents{Blob: []byte{}}, "blob", "text"},
	} {
		s := NewServer()
		_ = s.RegisterResource("res://e", "E", "application/octet-stream", func(context.Context) (ResourceContents, error) { return tc.contents, nil })
		c := wireResult(t, readResourceReq(t, context.Background(), s, "res://e"))["contents"].([]any)[0].(map[string]any)
		if v, ok := c[tc.want]; !ok || v != "" {
			t.Errorf("%s: missing %q in %v", tc.name, tc.want, c)
		}
		if _, ok := c[tc.not]; ok {
			t.Errorf("%s: unexpected %q in %v", tc.name, tc.not, c)
		}
	}
}

func TestEmbeddedResource_EmptyKeepsUnionKey(t *testing.T) {
	for _, tc := range []struct {
		name      string
		block     Content
		want, not string
	}{
		{"empty text", ResourceContent("res://e", "text/plain", ""), "text", "blob"},
		{"blob", Content{Type: "resource", Resource: &EmbeddedResource{URI: "res://b", Blob: "AA=="}}, "blob", "text"},
	} {
		s := NewServer()
		_ = s.RegisterTool("emb", "", nil, func(context.Context, map[string]any) (any, error) { return tc.block, nil })
		r := wireResult(t, callTool(t, s, "emb", nil))["content"].([]any)[0].(map[string]any)["resource"].(map[string]any)
		if _, ok := r[tc.want]; !ok {
			t.Errorf("%s: missing %q in %v", tc.name, tc.want, r)
		}
		if _, ok := r[tc.not]; ok {
			t.Errorf("%s: unexpected %q in %v", tc.name, tc.not, r)
		}
	}
}

func TestResourcesRead_ContentsFuncSeesContext(t *testing.T) {
	s := NewServer()
	type ctxKey string
	const k ctxKey = "role"
	var seen any
	_ = s.RegisterResource("secret://x", "X", "text/plain", func(ctx context.Context) (ResourceContents, error) {
		seen = ctx.Value(k)
		return ResourceContents{Text: "ok"}, nil
	})
	if resp := readResourceReq(t, context.WithValue(context.Background(), k, "admin"), s, "secret://x"); resp.Error != nil || seen != "admin" {
		t.Fatalf("err=%v seen=%v", resp.Error, seen)
	}
}

func TestResourcesRead_Unknown(t *testing.T) {
	if resp := readResourceReq(t, context.Background(), NewServer(), "ui://nope"); resp.Error == nil || resp.Error.Code != ErrResourceNotFound {
		t.Fatalf("got %v", resp.Error)
	}
}

func TestResourcesRead_PanicRecovers(t *testing.T) {
	s := NewServer()
	_ = s.RegisterResource("boom://x", "B", "text/plain", func(context.Context) (ResourceContents, error) { panic("kaboom") })
	resp := readResourceReq(t, context.Background(), s, "boom://x")
	if resp.Error == nil || resp.Error.Code != ErrInternalError || resp.Error.Message == "kaboom" {
		t.Fatalf("got %v", resp.Error)
	}
}

func TestResourcesCapability_OnlyWhenRegistered(t *testing.T) {
	s := NewServer()
	caps := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "initialize"}))["capabilities"].(map[string]any)
	if _, ok := caps["resources"]; ok {
		t.Errorf("tools-only advertised resources: %v", caps)
	}
	_ = staticResource(s, "ui://a", "A", "text/html", "x")
	caps2 := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 2, Method: "initialize"}))["capabilities"].(map[string]any)
	if _, ok := caps2["resources"]; !ok {
		t.Errorf("missing resources capability: %v", caps2)
	}
}

func TestRegisterApp_WiresToolAndResource(t *testing.T) {
	s := NewServer()
	if err := s.RegisterApp(sampleApp()); err != nil {
		t.Fatal(err)
	}
	meta := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}))["tools"].([]any)[0].(map[string]any)["_meta"].(map[string]any)
	if meta["ui"].(map[string]any)["resourceUri"] != "ui://app/studio.html" || meta["openai/outputTemplate"] != "ui://app/studio.html" {
		t.Errorf("tool linkage wrong: %v", meta)
	}
	res := listResources(t, s)[0].(map[string]any)
	csp, ok := res["_meta"].(map[string]any)["ui"].(map[string]any)["csp"].(map[string]any)
	if res["uri"] != "ui://app/studio.html" || res["mimeType"] != AppResourceMimeType || !ok || csp["connectDomains"] == nil {
		t.Errorf("resource wrong: %v", res)
	}
	if read := wireResult(t, readResourceReq(t, context.Background(), s, "ui://app/studio.html")); read["contents"].([]any)[0].(map[string]any)["text"] != "<h1>studio</h1>" {
		t.Errorf("HTML mismatch: %v", read)
	}
}

func TestRegisterApp_CSPObjectOnWire(t *testing.T) {
	app := sampleApp()
	app.CSP = AppCSP{ConnectDomains: []string{"https://api.openweathermap.org"}, ResourceDomains: []string{"https://cdn.jsdelivr.net"}}
	csp, ok := listAppUI(t, app)["csp"].(map[string]any)
	if !ok {
		t.Fatalf("csp is not an object")
	}
	b, err := json.Marshal(csp)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"connectDomains":["https://api.openweathermap.org"],"resourceDomains":["https://cdn.jsdelivr.net"]}`
	if string(b) != want {
		t.Errorf("got %s, want %s", b, want)
	}
	var back AppCSP
	if err := json.Unmarshal(b, &back); err != nil || back.ConnectDomains[0] != "https://api.openweathermap.org" || back.ResourceDomains[0] != "https://cdn.jsdelivr.net" || len(back.FrameDomains) != 0 || len(back.BaseURIDomains) != 0 {
		t.Errorf("round-trip mismatch: %+v err=%v", back, err)
	}
}

func TestRegisterApp_ZeroCSPOmitsKey(t *testing.T) {
	app := sampleApp()
	app.CSP = AppCSP{ConnectDomains: []string{}}
	app.Permissions = map[string]any{"fullscreen": true}
	if ui := listAppUI(t, app); ui["csp"] != nil {
		t.Errorf("zero AppCSP emitted csp: %v", ui)
	}
	app = sampleApp()
	app.CSP, app.Permissions = AppCSP{}, nil
	s := NewServer()
	if err := s.RegisterApp(app); err != nil {
		t.Fatal(err)
	}
	if _, ok := listResources(t, s)[0].(map[string]any)["_meta"]; ok {
		t.Error("app without csp/permissions emitted _meta")
	}
}

func TestRegisterApp_CSPEachFieldSpecName(t *testing.T) {
	app := sampleApp()
	app.CSP = AppCSP{
		ConnectDomains: []string{"https://api.example.com"}, ResourceDomains: []string{"https://cdn.example.com"},
		FrameDomains: []string{"https://embed.example.com"}, BaseURIDomains: []string{"https://base.example.com"},
	}
	csp := listAppUI(t, app)["csp"].(map[string]any)
	want := map[string]string{
		"connectDomains": "https://api.example.com", "resourceDomains": "https://cdn.example.com",
		"frameDomains": "https://embed.example.com", "baseUriDomains": "https://base.example.com",
	}
	for k, origin := range want {
		if got, ok := csp[k].([]any); !ok || len(got) != 1 || got[0] != origin {
			t.Errorf("csp.%s = %#v, want [%s]", k, csp[k], origin)
		}
	}
	if len(csp) != len(want) {
		t.Errorf("csp keys = %v", csp)
	}
}

func TestRegisterApp_DuplicateLeavesRegistryClean(t *testing.T) {
	s := NewServer()
	if err := s.RegisterApp(sampleApp()); err != nil {
		t.Fatal(err)
	}
	dup := sampleApp()
	dup.ResourceURI = "ui://app/other.html"
	if err := s.RegisterApp(dup); err == nil {
		t.Fatal("duplicate tool name should error")
	}
	if len(listResources(t, s)) != 1 {
		t.Error("dup app half-registered a resource")
	}
}

func TestRegisterApp_Validation(t *testing.T) {
	base := sampleApp()
	for name, mut := range map[string]func(*AppConfig){
		"empty name":        func(c *AppConfig) { c.Name = "" },
		"nil handler":       func(c *AppConfig) { c.Handler = nil },
		"empty resourceURI": func(c *AppConfig) { c.ResourceURI = "" },
		"empty HTML":        func(c *AppConfig) { c.HTML = "" },
	} {
		cfg := base
		mut(&cfg)
		if err := NewServer().RegisterApp(cfg); err == nil {
			t.Errorf("%s should error", name)
		}
	}
}

func TestWithResourceGate_BlocksAndAllows(t *testing.T) {
	s := NewServer()
	type ctxKey string
	const k ctxKey = "ok"
	_ = s.RegisterResource("sec://x", "X", "text/plain", func(context.Context) (ResourceContents, error) {
		return ResourceContents{Text: "secret"}, nil
	}, WithResourceGate(func(ctx context.Context) error {
		if ctx.Value(k) == true {
			return nil
		}
		return fmt.Errorf("forbidden")
	}))
	if resp := readResourceReq(t, context.Background(), s, "sec://x"); resp.Error == nil {
		t.Fatal("unauthorized read allowed")
	}
	allow := wireResult(t, readResourceReq(t, context.WithValue(context.Background(), k, true), s, "sec://x"))
	if allow["contents"].([]any)[0].(map[string]any)["text"] != "secret" {
		t.Errorf("authorized read = %v", allow)
	}
}

func TestWithResourceGate_PanicRecovers(t *testing.T) {
	s := NewServer()
	_ = s.RegisterResource("boom://g", "G", "text/plain", func(context.Context) (ResourceContents, error) {
		return ResourceContents{Text: "x"}, nil
	}, WithResourceGate(func(context.Context) error { panic("gate boom") }))
	resp := readResourceReq(t, context.Background(), s, "boom://g")
	if resp.Error == nil || resp.Error.Code != ErrResourceNotFound || resp.Error.Message != `resource "boom://g" not found` {
		t.Fatalf("got %v", resp.Error)
	}
}

func TestWithResourceGate_NilPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("WithResourceGate(nil) should panic")
		}
	}()
	_ = WithResourceGate(nil)
}

func TestRegisterApp_ToolMetaPreservesUILinkage(t *testing.T) {
	s := NewServer()
	cfg := sampleApp()
	cfg.ToolMeta = map[string]any{"ui": map[string]any{"preferredSize": "large"}}
	if err := s.RegisterApp(cfg); err != nil {
		t.Fatal(err)
	}
	ui := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}))["tools"].([]any)[0].(map[string]any)["_meta"].(map[string]any)["ui"].(map[string]any)
	if ui["resourceUri"] != "ui://app/studio.html" || ui["preferredSize"] != "large" {
		t.Errorf("ui meta = %v", ui)
	}
}

func TestRegisterApp_DoesNotMutateCallerMeta(t *testing.T) {
	s := NewServer()
	sharedUI := map[string]any{"preferredSize": "large"}
	cfg := sampleApp()
	cfg.ToolMeta = map[string]any{"ui": sharedUI}
	if err := s.RegisterApp(cfg); err != nil {
		t.Fatal(err)
	}
	if _, leaked := sharedUI["resourceUri"]; leaked {
		t.Errorf("mutated caller ui map: %v", sharedUI)
	}
}

func TestRegisterResource_Validation(t *testing.T) {
	s := NewServer()
	f := func(context.Context) (ResourceContents, error) { return ResourceContents{}, nil }
	for _, tc := range []struct {
		uri, name string
		fn        func(context.Context) (ResourceContents, error)
	}{
		{"", "n", f}, {"u", "", f}, {"u", "n", nil},
	} {
		if err := s.RegisterResource(tc.uri, tc.name, "m", tc.fn); err == nil {
			t.Errorf("expected error for %q/%q", tc.uri, tc.name)
		}
	}
	if err := s.RegisterResource("u", "n", "m", f); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterResource("u", "n", "m", f); err == nil {
		t.Error("duplicate uri should error")
	}
}

// --- WidgetDocument builder & security ---

func TestWidgetDocLangCannotBreakAttribute(t *testing.T) {
	html, err := (WidgetDocument{Title: "T", Lang: "en\" onload=\"alert(1)'><script>alert(2)</script>", Body: "<p>b</p>"}).HTML()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(html, "<script") != 2 || strings.Count(html, `<html lang="`) != 1 {
		t.Errorf("Lang payload broke document shape:\n%s", html)
	}
	assertNoneIn(t, html, `onload="alert`)
}

func TestWidgetDocument_AssemblesDocument(t *testing.T) {
	html, err := (WidgetDocument{Title: "Studio", Body: `<p id="status">idle</p>`, Script: `var app = window.__gofastrMcpApp; app.connect({});`}).HTML()
	if err != nil {
		t.Fatal(err)
	}
	assertAllIn(t, html, "<!DOCTYPE html>", `<html lang="en">`, `<meta charset="utf-8">`,
		`<meta name="viewport" content="width=device-width, initial-scale=1">`, `<title>Studio</title>`, `<div id="app"><p id="status">idle</p></div>`)
	clientTag := "<script>" + string(WidgetClientJS()) + "</script>"
	if strings.Count(html, clientTag) != 1 || strings.Index(html, "app.connect({});") < strings.Index(html, clientTag)+len(clientTag) {
		t.Error("client inline or script ordering wrong")
	}
	if srcs := scriptSrcRE.FindAllString(html, -1); len(srcs) != 0 {
		t.Errorf("unexpected script src: %q", srcs)
	}
	assertNoneIn(t, strings.Replace(html, clientTag, "", 1), "style")
}

func TestWidgetDocument_Defaults(t *testing.T) {
	html, err := (WidgetDocument{Body: "<p>x</p>"}).HTML()
	if err != nil {
		t.Fatal(err)
	}
	assertAllIn(t, html, `<html lang="en">`, `<div id="app">`, "<title></title>")
}

func TestWidgetDocument_Deterministic(t *testing.T) {
	doc := WidgetDocument{Title: "T", Body: "<p>b</p>", Script: "var x = 1;"}
	a, err := doc.HTML()
	if err != nil {
		t.Fatal(err)
	}
	b, err := doc.HTML()
	if err != nil || a != b {
		t.Fatalf("HTML() not deterministic: err=%v", err)
	}
}

func TestWidgetDocument_Validation(t *testing.T) {
	for _, tc := range []struct {
		name string
		doc  WidgetDocument
		want string
	}{
		{"empty", WidgetDocument{}, "Body, a Script"},
		{"whitespace", WidgetDocument{Body: "  \t ", Script: "  "}, "Body, a Script"},
		{"script close", WidgetDocument{Body: "x", Script: `el.innerHTML = "</script><script>alert(1)</script>";`}, `"</script"`},
		{"script close upper", WidgetDocument{Body: "x", Script: `el.innerHTML = "</SCRIPT>";`}, `"</SCRIPT"`},
		{"script close mixed", WidgetDocument{Body: "x", Script: `el.innerHTML = "</ScRiPt>";`}, `"</ScRiPt"`},
		{"html comment", WidgetDocument{Body: "x", Script: `var s = "<!--";`}, `"<!--"`},
		{"dotted I", WidgetDocument{Body: "x", Script: "İ</script"}, `"</script"`},
	} {
		if _, err := tc.doc.HTML(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want %q", tc.name, err, tc.want)
		}
	}
	if _, err := (WidgetDocument{Body: "x", Script: `el.innerHTML = "<\/script>ok";`}).HTML(); err != nil {
		t.Errorf("escaped string failed: %v", err)
	}
}

func TestWidgetDocument_RefusesUnsafeClient(t *testing.T) {
	saved := widgetClientJSBytes
	t.Cleanup(func() { widgetClientJSBytes = saved })
	for _, bad := range []string{`var s = "</script>";`, `var s = "</SCRIPT";`, `var s = "<!--";`} {
		widgetClientJSBytes = []byte(bad)
		if _, err := (WidgetDocument{Body: "x"}).HTML(); err == nil || !strings.Contains(err.Error(), "widget client") {
			t.Errorf("client %q: err=%v", bad, err)
		}
	}
}

func TestWidgetDocument_EscapesDataFields(t *testing.T) {
	html, err := (WidgetDocument{
		Title: `</title></head><body><script>alert("title")</script>`, RootID: `app" onload="alert(1)`, Body: "<p>b</p>", Script: "var x = 1;",
	}).HTML()
	if err != nil {
		t.Fatal(err)
	}
	assertNoneIn(t, html, `<script>alert("title")</script>`, `id="app" onload=`, `onload="alert`)
	if !strings.Contains(html, "&lt;script&gt;alert(&#34;title&#34;)&lt;/script&gt;") && !strings.Contains(html, "&lt;script&gt;alert(&quot;title&quot;)&lt;/script&gt;") {
		t.Errorf("Title not escaped:\n%s", html)
	}
	if strings.Count(html, "<script") != 2 || len(scriptSrcRE.FindAllStringSubmatch(html, -1)) != 0 {
		t.Fatalf("script structure broken:\n%s", html)
	}
}

func TestWidgetDocument_RoundTrip(t *testing.T) {
	html, err := (WidgetDocument{
		Title: "Studio", Body: `<p id="status">idle</p>`, Script: `var app = window.__gofastrMcpApp; app.connect({ availableDisplayModes: ["inline"] });`,
	}).HTML()
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer()
	if err := s.RegisterApp(AppConfig{
		Name: "studio", Description: "Open the studio widget.", InputSchema: map[string]any{"type": "object"},
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			return fmt.Sprintf("studio:%v", args["q"]), nil
		},
		ResourceURI: "ui://demo/studio.html", HTML: html,
	}); err != nil {
		t.Fatal(err)
	}
	text := wireResult(t, readResourceReq(t, t.Context(), s, "ui://demo/studio.html"))["contents"].([]any)[0].(map[string]any)["text"].(string)
	assertAllIn(t, text, "<script>"+string(WidgetClientJS())+"</script>")
	if srcs := scriptSrcRE.FindAllStringSubmatch(text, -1); len(srcs) != 0 {
		t.Errorf("unexpected script src: %q", srcs)
	}
	if call := callTool(t, s, "studio", map[string]any{"q": "hello"}); call.Error != nil {
		t.Fatalf("tools/call: %v", call.Error)
	}
}

// --- WidgetClientJS source pins ---

func TestWidgetClientJS_PinMethodNames(t *testing.T) {
	code := jstest.NonCommentJS(string(widgetClientJSBytes))
	for _, m := range []string{
		"ui/initialize", "ui/notifications/initialized", "tools/call", "resources/read",
		"ui/open-link", "ui/request-display-mode", "ui/message", "ui/update-model-context",
		"ui/notifications/size-changed", "ui/notifications/tool-input", "ui/notifications/tool-input-partial",
		"ui/notifications/tool-result", "ui/notifications/tool-cancelled", "ui/notifications/host-context-changed",
		"ui/resource-teardown", "notifications/message",
	} {
		assertAllIn(t, code, `"`+m+`"`)
	}
}

func TestWidgetClientJS_HandshakeNotifiesAfterInitializeResult(t *testing.T) {
	code := jstest.NonCommentJS(string(widgetClientJSBytes))
	body := jsBody(code, "connect: function", "request: request")
	ii, ni := strings.Index(body, `"ui/initialize"`), strings.Index(body, `"ui/notifications/initialized"`)
	if body == "" || ii < 0 || ni < ii {
		t.Fatal("handshake ordering wrong in connect()")
	}
	assertAllIn(t, body, "appCapabilities: appCapabilities", "appInfo: initAppInfo(appInfo)", "protocolVersion: PROTOCOL_VERSION")
	assertAllIn(t, code, `const PROTOCOL_VERSION = "2026-01-26";`)
}

func TestWidgetClientJS_ValidatesMessageSource(t *testing.T) {
	code := jstest.NonCommentJS(string(widgetClientJSBytes))
	if !strings.Contains(code, "event.source === window.parent") && !strings.Contains(code, "window.parent === event.source") {
		t.Error("missing parent window source check")
	}
	assertAllIn(t, code, "if (!fromParent) return;", "msg.jsonrpc !== JSON_RPC_VERSION", "if (msg.id !== undefined) return;")
	assertNoneIn(t, code, "event.origin")
}

func TestWidgetClientJS_PostsWithWildcardTargetOrigin(t *testing.T) {
	assertAllIn(t, string(widgetClientJSBytes), `postMessage(msg, "*")`)
}

func TestWidgetClientJS_NoExternalURLs(t *testing.T) {
	for _, line := range jstest.ExternalURLCodeLines(string(widgetClientJSBytes)) {
		t.Errorf("external URL in executable code: %q", line)
	}
}

func TestWidgetClientJS_EnvelopeVersion(t *testing.T) {
	m := regexp.MustCompile(`JSON_RPC_VERSION = "(\d+\.\d+)"`).FindStringSubmatch(string(widgetClientJSBytes))
	if m == nil || m[1] != "2.0" {
		t.Fatalf("JSON_RPC_VERSION = %v, want 2.0", m)
	}
	assertAllIn(t, jstest.NonCommentJS(string(widgetClientJSBytes)), "jsonrpc: JSON_RPC_VERSION", "msg.jsonrpc !== JSON_RPC_VERSION")
}

func assertWidgetTeardownContract(t *testing.T, code string) {
	t.Helper()
	tn := jsBody(code, "function handleTeardown(", "function onWindowMessage(")
	if tn == "" {
		t.Fatal("handleTeardown() not found")
	}
	assertAllIn(t, tn, `"ui/resource-teardown"`, "Promise.resolve().then", "reply(msg.id, {}, null);", `reply(msg.id, null, { code: INTERNAL_ERROR,`)
	assertAllIn(t, code, "const INTERNAL_ERROR = -32603;", `"pagehide"`)
	if m := regexp.MustCompile(`reply\([^)]*code:\s*"`).FindString(code); m != "" {
		t.Errorf("reply posts string error code: %s", m)
	}
	tnLines := strings.Split(tn, "\n")
	for i, line := range tnLines {
		if strings.Contains(line, "rejectOutstanding(") && (i == 0 || !strings.Contains(tnLines[i-1], "reply(msg.id")) {
			t.Error("handleTeardown must reply before rejectOutstanding")
		}
	}
	om := jsBody(code, "function onWindowMessage(", "const p = pending[msg.id];")
	ti, di := strings.Index(om, `if (msg.method === "ui/resource-teardown" && msg.id !== undefined) {`), strings.Index(om, "if (msg.id !== undefined) return;")
	if om == "" || ti < 0 || di < ti || !strings.Contains(om[ti:], "handleTeardown(msg);") {
		t.Error("onWindowMessage teardown routing wrong")
	}
}

func TestWidgetClientJS_ChannelContract(t *testing.T) {
	code := jstest.NonCommentJS(string(widgetClientJSBytes))
	assertAllIn(t, code, "MAX_INFLIGHT = 64;", `"E_TIMEOUT"`, `"E_SATURATED"`, `"E_SEND"`, `"E_TEARDOWN"`,
		"Object.keys(pending).length >= MAX_INFLIGHT", `if (typeof h !== "function") return;`)
	if strings.Count(code, "pending = Object.create(null)") < 2 {
		t.Error("pending must use Object.create(null) at declaration and reset")
	}
	to := jsBody(code, "const timer = setTimeout(function () {", "}, timeoutMs);")
	assertAllIn(t, to, "delete pending[id]", `"E_TIMEOUT"`)
	catch := jsBody(code, "} catch (e) {", `reject({ code: "E_SEND"`)
	assertAllIn(t, catch, "clearTimeout(timer)", "delete pending[id]")
	assertWidgetTeardownContract(t, code)
}

func TestWidgetClientJS_ReturnsACopy(t *testing.T) {
	b := WidgetClientJS()
	orig := string(WidgetClientJS())
	if len(b) == 0 {
		t.Fatal("empty")
	}
	b[0] = 'X'
	if string(WidgetClientJS()) != orig {
		t.Error("WidgetClientJS did not return a copy")
	}
}

func TestWidgetClientJS_AppliesHostThemeToDocumentRoot(t *testing.T) {
	body := jsBody(jstest.NonCommentJS(string(widgetClientJSBytes)), "function applyHostTheme", "function applyHostContext")
	assertAllIn(t, body, `setAttribute("data-theme", theme)`, `root.style.colorScheme = theme`,
		`root.style.setProperty(name, value)`, `name.indexOf("--") === 0`, `"style[data-mcpapp-fonts]"`, `el.textContent = fonts`,
		`theme === "light" || theme === "dark"`)
}

func TestWidgetClientJS_HostThemeStateIsReplacedNotPiled(t *testing.T) {
	body := jsBody(jstest.NonCommentJS(string(widgetClientJSBytes)), "function applyHostTheme", "function applyHostContext")
	assertAllIn(t, body, `appliedThemeVars = seen`, `root.style.removeProperty(prev)`, `el.remove()`)
}

func TestWidgetClientJS_ConnectAppliesThemeBeforeInitialized(t *testing.T) {
	body := jsBody(jstest.NonCommentJS(string(widgetClientJSBytes)), "connect: function", "request: request")
	ai, ni := strings.Index(body, "applyHostContext(result.hostContext)"), strings.Index(body, `"ui/notifications/initialized"`)
	if body == "" || ai < 0 || ni < ai {
		t.Error("theme must apply before initialized notification")
	}
}

func TestWidgetClientJS_HostContextChangedAppliedInDispatch(t *testing.T) {
	body := jsBody(jstest.NonCommentJS(string(widgetClientJSBytes)), "function handleNotification", "function handleTeardown")
	ai, hi := strings.Index(body, "applyHostContext(params)"), strings.Index(body, "inboundHandlers[method]")
	if body == "" || ai < 0 || hi < ai || !strings.Contains(body, `"ui/notifications/host-context-changed"`) {
		t.Error("host-context-changed dispatch ordering wrong")
	}
}

func TestWidgetClientJS_HostContextReturnsACopy(t *testing.T) {
	body := jsBody(jstest.NonCommentJS(string(widgetClientJSBytes)), "hostContext: function", "applyHostContext: applyHostContext")
	assertAllIn(t, body, "const copy = {}")
	assertNoneIn(t, body, "return hostContextState")
}
