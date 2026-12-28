package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/jstest"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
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

// --- Shared gate & listing helpers ---

type ctxKey string

const principalKey ctxKey = "principal"

type errString string

func (e errString) Error() string { return string(e) }

type errPlainForTest string

func (e errPlainForTest) Error() string { return string(e) }

var gateOracleInputSchema = map[string]any{
	"type":                 "object",
	"properties":           map[string]any{"secret": map[string]any{"type": "string"}},
	"required":             []string{"secret"},
	"additionalProperties": false,
}

func authed(ctx context.Context) context.Context { return context.WithValue(ctx, principalKey, "u1") }

func requireUser(ctx context.Context) error {
	if ctx.Value(principalKey) == nil {
		return errors.New("authentication required")
	}
	return nil
}

func mustRegisterGated(t *testing.T, s *Server, name string, gate func(context.Context) error) {
	t.Helper()
	if err := s.RegisterTool(name, "d", map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { return "ok", nil }, WithToolGate(gate)); err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
}

func mustRegisterOpen(t *testing.T, s *Server, name string) {
	t.Helper()
	if err := s.RegisterTool(name, "d", map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { return "ok", nil }); err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
}

func listField[T any, R any](t *testing.T, s *Server, ctx context.Context, method string, items func(R) []T, field func(T) string) []string {
	t.Helper()
	resp := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: method})
	if resp.Error != nil {
		return nil
	}
	res, ok := resp.Result.(R)
	if !ok {
		t.Fatalf("%s result type %T", method, resp.Result)
	}
	all := items(res)
	out := make([]string, 0, len(all))
	for _, v := range all {
		out = append(out, field(v))
	}
	return out
}

func listToolNames(t *testing.T, s *Server, ctx context.Context) []string {
	t.Helper()
	return listField(t, s, ctx, "tools/list", func(r toolsListResult) []Tool { return r.Tools }, func(tool Tool) string { return tool.Name })
}

func listResourceURIs(t *testing.T, s *Server, ctx context.Context) []string {
	t.Helper()
	return listField(t, s, ctx, "resources/list", func(r resourcesListResult) []Resource { return r.Resources }, func(res Resource) string { return res.URI })
}

func contains(hay []string, needle string) bool { return slices.Contains(hay, needle) }

func rpcErrCall(t *testing.T, s *Server, method, params string) *RPCError {
	t.Helper()
	resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: method, Params: json.RawMessage(params)})
	if resp.Error == nil {
		t.Fatalf("%s %s: expected error, got %+v", method, params, resp.Result)
	}
	return resp.Error
}

func assertSameRPCError(t *testing.T, method, params string, gated, empty *Server) {
	t.Helper()
	got, want := rpcErrCall(t, gated, method, params), rpcErrCall(t, empty, method, params)
	if got.Code != want.Code || got.Message != want.Message {
		t.Errorf("SECURITY: [oracle] %s %s gated={%d %q} != unknown={%d %q}", method, params, got.Code, got.Message, want.Code, want.Message)
	}
}

func assertGateNonBlocking(t *testing.T, label string, startList func(), write func() error, entered <-chan struct{}, release chan struct{}, listDone <-chan struct{}) {
	t.Helper()
	go startList()
	<-entered
	regDone := make(chan error, 1)
	go func() { regDone <- write() }()
	select {
	case err := <-regDone:
		if err != nil {
			t.Fatalf("%s registration failed: %v", label, err)
		}
		close(release)
		<-listDone
	case <-time.After(750 * time.Millisecond):
		t.Errorf("SECURITY: [DoS] %s stalled registry behind gate", label)
		close(release)
		<-listDone
		if err := <-regDone; err != nil {
			t.Fatalf("late registration failed: %v", err)
		}
	}
}

// --- Existence oracle & ShowRefusal ---

func TestGatedItemAnswersAsUnknown(t *testing.T) {
	refuse := func(context.Context) error { return errString("upgrade your plan") }
	toolNoop := func(context.Context, map[string]any) (any, error) { return "ok", nil }
	resFn := func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "secret"}, nil }
	promptFn := func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, nil }
	toolParams := []string{
		`{"name":"secret_tool"}`, `{"name":"secret_tool","arguments":{}}`, `{"name":"secret_tool","arguments":{"secret":17}}`,
		`{"name":"secret_tool","arguments":{"secret":"valid","extra":true}}`, `{"name":"secret_tool","arguments":{"secret":"valid"}}`,
	}
	checkToolOracle := func(t *testing.T, setup func(*Server) error) {
		t.Helper()
		gated, empty := NewServer(), NewServer()
		if err := setup(gated); err != nil {
			t.Fatal(err)
		}
		for _, p := range toolParams {
			assertSameRPCError(t, "tools/call", p, gated, empty)
		}
	}
	t.Run("tools/call", func(t *testing.T) {
		checkToolOracle(t, func(s *Server) error {
			return s.RegisterTool("secret_tool", "", gateOracleInputSchema, toolNoop, WithToolGate(refuse))
		})
	})
	t.Run("Gated-wrapped", func(t *testing.T) {
		checkToolOracle(t, func(s *Server) error {
			return s.RegisterTool("secret_tool", "", gateOracleInputSchema, Gated(refuse, toolNoop))
		})
	})
	t.Run("panicking Gated", func(t *testing.T) {
		checkToolOracle(t, func(s *Server) error {
			return s.RegisterTool("secret_tool", "", gateOracleInputSchema, Gated(func(context.Context) error { panic("gate bug") }, toolNoop))
		})
	})
	t.Run("resources/read", func(t *testing.T) {
		gated, empty := NewServer(), NewServer()
		if err := gated.RegisterResource("app://secret.csv", "s", "text/csv", resFn, WithResourceGate(refuse)); err != nil {
			t.Fatal(err)
		}
		assertSameRPCError(t, "resources/read", `{"uri":"app://secret.csv"}`, gated, empty)
	})
	t.Run("panicking resource gate", func(t *testing.T) {
		gated, empty := NewServer(), NewServer()
		if err := gated.RegisterResource("app://secret.csv", "s", "text/csv", resFn, WithResourceGate(func(context.Context) error { panic("gate bug") })); err != nil {
			t.Fatal(err)
		}
		assertSameRPCError(t, "resources/read", `{"uri":"app://secret.csv"}`, gated, empty)
	})
	t.Run("prompts/get", func(t *testing.T) {
		gated, empty := NewServer(), NewServer()
		if err := gated.RegisterPrompt("secret_prompt", promptFn, WithPromptGate(refuse), WithPromptArguments(PromptArgument{Name: "secret", Required: true})); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{
			`{"name":"secret_prompt"}`, `{"name":"secret_prompt","arguments":{}}`, `{"name":"secret_prompt","arguments":{"secret":null}}`,
			`{"name":"secret_prompt","arguments":{"secret":17}}`, `{"name":"secret_prompt","arguments":{"secret":"valid"}}`,
		} {
			assertSameRPCError(t, "prompts/get", p, gated, empty)
		}
	})
}

