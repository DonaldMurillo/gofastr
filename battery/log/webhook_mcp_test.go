package log

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/outputtest"
)

func okWebhookServer(t *testing.T, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if hits != nil {
			hits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestWebhookBatchesAndPosts(t *testing.T) {
	var mu sync.Mutex
	var captured [][]json.RawMessage
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body struct {
			Entries []json.RawMessage `json:"entries"`
		}
		mustLogIf(t, json.NewDecoder(r.Body).Decode(&body) != nil, "decode failed")
		mu.Lock()
		captured = append(captured, body.Entries)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 3, BatchInterval: time.Hour})
	want := []string{`{"i":0}`, `{"i":1}`, `{"i":2}`}
	var entry []byte
	for _, line := range want {
		entry = append(entry[:0], line...)
		mustNoErr(t, s.Write(entry))
	}
	waitUntil(2*time.Second, func() bool { return hits.Load() > 0 })
	mustNoErr(t, s.Close())
	mustIf(t, hits.Load() != 1, "hits = %d, want 1", hits.Load())
	mu.Lock()
	defer mu.Unlock()
	mustIf(t, len(captured) != 1 || len(captured[0]) != len(want), "batches = %v", captured)
	for i, line := range want {
		mustLogIf(t, string(captured[0][i]) != line, "entry %d = %s, want %s", i, captured[0][i], line)
	}
}

func TestWebhookFlushesOnInterval(t *testing.T) {
	var hits atomic.Int32
	srv := okWebhookServer(t, &hits)
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1000, BatchInterval: 100 * time.Millisecond})
	_ = s.Write([]byte(`{"k":1}`))
	ok := waitUntil(2*time.Second, func() bool { return hits.Load() > 0 })
	_ = s.Close()
	mustIf(t, !ok, "expected interval flush")
}

func TestWebhookCloseFlushesPending(t *testing.T) {
	var hits atomic.Int32
	srv := okWebhookServer(t, &hits)
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1000, BatchInterval: time.Hour})
	for range 5 {
		_ = s.Write([]byte(`{"k":1}`))
	}
	_ = s.Close()
	mustIf(t, hits.Load() != 1, "close should flush pending; hits=%d", hits.Load())
}

func TestWebhookCloseIsRaceSafe(t *testing.T) {
	s := WebhookSink(okWebhookServer(t, nil).URL, WebhookOpts{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			defer func() { _ = recover() }()
			_ = s.Close()
		})
	}
	wg.Wait()
	mustNoErr(t, s.Close())
}

func TestWebhookWriteAfterClose(t *testing.T) {
	s := WebhookSink(okWebhookServer(t, nil).URL, WebhookOpts{})
	mustNoErr(t, s.Close())
	mustIf(t, s.Write([]byte(`{"a":1}`)) != ErrSinkClosed, "Write after Close want ErrSinkClosed")
	mustNoErr(t, s.Close())
}

func TestWebhookWriteRacingCloseRefuses(t *testing.T) {
	s := WebhookSink(okWebhookServer(t, nil).URL, WebhookOpts{}).(*webhookSink)
	s.mu.Lock()
	wrote := make(chan error, 1)
	go func() { wrote <- s.Write([]byte(`{"a":1}`)) }()
	time.Sleep(20 * time.Millisecond)
	s.closeOnce.Do(func() { close(s.closed) })
	s.mu.Unlock()
	mustLogIf(t, <-wrote != ErrSinkClosed, "Write racing Close want ErrSinkClosed")
	_ = s.Close()
}

func TestWebhookCloseInterruptsRetry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, MaxRetries: 20, Timeout: 100 * time.Millisecond})
	_ = s.Write([]byte(`{"k":1}`))
	time.Sleep(50 * time.Millisecond)
	closed, start := make(chan struct{}), time.Now()
	go func() { _ = s.Close(); close(closed) }()
	select {
	case <-closed:
		mustIf(t, time.Since(start) > 2*time.Second, "Close took %v", time.Since(start))
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not interrupt retry")
	}
}

