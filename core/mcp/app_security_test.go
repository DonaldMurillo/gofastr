package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Property: RegisterApp stamps the app linkage into a COPY of the
// caller's ToolMeta. A developer may share one meta map across several
// RegisterApp calls; stamping resourceUri in place would bleed the first
// app's linkage into every later app's tool (and into the caller's own
// map), pointing the model at the wrong resource — the exact bleed the
// clone comment in RegisterApp describes.
func TestRegisterAppDoesNotMutateCallerMeta(t *testing.T) {
	s := NewServer()
	sharedUI := map[string]any{"preferredSize": "large"}
	shared := map[string]any{"ui": sharedUI}

	appOne := sampleApp()
	appOne.Name = "app_one"
	appOne.ResourceURI = "ui://app/one.html"
	appOne.ToolMeta = shared
	if err := s.RegisterApp(appOne); err != nil {
		t.Fatal(err)
	}

	appTwo := sampleApp()
	appTwo.Name = "app_two"
	appTwo.ResourceURI = "ui://app/two.html"
	appTwo.ToolMeta = shared
	if err := s.RegisterApp(appTwo); err != nil {
		t.Fatal(err)
	}

	// The caller's maps carry no linkage stamps.
	if _, ok := sharedUI["resourceUri"]; ok {
		t.Error("RegisterApp wrote resourceUri into the caller's shared ui map")
	}
	if _, ok := shared["openai/outputTemplate"]; ok {
		t.Error("RegisterApp wrote openai/outputTemplate into the caller's shared meta map")
	}

	// Each app's tool links to its OWN resource, not the first app's.
	want := map[string]string{"app_one": "ui://app/one.html", "app_two": "ui://app/two.html"}
	lm := wireResult(t, s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}))
	for _, raw := range lm["tools"].([]any) {
		tool := raw.(map[string]any)
		name := tool["name"].(string)
		meta := tool["_meta"].(map[string]any)
		if got := meta["ui"].(map[string]any)["resourceUri"]; got != want[name] {
			t.Errorf("SECURITY: [linkage] tool %q points at %v, want %v (meta bleed between apps)", name, got, want[name])
		}
		if got := meta["openai/outputTemplate"]; got != want[name] {
			t.Errorf("tool %q outputTemplate = %v, want %v", name, got, want[name])
		}
		// The caller's shared keys survive untouched.
		if meta["ui"].(map[string]any)["preferredSize"] != "large" {
			t.Errorf("tool %q lost the caller's ui.preferredSize: %v", name, meta["ui"])
		}
	}
}

func newGatedAppServer(t *testing.T, gate func(context.Context) error, wrap func(ToolHandler) ToolHandler) *Server {
	t.Helper()
	handler := Gated(gate, func(context.Context, map[string]any) (any, error) {
		return "admin-data", nil
	})
	if wrap != nil {
		handler = wrap(handler)
	}
	s := NewServer()
	if err := s.RegisterApp(AppConfig{
		Name:        "admin_console",
		Description: "Admin console",
		InputSchema: map[string]any{"type": "object"},
		Handler:     handler,
		ResourceURI: "ui://app/admin.html",
		HTML:        "<h1>SECRET_ADMIN_WIDGET</h1>",
	}); err != nil {
		t.Fatalf("RegisterApp: %v", err)
	}
	return s
}

func assertGatedAppAllowed(t *testing.T, s *Server, ctx context.Context, gateRuns *int) {
	t.Helper()
	if !contains(listResourceURIs(t, s, ctx), "ui://app/admin.html") {
		t.Fatal("admin cannot list its own gated app resource")
	}
	if !contains(listToolNames(t, s, ctx), "admin_console") {
		t.Fatal("admin cannot list its own gated app tool")
	}
	readOK := s.HandleRequest(ctx, Request{
		JSONRPC: "2.0", ID: 1, Method: "resources/read",
		Params: json.RawMessage(`{"uri":"ui://app/admin.html"}`),
	})
	if readOK.Error != nil {
		t.Fatalf("admin resources/read failed: %v", readOK.Error)
	}
	*gateRuns = 0
	callOK := s.HandleRequest(ctx, Request{
		JSONRPC: "2.0", ID: 2, Method: "tools/call",
		Params: json.RawMessage(`{"name":"admin_console","arguments":{}}`),
	})
	if callOK.Error != nil || *gateRuns != 1 {
		t.Fatalf("admin tools/call err=%v gateRuns=%d, want nil and 1", callOK.Error, *gateRuns)
	}
}

func assertGatedAppRefused(t *testing.T, s *Server, label string, ctx context.Context) {
	t.Helper()
	if uris := listResourceURIs(t, s, ctx); contains(uris, "ui://app/admin.html") {
		t.Errorf("SECURITY: [authz] %s resources/list exposed gated app resource: %v", label, uris)
	}
	if names := listToolNames(t, s, ctx); contains(names, "admin_console") {
		t.Errorf("SECURITY: [authz] %s tools/list exposed gated app tool: %v", label, names)
	}
	for _, tc := range []struct {
		era, params string
		code        int
	}{
		{"legacy", `{"uri":"ui://app/admin.html"}`, ErrResourceNotFound},
		{"modern", `{"uri":"ui://app/admin.html",` + modernMeta + `}`, ErrInvalidParams},
	} {
		resp := s.HandleRequest(ctx, Request{
			JSONRPC: "2.0", ID: 3, Method: "resources/read",
			Params: json.RawMessage(tc.params),
		})
		if resp.Error == nil {
			blob, _ := json.Marshal(resp.Result)
			t.Errorf("SECURITY: [authz] %s %s resources/read leaked gated app HTML: %s", label, tc.era, blob)
			continue
		}
		if resp.Error.Code != tc.code || strings.Contains(resp.Error.Message, "admin required") {
			t.Errorf("%s %s resources/read error = {%d %q}, want masked %d", label, tc.era, resp.Error.Code, resp.Error.Message, tc.code)
		}
	}
}

// Property: a gated MCP App enforces its handler's Gated preconditions across
// every surface (resources/read, resources/list, tools/list, tools/call, and
// notifications), both legacy and modern 2026-07-28, and through Decorate.
func TestGatedAppProtectsResourceAndList(t *testing.T) {
	adminCtx := context.WithValue(context.Background(), principalKey, "admin")
	memberCtx := context.WithValue(context.Background(), principalKey, "member")
	anonCtx := context.Background()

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
			assertGatedAppRefused(t, s, "anon", anonCtx)
			assertGatedAppRefused(t, s, "member", memberCtx)
		})
	}

	t.Run("panicking gate fails closed", func(t *testing.T) {
		s := newGatedAppServer(t, func(context.Context) error { panic("gate boom") }, nil)
		assertGatedAppRefused(t, s, "panic", adminCtx)
	})

	t.Run("list_changed notifications withheld from refused stream", func(t *testing.T) {
		s := NewServer()
		ts := newNotificationServer(t, s)
		anonEvents := openStream(t, ts, false)
		waitForSubscribers(t, s, 1)
		if err := s.RegisterApp(AppConfig{
			Name:        "admin_console",
			Description: "Admin console",
			Handler:     Gated(requireUser, func(context.Context, map[string]any) (any, error) { return "ok", nil }),
			ResourceURI: "ui://app/admin.html",
			HTML:        "<h1>SECRET</h1>",
		}); err != nil {
			t.Fatal(err)
		}
		expectNoSSE(t, anonEvents, "gated app registration must not notify refused stream")
	})
}
