package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestIsListingCheckDistinguishesListFromCall(t *testing.T) {
	if IsListingCheck(nil) || IsNotificationCheck(nil) {
		t.Fatal("nil context must report false for listing and notification checks")
	}
	if IsListingCheck(context.Background()) || IsNotificationCheck(context.Background()) {
		t.Fatal("Background context must report false for listing and notification checks")
	}

	srv := NewServer()
	var seen []bool
	err := srv.RegisterTool(
		"secret_tool",
		"Secret",
		map[string]any{"type": "object"},
		func(ctx context.Context, _ map[string]any) (any, error) {
			if IsListingCheck(ctx) || IsNotificationCheck(ctx) {
				t.Error("handler observed listing/notification marker")
			}
			return "ok", nil
		},
		WithToolGate(func(ctx context.Context) error {
			seen = append(seen, IsListingCheck(ctx))
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}

	if resp := srv.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}); resp.Error != nil {
		t.Fatalf("tools/list: %v", resp.Error)
	}
	if resp := srv.HandleRequest(context.Background(), Request{
		JSONRPC: "2.0", ID: 2, Method: "tools/call", Params: []byte(`{"name":"secret_tool","arguments":{}}`),
	}); resp.Error != nil {
		t.Fatalf("tools/call: %v", resp.Error)
	}
	if _, err := srv.CallTool(withListingCheck(context.Background()), "secret_tool", nil); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !slicesEqualBool(seen, []bool{true, false, false}) {
		t.Fatalf("tool gate observed %v, want [true false false]", seen)
	}

	assertServerGateListingCheck(t, srv)
	assertDirectPromptAndResourceClearMarker(t)
	assertNotificationCheckMarker(t)
}

func assertServerGateListingCheck(t *testing.T, srv *Server) {
	t.Helper()
	var seen []bool
	srv.SetGate(func(ctx context.Context) error {
		seen = append(seen, IsListingCheck(ctx))
		return nil
	})
	if resp := srv.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 3, Method: "tools/list"}); resp.Error != nil {
		t.Fatalf("tools/list with SetGate: %v", resp.Error)
	}
	if _, err := srv.ListToolsFor(context.Background()); err != nil {
		t.Fatalf("ListToolsFor with SetGate: %v", err)
	}
	if resp := srv.HandleRequest(context.Background(), Request{
		JSONRPC: "2.0", ID: 4, Method: "tools/call", Params: []byte(`{"name":"secret_tool","arguments":{}}`),
	}); resp.Error != nil {
		t.Fatalf("tools/call with SetGate: %v", resp.Error)
	}
	if _, err := srv.CallToolFor(withListingCheck(context.Background()), "secret_tool", nil); err != nil {
		t.Fatalf("CallToolFor with SetGate: %v", err)
	}
	if !slicesEqualBool(seen, []bool{true, true, false, false}) {
		t.Fatalf("SetGate observed %v, want [true true false false]", seen)
	}
}

func assertDirectPromptAndResourceClearMarker(t *testing.T) {
	t.Helper()
	srv := NewServer()
	srv.RegisterPrompt("p1", func(ctx context.Context, _ map[string]string) ([]PromptMessage, error) {
		if IsListingCheck(ctx) {
			t.Error("prompts/get handler observed IsListingCheck=true")
		}
		return []PromptMessage{{Role: "user", Content: TextContent("hi")}}, nil
	}, WithPromptGate(func(ctx context.Context) error {
		if IsListingCheck(ctx) {
			t.Error("prompts/get gate observed IsListingCheck=true")
		}
		return nil
	}))
	srv.RegisterResource("doc://one", "One", "text/plain", func(ctx context.Context) (ResourceContents, error) {
		if IsListingCheck(ctx) {
			t.Error("resources/read handler observed IsListingCheck=true")
		}
		return ResourceContents{Text: "body"}, nil
	}, WithResourceGate(func(ctx context.Context) error {
		if IsListingCheck(ctx) {
			t.Error("resources/read gate observed IsListingCheck=true")
		}
		return nil
	}))

	marked := withListingCheck(context.Background())
	if resp := srv.HandleRequest(marked, Request{
		JSONRPC: "2.0", ID: 1, Method: "prompts/get", Params: []byte(`{"name":"p1"}`),
	}); resp.Error != nil {
		t.Fatalf("prompts/get: %v", resp.Error)
	}
	if resp := srv.HandleRequest(marked, Request{
		JSONRPC: "2.0", ID: 2, Method: "resources/read", Params: []byte(`{"uri":"doc://one"}`),
	}); resp.Error != nil {
		t.Fatalf("resources/read: %v", resp.Error)
	}
}

type sseNotifyRecorder struct {
	mu      sync.Mutex
	rec     *httptest.ResponseRecorder
	ready   chan struct{}
	notif   chan struct{}
	readyFn sync.Once
	notifFn sync.Once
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
	rec := &sseNotifyRecorder{
		rec:   httptest.NewRecorder(),
		ready: make(chan struct{}),
		notif: make(chan struct{}),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.ServeSSE("/mcp").ServeHTTP(rec, req)
	}()

	<-rec.ready
	err := srv.RegisterTool("live_notify_tool", "Notify", map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { return "ok", nil },
		WithToolGate(func(ctx context.Context) error {
			mu.Lock()
			itemNotif, itemList = IsNotificationCheck(ctx), IsListingCheck(ctx)
			mu.Unlock()
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}

	<-rec.notif
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if !srvNotif || !itemNotif || srvList || itemList {
		t.Fatalf("notification markers = (srvNotif=%v itemNotif=%v srvList=%v itemList=%v), want (true true false false)",
			srvNotif, itemNotif, srvList, itemList)
	}
}

func slicesEqualBool(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
