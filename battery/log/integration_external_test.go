package log_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/DonaldMurillo/gofastr/battery/log"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

type memSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (m *memSink) Write(entry []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.buf.Write(entry)
	m.buf.WriteByte('\n')
	return nil
}
func (m *memSink) Close() error { return nil }

func (m *memSink) entries(t *testing.T) []map[string]any {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	dec := json.NewDecoder(bytes.NewReader(m.buf.Bytes()))
	var out []map[string]any
	for dec.More() {
		var v map[string]any
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("decode entry: %v", err)
		}
		out = append(out, v)
	}
	return out
}

func newAppWithLog(t *testing.T, cfg log.Config, opts ...framework.AppOption) (*framework.App, *log.Plugin) {
	t.Helper()
	allOpts := append([]framework.AppOption{framework.WithConfig(framework.AppConfig{Name: "test"})}, opts...)
	app := framework.NewApp(allOpts...)
	lp := log.New(cfg)
	app.RegisterPlugin(lp)
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	return app, lp
}

func getStatus(t *testing.T, url string) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func scrapeMetrics(t *testing.T, url string) (int, string, http.Header) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body), resp.Header
}

func TestPluginInstallsAccessMiddleware(t *testing.T) {
	sink := &memSink{}
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{sink}})
	app.Router().Get("/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	getStatus(t, srv.URL+"/ping")

	var saw bool
	for _, e := range sink.entries(t) {
		if e["msg"] == "http.access" {
			saw = true
			if e["status"].(float64) != 204 || e["path"] != "/ping" {
				t.Errorf("access entry wrong: %v", e)
			}
		}
	}
	if !saw {
		t.Fatalf("no http.access entry; got %d entries", len(sink.entries(t)))
	}
}

func assertPanicCaptured(t *testing.T, opts ...framework.AppOption) {
	t.Helper()
	sink := &memSink{}
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{sink}}, opts...)
	app.Router().Get("/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("explode") }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	if code := getStatus(t, srv.URL+"/boom"); code != 500 {
		t.Fatalf("status = %d, want 500", code)
	}
	if !slices.ContainsFunc(sink.entries(t), func(e map[string]any) bool { return e["msg"] == "http.panic" && e["panic"] == "explode" }) {
		t.Fatalf("expected http.panic; got %v", sink.entries(t))
	}
}

func TestPluginRecoversPanic(t *testing.T) {
	assertPanicCaptured(t, framework.WithoutDefaultMiddleware())
}

func TestPluginRecoveryFiresWithDefaultsOn(t *testing.T) {
	assertPanicCaptured(t)
}

func TestSpoofedXFFDoesNotChangeRemote(t *testing.T) {
	sink := &memSink{}
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{sink}})
	app.Router().Get("/p", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/p", nil)
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	var entry map[string]any
	for _, e := range sink.entries(t) {
		if e["msg"] == "http.access" && e["path"] == "/p" {
			entry = e
		}
	}
	if entry == nil {
		t.Fatal("no http.access entry")
	}
	if strings.Contains(entry["remote"].(string), "1.2.3.4") || entry["forwarded_for"] != "1.2.3.4" {
		t.Errorf("remote=%q forwarded_for=%q", entry["remote"], entry["forwarded_for"])
	}
}

func TestAccessPathCapped(t *testing.T) {
	sink := &memSink{}
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{sink}})
	app.Router().Get("/{rest...}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	getStatus(t, srv.URL+"/"+strings.Repeat("a", 64<<10))
	for _, e := range sink.entries(t) {
		if e["msg"] == "http.access" && len(e["path"].(string)) > 4<<10 {
			t.Fatalf("path length = %d > 4 KiB", len(e["path"].(string)))
		}
	}
}