func blockingWebhookSink(t *testing.T, timeout time.Duration) *webhookSink {
	t.Helper()
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-block
		w.WriteHeader(http.StatusOK)
	}))
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1000, BatchInterval: time.Hour, QueueSize: 2, Timeout: timeout, MaxRetries: 0}).(*webhookSink)
	t.Cleanup(func() { _ = s.Close(); close(block); srv.Close() })
	return s
}

func TestWebhookDroppedCounterAdvances(t *testing.T) {
	s := blockingWebhookSink(t, 20*time.Millisecond)
	for range 50 {
		_ = s.Write([]byte(`{"k":1}`))
	}
	mustIf(t, s.Dropped() == 0, "Dropped() == 0 after overfilling QueueSize=2")
}

func TestWebhookDropsOldestWhenQueueFull(t *testing.T) {
	s := blockingWebhookSink(t, 50*time.Millisecond)
	done := make(chan struct{})
	go func() {
		for range 100 {
			_ = s.Write([]byte(`{"k":1}`))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Write blocked when queue full")
	}
}

func TestWebhookRefusesRedirects(t *testing.T) {
	var leaked, hits atomic.Int32
	other := okWebhookServer(t, &leaked)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, Headers: map[string]string{"X-API-Key": "k"}})
	_ = s.Write([]byte(`{"i":1}`))
	waitUntil(2*time.Second, func() bool { return hits.Load() > 0 })
	_ = s.Close()
	mustIf(t, hits.Load() == 0, "webhook never posted")
	mustIf(t, leaked.Load() != 0, "redirect target got %d requests", leaked.Load())
}

func TestWebhookNoRetryOn4xx(t *testing.T) {
	for _, code := range []int{http.StatusMultipleChoices, http.StatusUnauthorized, http.StatusRequestEntityTooLarge, 499} {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(code)
		}))
		s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, MaxRetries: 3})
		_ = s.Write([]byte(`{"i":1}`))
		waitUntil(2*time.Second, func() bool { return hits.Load() > 0 })
		time.Sleep(600 * time.Millisecond)
		_ = s.Close()
		srv.Close()
		mustLogIf(t, hits.Load() != 1, "status %d: posted %d times, want 1", code, hits.Load())
	}
}

func TestWebhookRetriesOn5xx(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, MaxRetries: 3})
	_ = s.Write([]byte(`{"i":1}`))
	waitUntil(3*time.Second, func() bool { return hits.Load() >= 2 })
	_ = s.Close()
	mustIf(t, hits.Load() != 2, "posted %d times, want 2", hits.Load())
}

func TestWebhookContentTypeIsForcedWhateverTheKeyCase(t *testing.T) {
	got := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case got <- r.Header.Clone():
		default:
		}
	}))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, Headers: map[string]string{"content-type": "text/plain", "x-source": "app"}})
	_ = s.Write([]byte(`{"i":1}`))
	select {
	case h := <-got:
		mustLogIf(t, !slices.Equal(h.Values("Content-Type"), []string{"application/json"}), "Content-Type = %q", h.Values("Content-Type"))
		mustLogIf(t, h.Get("X-Source") != "app", "X-Source = %q", h.Get("X-Source"))
	case <-time.After(5 * time.Second):
		t.Fatal("no batch arrived")
	}
	mustNoErr(t, s.Close())
}

func TestWebhookGiveUpWarningHidesURLCredential(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	mustNoErr(t, err)
	addr := ln.Addr().String()
	_ = ln.Close()
	const pathSecret, querySecret = "XXpathSecretXX", "XXquerySecretXX"
	url := "http://" + addr + "/services/T000/B000/" + pathSecret + "?token=" + querySecret

	var ws *webhookSink
	got := outputtest.Stderr(t, func() {
		s := WebhookSink(url, WebhookOpts{BatchSize: 1, BatchInterval: 10 * time.Millisecond, MaxRetries: 1, Timeout: time.Second})
		ws = s.(*webhookSink)
		mustNoErr(t, s.Write([]byte(`{"msg":"x"}`)))
		waitUntil(5*time.Second, func() bool { return ws.GaveUp() > 0 })
		_ = s.Close()
	})
	mustIf(t, ws.GaveUp() == 0 || !strings.Contains(got, "gave up"), "stderr = %q", got)
	for _, secret := range []string{pathSecret, querySecret} {
		mustLogIf(t, strings.Contains(got, secret), "warning leaked %q: %q", secret, got)
	}
	mustLogIf(t, !strings.Contains(got, addr), "warning missing host %q: %q", addr, got)
}

