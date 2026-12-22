package framework

import (
	"io"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

func TestDevLoopToolsFollowTheRecord(t *testing.T) {
	record, err := devstate.NewRecorder(t.TempDir(), "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
	for _, tc := range []struct {
		name, dev, optOut, dir, bind string
		want                         bool
	}{
		{"under gofastr dev", "1", "", record.Dir(), "localhost:8080", true},
		{"opted out", "1", "0", record.Dir(), "localhost:8080", false},
		{"exposed bind", "1", "", record.Dir(), "0.0.0.0:8080", false},
		{"no record", "1", "", "", "localhost:8080", false},
		{"not in dev", "", "", record.Dir(), "localhost:8080", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFASTR_DEV", tc.dev)
			t.Setenv("GOFASTR_DEV_MCP", tc.optOut)
			t.Setenv(devstate.DirEnv, tc.dir)
			a := NewApp(WithMCPIntrospection())
			if err := a.InitPlugins(); err != nil {
				t.Fatal(err)
			}
			a.guardDevMCPBind(tc.bind, "tcp")
			status, output := a.MCP.HasTool(devstate.StatusTool), a.MCP.HasTool(devstate.OutputTool)
			if status != tc.want || output != tc.want {
				t.Errorf("registered: dev_status %v, dev_output %v; want %v", status, output, tc.want)
			}
		})
	}
}

func TestDevStatusShowsNoOutputWithoutTheKey(t *testing.T) {
	record, err := devstate.NewRecorder(t.TempDir(), "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	a := devApp(t, func(*App) { t.Setenv(devstate.DirEnv, record.Dir()) })
	_, _ = io.WriteString(record.Tee(io.Discard), "panic: s3cret\n")
	record.Phase(devstate.Exited, "exit status 2")
	var out devAnswer
	if err := askMCP(t, a, "", "tools/call", map[string]any{"name": devstate.StatusTool, "arguments": map[string]any{}}, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Content) == 0 || !strings.Contains(out.Content[0].Text, devstate.Exited) || strings.Contains(out.Content[0].Text, "s3cret") {
		t.Errorf("SECURITY: [output-disclosure] dev_status without the key = %+v", out)
	}
}