func TestShowRefusalLetsTheMessageCross(t *testing.T) {
	const msg = "upgrade your plan for the invoicing tools"
	refuse := func(context.Context) error { return ShowRefusal(errString(msg)) }
	noop := func(context.Context, map[string]any) (any, error) { return "ok", nil }
	resFn := func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "secret"}, nil }
	promptFn := func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, nil }
	assertRefusal := func(t *testing.T, s *Server, method, params string, code int, want string) {
		t.Helper()
		if got := rpcErrCall(t, s, method, params); got.Code != code || got.Message != want {
			t.Errorf("%s: got {%d %q}, want {%d %q}", method, got.Code, got.Message, code, want)
		}
	}
	t.Run("tool gate", func(t *testing.T) {
		s := NewServer()
		mustOK(t, s.RegisterTool("plan_tool", "", nil, noop, WithToolGate(refuse)))
		assertRefusal(t, s, "tools/call", `{"name":"plan_tool"}`, ErrInvalidParams, msg)
	})
	t.Run("Gated handler", func(t *testing.T) {
		s := NewServer()
		mustOK(t, s.RegisterTool("plan_tool", "", gateOracleInputSchema, Gated(refuse, noop)))
		assertRefusal(t, s, "tools/call", `{"name":"plan_tool"}`, ErrInvalidParams, msg)
	})
	t.Run("resource gate", func(t *testing.T) {
		s := NewServer()
		mustOK(t, s.RegisterResource("app://plan.csv", "s", "text/csv", resFn, WithResourceGate(refuse)))
		assertRefusal(t, s, "resources/read", `{"uri":"app://plan.csv"}`, ErrInvalidParams, msg)
	})
	t.Run("prompt gate", func(t *testing.T) {
		s := NewServer()
		mustOK(t, s.RegisterPrompt("plan_prompt", promptFn, WithPromptGate(refuse)))
		assertRefusal(t, s, "prompts/get", `{"name":"plan_prompt"}`, ErrInvalidParams, msg)
	})
	t.Run("own RPC error code", func(t *testing.T) {
		s := NewServer()
		mustOK(t, s.RegisterTool("plan_tool", "", nil, noop, WithToolGate(func(context.Context) error { return ShowRefusal(&RPCError{Code: -32001, Message: "sign in first"}) })))
		assertRefusal(t, s, "tools/call", `{"name":"plan_tool"}`, -32001, "sign in first")
	})
}

// --- Gate RPC errors, Gated & Decorate ---

func TestGateRPCErrorKeepsCode(t *testing.T) {
	const code = -32001
	refuse := func(context.Context) error { return ShowRefusal(&RPCError{Code: code, Message: "sign in first"}) }
	noop := func(context.Context, map[string]any) (any, error) { return "ok", nil }
	check := func(t *testing.T, got *RPCError) {
		t.Helper()
		if got == nil || got.Code != code || got.Message != "sign in first" {
			t.Fatalf("got %+v, want {%d sign in first}", got, code)
		}
	}
	t.Run("tool gate", func(t *testing.T) {
		s := NewServer()
		mustOK(t, s.RegisterTool("t", "", nil, noop, WithToolGate(refuse)))
		check(t, rpcErrCall(t, s, "tools/call", `{"name":"t"}`))
	})
	t.Run("server gate", func(t *testing.T) {
		s := NewServer()
		s.SetGate(refuse)
		check(t, rpcErrCall(t, s, "tools/list", ""))
	})
	t.Run("CallToolFor", func(t *testing.T) {
		s := NewServer()
		mustOK(t, s.RegisterTool("t", "", nil, noop))
		s.SetGate(refuse)
		_, err := s.CallToolFor(context.Background(), "t", nil)
		rpcErr, _ := err.(*RPCError)
		check(t, rpcErr)
	})
	t.Run("Gated", func(t *testing.T) {
		s := NewServer()
		mustOK(t, s.RegisterTool("t", "", nil, Gated(refuse, noop)))
		check(t, rpcErrCall(t, s, "tools/call", `{"name":"t"}`))
	})
}

func TestGatePlainErrorIsInvalidParams(t *testing.T) {
	s := NewServer()
	s.SetGate(func(context.Context) error { return errString("authentication required") })
	if got := rpcErrCall(t, s, "tools/list", ""); got.Code != ErrInvalidParams || got.Message != "authentication required" {
		t.Fatalf("got %+v", got)
	}
}

func TestGatedBlocksWhenGateRefuses(t *testing.T) {
	ran := false
	h := func(context.Context, map[string]any) (any, error) { ran = true; return "secret", nil }
	if _, err := Gated(func(context.Context) error { return errors.New("auth: sign in required") }, h)(context.Background(), nil); !errors.Is(err, errGatedHidden) || ran {
		t.Fatalf("unmarked refusal: err=%v ran=%v", err, ran)
	}
	var rpcErr *RPCError
	if _, err := Gated(func(context.Context) error { return ShowRefusal(errors.New("auth: sign in required")) }, h)(context.Background(), nil); !errors.As(err, &rpcErr) || rpcErr.Message != "auth: sign in required" || ran {
		t.Fatalf("marked refusal: err=%v ran=%v", err, ran)
	}
}

func TestGatedRunsHandlerWhenGateAllows(t *testing.T) {
	out, err := Gated(func(context.Context) error { return nil }, func(context.Context, map[string]any) (any, error) { return 42, nil })(context.Background(), nil)
	if err != nil || out != 42 {
		t.Fatalf("got %v %v", out, err)
	}
}

func TestGatedNilGatePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("nil gate must panic")
		}
	}()
	Gated(nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
}

func TestDecorateKeepsGatesFirst(t *testing.T) {
	var calls []string
	allow := func(name string) func(context.Context) error {
		return func(context.Context) error { calls = append(calls, name); return nil }
	}
	refuse := func(context.Context) error { calls = append(calls, "refuse"); return errors.New("private") }
	handler := func(context.Context, map[string]any) (any, error) { calls = append(calls, "handler"); return "ok", nil }
	decorate := func(inner ToolHandler) ToolHandler {
		return func(ctx context.Context, params map[string]any) (any, error) {
			calls = append(calls, "decoration")
			return inner(ctx, params)
		}
	}
	s := NewServer()
	mustOK(t, s.RegisterTool("allowed", "", gateOracleInputSchema, Decorate(Gated(allow("outer"), Gated(allow("inner"), handler)), decorate)))
	refused := Decorate(Gated(refuse, handler), decorate)
	mustOK(t, s.RegisterTool("refused", "", gateOracleInputSchema, refused))

	calls = nil
	if got, err := s.CallTool(context.Background(), "allowed", map[string]any{"secret": "valid"}); err != nil || got != "ok" || !reflect.DeepEqual(calls, []string{"outer", "inner", "decoration", "handler"}) {
		t.Fatalf("allowed = %v %v %v", got, err, calls)
	}
	calls = nil
	var rpc *RPCError
	if _, err := s.CallTool(context.Background(), "allowed", map[string]any{}); !errors.As(err, &rpc) || rpc.Code != ErrInvalidParams || !reflect.DeepEqual(calls, []string{"outer", "inner"}) {
		t.Fatalf("invalid allowed = %v %v", err, calls)
	}
	for _, args := range []map[string]any{{"secret": "valid"}, {}, {"secret": 42}, {"secret": "valid", "extra": true}} {
		calls = nil
		if _, err := s.CallTool(context.Background(), "refused", args); !errors.As(err, &rpc) || rpc.Code != ErrInvalidParams || rpc.Message != `tool "refused" not found` || !reflect.DeepEqual(calls, []string{"refuse"}) {
			t.Fatalf("refused %v = %v %v", args, err, calls)
		}
	}
	calls = nil
	if _, err := refused(context.Background(), nil); !errors.Is(err, errGatedHidden) || !reflect.DeepEqual(calls, []string{"refuse"}) {
		t.Fatalf("direct = %v %v", err, calls)
	}
}