func TestWebhookRequestBuildErrorHidesURL(t *testing.T) {
	const secret = "XXsecretXX"
	s := &webhookSink{url: "http://example.invalid/" + secret + "\x7f", opts: WebhookOpts{Method: "POST", Timeout: time.Second}}
	err := s.postOnce([]byte(`{}`))
	mustIf(t, err == nil, "expected request-build error")
	mustLogIf(t, strings.Contains(err.Error(), secret), "request-build error leaked URL: %q", err.Error())
}

type panicTransport struct{}

func (panicTransport) RoundTrip(*http.Request) (*http.Response, error) {
	panic("host transport exploded")
}

func TestWebhookClientPanicContained(t *testing.T) {
	s := WebhookSink("http://receiver.invalid/hook", WebhookOpts{
		BatchSize: 1, BatchInterval: time.Hour, HTTPClient: &http.Client{Transport: panicTransport{}},
	})
	ws := s.(*webhookSink)
	ws.warnInterval = time.Hour
	ws.lastWarnAt.Store(time.Now().UnixNano())
	mustNoErr(t, s.Write([]byte(`{"i":1}`)))
	waitUntil(2*time.Second, func() bool { return ws.GaveUp() > 0 })
	mustIf(t, ws.GaveUp() != 1, "GaveUp = %d, want 1", ws.GaveUp())
	mustNoErr(t, s.Close())
}

func TestDevLoopAutoEnablesMCPTools(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}})
	got := map[string]bool{}
	for _, tool := range app.MCP.ListTools() {
		got[tool.Name] = true
	}
	for _, want := range []string{"log_recent", "log_filter", "log_metrics", "log_set_level"} {
		mustLogIf(t, !got[want], "dev loop did not auto-enable %q", want)
	}
}

type devtoolsAccessCase struct {
	name, dev, tool, args, header string
	explicit, logged              bool
}

func runDevtoolsAccessCase(t *testing.T, tc devtoolsAccessCase) {
	t.Helper()
	t.Setenv("GOFASTR_DEV", tc.dev)
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV_MCP", "")
	ring := NewRingSink(10)
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{ring}, Console: ConsoleOff, EnableMCP: tc.explicit, MCPGate: func(context.Context) error { return nil }})
	app.Router().Post("/mcp", app.MCP.ServeSSE("/mcp"))
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tc.tool+`","arguments":`+cmp.Or(tc.args, `{"level":"INFO"}`)+`}}`))
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if tc.header != "" {
		req.Header.Set("X-Gofastr-Devtools", tc.header)
	}
	res := httptest.NewRecorder()
	app.Router().ServeHTTP(res, req)
	mustIf(t, tc.tool == "log_filter" && strings.Contains(res.Body.String(), "entries") == (tc.args != ""), "call answered %d %s", res.Code, res.Body)
	logged := slices.ContainsFunc(ring.SnapshotDecoded(), func(e map[string]any) bool { return e["msg"] == "http.access" })
	mustLogIf(t, logged != tc.logged, "logged = %v, want %v", logged, tc.logged)
}

func TestAccessLogLeavesOutDevtoolsReadsInDev(t *testing.T) {
	for _, tc := range []devtoolsAccessCase{
		{name: "the panel reads the log", dev: "1", tool: "log_filter", header: "1"},
		{name: "another MCP client reads the log", dev: "1", tool: "log_filter", logged: true},
		{name: "the panel's read fails", dev: "1", tool: "log_filter", args: `{"since_ts":"yesterday"}`, header: "1", logged: true},
		{name: "the header on a call that changes the level", dev: "1", tool: "log_set_level", header: "1", logged: true},
		{name: "the header on a call of another tool", dev: "1", tool: "log_metrics", header: "1", logged: true},
		{name: "the header on a tool that does not exist", dev: "1", tool: "nope", header: "1", logged: true},
		{name: "outside dev", tool: "log_filter", header: "1", explicit: true, logged: true},
	} {
		t.Run(tc.name, func(t *testing.T) { runDevtoolsAccessCase(t, tc) })
	}
}

