package log

import (
	"cmp"
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
)

// In the dev loop the debug tools auto-enable on a ZERO Config, the
// generated apps rely on this ("livereload for agents"). Outside dev
// the explicit fields stay the only path.
func TestDevLoopAutoEnablesMCPTools(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.RegisterPlugin(New(Config{Sinks: []Sink{discardSink{}}}))
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	got := map[string]bool{}
	for _, tool := range app.MCP.ListTools() {
		got[tool.Name] = true
	}
	for _, want := range []string{"log_recent", "log_filter", "log_metrics", "log_set_level"} {
		if !got[want] {
			t.Errorf("dev loop did not auto-enable %q", want)
		}
	}
}

func TestAccessLogLeavesOutDevtoolsReadsInDev(t *testing.T) {
	for _, tc := range []struct {
		name, dev, tool, args, header string
		explicit, logged              bool
	}{
		{name: "the panel reads the log", dev: "1", tool: "log_filter", header: "1"},
		{name: "another MCP client reads the log", dev: "1", tool: "log_filter", logged: true},
		{name: "the panel's read fails", dev: "1", tool: "log_filter", args: `{"since_ts":"yesterday"}`, header: "1", logged: true},
		{name: "the header on a call that changes the level", dev: "1", tool: "log_set_level", header: "1", logged: true},
		{name: "the header on a call of another tool", dev: "1", tool: "log_metrics", header: "1", logged: true},
		{name: "the header on a tool that does not exist", dev: "1", tool: "nope", header: "1", logged: true},
		{name: "outside dev", tool: "log_filter", header: "1", explicit: true, logged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFASTR_DEV", tc.dev)
			t.Setenv("GOFASTR_ENV", "")
			t.Setenv("GOFASTR_DEV_MCP", "")
			ring := NewRingSink(10)
			app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
			app.RegisterPlugin(New(Config{Sinks: []Sink{ring}, Console: ConsoleOff, EnableMCP: tc.explicit, MCPGate: func(context.Context) error { return nil }}))
			if err := app.InitPlugins(); err != nil {
				t.Fatalf("InitPlugins: %v", err)
			}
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
			if tc.tool == "log_filter" && strings.Contains(res.Body.String(), "entries") == (tc.args != "") {
				t.Fatalf("the call was answered with %d %s", res.Code, res.Body)
			}
			logged := slices.ContainsFunc(ring.SnapshotDecoded(), func(e map[string]any) bool { return e["msg"] == "http.access" })
			if logged != tc.logged {
				t.Errorf("logged = %v, want %v", logged, tc.logged)
			}
		})
	}
}

func TestNoDevNoMCPToolsOnZeroConfig(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.RegisterPlugin(New(Config{Sinks: []Sink{discardSink{}}}))
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	for _, tool := range app.MCP.ListTools() {
		if tool.Name == "log_recent" || tool.Name == "log_set_level" {
			t.Fatalf("zero Config outside dev registered %s", tool.Name)
		}
	}
}