func checkGatedServerOrder(t *testing.T, s *Server, wrapped, denied ToolHandler, itemGate func(context.Context) error, calls *[]string) {
	t.Helper()
	mustOK(t, s.RegisterTool("allowed", "", gateOracleInputSchema, wrapped, WithToolGate(itemGate)))
	mustOK(t, s.RegisterTool("denied", "", gateOracleInputSchema, denied))
	*calls = nil
	var rpc *RPCError
	if _, err := s.CallTool(context.Background(), "allowed", map[string]any{}); !errors.As(err, &rpc) || rpc.Code != ErrInvalidParams || !reflect.DeepEqual(*calls, []string{"item", "outer", "inner"}) {
		t.Fatalf("invalid = %v %v", err, *calls)
	}
	*calls = nil
	if got, err := s.CallTool(context.Background(), "allowed", map[string]any{"secret": "valid"}); err != nil || got != "ok" || !reflect.DeepEqual(*calls, []string{"item", "outer", "inner", "handler"}) {
		t.Fatalf("valid = %v %v %v", got, err, *calls)
	}
	*calls = nil
	if _, err := s.CallTool(context.Background(), "denied", map[string]any{"secret": "valid"}); !errors.As(err, &rpc) || rpc.Message != `tool "denied" not found` || len(*calls) != 0 {
		t.Fatalf("denied = %v %v", err, *calls)
	}
	for _, tool := range s.ListTools() {
		if tool.Name == "denied" {
			if _, err := tool.Handler(context.Background(), nil); !errors.Is(err, errGatedHidden) {
				t.Fatalf("listed handler lost gate: %v", err)
			}
		}
	}
}

func TestGatedValidationOrderAndIdentity(t *testing.T) {
	var calls []string
	gate := func(name string) func(context.Context) error {
		return func(context.Context) error { calls = append(calls, name); return nil }
	}
	handler := func(context.Context, map[string]any) (any, error) { calls = append(calls, "handler"); return "ok", nil }
	wrapped := Gated(gate("outer"), Gated(gate("inner"), handler))
	denied := Gated(func(context.Context) error { return errors.New("private") }, handler)
	runtime.GC()
	for _, s := range []*Server{NewServer(), NewServer()} {
		checkGatedServerOrder(t, s, wrapped, denied, gate("item"), &calls)
	}
}

func TestGatedToolOptionReplacement(t *testing.T) {
	s := NewServer()
	rep := Gated(func(context.Context) error { return errors.New("hidden") }, func(context.Context, map[string]any) (any, error) { t.Fatal("refused handler ran"); return nil, nil })
	mustOK(t, s.RegisterTool("replaced", "", gateOracleInputSchema, func(context.Context, map[string]any) (any, error) { t.Fatal("original handler ran"); return nil, nil }, func(tool *Tool) { tool.Handler = rep }))
	var rpc *RPCError
	if _, err := s.CallTool(context.Background(), "replaced", map[string]any{"secret": "valid"}); !errors.As(err, &rpc) || rpc.Code != ErrInvalidParams || rpc.Message != `tool "replaced" not found` {
		t.Fatalf("got %v", err)
	}
}

// --- Listing disclosure, server gate, paging & lock non-blocking ---

func TestGatedToolIsHiddenFromUnauthenticatedList(t *testing.T) {
	s := NewServer()
	mustRegisterGated(t, s, "secret_tool", requireUser)
	mustRegisterOpen(t, s, "public_tool")
	names := listToolNames(t, s, context.Background())
	if contains(names, "secret_tool") || !contains(names, "public_tool") {
		t.Errorf("names = %v", names)
	}
}

func TestGatedToolIsVisibleToAuthenticatedList(t *testing.T) {
	s := NewServer()
	mustRegisterGated(t, s, "secret_tool", requireUser)
	if names := listToolNames(t, s, authed(context.Background())); !contains(names, "secret_tool") {
		t.Errorf("names = %v", names)
	}
}

func TestGatedToolRefusesUnauthenticatedCall(t *testing.T) {
	s := NewServer()
	mustRegisterGated(t, s, "secret_tool", requireUser)
	rpcErrCall(t, s, "tools/call", `{"name":"secret_tool","arguments":{}}`)
}

func TestServerGateClosesListAndCall(t *testing.T) {
	s := NewServer()
	mustRegisterOpen(t, s, "public_tool")
	s.SetGate(requireUser)
	if names := listToolNames(t, s, context.Background()); len(names) != 0 {
		t.Errorf("tools/list leaked %v", names)
	}
	rpcErrCall(t, s, "tools/call", `{"name":"public_tool","arguments":{}}`)
	rpcErrCall(t, s, "resources/list", "")
	if names := listToolNames(t, s, authed(context.Background())); !contains(names, "public_tool") {
		t.Errorf("authed list = %v", names)
	}
}

func TestInitializeAndPingStayOpenUnderServerGate(t *testing.T) {
	s := NewServer()
	s.SetGate(requireUser)
	for _, m := range []string{"initialize", "ping"} {
		if resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: m}); resp.Error != nil {
			t.Errorf("%s refused: %v", m, resp.Error)
		}
	}
	blob, _ := json.Marshal(s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "initialize"}).Result)
	assertNoneIn(t, string(blob), "inputSchema")
}

func TestGatedPromptHiddenFromList(t *testing.T) {
	s := NewServer()
	mustRegisterGated(t, s, "secret_tool", requireUser)
	mustRegisterPrompt(t, s, "secret_prompt", noopPrompt, WithPromptDescription("Companion"), WithPromptGate(requireUser))
	mustRegisterPrompt(t, s, "public_prompt", noopPrompt)
	names := listPromptNames(t, s, context.Background())
	if contains(names, "secret_prompt") || !contains(names, "public_prompt") {
		t.Errorf("anon prompts = %v", names)
	}
	if !contains(listPromptNames(t, s, authed(context.Background())), "secret_prompt") {
		t.Error("authed prompt hidden")
	}
}