func TestNoDevNoMCPToolsOnZeroConfig(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}})
	for _, tool := range app.MCP.ListTools() {
		mustIf(t, tool.Name == "log_recent" || tool.Name == "log_set_level", "zero Config registered %s", tool.Name)
	}
}

func TestMCPToolsCarryListingHints(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	const read = `{"readOnlyHint":true,"destructiveHint":false,"idempotentHint":true,"openWorldHint":false}`
	const toggle = `{"readOnlyHint":false,"destructiveHint":false,"idempotentHint":true,"openWorldHint":false}`
	want := map[string]string{"log_recent": read, "log_filter": read, "log_metrics": read, "log_set_level": toggle}
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}})
	got := map[string]string{}
	for _, tool := range app.MCP.ListTools() {
		raw, _ := json.Marshal(tool.Annotations)
		got[tool.Name] = string(raw)
	}
	for name, hints := range want {
		mustLogIf(t, got[name] != hints, "%s: annotations %s, want %s", name, got[name], hints)
	}
}

func callToolNoPanic(t *testing.T, name string, fn func(context.Context, map[string]any) (any, error), params map[string]any) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("SECURITY: [crash] %s panicked on %v: %v", name, params, r)
		}
	}()
	_, _ = fn(context.Background(), params)
}

func TestMCPArgsAdversarialNoPanic(t *testing.T) {
	_, p := newLogMCPApp(t)
	p.logger.Info("seed.entry", "path", "/x")
	shapes := []map[string]any{
		{"limit": 1e308}, {"limit": 9.3e18}, {"limit": "50"}, {"limit": []any{1}},
		{"limit": -1}, {"limit": 0.5}, {"level": 7}, {"level": []string{"ERROR"}},
		{"msg": 42}, {"historical": "true"}, {"request_id": false},
		{"since_ts": 1.7e9}, {"until_ts": []string{"x"}},
	}
	for _, tool := range []struct {
		name string
		fn   func(context.Context, map[string]any) (any, error)
	}{{"log_recent", p.toolRecent}, {"log_filter", p.toolFilter}, {"log_set_level", p.toolSetLevel}} {
		for _, params := range shapes {
			callToolNoPanic(t, tool.name, tool.fn, params)
		}
	}
	res, err := p.toolRecent(context.Background(), map[string]any{"limit": 1e308})
	if err == nil {
		entries, _ := res.(map[string]any)["entries"].([]map[string]any)
		mustLogIf(t, len(entries) > p.ring.Cap(), "SECURITY: [resource] limit 1e308 returned %d > cap %d", len(entries), p.ring.Cap())
	}
}

func TestFilterTimestampTypeConfusionErr(t *testing.T) {
	_, p := newLogMCPApp(t)
	p.logger.Info("e1")
	for name, v := range map[string]any{"since_ts": 1767225600, "until_ts": 1767225600.5} {
		_, err := p.toolFilter(context.Background(), map[string]any{name: v})
		mustLogIf(t, err == nil, "SECURITY: [validation] %s=%v silently ignored", name, v)
	}
	_, err := p.toolFilter(context.Background(), map[string]any{"since_ts": "yesterday"})
	mustLogIf(t, err == nil, "malformed since_ts string did not error")
}

func TestSetLevelRefusesUnauthenticatedCaller(t *testing.T) {
	app, p := newLogMCPApp(t)
	before := p.level.Level()
	err := callLogTool(app, context.Background(), "log_set_level", `{"level":"DEBUG"}`)
	mustIf(t, err == nil, "SECURITY: [authz] log_set_level ran unauthenticated")
	mustLogIf(t, !strings.Contains(err.Message, "not found"), "wrong refusal: %q", err.Message)
	mustLogIf(t, p.level.Level() != before, "level changed despite refusal")
}

