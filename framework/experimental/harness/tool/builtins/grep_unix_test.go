//go:build unix

package builtins

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

func runGrepBounded(t *testing.T, args map[string]any) *tool.ToolResult {
	t.Helper()
	done := make(chan *tool.ToolResult, 1)
	go func() {
		res, _ := Grep{}.Run(context.Background(), mustCall(t, args), nil)
		done <- res
	}()
	select {
	case res := <-done:
		return res
	case <-time.After(3 * time.Second):
		t.Fatal("Grep blocked on FIFO")
		return nil
	}
}

func TestGrepSkipsFIFO(t *testing.T) {
	dir := t.TempDir()
	mustOK(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("needle\n"), 0o600))
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Skip("mkfifo:", err)
	}
	mustOK(t, os.Symlink(filepath.Join(dir, "pipe"), filepath.Join(dir, "link")))
	if res := runGrepBounded(t, map[string]any{"pattern": "needle", "path": dir}); res == nil || !strings.Contains(res.Content[0].Text, "a.txt:1: needle") {
		t.Fatalf("result = %+v", res)
	}
}

func TestGrepRefusesFIFOPath(t *testing.T) {
	p := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip("mkfifo:", err)
	}
	if res := runGrepBounded(t, map[string]any{"pattern": "x", "path": p}); res == nil || !res.IsError {
		t.Fatalf("result = %+v, want error", res)
	}
}

func TestBashOutputWaitCoversASandboxedCommand(t *testing.T) {
	old := bashWaitDelay
	bashWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { bashWaitDelay = old })
	b := bashImpl{SandboxFn: func(c *exec.Cmd) *exec.Cmd {
		wrapped := exec.CommandContext(t.Context(), "/usr/bin/env", c.Args...)
		wrapped.Dir, wrapped.Env = c.Dir, c.Env
		return wrapped
	}}
	start := time.Now()
	if _, err := b.Run(t.Context(), mustCall(t, map[string]any{"cmd": "sleep 6 & echo started"}), nil); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("Bash waited %v for a background child of a sandboxed command", took)
	}
}