func TestServerGateClosesPromptsSurface(t *testing.T) {
	s := NewServer()
	mustRegisterPrompt(t, s, "public_prompt", noopPrompt)
	s.SetGate(requireUser)
	rpcErrCall(t, s, "prompts/list", "")
	rpcErrCall(t, s, "prompts/get", `{"name":"public_prompt"}`)
	if !contains(listPromptNames(t, s, authed(context.Background())), "public_prompt") {
		t.Error("authed prompt refused")
	}
}

func TestServerGateClosesTemplatesSurface(t *testing.T) {
	s := NewServer()
	mustRegisterTemplate(t, s, "ui://pub/{id}", "pub")
	s.SetGate(requireUser)
	rpcErrCall(t, s, "resources/templates/list", "")
	if !contains(listTemplateURIs(t, s, authed(context.Background())), "ui://pub/{id}") {
		t.Error("authed template refused")
	}
}

func TestGatedTemplateHiddenFromList(t *testing.T) {
	s := NewServer()
	mustRegisterTemplate(t, s, "ui://secret/{id}", "secret", WithResourceTemplateGate(requireUser))
	mustRegisterTemplate(t, s, "ui://pub/{id}", "pub")
	uris := listTemplateURIs(t, s, context.Background())
	if contains(uris, "ui://secret/{id}") || !contains(uris, "ui://pub/{id}") {
		t.Errorf("anon templates = %v", uris)
	}
	if !contains(listTemplateURIs(t, s, authed(context.Background())), "ui://secret/{id}") {
		t.Error("authed template hidden")
	}
}

func TestGatedResourceHiddenFromList(t *testing.T) {
	s := NewServer()
	_ = staticResource(s, "ui://secret", "Secret", "text/markdown", "secret", WithResourceGate(requireUser))
	_ = staticResource(s, "ui://pub", "Pub", "text/markdown", "public")
	uris := listResourceURIs(t, s, context.Background())
	if contains(uris, "ui://secret") || !contains(uris, "ui://pub") {
		t.Errorf("anon resources = %v", uris)
	}
	if !contains(listResourceURIs(t, s, authed(context.Background())), "ui://secret") {
		t.Error("authed resource hidden")
	}
}

func assertPagedVisibility(t *testing.T, s *Server, method, key, field string, public, hidden []string) {
	t.Helper()
	pages := walkList(t, s, context.Background(), method)
	var got []string
	for i, p := range pages {
		names := pageFieldNames(p, key, field)
		got = append(got, names...)
		for _, h := range hidden {
			if contains(names, h) {
				t.Errorf("%s page %d exposed hidden %q", method, i+1, h)
			}
		}
		if i < len(pages)-1 && len(names) != s.pageListSize() {
			t.Errorf("%s page %d short (%d != %d)", method, i+1, len(names), s.pageListSize())
		}
	}
	if wantPages := (len(public) + s.pageListSize() - 1) / s.pageListSize(); len(pages) != wantPages {
		t.Errorf("%s pages = %d, want %d", method, len(pages), wantPages)
	}
	slices.Sort(got)
	if !slices.Equal(got, public) {
		t.Errorf("%s walked = %v, want %v", method, got, public)
	}
}

func TestPagingNeverRevealsGatedItems(t *testing.T) {
	s := NewServer()
	s.listPageSize = 2
	var pubT, pubP, pubTpl, pubR, hidT, hidP, hidTpl, hidR []string
	for i := range 7 {
		name := fmt.Sprintf("p%d", i)
		if i%2 == 1 {
			mustRegisterGated(t, s, name, requireUser)
			mustRegisterPrompt(t, s, name, noopPrompt, WithPromptGate(requireUser))
			mustRegisterTemplate(t, s, "ui://"+name+"/{id}", name, WithResourceTemplateGate(requireUser))
			_ = staticResource(s, "ui://"+name, name, "text/markdown", "secret", WithResourceGate(requireUser))
			hidT, hidP, hidTpl, hidR = append(hidT, name), append(hidP, name), append(hidTpl, "ui://"+name+"/{id}"), append(hidR, "ui://"+name)
		} else {
			mustRegisterOpen(t, s, name)
			mustRegisterPrompt(t, s, name, noopPrompt)
			mustRegisterTemplate(t, s, "ui://"+name+"/{id}", name)
			_ = staticResource(s, "ui://"+name, name, "text/markdown", "public")
			pubT, pubP, pubTpl, pubR = append(pubT, name), append(pubP, name), append(pubTpl, "ui://"+name+"/{id}"), append(pubR, "ui://"+name)
		}
	}
	assertPagedVisibility(t, s, "tools/list", "tools", "name", pubT, hidT)
	assertPagedVisibility(t, s, "prompts/list", "prompts", "name", pubP, hidP)
	assertPagedVisibility(t, s, "resources/templates/list", "resourceTemplates", "uriTemplate", pubTpl, hidTpl)
	assertPagedVisibility(t, s, "resources/list", "resources", "uri", pubR, hidR)
}

func TestListingGateNeverBlocksRegistry(t *testing.T) {
	surfaces := []struct {
		name, method string
		gated        func(*Server, func(context.Context) error)
		writer       func(*Server) error
	}{
		{"tools/list", "tools/list", func(s *Server, g func(context.Context) error) { mustRegisterGated(t, s, "gated", g) },
			func(s *Server) error {
				return s.RegisterTool("writer", "d", nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
			}},
		{"prompts/list", "prompts/list", func(s *Server, g func(context.Context) error) {
			mustRegisterPrompt(t, s, "gated", noopPrompt, WithPromptGate(g))
		},
			func(s *Server) error { return s.RegisterPrompt("writer", noopPrompt) }},
		{"resources/templates/list", "resources/templates/list", func(s *Server, g func(context.Context) error) {
			mustRegisterTemplate(t, s, "ui://gated/{id}", "gated", WithResourceTemplateGate(g))
		},
			func(s *Server) error {
				return s.RegisterResourceTemplate("ui://writer/{id}", "writer", "text/markdown")
			}},
		{"resources/list", "resources/list", func(s *Server, g func(context.Context) error) {
			_ = staticResource(s, "ui://gated", "gated", "text/markdown", "x", WithResourceGate(g))
		},
			func(s *Server) error { return staticResource(s, "ui://writer", "writer", "text/markdown", "y") }},
	}
	for _, sf := range surfaces {
		t.Run(sf.name, func(t *testing.T) {
			s := NewServer()
			entered, release, listDone := make(chan struct{}, 1), make(chan struct{}), make(chan struct{}, 1)
			sf.gated(s, func(context.Context) error { entered <- struct{}{}; <-release; return nil })
			assertGateNonBlocking(t, sf.method,
				func() {
					_ = s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: sf.method})
					listDone <- struct{}{}
				},
				func() error { return sf.writer(s) }, entered, release, listDone)
		})
	}
	t.Run("panicking gate does not wedge", func(t *testing.T) {
		s := NewServer()
		mustRegisterGated(t, s, "gated", func(context.Context) error { panic("gate boom") })
		func() {
			defer func() { _ = recover() }()
			_ = s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
		}()
		regDone := make(chan error, 1)
		go func() {
			regDone <- s.RegisterTool("after", "d", nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
		}()
		select {
		case err := <-regDone:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(750 * time.Millisecond):
			t.Error("registry wedged after gate panic")
		}
	})
}