func TestPanicEntrySizeCapped(t *testing.T) {
	sink := &memSink{}
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{sink}})
	huge := strings.Repeat("A", 1<<20)
	app.Router().Get("/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(huge) }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	getStatus(t, srv.URL+"/boom")

	for _, e := range sink.entries(t) {
		if e["msg"] != "http.panic" {
			continue
		}
		if p, _ := e["panic"].(string); len(p) > 8<<10 {
			t.Errorf("panic len = %d > 8KiB", len(p))
		}
		if st, _ := e["stack"].(string); len(st) > 80<<10 {
			t.Errorf("stack len = %d > 80KiB", len(st))
		}
		return
	}
	t.Fatal("no http.panic entry captured")
}

func TestOneAccessEntryPerRequest(t *testing.T) {
	sink := &memSink{}
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{sink}})
	app.Router().Get("/probe", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	getStatus(t, srv.URL+"/probe")

	requests, httpAccess := 0, 0
	for _, e := range sink.entries(t) {
		switch e["msg"] {
		case "request":
			requests++
		case "http.access":
			httpAccess++
		}
	}
	if requests != 0 || httpAccess != 1 {
		t.Errorf("request=%d http.access=%d, want 0 and 1", requests, httpAccess)
	}
}

func TestAccessLogEmittedOnPanic(t *testing.T) {
	sink := &memSink{}
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{sink}})
	app.Router().Get("/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("explode") }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	getStatus(t, srv.URL+"/boom")
	if !slices.ContainsFunc(sink.entries(t), func(e map[string]any) bool {
		return e["msg"] == "http.access" && e["path"] == "/boom" && e["status"].(float64) == 500
	}) {
		t.Fatalf("no http.access entry for panicking request; entries=%v", sink.entries(t))
	}
}

func TestPluginDefaultsToFileSinkWhenEmpty(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	app, _ := newAppWithLog(t, log.Config{}, framework.WithConfig(framework.AppConfig{Name: "tmpapp"}))
	p, _ := app.Plugins.Get("log")
	if p == nil {
		t.Fatal("log plugin not registered")
	}
	p.(*log.Plugin).Logger().Info("hello")
}

func TestLogInit_AttachesFrameworkMetrics(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{&memSink{}}}, framework.WithDB(db), framework.WithMetrics())
	m := app.Metrics()
	if m == nil {
		t.Fatal("app.Metrics() = nil")
	}
	rec := httptest.NewRecorder()
	middleware.MetricsHandler(m).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(rec.Body.String(), "db_pool_open_connections") {
		t.Fatalf("missing db_pool metrics:\n%s", rec.Body.String())
	}
}

type panicInit struct{}

func (panicInit) Name() string              { return "panicky" }
func (panicInit) Init(*framework.App) error { panic("init kaboom") }

func TestInitPanicErrorNamesServerLog(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "panicapp"}))
	app.RegisterPlugin(log.New(log.Config{Console: log.ConsoleOff}))
	app.RegisterBattery(panicInit{})
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	err := app.InitPlugins()
	if err == nil {
		t.Fatal("panicking battery Init returned no error")
	}
	want := filepath.Join(dir, "panicapp", "server.log")
	if !strings.Contains(err.Error(), strconv.Quote(want)) {
		t.Errorf("error does not name %s: %v", want, err)
	}
}

func TestLinesCarryTraceAndSpanIDs(t *testing.T) {
	prev := otel.GetTracerProvider()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	sink := &memSink{}
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{sink}}, framework.WithTracing())
	logger := app.Logger()
	app.Router().Get("/ping", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger.WithGroup("req").InfoContext(r.Context(), "in.handler", "k", "v")
		w.WriteHeader(204)
	}))
	logger.InfoContext(context.Background(), "no.span")
	app.Router().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ping", nil))

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}
	traceID, spanID := spans[0].SpanContext().TraceID().String(), spans[0].SpanContext().SpanID().String()
	seen := map[string]bool{}
	for _, e := range sink.entries(t) {
		msg, _ := e["msg"].(string)
		seen[msg] = true
		if (msg == "in.handler" || msg == "http.access") && (e["trace_id"] != traceID || e["span_id"] != spanID) {
			t.Errorf("%s: trace_id=%v span_id=%v, want %s %s", msg, e["trace_id"], e["span_id"], traceID, spanID)
		}
		if _, has := e["trace_id"]; msg == "no.span" && has {
			t.Errorf("no.span carries trace_id %v", e["trace_id"])
		}
	}
	for _, msg := range []string{"in.handler", "http.access", "no.span"} {
		if !seen[msg] {
			t.Errorf("missing %s line", msg)
		}
	}
}

