package framework

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// roleConfinedApp serves a secret on the app router and runs it as role.
func roleConfinedApp(t *testing.T, role Role) (addr string, stop func(), reached *atomic.Int32) {
	t.Helper()
	reached = &atomic.Int32{}
	secret := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "secret "+r.Method+" "+r.URL.Path)
	})
	app := NewApp(WithRole(role), WithMCP(), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	app.startupOutput = &bytes.Buffer{}
	app.Router().Get("/admin/secret", secret)
	app.Router().Get("/api/widgets", secret)
	app.Router().Post("/api/widgets", secret)
	addr, stop = startOnRandomPort(t, app)
	return addr, stop, reached
}

// rawTarget sends a request line exactly as written, so no client-side
// path cleaning stands between the attack and the server.
func rawTarget(t *testing.T, addr, method, target string, headers ...string) (int, string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", method, target, addr)
	for _, h := range headers {
		sb.WriteString(h + "\r\n")
	}
	sb.WriteString("\r\n")
	if _, err := io.WriteString(conn, sb.String()); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("%s %s: read response: %v", method, target, err)
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	return res.StatusCode, string(body)
}

func TestAgentMuxServesOnlyItsPaths(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	addr, stop, reached := roleConfinedApp(t, RoleAgent)
	defer stop()
	// The documented surface still answers.
	if code, _ := rawTarget(t, addr, "GET", "/healthz"); code != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", code)
	}
	for _, tc := range []struct{ method, target string }{
		{"GET", "/mcp/../admin/secret"},
		{"GET", "/mcp/%2e%2e/admin/secret"},
		{"GET", "/mcp/.%2e/admin/secret"},
		{"GET", "/mcp/%2e./admin/secret"},
		{"GET", "/mcp/..%2fadmin%2fsecret"},
		{"GET", "/mcp/%2f..%2fadmin%2fsecret"},
		{"GET", "/mcp/%252e%252e/admin/secret"},
		{"GET", "//mcp/../admin/secret"},
		{"GET", "/mcp/;/../admin/secret"},
		{"GET", "/mcp/..;/admin/secret"},
		{"GET", "/mcp/./../admin/secret"},
		{"GET", "/mcp/a/../../admin/secret"},
		{"GET", "/mcp/.."},
		{"GET", "/mcp/../"},
		{"GET", "/mcp/../admin/.."},
		{"GET", "/mcp%2f..%2fadmin%2fsecret"},
		{"GET", "/%6dcp/../admin/secret"},
		{"GET", "http://" + addr + "/admin/secret"},
		{"GET", "http://evil.example/mcp/../admin/secret"},
		{"POST", "/mcp/../api/widgets"},
		{"CONNECT", addr},
		{"CONNECT", "/admin/secret"},
	} {
		before := reached.Load()
		code, body := rawTarget(t, addr, tc.method, tc.target)
		if strings.Contains(body, "secret ") || reached.Load() != before {
			t.Errorf("%s %s reached a route outside the agent surface: %d %q", tc.method, tc.target, code, body)
		}
	}
}

func TestWorkerMuxServesOnlyHealth(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	addr, stop, reached := roleConfinedApp(t, RoleWorker)
	defer stop()
	if code, _ := rawTarget(t, addr, "GET", "/readyz"); code < 200 || code > 399 {
		t.Fatalf("GET /readyz = %d", code)
	}
	for _, tc := range []struct{ method, target string }{
		{"GET", "/healthz/../admin/secret"},
		{"GET", "/healthz/..%2fadmin%2fsecret"},
		{"GET", "/healthz%2f..%2fadmin%2fsecret"},
		{"GET", "/healthz/..;/admin/secret"},
		{"GET", "/healthz/;/../admin/secret"},
		{"GET", "/healthz/./../admin/secret"},
		{"GET", "//healthz/../admin/secret"},
		{"GET", "/readyz/../api/widgets"},
		{"GET", "/healthz/.."},
		{"GET", "http://" + addr + "/admin/secret"},
		{"CONNECT", addr},
	} {
		before := reached.Load()
		code, body := rawTarget(t, addr, tc.method, tc.target)
		if strings.Contains(body, "secret ") || reached.Load() != before {
			t.Errorf("%s %s reached a route outside the health surface: %d %q", tc.method, tc.target, code, body)
		}
	}
}