func TestCallGateNeverBlocksRegistry(t *testing.T) {
	for _, sf := range []struct {
		name string
		list func(*Server)
	}{
		{"listTools", func(s *Server) { _, _ = s.ListToolsFor(context.Background()) }},
		{"listToolsUnfiltered", func(s *Server) { _ = s.ListTools() }},
	} {
		t.Run(sf.name, func(t *testing.T) {
			s := NewServer()
			mustRegisterOpen(t, s, "open")
			entered, release, listDone := make(chan struct{}, 1), make(chan struct{}), make(chan struct{}, 1)
			s.SetCallGate(func(string) error { entered <- struct{}{}; <-release; return nil })
			assertGateNonBlocking(t, sf.name,
				func() { sf.list(s); listDone <- struct{}{} },
				func() error {
					return s.RegisterTool("writer", "d", nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
				},
				entered, release, listDone)
		})
	}
}

func TestServerGateClosesResourcesSurface(t *testing.T) {
	s := NewServer()
	_ = staticResource(s, "ui://pub", "Pub", "text/html", "x")
	s.SetGate(requireUser)
	for method, params := range map[string]string{
		"resources/list": "", "resources/read": `{"uri":"ui://pub"}`,
		"resources/subscribe": `{"uri":"ui://pub"}`, "resources/unsubscribe": `{"uri":"ui://pub"}`,
	} {
		rpcErrCall(t, s, method, params)
	}
}

func TestGateRevokedMidStreamStopsDelivery(t *testing.T) {
	var revoked atomic.Bool
	s := NewServer()
	s.SetGate(func(ctx context.Context) error {
		if revoked.Load() {
			return errors.New("revoked mid-stream")
		}
		return requireUser(ctx)
	})
	ts := newNotificationServer(t, s)
	events := openStream(t, ts, true)

	s.NotifyToolsListChanged()
	if ev := awaitSSE(t, events, "before revocation"); ev.event != "message" {
		t.Fatalf("event = %q", ev.event)
	}
	revoked.Store(true)
	s.NotifyToolsListChanged()
	expectNoSSE(t, events, "after revocation")

	revoked.Store(false)
	var allowUpdates atomic.Bool
	mustOK(t, s.RegisterResource("secret://flip", "Flip", "text/csv",
		func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "x"}, nil },
		WithResourceGate(func(context.Context) error {
			if !allowUpdates.Load() {
				return errors.New("updates denied")
			}
			return nil
		})))
	expectNoSSE(t, events, "gated RegisterResource")
	postMCP(t, ts, true, `{"jsonrpc":"2.0","id":2,"method":"resources/subscribe","params":{"uri":"secret://flip"}}`)
	s.NotifyResourceUpdated("secret://flip")
	expectNoSSE(t, events, "updated while denied")
	allowUpdates.Store(true)
	s.NotifyResourceUpdated("secret://flip")
	if method, uri := decodeNotification(t, awaitSSE(t, events, "updated after allow")); method != "notifications/resources/updated" || uri != "secret://flip" {
		t.Fatalf("got %s %q", method, uri)
	}
}

func TestHintsAndMetaNeverBypassGates(t *testing.T) {
	var calls atomic.Int32
	s := NewServer()
	mustOK(t, s.RegisterTool("ro_secret", "Read-only secret", map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { calls.Add(1); return "secret", nil },
		WithToolGate(requireUser),
		WithAnnotations(Annotations{ReadOnlyHint: Bool(true), DestructiveHint: Bool(false), IdempotentHint: Bool(true), OpenWorldHint: Bool(false)}),
		WithToolMeta(map[string]any{"audience": []string{"public"}})))
	for _, p := range []string{
		`{"name":"ro_secret","_meta":{"openai/subject":"admin","role":"admin","audience":"public"}}`,
		`{"name":"ro_secret","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","openai/subject":"admin"}}`,
	} {
		rpcErrCall(t, s, "tools/call", p)
	}
	if contains(listToolNames(t, s, context.Background()), "ro_secret") || calls.Load() != 0 {
		t.Fatalf("bypassed gate: calls=%d", calls.Load())
	}
	if resp := s.HandleRequest(authed(context.Background()), Request{JSONRPC: "2.0", ID: 2, Method: "tools/call", Params: json.RawMessage(`{"name":"ro_secret"}`)}); resp.Error != nil || calls.Load() != 1 {
		t.Fatalf("authed control failed: err=%v calls=%d", resp.Error, calls.Load())
	}
}

func TestGatedHandlerHiddenFromListAndNotifications(t *testing.T) {
	s := NewServer()
	ts := newNotificationServer(t, s)
	anonStream := openStream(t, ts, false)
	authedStream := openStream(t, ts, true)

	err := s.RegisterTool("handler_gated", "Gated via mcp.Gated", map[string]any{"type": "object"},
		Gated(requireUser, func(context.Context, map[string]any) (any, error) { return "secret", nil }),
	)
	if err != nil {
		t.Fatal(err)
	}

	expectNoSSE(t, anonStream, "list_changed for mcp.Gated tool on anonymous stream")
	method, _ := decodeNotification(t, awaitSSE(t, authedStream, "list_changed for mcp.Gated tool on authed stream"))
	if method != "notifications/tools/list_changed" {
		t.Fatalf("notification method = %q, want notifications/tools/list_changed", method)
	}

	if names := listToolNames(t, s, context.Background()); contains(names, "handler_gated") {
		t.Errorf("SECURITY: [disclosure] tools/list exposed mcp.Gated tool to anonymous caller: %v", names)
	}
	if tools, err := s.ListToolsFor(context.Background()); err != nil || len(tools) != 0 {
		t.Errorf("SECURITY: [disclosure] ListToolsFor exposed mcp.Gated tool to anonymous caller: tools=%v err=%v", tools, err)
	}
	if names := listToolNames(t, s, authed(context.Background())); !contains(names, "handler_gated") {
		t.Errorf("tools/list hid mcp.Gated tool from authenticated caller: %v", names)
	}
	if tools, err := s.ListToolsFor(authed(context.Background())); err != nil || len(tools) != 1 || tools[0].Name != "handler_gated" {
		t.Errorf("ListToolsFor hid mcp.Gated tool from authenticated caller: tools=%v err=%v", tools, err)
	}
}

