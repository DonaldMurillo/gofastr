package logging

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func dailyLogName() string { return "harness-" + time.Now().UTC().Format("20060102") + ".log" }

func TestLogJSONShape(t *testing.T) {
	var buf bytes.Buffer
	New(&buf, LevelInfo).WithComponent("engine").Info("hello", "k", "v", "n", 7)
	var rec map[string]any
	if out := buf.String(); !strings.HasSuffix(out, "\n") || json.Unmarshal([]byte(strings.TrimSpace(out)), &rec) != nil || rec["msg"] != "hello" || rec["component"] != "engine" || rec["k"] != "v" {
		t.Fatalf("out=%q rec=%v", out, rec)
	}
}

func TestLevelFiltering(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf, LevelWarn).WithComponent("engine")
	l.Debug("hidden")
	l.Warn("visible")
	if out := buf.String(); strings.Contains(out, "hidden") || !strings.Contains(out, "visible") {
		t.Errorf("unexpected output: %q", out)
	}
}

func TestPerComponentLevel(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf, LevelWarn)
	must(t, l.ApplyOverrides("engine=debug,provider.openrouter=trace"))
	l.WithComponent("engine").Debug("engine-debug")
	l.WithComponent("provider.openrouter").Trace("openrouter-trace")
	l.WithComponent("mcpclient").Debug("mcp-debug")
	if out := buf.String(); !strings.Contains(out, "engine-debug") || !strings.Contains(out, "openrouter-trace") || strings.Contains(out, "mcp-debug") {
		t.Errorf("unexpected output: %q", out)
	}
}

func TestDailyFileWriter(t *testing.T) {
	dir := t.TempDir()
	w, err := NewDailyFileWriter(dir)
	must(t, err)
	defer w.Close()
	_, err = w.Write([]byte("hello\n"))
	must(t, err)
	if got, err := os.ReadFile(filepath.Join(dir, dailyLogName())); err != nil || string(got) != "hello\n" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestParseLevel(t *testing.T) {
	for _, name := range []string{"trace", "debug", "info", "warn", "warning", "error"} {
		if _, err := ParseLevel(name); err != nil {
			t.Errorf("ParseLevel(%q): %v", name, err)
		}
	}
	if _, err := ParseLevel("bogus"); err == nil {
		t.Error("expected error for bogus")
	}
}

// DailyFileWriter refuses a symlinked daily log leaf and tightens a pre-existing weak-mode file to 0600 on append.
func TestDailyWriterRedSymlinkRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	name, dir := dailyLogName(), t.TempDir()
	target := filepath.Join(dir, "target.log")
	must(t, os.WriteFile(target, []byte("attacker-owned\n"), 0o600))
	must(t, os.Symlink(target, filepath.Join(dir, name)))
	w, err := NewDailyFileWriter(dir)
	must(t, err)
	if _, err := w.Write([]byte("harness-log-line\n")); err == nil {
		t.Error("DailyFileWriter.Write followed symlink")
	}
	_ = w.Close()
	if got, err := os.ReadFile(target); err != nil || strings.Contains(string(got), "harness-log-line") {
		t.Errorf("target err=%v content=%q", err, got)
	}

	dir2 := t.TempDir()
	stale := filepath.Join(dir2, name)
	must(t, os.WriteFile(stale, []byte("old\n"), 0o644))
	must(t, os.Chmod(stale, 0o644))
	w2, err := NewDailyFileWriter(dir2)
	must(t, err)
	_, err = w2.Write([]byte("new\n"))
	must(t, err)
	_ = w2.Close()
	if body, err := os.ReadFile(stale); err != nil || !strings.Contains(string(body), "new") {
		t.Fatalf("append err=%v body=%q", err, body)
	}
	if fi, err := os.Stat(stale); err != nil || fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("daily log stat=%v err=%v, want owner-only", fi, err)
	}
}