func TestMetricsBeforeInitIsZero(t *testing.T) {
	plugin := log.New(log.Config{Sinks: []log.Sink{log.NewRingSink(8)}, Console: log.ConsoleOff, DisableLifecycleEvents: true})
	if got := plugin.Metrics(); got != (log.Metrics{}) {
		t.Fatalf("Metrics before Init = %+v", got)
	}
	srv := httptest.NewServer(plugin.MetricsHandler())
	t.Cleanup(srv.Close)
	status, body, _ := scrapeMetrics(t, srv.URL)
	if status != http.StatusOK {
		t.Fatalf("scrape before Init = %d", status)
	}
	for _, name := range []string{"post_stop_drops", "sink_write_failures", "webhook_dropped", "webhook_gave_up"} {
		if !strings.Contains(body, "gofastr_log_"+name+"_total 0\n") {
			t.Errorf("missing zero %s counter", name)
		}
	}
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "metrics-before-init"}))
	app.RegisterPlugin(plugin)
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	plugin.Logger().Info("after close")
	if plugin.Metrics().PostStopDrops != 1 {
		t.Errorf("PostStopDrops = %d, want 1", plugin.Metrics().PostStopDrops)
	}
	if _, body, _ := scrapeMetrics(t, srv.URL); !strings.Contains(body, "gofastr_log_post_stop_drops_total 1\n") {
		t.Errorf("pre-Init handler missed live counter:\n%s", body)
	}
}

func TestMetricsHandlerExpositionFormat(t *testing.T) {
	_, lp := newAppWithLog(t, log.Config{Sinks: []log.Sink{&memSink{}}})
	srv := httptest.NewServer(lp.MetricsHandler())
	defer srv.Close()
	_, out, hdr := scrapeMetrics(t, srv.URL)
	if !strings.HasPrefix(hdr.Get("Content-Type"), "text/plain") {
		t.Errorf("Content-Type = %q", hdr.Get("Content-Type"))
	}
	for _, name := range []string{
		"gofastr_log_post_stop_drops_total", "gofastr_log_sink_write_failures_total",
		"gofastr_log_webhook_dropped_total", "gofastr_log_webhook_gave_up_total",
	} {
		q := regexp.QuoteMeta(name)
		for _, pat := range []string{`(?m)^# HELP ` + q + ` .+$`, `(?m)^# TYPE ` + q + ` counter$`, `(?m)^` + q + ` \d+$`} {
			if !regexp.MustCompile(pat).MatchString(out) {
				t.Errorf("missing pattern %s", pat)
			}
		}
	}
}

func TestMetricsHandlerReflectsCounters(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer upstream.Close()
	app, lp := newAppWithLog(t, log.Config{Sinks: []log.Sink{log.WebhookSink(upstream.URL, log.WebhookOpts{
		BatchSize: 1, BatchInterval: time.Hour, MaxRetries: 0, Timeout: 50 * time.Millisecond,
	})}})
	srv := httptest.NewServer(lp.MetricsHandler())
	defer srv.Close()
	app.Logger().Info("kick")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, body, _ := scrapeMetrics(t, srv.URL)
		if strings.Contains(body, "gofastr_log_webhook_gave_up_total 1") || strings.Contains(body, "gofastr_log_webhook_gave_up_total 2") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("counter never advanced")
}

// --- MCP external tests ---

type adminCaller struct{}

func (adminCaller) GetRoles() []string { return []string{"admin"} }

func mcpTestCaller() context.Context { return handler.SetUser(context.Background(), adminCaller{}) }