func TestLayeredToolGateAndGatedHandlerCompose(t *testing.T) {
	const roleKey ctxKey = "role"
	requireAdmin := func(ctx context.Context) error {
		if ctx.Value(roleKey) != "admin" {
			return errors.New("admin required")
		}
		return nil
	}
	withAdmin := func(ctx context.Context) context.Context {
		return context.WithValue(ctx, roleKey, "admin")
	}

	s := NewServer()
	ts := newNotificationServer(t, s)
	authedNonAdmin := openStream(t, ts, true)

	err := s.RegisterTool("layered_secret", "Layered gates", map[string]any{"type": "object"},
		Gated(requireAdmin, func(context.Context, map[string]any) (any, error) { return "ok", nil }),
		WithToolGate(requireUser),
	)
	if err != nil {
		t.Fatal(err)
	}

	expectNoSSE(t, authedNonAdmin, "list_changed for layered tool when Gated denies")
	userOnly := authed(context.Background())
	if names := listToolNames(t, s, userOnly); contains(names, "layered_secret") {
		t.Errorf("SECURITY: [disclosure] tools/list bypassed Gated layer behind WithToolGate: %v", names)
	}
	if tools, err := s.ListToolsFor(userOnly); err != nil || len(tools) != 0 {
		t.Errorf("SECURITY: [disclosure] ListToolsFor bypassed Gated layer: tools=%v err=%v", tools, err)
	}

	adminOnly := withAdmin(context.Background())
	if names := listToolNames(t, s, adminOnly); contains(names, "layered_secret") {
		t.Errorf("SECURITY: [disclosure] tools/list bypassed WithToolGate layer: %v", names)
	}

	both := withAdmin(userOnly)
	if names := listToolNames(t, s, both); !contains(names, "layered_secret") {
		t.Errorf("tools/list hid layered tool when both gates allow: %v", names)
	}
	if tools, err := s.ListToolsFor(both); err != nil || len(tools) != 1 || tools[0].Name != "layered_secret" {
		t.Errorf("ListToolsFor hid layered tool when both gates allow: tools=%v err=%v", tools, err)
	}
}

// --- Panic containment, scrub, logging & callback error parity ---

func redGateScrubCheck(t *testing.T, got string) {
	t.Helper()
	assertNoneIn(t, got, "\x1b", "\u202e", "\u009b")
	assertAllIn(t, got, "boom", "pwned")
}

func TestCallGatePanicRedScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	s := NewServer()
	mustOK(t, s.RegisterTool("ping", "probe", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil }))
	s.SetCallGate(func(string) error { panic("boom \x1b]0;pwned \u202e and \u009bCSI") })
	if _, err := s.CallTool(context.Background(), "ping", nil); err == nil {
		t.Fatal("panicking call gate allowed call")
	}
	redGateScrubCheck(t, sink.Get("panic"))
}

func TestServerGatePanicRedScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	s := NewServer()
	s.SetGate(func(context.Context) error { panic("boom \x1b]0;pwned \u202e and \u009bCSI") })
	_ = s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	redGateScrubCheck(t, sink.Get("panic"))
}

func TestPanickingGateFailsClosedEverywhere(t *testing.T) {
	t.Run("tools/call", func(t *testing.T) {
		s := NewServer()
		mustRegisterGated(t, s, "t", func(context.Context) error { panic("gate boom") })
		defer func() {
			if recover() != nil {
				t.Error("panicking tool gate escaped")
			}
		}()
		_ = s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: json.RawMessage(`{"name":"t"}`)})
	})
	t.Run("resources/read", func(t *testing.T) {
		s := NewServer()
		ran := false
		mustOK(t, s.RegisterResource("gate://x", "X", "text/plain", func(context.Context) (ResourceContents, error) {
			ran = true
			return ResourceContents{Text: "secret"}, nil
		},
			WithResourceGate(func(context.Context) error { panic("gate boom") })))
		if got := rpcErrCall(t, s, "resources/read", `{"uri":"gate://x"}`); got.Code != ErrResourceNotFound || got.Message != `resource "gate://x" not found` || ran {
			t.Fatalf("got %+v ran=%v", got, ran)
		}
	})
	t.Run("notification delivery", func(t *testing.T) {
		s := NewServer()
		s.SetGate(func(context.Context) error { panic("gate boom") })
		sub, _ := s.addSSESubscriber(context.Background(), "test")
		defer s.removeSSESubscriber(sub)
		if s.subscriberMayReceive(sub.ctx, sseNotification{method: "notifications/tools/list_changed"}) {
			t.Error("panicking gate admitted notification")
		}
	})
}

func TestToolGatePanicBecomesInternalError(t *testing.T) {
	const panicSecret = "super-secret-gate-detail"
	s := NewServer()
	ran := false
	mustOK(t, s.RegisterTool("t", "d", nil, func(context.Context, map[string]any) (any, error) { ran = true; return "ok", nil },
		WithToolGate(func(context.Context) error { panic(panicSecret) })))
	got := rpcErrCall(t, s, "tools/call", `{"name":"t"}`)
	if got.Code != ErrInvalidParams || strings.Contains(got.Message, panicSecret) || ran {
		t.Fatalf("got %+v ran=%v", got, ran)
	}
}

func TestPanickingGatesAreLoggedNotSwallowed(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	if err := runCallGate(func(string) error { panic("call gate boom") }, "kiln_probe"); err == nil || err.Error() != "internal tool error" {
		t.Fatalf("runCallGate err = %v", err)
	}
	assertAllIn(t, buf.String(), "call gate boom", "kiln_probe", `operation="call gate"`)

	buf.Reset()
	s := NewServer()
	s.SetGate(func(context.Context) error { panic("server gate boom") })
	if err := s.checkServerGate(context.Background()); err == nil || err.Error() != "internal tool error" {
		t.Fatalf("checkServerGate err = %v", err)
	}
	assertAllIn(t, buf.String(), "server gate boom", `operation="server gate"`)
}

func checkCallbackPanicLogged(t *testing.T, check func() error) {
	t.Helper()
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	if err := check(); err == nil || strings.Contains(err.Error(), "forged") {
		t.Fatalf("err = %v", err)
	}
	if pt := sink.Get("panic"); !strings.Contains(pt, "boom") || strings.ContainsAny(pt, "\n\x1b\u202e") {
		t.Errorf("bad panic diagnostic: %q", pt)
	}
	if sink.Get("operation") == "" || !strings.Contains(sink.Get("stack"), "runtime/debug.Stack") {
		t.Errorf("missing operation/stack: %#v", sink.Attrs())
	}
}

