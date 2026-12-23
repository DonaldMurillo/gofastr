package log

import (
	"net/http/httptest"
	"slices"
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

func TestAccessLogLeavesOutDevtoolsCallsInDev(t *testing.T) {
	for _, tc := range []struct {
		name, dev, optOut, method, path, header string
		logged                                  bool
	}{
		{name: "the panel's call", dev: "1", method: "POST", path: "/mcp", header: "1"},
		{name: "another MCP client", dev: "1", method: "POST", path: "/mcp", logged: true},
		{name: "the header on another path", dev: "1", method: "POST", path: "/login", header: "1", logged: true},
		{name: "the header on another method", dev: "1", method: "GET", path: "/mcp", header: "1", logged: true},
		{name: "dev tools turned off", dev: "1", optOut: "0", method: "POST", path: "/mcp", header: "1", logged: true},
		{name: "outside dev", method: "POST", path: "/mcp", header: "1", logged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFASTR_DEV", tc.dev)
			t.Setenv("GOFASTR_ENV", "")
			t.Setenv("GOFASTR_DEV_MCP", tc.optOut)
			ring := NewRingSink(10)
			app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
			app.RegisterPlugin(New(Config{Sinks: []Sink{ring}, Console: ConsoleOff}))
			if err := app.InitPlugins(); err != nil {
				t.Fatalf("InitPlugins: %v", err)
			}
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.header != "" {
				req.Header.Set("X-Gofastr-Devtools", tc.header)
			}
			app.Router().ServeHTTP(httptest.NewRecorder(), req)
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