func newMCPApp(t *testing.T) *framework.App {
	t.Helper()
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{&memSink{}}, EnableMCP: true, MCPRingSize: 64, AllowMCPMutation: true})
	return app
}

func mcpToolSet(app *framework.App) map[string]bool {
	got := map[string]bool{}
	for _, tool := range app.MCP.ListTools() {
		got[tool.Name] = true
	}
	return got
}

func TestMCPToolsRegistered(t *testing.T) {
	got := mcpToolSet(newMCPApp(t))
	for _, name := range []string{"log_recent", "log_filter", "log_metrics", "log_set_level"} {
		if !got[name] {
			t.Errorf("MCP tool %q not registered", name)
		}
	}
}

func TestMCPToolsDisabledWhenNotEnabled(t *testing.T) {
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{&memSink{}}})
	got := mcpToolSet(app)
	for _, name := range []string{"log_recent", "log_filter", "log_metrics", "log_set_level"} {
		if got[name] {
			t.Errorf("MCP tool %q registered without EnableMCP", name)
		}
	}
}

func TestMCPMutationGated(t *testing.T) {
	app, _ := newAppWithLog(t, log.Config{Sinks: []log.Sink{&memSink{}}, EnableMCP: true, MCPRingSize: 16})
	got := mcpToolSet(app)
	if got["log_set_level"] {
		t.Fatal("log_set_level registered without AllowMCPMutation")
	}
	for _, name := range []string{"log_recent", "log_filter", "log_metrics"} {
		if !got[name] {
			t.Errorf("read-only tool %q missing", name)
		}
	}
}

