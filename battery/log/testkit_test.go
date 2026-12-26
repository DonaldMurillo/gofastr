package log

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework"
	"golang.org/x/term"
)

func mustNoErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

func mustLogIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}

func waitUntil(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

type memSink struct {
	mu      sync.Mutex
	entries [][]byte
	closed  bool
}

func (m *memSink) Write(entry []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, append([]byte(nil), entry...))
	return nil
}

func (m *memSink) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}

func (m *memSink) lines() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]byte, len(m.entries))
	for i, e := range m.entries {
		out[i] = append([]byte(nil), e...)
	}
	return out
}

type failingSink struct{ err error }

func (f failingSink) Write([]byte) error { return f.err }
func (f failingSink) Close() error       { return nil }

type discardSink struct{}

func (discardSink) Write([]byte) error { return nil }
func (discardSink) Close() error       { return nil }

type sinkWriter struct{ sink Sink }

func (w sinkWriter) Write(p []byte) (int, error) { return len(p), w.sink.Write(p) }

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

type closeTrackingWriter struct {
	bytes.Buffer
	closed bool
}

func (w *closeTrackingWriter) Close() error { w.closed = true; return nil }

type recordingReporter struct {
	mu      sync.Mutex
	reports []ErrorReport
}

func (r *recordingReporter) Report(rep ErrorReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reports = append(r.reports, rep)
}

func keepAll(map[string]any) bool { return true }

func fanoutEntry(t *testing.T, msg string, args ...any) []byte {
	t.Helper()
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info(msg, args...)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func splitLines(t *testing.T, s string) []string {
	t.Helper()
	mustIf(t, s != "" && !strings.HasSuffix(s, "\n"), "output lacks trailing newline: %q", s)
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func sinkFor(w *bytes.Buffer, color bool) *consoleSink {
	on := color
	return ConsoleSink(ConsoleOpts{Writer: w, Color: &on}).(*consoleSink)
}

func consoleLine(t *testing.T, args ...any) string {
	t.Helper()
	var buf bytes.Buffer
	slog.New(newFanoutHandler([]Sink{sinkFor(&buf, false)}, nil)).Info("m", args...)
	return strings.TrimSuffix(buf.String(), "\n")
}

func termIsTTY() bool { return term.IsTerminal(int(os.Stderr.Fd())) }

func hasConsoleSink(p *Plugin) bool {
	h := p.handler.Load()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.sinks {
		if _, ok := s.(*consoleSink); ok {
			return true
		}
	}
	return false
}

func newConsoleApp(t *testing.T, cfg Config) (*framework.App, *Plugin) {
	t.Helper()
	p := New(cfg)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.RegisterPlugin(p)
	mustNoErr(t, app.InitPlugins())
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	return app, p
}

func newLogMCPApp(t *testing.T) (*framework.App, *Plugin) {
	t.Helper()
	t.Setenv("GOFASTR_DEV", "")
	t.Setenv("GOFASTR_DEV_MCP", "0")
	return newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, EnableMCP: true, AllowMCPMutation: true, Level: slog.LevelInfo})
}

type roleUser struct{ roles []string }

func (u roleUser) GetRoles() []string { return u.roles }

func callLogTool(app *framework.App, ctx context.Context, name, args string) *mcp.RPCError {
	return app.MCP.HandleRequest(ctx, mcp.Request{
		JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: json.RawMessage(`{"name":"` + name + `","arguments":` + args + `}`),
	}).Error
}

func driveAccess(t *testing.T, method, target string, hdr map[string]string) map[string]any {
	t.Helper()
	return driveAccessTrust(t, method, target, hdr, false)
}

func driveAccessTrust(t *testing.T, method, target string, hdr map[string]string, trustXFF bool) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	h := accessMiddleware(slog.New(slog.NewJSONHandler(&buf, nil)), trustXFF)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	var entry map[string]any
	mustNoErr(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry))
	return entry
}

func hasRawC0(s string) bool {
	for i := range len(s) {
		if (s[i] < 0x20 && s[i] != '\t' && s[i] != '\n') || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func hasInvisibleLogChar(s string) bool {
	for _, r := range s {
		switch {
		case r >= 0x80 && r <= 0x9F, r >= 0x200B && r <= 0x200F, r == 0xFEFF, r == 0x2060,
			r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
			return true
		}
	}
	return false
}