func TestSetLevelHiddenFromUnauthenticatedList(t *testing.T) {
	app, _ := newLogMCPApp(t)
	resp := app.MCP.HandleRequest(context.Background(), mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	blob, _ := json.Marshal(resp.Result)
	mustLogIf(t, strings.Contains(string(blob), "log_set_level") || strings.Contains(string(blob), "log_recent"), "SECURITY: [disclosure] listed to anon: %s", blob)

	authed := app.MCP.HandleRequest(handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}}), mcp.Request{JSONRPC: "2.0", ID: 2, Method: "tools/list"})
	authedBlob, _ := json.Marshal(authed.Result)
	mustLogIf(t, !strings.Contains(string(authedBlob), "log_recent"), "read-only tools vanished for admin")
}

func TestDevImpliedSetLevelStaysUngated(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}})
	mustIf(t, callLogTool(app, context.Background(), "log_set_level", `{"level":"DEBUG"}`) != nil, "dev-implied log_set_level refused")
}

func TestExplicitMutationStaysGatedUnderDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, EnableMCP: true, AllowMCPMutation: true})
	mustIf(t, callLogTool(app, context.Background(), "log_set_level", `{"level":"DEBUG"}`) == nil, "explicit log_set_level ran unauthenticated under dev")
}

func TestLogReadToolsRefuseAnonCaller(t *testing.T) {
	app, _ := newLogMCPApp(t)
	for _, tc := range []struct{ name, args string }{
		{"log_recent", `{"level":"DEBUG"}`}, {"log_filter", `{"level":"DEBUG"}`}, {"log_metrics", `{}`},
	} {
		err := callLogTool(app, context.Background(), tc.name, tc.args)
		mustLogIf(t, err == nil || !strings.Contains(err.Message, "not found"), "SECURITY: [authz] %s err=%v", tc.name, err)
	}
	list := app.MCP.HandleRequest(context.Background(), mcp.Request{JSONRPC: "2.0", ID: 2, Method: "tools/list"})
	blob, _ := json.Marshal(list.Result)
	for _, name := range []string{"log_recent", "log_filter", "log_metrics"} {
		mustLogIf(t, strings.Contains(string(blob), name), "SECURITY: [disclosure] %s listed to anon", name)
	}
	admin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})
	mustLogIf(t, callLogTool(app, admin, "log_recent", `{}`) != nil, "log_recent refused admin")
}

func TestLogFilterSurfacesHistoricalReadError(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "real.log"), filepath.Join(dir, "link.log")
	mustNoErr(t, os.WriteFile(target, []byte(`{"msg":"x"}`+"\n"), 0o600))
	mustNoErr(t, os.Symlink(target, link))
	p := &Plugin{ring: NewRingSink(4), resolvedFilePath: link}
	_, err := p.toolFilter(context.Background(), map[string]any{"historical": true})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "refuses symlink"), "err = %v, want symlink refusal", err)
}

func TestLogToolsRequireAdmin(t *testing.T) {
	app, p := newLogMCPApp(t)
	before := p.level.Level()
	member := handler.SetUser(context.Background(), roleUser{roles: []string{"member"}})
	admin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})
	for _, tool := range []string{"log_recent", "log_filter", "log_metrics"} {
		mustLogIf(t, callLogTool(app, member, tool, `{}`) == nil, "SECURITY: %s ran for member", tool)
		mustLogIf(t, callLogTool(app, admin, tool, `{}`) != nil, "%s refused admin", tool)
	}
	mustLogIf(t, callLogTool(app, member, "log_set_level", `{"level":"DEBUG"}`) == nil, "log_set_level ran for member")
	mustIf(t, p.level.Level() != before, "member changed level")
	mustLogIf(t, callLogTool(app, admin, "log_set_level", `{"level":"DEBUG"}`) != nil, "log_set_level refused admin")
}