func TestMCPRecentReturnsRingEntries(t *testing.T) {
	app := newMCPApp(t)
	app.Router().Get("/p", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	for range 3 {
		getStatus(t, srv.URL+"/p")
	}
	res, err := app.MCP.CallTool(mcpTestCaller(), "log_recent", map[string]any{"limit": 50})
	if err != nil {
		t.Fatal(err)
	}
	entries := res.(map[string]any)["entries"].([]map[string]any)
	if !slices.ContainsFunc(entries, func(e map[string]any) bool { return e["msg"] == "http.access" && e["path"] == "/p" }) {
		t.Fatalf("no http.access for /p in: %v", entries)
	}
}

func TestMCPFilterByMessageSubstring(t *testing.T) {
	app := newMCPApp(t)
	app.Logger().Info("worker.tick", "queue", "ingest")
	app.Logger().Info("worker.tock", "queue", "ingest")
	app.Logger().Error("disk.full", "path", "/var/log")
	res, err := app.MCP.CallTool(mcpTestCaller(), "log_filter", map[string]any{"msg": "worker", "limit": 10})
	if err != nil {
		t.Fatal(err)
	}
	entries := res.(map[string]any)["entries"].([]map[string]any)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
}

func TestMCPSetLevelMutatesThreshold(t *testing.T) {
	app := newMCPApp(t)
	app.Logger().Debug("invisible-at-info")
	res, err := app.MCP.CallTool(mcpTestCaller(), "log_set_level", map[string]any{"level": "DEBUG"})
	if err != nil {
		t.Fatal(err)
	}
	rm := res.(map[string]any)
	if rm["previous_level"] != "INFO" || rm["current_level"] != "DEBUG" {
		t.Fatalf("transition wrong: %v", rm)
	}
	app.Logger().Debug("visible-at-debug")
	res, err = app.MCP.CallTool(mcpTestCaller(), "log_recent", map[string]any{"limit": 50, "level": "DEBUG"})
	if err != nil {
		t.Fatal(err)
	}
	entries := res.(map[string]any)["entries"].([]map[string]any)
	hasMsg := func(msg string) bool {
		return slices.ContainsFunc(entries, func(e map[string]any) bool { return e["msg"] == msg })
	}
	if !hasMsg("visible-at-debug") || hasMsg("invisible-at-info") {
		t.Errorf("unexpected debug capture state: %v", entries)
	}
}

func TestMCPFilterReturnsNewestMatches(t *testing.T) {
	app := newMCPApp(t)
	for i := range 10 {
		app.Logger().Info("worker.tick", "i", i)
	}
	res, err := app.MCP.CallTool(mcpTestCaller(), "log_filter", map[string]any{"msg": "worker.tick", "limit": 3})
	if err != nil {
		t.Fatal(err)
	}
	entries := res.(map[string]any)["entries"].([]map[string]any)
	if len(entries) != 3 {
		t.Fatalf("got %d, want 3", len(entries))
	}
	for idx, want := range []float64{7, 8, 9} {
		if entries[idx]["i"] != want {
			t.Errorf("entry[%d].i = %v, want %v", idx, entries[idx]["i"], want)
		}
	}
}

func TestMCPFilterBadTimestampErrors(t *testing.T) {
	if _, err := newMCPApp(t).MCP.CallTool(mcpTestCaller(), "log_filter", map[string]any{"since_ts": "yesterday"}); err == nil {
		t.Fatal("expected error for malformed since_ts")
	}
}

func TestMCPFilterSinceAfterUntilErrors(t *testing.T) {
	_, err := newMCPApp(t).MCP.CallTool(mcpTestCaller(), "log_filter", map[string]any{
		"since_ts": "2026-05-20T12:00:00Z", "until_ts": "2026-05-20T11:00:00Z",
	})
	if err == nil {
		t.Fatal("expected error for since_ts > until_ts")
	}
}

func TestMCPLimitClampedToRingCap(t *testing.T) {
	app := newMCPApp(t)
	for i := range 10 {
		app.Logger().Info("e", "i", i)
	}
	res, err := app.MCP.CallTool(mcpTestCaller(), "log_recent", map[string]any{"limit": 1_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(res.(map[string]any)["entries"].([]map[string]any)); n > 64 {
		t.Fatalf("entries=%d > ring cap 64", n)
	}
}

func TestMCPMetricsReturnsSnapshot(t *testing.T) {
	res, err := newMCPApp(t).MCP.CallTool(mcpTestCaller(), "log_metrics", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	for _, want := range []string{"post_stop_drops", "sink_write_failures", "webhook_dropped", "webhook_gave_up"} {
		if _, ok := m[want]; !ok {
			t.Errorf("metrics missing %q", want)
		}
	}
}

func newHistoryApp(t *testing.T, seed func(f *os.File)) *framework.App {
	t.Helper()
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("GOFASTR_DEV", "")
	dir := filepath.Join(state, "history")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "server.log"), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	seed(f)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	app, _ := newAppWithLog(t, log.Config{EnableMCP: true, MCPRingSize: 4, Console: log.ConsoleOff}, framework.WithConfig(framework.AppConfig{Name: "history"}))
	return app
}

func filterLogs(t *testing.T, app *framework.App, args map[string]any) (map[string]any, string) {
	t.Helper()
	res, err := app.MCP.CallTool(mcpTestCaller(), "log_filter", args)
	if err != nil {
		t.Fatalf("log_filter: %v", err)
	}
	m := res.(map[string]any)
	var msgs []string
	for _, e := range m["entries"].([]map[string]any) {
		msgs = append(msgs, fmt.Sprint(e["msg"]))
	}
	return m, strings.Join(msgs, ",")
}

func TestLogFilterHistoryFindsMatchesBehindOtherEntries(t *testing.T) {
	app := newHistoryApp(t, func(*os.File) {})
	pad := strings.Repeat("x", 4096)
	for i := range 3 {
		app.Logger().Info(fmt.Sprintf("wanted.%d", i), "request_id", "r1")
		for range 400 {
			app.Logger().Info("other", "pad", pad)
		}
	}
	app.Logger().Info("wanted.ring", "request_id", "r1")
	for limit, want := range map[int]string{1: "wanted.ring", 3: "wanted.1,wanted.2,wanted.ring", 4: "wanted.0,wanted.1,wanted.2,wanted.ring"} {
		res, got := filterLogs(t, app, map[string]any{"request_id": "r1", "historical": true, "limit": limit})
		if got != want || res["history_truncated"] != nil {
			t.Errorf("limit %d: got=%q trunc=%v, want %q nil", limit, got, res["history_truncated"], want)
		}
	}
}

func TestLogFilterSaysWhenHistoryWasCutShort(t *testing.T) {
	const old = `{"level":"INFO","msg":"wanted.old","request_id":"r1"}` + "\n"
	app := newHistoryApp(t, func(f *os.File) {
		_, _ = f.WriteString(old)
		_ = f.Truncate(40 << 20)
		_, _ = f.WriteAt([]byte("\n"), 40<<20)
	})
	app.Logger().Info("wanted.new", "request_id", "r1")
	args := map[string]any{"request_id": "r1", "historical": true, "limit": 2}
	if res, got := filterLogs(t, app, args); got != "wanted.new" || res["history_truncated"] != true {
		t.Errorf("got=%q trunc=%v", got, res["history_truncated"])
	}
	args["limit"] = 1
	if res, _ := filterLogs(t, app, args); res["history_truncated"] != nil {
		t.Errorf("filled limit reported history_truncated=%v", res["history_truncated"])
	}
}

func TestLogFilterSaysWhenItSkippedALongLine(t *testing.T) {
	app := newHistoryApp(t, func(f *os.File) {
		long := `{"msg":"wanted.long","request_id":"r1","blob":"` + strings.Repeat("x", 1<<20) + `"}` + "\n"
		_, _ = f.WriteString(long + `{"msg":"wanted.old","request_id":"r1"}` + "\n")
	})
	args := map[string]any{"request_id": "r1", "historical": true}
	if res, got := filterLogs(t, app, args); got != "wanted.old" || res["history_truncated"] != true || !strings.Contains(fmt.Sprint(res["note"]), "over 1 MiB") {
		t.Errorf("got=%q trunc=%v note=%v", got, res["history_truncated"], res["note"])
	}
	args["limit"] = 1
	if res, _ := filterLogs(t, app, args); res["history_truncated"] != nil {
		t.Errorf("filled limit reported history_truncated=%v", res["history_truncated"])
	}
}

func TestLogFilterSaysWhenABackupHoldsOlderEntries(t *testing.T) {
	app := newHistoryApp(t, func(f *os.File) {
		if err := os.WriteFile(f.Name()+".1", []byte(`{"msg":"wanted.rotated"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	app.Logger().Info("wanted.new")
	if res, got := filterLogs(t, app, map[string]any{"msg": "wanted", "historical": true}); got != "wanted.new" || res["history_truncated"] != true {
		t.Errorf("got=%q trunc=%v", got, res["history_truncated"])
	}
}

func TestLogToolsKeepCustomLevels(t *testing.T) {
	app := newHistoryApp(t, func(*os.File) {})
	levels := []slog.Level{slog.LevelError + 4, slog.LevelWarn + 1, slog.LevelInfo + 2, slog.LevelInfo}
	for _, tool := range []string{"log_recent", "log_filter"} {
		for _, lv := range levels {
			app.Logger().Log(context.Background(), lv, lv.String())
		}
		res, err := app.MCP.CallTool(mcpTestCaller(), tool, map[string]any{"level": "WARN", "limit": 4})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range res.(map[string]any)["entries"].([]map[string]any) {
			got = append(got, fmt.Sprint(e["level"]))
		}
		if want := []string{"ERROR+4", "WARN+1"}; !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", tool, got, want)
		}
	}
}

func TestLogFilterOverHistoryAnswersAnEmptyList(t *testing.T) {
	app := newHistoryApp(t, func(*os.File) {})
	app.Logger().Info("other")
	res, _ := filterLogs(t, app, map[string]any{"msg": "nowhere", "historical": true})
	if got := res["entries"].([]map[string]any); got == nil || len(got) != 0 {
		t.Errorf("entries = %#v, want empty list", got)
	}
}

// --- Load tests (skipped under -short) ---

const (
	loadDuration    = 3 * time.Second
	loadConcurrency = 32
)

type countingSink struct {
	writes atomic.Uint64
	closed atomic.Bool
}

func (c *countingSink) Write([]byte) error {
	if c.closed.Load() {
		return log.ErrSinkClosed
	}
	c.writes.Add(1)
	return nil
}
func (c *countingSink) Close() error { c.closed.Store(true); return nil }

type alwaysFailSink struct{}

func (alwaysFailSink) Write([]byte) error { return errors.New("simulated sink failure") }
func (alwaysFailSink) Close() error       { return nil }

func hammer(t *testing.T, url string, workers int, dur time.Duration) {
	t.Helper()
	tr := &http.Transport{MaxIdleConnsPerHost: workers}
	defer tr.CloseIdleConnections()
	client := &http.Client{Timeout: 2 * time.Second, Transport: tr}
	defer client.CloseIdleConnections()
	deadline := time.Now().Add(dur)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for time.Now().Before(deadline) {
				if resp, err := client.Get(url); err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
			}
		})
	}
	wg.Wait()
}

func TestLoadHappyPath(t *testing.T) {
	if testing.Short() {
		t.Skip("load test; skipped under -short")
	}
	before := runtime.NumGoroutine()
	sink := &countingSink{}
	app, lp := newAppWithLog(t, log.Config{Sinks: []log.Sink{sink}})
	app.Router().Get("/ok", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	hammer(t, srv.URL+"/ok", loadConcurrency, loadDuration)

	if m := lp.Metrics(); m.PostStopDrops != 0 || m.SinkWriteFailures != 0 || sink.writes.Load() == 0 {
		t.Fatalf("happy path metrics=%+v writes=%d", m, sink.writes.Load())
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		runtime.GC()
		if runtime.NumGoroutine()-before <= 16 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("possible goroutine leak: before=%d after=%d", before, runtime.NumGoroutine())
}

func TestLoadSinkAlwaysFails(t *testing.T) {
	if testing.Short() {
		t.Skip("load test; skipped under -short")
	}
	app, lp := newAppWithLog(t, log.Config{Sinks: []log.Sink{alwaysFailSink{}}})
	app.Router().Get("/ok", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	hammer(t, srv.URL+"/ok", loadConcurrency, loadDuration)

	if m := lp.Metrics(); m.SinkWriteFailures == 0 {
		t.Fatalf("failing sink did not advance SinkWriteFailures: %+v", m)
	}
	t0 := time.Now()
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if time.Since(t0) > 2*time.Second {
		t.Fatalf("Shutdown took %v", time.Since(t0))
	}
}

func TestLoadHandlerPanics(t *testing.T) {
	if testing.Short() {
		t.Skip("load test; skipped under -short")
	}
	sink := &countingSink{}
	app, lp := newAppWithLog(t, log.Config{Sinks: []log.Sink{sink}})
	app.Router().Get("/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("intentional") }))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	hammer(t, srv.URL+"/boom", loadConcurrency, loadDuration)
	if m := lp.Metrics(); m.PostStopDrops != 0 || m.SinkWriteFailures != 0 || sink.writes.Load() == 0 {
		t.Fatalf("panic load metrics=%+v writes=%d", m, sink.writes.Load())
	}
}

func TestLoadShutdownDuringTraffic(t *testing.T) {
	if testing.Short() {
		t.Skip("load test; skipped under -short")
	}
	app, lp := newAppWithLog(t, log.Config{Sinks: []log.Sink{&countingSink{}}})
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			default:
				app.Logger().Info("bg work", "k", "v")
			}
		}
	}()
	time.Sleep(200 * time.Millisecond)
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	close(done)
	time.Sleep(50 * time.Millisecond)
	if lp.Metrics().PostStopDrops == 0 {
		t.Errorf("PostStopDrops should advance; metrics=%+v", lp.Metrics())
	}
}