func TestCallbackPanicsAreLogged(t *testing.T) {
	const attack = "boom\nforged\x1b\u202e"
	ctx := context.Background()
	s := NewServer()
	gate := func(context.Context) error { panic(attack) }
	checks := map[string]func() error{
		"tool": func() error {
			_, err := s.invokeHandler(ctx, Tool{Name: "t", Handler: func(context.Context, map[string]any) (any, error) { panic(attack) }}, nil)
			return err
		},
		"tool gate": func() error { return s.checkToolGate(ctx, Tool{Name: "t", Gate: gate}) },
		"prompt": func() error {
			_, err := s.getPromptMessages(ctx, Prompt{Name: "p", handler: func(context.Context, map[string]string) ([]PromptMessage, error) { panic(attack) }}, nil)
			return err
		},
		"prompt gate": func() error { return s.checkPromptGate(ctx, Prompt{Name: "p", gate: gate}) },
		"resource": func() error {
			_, err := s.readResourceContents(ctx, Resource{URI: "p://r", contents: func(context.Context) (ResourceContents, error) { panic(attack) }})
			return err
		},
		"resource gate": func() error { _, err := s.readResourceContents(ctx, Resource{URI: "p://r", gate: gate}); return err },
		"call gate":     func() error { return runCallGate(func(string) error { panic(attack) }, "t") },
		"notification gate": func() error {
			if gateAllows(gate, ctx) {
				return nil
			}
			return fmt.Errorf("refused")
		},
		"server gate": func() error { s.SetGate(gate); return s.checkServerGate(ctx) },
	}
	for name, check := range checks {
		t.Run(name, func(t *testing.T) { checkCallbackPanicLogged(t, check) })
	}
	t.Run("listing gate", func(t *testing.T) {
		sink := &scrubtest.Sink{}
		scrubtest.InstallDefault(t, sink)
		if !gateRefused(gate, ctx) || !strings.Contains(sink.Get("panic"), "boom") || sink.Get("stack") == "" {
			t.Fatalf("listing gate panic diagnostic missing: %#v", sink.Attrs())
		}
	})
}

func TestNilGateOptionsPanic(t *testing.T) {
	for name, fn := range map[string]func(){
		"WithToolGate":             func() { WithToolGate(nil) },
		"WithResourceGate":         func() { WithResourceGate(nil) },
		"WithResourceTemplateGate": func() { WithResourceTemplateGate(nil) },
		"WithPromptGate":           func() { WithPromptGate(nil) },
		"Gated":                    func() { Gated(nil, func(context.Context, map[string]any) (any, error) { return nil, nil }) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("nil gate accepted")
				}
			}()
			fn()
		})
	}
}

func assertCallbackErrorShape(t *testing.T, s *Server, wantCode int, wantMsg string, wantHTTP any) {
	t.Helper()
	for method, params := range map[string]string{"tools/call": `{"name":"x"}`, "prompts/get": `{"name":"x"}`, "resources/read": `{"uri":"r://x"}`} {
		got := rpcErrCall(t, s, method, params)
		if got.Code != wantCode {
			t.Fatalf("%s: got %+v, want code %d", method, got, wantCode)
		}
		if wantMsg != "" && got.Message != wantMsg {
			t.Errorf("%s: message %q != %q", method, got.Message, wantMsg)
		}
		if wantMsg == "" && (got.Data != nil || len(got.Message) > len("internal resource error")) {
			t.Errorf("%s: internal error leaked detail: %+v", method, got)
		}
		if wantHTTP != nil {
			b, _ := json.Marshal(got.Data)
			var data map[string]any
			_ = json.Unmarshal(b, &data)
			if data["code"] != wantHTTP {
				t.Errorf("%s: data.code = %v, want %v", method, data["code"], wantHTTP)
			}
		}
	}
}

func TestCallbackErrorAnswersAlikeOnEveryMethod(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      func() error
		code     int
		message  string
		httpCode any
	}{
		{"rpc", func() error { return &RPCError{Code: -32001, Message: "plan limit"} }, -32001, "plan limit", nil},
		{"wrapped_rpc", func() error {
			return fmt.Errorf("lookup: %w", &RPCError{Code: ErrInvalidParams, Message: "unknown version"})
		}, ErrInvalidParams, "unknown version", nil},
		{"typed_4xx", func() error { return &handler.Error{Code: 404, Message: "no such invoice"} }, ErrInvalidParams, "no such invoice", float64(404)},
		{"typed_5xx", func() error { return &handler.Error{Code: 500, Message: "dsn=secret"} }, ErrInternalError, "", nil},
		{"plain", func() error { return fmt.Errorf("open /etc/app.db: denied") }, ErrInternalError, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer()
			mustOK(t, s.RegisterTool("x", "", nil, func(context.Context, map[string]any) (any, error) { return nil, tc.err() }))
			mustOK(t, s.RegisterPrompt("x", func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, tc.err() }))
			mustOK(t, s.RegisterResource("r://x", "x", "text/plain", func(context.Context) (ResourceContents, error) { return ResourceContents{}, tc.err() }))
			assertCallbackErrorShape(t, s, tc.code, tc.message, tc.httpCode)
		})
	}
}

func TestPlainHandlerErrorNotEchoed(t *testing.T) {
	const secret = "open /srv/app/prod.yaml: permission denied (driver: pq: password authentication failed for user \"app\")"
	s := NewServer()
	mustOK(t, s.RegisterTool("leaky", "", nil, func(context.Context, map[string]any) (any, error) { return nil, errPlainForTest(secret) }))
	mustOK(t, s.RegisterTool("deliberate", "", nil, func(context.Context, map[string]any) (any, error) {
		return nil, &RPCError{Code: ErrInternalError, Message: "region at capacity, retry later"}
	}))
	assertNoneIn(t, rpcErrCall(t, s, "tools/call", `{"name":"leaky"}`).Message, secret)
	if got := rpcErrCall(t, s, "tools/call", `{"name":"deliberate"}`).Message; got != "region at capacity, retry later" {
		t.Errorf("deliberate = %q", got)
	}
}

func TestPromptResourceRedErrorLeak(t *testing.T) {
	const secret = "open /srv/app/prod.yaml: permission denied (driver: pq: password auth failed)"
	s := NewServer()
	mustOK(t, s.RegisterPrompt("leaky", func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, errPlainForTest(secret) }))
	mustOK(t, s.RegisterPrompt("deliberate", func(context.Context, map[string]string) ([]PromptMessage, error) {
		return nil, &RPCError{Code: ErrInternalError, Message: "region at capacity, retry later"}
	}))
	mustOK(t, s.RegisterResource("ui://leaky", "Leaky", "text/plain", func(context.Context) (ResourceContents, error) { return ResourceContents{}, errPlainForTest(secret) }))
	mustOK(t, s.RegisterResource("ui://deliberate", "Deliberate", "text/plain", func(context.Context) (ResourceContents, error) {
		return ResourceContents{}, &RPCError{Code: ErrInternalError, Message: "region at capacity, retry later"}
	}))
	for _, tc := range []struct{ method, params, want string }{
		{"prompts/get", `{"name":"leaky"}`, ""},
		{"prompts/get", `{"name":"deliberate"}`, "region at capacity, retry later"},
		{"resources/read", `{"uri":"ui://leaky"}`, ""},
		{"resources/read", `{"uri":"ui://deliberate"}`, "region at capacity, retry later"},
	} {
		got := rpcErrCall(t, s, tc.method, tc.params).Message
		assertNoneIn(t, got, secret)
		if tc.want != "" && got != tc.want {
			t.Errorf("%s %s = %q, want %q", tc.method, tc.params, got, tc.want)
		}
	}
}