func TestLogMCPGateOverridesRole(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	t.Setenv("GOFASTR_DEV_MCP", "0")
	app, _ := newConsoleApp(t, Config{
		Sinks: []Sink{discardSink{}}, EnableMCP: true, AllowMCPMutation: true, Level: slog.LevelInfo,
		MCPGate: framework.MCPRequireRole("ops"),
	})
	admin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})
	ops := handler.SetUser(context.Background(), roleUser{roles: []string{"ops"}})
	for tool, args := range map[string]string{"log_recent": `{}`, "log_set_level": `{"level":"WARN"}`} {
		mustLogIf(t, callLogTool(app, admin, tool, args) == nil, "%s admitted admin under ops gate", tool)
		mustLogIf(t, callLogTool(app, ops, tool, args) != nil, "%s refused ops under ops gate", tool)
	}
}

func TestLogMCPGateHoldsInDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	app, _ := newConsoleApp(t, Config{
		Sinks: []Sink{discardSink{}}, EnableMCP: true, Level: slog.LevelInfo,
		MCPGate: framework.MCPRequireRole("ops"),
	})
	member := handler.SetUser(context.Background(), roleUser{roles: []string{"member"}})
	ops := handler.SetUser(context.Background(), roleUser{roles: []string{"ops"}})
	for _, tool := range []string{"log_recent", "log_filter", "log_metrics"} {
		mustLogIf(t, callLogTool(app, member, tool, `{}`) == nil, "SECURITY: %s skipped MCPGate in dev", tool)
		mustLogIf(t, callLogTool(app, ops, tool, `{}`) != nil, "%s refused ops in dev", tool)
	}
	implied, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Level: slog.LevelInfo, MCPGate: framework.MCPRequireRole("ops")})
	mustLogIf(t, callLogTool(implied, context.Background(), "log_recent", `{}`) != nil, "dev-implied log_recent refused dev agent")
}

func TestLogMCPToolsRefuseTenantAdmin(t *testing.T) {
	app, p := newLogMCPApp(t)
	platformAdmin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})
	tenantAdmin := tenant.SetTenantID(platformAdmin, "acme")
	for tool, args := range map[string]string{"log_recent": `{}`, "log_filter": `{}`, "log_metrics": `{}`, "log_set_level": `{"level":"DEBUG"}`} {
		mustLogIf(t, callLogTool(app, tenantAdmin, tool, args) == nil, "SECURITY: %s allowed tenant admin", tool)
		mustLogIf(t, callLogTool(app, platformAdmin, tool, args) != nil, "%s refused platform admin", tool)
	}
	mustIf(t, p.level.Level() != slog.LevelDebug, "platform admin did not change level; got %v", p.level.Level())
}

func TestExplicitReadToolsStayGatedInDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, EnableMCP: true, Level: slog.LevelInfo})
	anon := context.Background()
	member := handler.SetUser(anon, roleUser{roles: []string{"member"}})
	admin := handler.SetUser(anon, roleUser{roles: []string{"admin"}})
	for _, tool := range []string{"log_recent", "log_filter", "log_metrics"} {
		mustLogIf(t, callLogTool(app, anon, tool, `{}`) == nil, "SECURITY: %s ran unauth under dev", tool)
		mustLogIf(t, callLogTool(app, member, tool, `{}`) == nil, "SECURITY: %s ran for member under dev", tool)
		mustLogIf(t, callLogTool(app, admin, tool, `{}`) != nil, "%s refused admin under dev", tool)
	}
	implied, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Level: slog.LevelInfo})
	implied.MCP.UnregisterDevImpliedTools()
	assertDevImpliedLogToolsWithdrawn(t, implied)
}

func assertDevImpliedLogToolsWithdrawn(t *testing.T, app *framework.App) {
	t.Helper()
	anon := context.Background()
	resp := app.MCP.HandleRequest(anon, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	mustIf(t, resp.Error != nil, "tools/list: %v", resp.Error)
	raw, err := json.Marshal(resp.Result)
	mustNoErr(t, err)
	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	mustNoErr(t, json.Unmarshal(raw, &list))
	forbidden := map[string]bool{"log_recent": true, "log_filter": true, "log_metrics": true, "log_set_level": true}
	for _, tool := range list.Tools {
		mustLogIf(t, forbidden[tool.Name], "SECURITY: %s stayed listed after UnregisterDevImpliedTools", tool.Name)
	}
	mustLogIf(t, callLogTool(app, anon, "log_metrics", `{}`) == nil, "SECURITY: log_metrics answered after withdraw")
}
