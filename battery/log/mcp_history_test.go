package log_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/log"
	"github.com/DonaldMurillo/gofastr/framework"
)

// newHistoryApp runs the default file sink, with a ring of four entries,
// over a log file that starts as seed leaves it.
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
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "history"}))
	app.RegisterPlugin(log.New(log.Config{EnableMCP: true, MCPRingSize: 4, Console: log.ConsoleOff}))
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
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

	for limit, want := range map[int]string{
		1: "wanted.ring",
		3: "wanted.1,wanted.2,wanted.ring",
		4: "wanted.0,wanted.1,wanted.2,wanted.ring",
	} {
		res, got := filterLogs(t, app, map[string]any{"request_id": "r1", "historical": true, "limit": limit})
		if got != want {
			t.Errorf("limit %d: entries = %q, want %q", limit, got, want)
		}
		if res["history_truncated"] != nil {
			t.Errorf("limit %d: history_truncated = %v over a file read to its start", limit, res["history_truncated"])
		}
	}
}

func TestLogFilterSaysWhenHistoryWasCutShort(t *testing.T) {
	const old = `{"level":"INFO","msg":"wanted.old","request_id":"r1"}` + "\n"
	app := newHistoryApp(t, func(f *os.File) {
		if _, err := f.WriteString(old); err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(40 << 20); err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt([]byte("\n"), 40<<20); err != nil {
			t.Fatal(err)
		}
	})
	app.Logger().Info("wanted.new", "request_id", "r1")

	args := map[string]any{"request_id": "r1", "historical": true, "limit": 2}
	res, got := filterLogs(t, app, args)
	if got != "wanted.new" || res["history_truncated"] != true {
		t.Errorf("entries = %q, history_truncated = %v; want wanted.new and true", got, res["history_truncated"])
	}
	args["limit"] = 1
	if res, _ := filterLogs(t, app, args); res["history_truncated"] != nil {
		t.Errorf("a filled limit reports history_truncated = %v", res["history_truncated"])
	}
}

// The search skips a line over 1 MiB, so a trace by request ID must not read
// as complete when such a line may belong to it.
func TestLogFilterSaysWhenItSkippedALongLine(t *testing.T) {
	app := newHistoryApp(t, func(f *os.File) {
		long := `{"msg":"wanted.long","request_id":"r1","blob":"` + strings.Repeat("x", 1<<20) + `"}` + "\n"
		if _, err := f.WriteString(long + `{"msg":"wanted.old","request_id":"r1"}` + "\n"); err != nil {
			t.Fatal(err)
		}
	})
	args := map[string]any{"request_id": "r1", "historical": true}
	res, got := filterLogs(t, app, args)
	if note := fmt.Sprint(res["note"]); got != "wanted.old" || res["history_truncated"] != true || !strings.Contains(note, "over 1 MiB") {
		t.Errorf("entries = %q, history_truncated = %v, note = %q; want wanted.old, true and the skipped line named", got, res["history_truncated"], note)
	}
	args["limit"] = 1
	if res, _ := filterLogs(t, app, args); res["history_truncated"] != nil {
		t.Errorf("a filled limit reports history_truncated = %v", res["history_truncated"])
	}
}

func TestLogFilterSaysWhenABackupHoldsOlderEntries(t *testing.T) {
	app := newHistoryApp(t, func(f *os.File) {
		if err := os.WriteFile(f.Name()+".1", []byte(`{"msg":"wanted.rotated"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	app.Logger().Info("wanted.new")
	res, got := filterLogs(t, app, map[string]any{"msg": "wanted", "historical": true})
	if got != "wanted.new" || res["history_truncated"] != true {
		t.Errorf("entries = %q, history_truncated = %v; want wanted.new and true", got, res["history_truncated"])
	}
}

func TestLogToolsKeepCustomLevels(t *testing.T) {
	app := newHistoryApp(t, func(*os.File) {})
	ctx := context.Background()
	levels := []slog.Level{slog.LevelError + 4, slog.LevelWarn + 1, slog.LevelInfo + 2, slog.LevelInfo}
	for _, tool := range []string{"log_recent", "log_filter"} {
		for _, lv := range levels {
			app.Logger().Log(ctx, lv, lv.String())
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
			t.Errorf("%s at level WARN = %v, want %v", tool, got, want)
		}
	}
}

func TestLogFilterOverHistoryAnswersAnEmptyList(t *testing.T) {
	app := newHistoryApp(t, func(*os.File) {})
	app.Logger().Info("other")
	res, _ := filterLogs(t, app, map[string]any{"msg": "nowhere", "historical": true})
	if got := res["entries"].([]map[string]any); got == nil || len(got) != 0 {
		t.Errorf("entries = %#v, want an empty list", got)
	}
}