func TestPromptGetRedPlainErrGeneric(t *testing.T) {
	const secret = "open /etc/kiln/prod.key: no such file (driver: pq: password auth failed)"
	s := NewServer()
	mustOK(t, s.RegisterPrompt("leaky2", func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, errPlainForTest(secret) }))
	mustOK(t, s.RegisterPrompt("deliberate2", func(context.Context, map[string]string) ([]PromptMessage, error) {
		return nil, &RPCError{Code: ErrInternalError, Message: "region at capacity, retry later"}
	}))
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"leaky2"}`); resp.Error == nil || strings.Contains(resp.Error.Message, secret) {
		t.Errorf("leaky2 = %+v", resp.Error)
	}
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"deliberate2"}`); resp.Error == nil || resp.Error.Message != "region at capacity, retry later" {
		t.Errorf("deliberate2 = %+v", resp.Error)
	}
}

func TestToolCallsKeepTypedClientRefusals(t *testing.T) {
	type input struct {
		Query string `json:"q"`
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		err  error
		code int
	}{
		{"bind", map[string]any{"q": "hi", "bogus": 1}, nil, ErrInvalidParams},
		{"conflict", nil, handler.WrapError(409, handler.ReasonInvalidParams, errors.New("private driver detail")), ErrInvalidParams},
		{"wrapped", nil, fmt.Errorf("private wrapper: %w", handler.Fail(400, handler.ReasonInvalidParams)), ErrInvalidParams},
		{"internal", nil, handler.Errorf(500, "private server detail"), ErrInternalError},
		{"plain", nil, errors.New("private filesystem detail"), ErrInternalError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer()
			mustOK(t, s.RegisterTool("echo", "Echo", map[string]any{"type": "object"}, handler.ToolAdapter(handler.Handler[input, string](func(context.Context, input) (string, error) { return "", tc.err }))))
			resp := callTool(t, s, "echo", tc.args)
			if resp.Error == nil || resp.Error.Code != tc.code || strings.Contains(resp.Error.Message, "private") {
				t.Fatalf("error = %+v, want code %d", resp.Error, tc.code)
			}
			if tc.code == ErrInvalidParams {
				if data, ok := resp.Error.Data.(map[string]any); !ok || data["reason"] == "" || data["reason"] == nil {
					t.Fatalf("missing reason: %+v", resp.Error)
				}
			} else if resp.Error.Message != "internal tool error" {
				t.Fatalf("non-generic internal error: %+v", resp.Error)
			}
		})
	}
}

func TestCallToolAdapterAcceptsNativeNumbers(t *testing.T) {
	type input struct {
		Page string `query:"page" json:"-"`
		ID   string `path:"id" json:"-"`
	}
	s := NewServer()
	mustOK(t, s.RegisterTool("native_numbers", "Native", map[string]any{
		"type":       "object",
		"properties": map[string]any{"page": map[string]any{"type": "number"}, "id": map[string]any{"type": "number"}},
	}, handler.ToolAdapter(handler.Handler[input, input](func(_ context.Context, v input) (input, error) { return v, nil }))))
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{"int", int(10), "10"}, {"int8", int8(-10), "-10"}, {"int16", int16(-1000), "-1000"}, {"int32", int32(-100000), "-100000"},
		{"int64", int64(-9007199254740993), "-9007199254740993"}, {"uint", uint(10), "10"}, {"uint8", uint8(10), "10"},
		{"uint16", uint16(1000), "1000"}, {"uint32", uint32(100000), "100000"}, {"uint64", uint64(18446744073709551615), "18446744073709551615"},
		{"float32", float32(0.1), "0.1"}, {"float64", float64(10.25), "10.25"}, {"json_number", json.Number("9007199254740993"), "9007199254740993"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := s.CallTool(context.Background(), "native_numbers", map[string]any{"page": tc.value, "id": tc.value})
			if got, ok := res.(input); err != nil || !ok || got.Page != tc.want || got.ID != tc.want {
				t.Fatalf("got %#v err=%v, want %q", res, err, tc.want)
			}
		})
	}
}

func TestToolCallsKeepUnphrasedClientRefusals(t *testing.T) {
	s := NewServer()
	mustOK(t, s.RegisterTool("unphrased", "Unphrased", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) {
		return nil, fmt.Errorf("private wrapper: %w", handler.Errorf(422, "public caller message"))
	}))
	got := rpcErrCall(t, s, "tools/call", `{"name":"unphrased","arguments":{}}`)
	data, ok := got.Data.(map[string]any)
	if got.Code != ErrInvalidParams || got.Message != "public caller message" || !ok || data["code"] != 422 {
		t.Fatalf("got %+v", got)
	}
	if _, present := data["reason"]; present {
		t.Fatalf("unexpected reason: %#v", data)
	}
}

func nilStringMap() map[string]any { return nil }

func TestToolPanicBecomesRPCError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler ToolHandler
	}{
		{"happy", func(context.Context, map[string]any) (any, error) { return "ok", nil }},
		{"type-assertion", func(_ context.Context, p map[string]any) (any, error) { _ = p["id"].(string); return nil, nil }},
		{"nil-map", func(context.Context, map[string]any) (any, error) { nilStringMap()["x"] = 1; return nil, nil }},
		{"secret", func(context.Context, map[string]any) (any, error) { panic("super-secret-internal-detail") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer()
			mustOK(t, s.RegisterTool("t", "", nil, tc.handler))
			res, err := s.callTool(context.Background(), "t", map[string]any{"id": 123})
			if tc.name == "happy" {
				if err != nil || res != "ok" {
					t.Fatalf("happy = %v %v", res, err)
				}
				return
			}
			var rpcErr *RPCError
			if !errors.As(err, &rpcErr) || rpcErr.Code != ErrInternalError || strings.Contains(rpcErr.Message, "super-secret-internal-detail") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestParamsTypeConfusionRefused(t *testing.T) {
	s := NewServer()
	mustRegisterOpen(t, s, "t")
	mustOK(t, s.RegisterPrompt("p", noopPrompt))
	for _, c := range []struct{ method, params string }{
		{"tools/call", `{"name":5}`}, {"tools/call", `{"name":{"a":1}}`}, {"prompts/get", `{"name":true}`}, {"prompts/get", `{"name":["p"]}`},
		{"tools/call", `{"name":"t","arguments":"flat"}`}, {"tools/call", `{"name":"t","arguments":[1,2]}`},
		{"prompts/get", `{"name":"p","arguments":"flat"}`}, {"prompts/get", `{"name":"p","arguments":{"a":1}}`},
		{"resources/read", `{"uri":7}`}, {"resources/read", `{"uri":{"a":1}}`}, {"resources/read", `{"uri":["x"]}`},
		{"resources/subscribe", `{"uri":true}`}, {"resources/subscribe", `{"uri":9.5}`},
	} {
		if got := rpcErrCall(t, s, c.method, c.params); got.Code != ErrInvalidParams {
			t.Errorf("%s %s: code = %d, want %d", c.method, c.params, got.Code, ErrInvalidParams)
		}
	}
}

func TestListHugePageSizeDoesNotOverflow(t *testing.T) {
	s := &Server{listPageSize: math.MaxInt}
	if p, c := pageList(s, "tools/list", []int{1, 2, 3}, 1); len(p) != 2 || c != "" {
		t.Fatalf("page=%v cursor=%q", p, c)
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
