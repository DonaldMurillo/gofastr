package builtins

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/childexit/childexittest"
)

func skipNonUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Bash tests require /bin/sh; skipping on Windows")
	}
}

func TestBashEcho(t *testing.T) {
	skipNonUnix(t)
	res, err := (Bash{}).Run(context.Background(), mustCall(t, map[string]any{
		"cmd": "echo hi",
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %+v", res)
	}
	if got := res.Content[0].Text; !strings.Contains(got, "hi") {
		t.Errorf("output = %q", got)
	}
}

func TestBashBlocklist(t *testing.T) {
	skipNonUnix(t)
	for _, banned := range DefaultBashBlocklist {
		res, _ := (Bash{}).Run(context.Background(), mustCall(t, map[string]any{
			"cmd": banned + " find-generic-password -s gofastr -w",
		}), nil)
		if !res.IsError {
			t.Errorf("Bash allowed banned command %q", banned)
		}
	}
}

func TestBashExitCodeSurfaced(t *testing.T) {
	skipNonUnix(t)
	res, _ := (Bash{}).Run(context.Background(), mustCall(t, map[string]any{
		"cmd": "exit 7",
	}), nil)
	if !res.IsError {
		t.Fatal("expected error on non-zero exit")
	}
	if !strings.Contains(res.Content[0].Text, "exit code 7") {
		t.Errorf("output missing exit code: %q", res.Content[0].Text)
	}
}

func TestBashTimeout(t *testing.T) {
	skipNonUnix(t)
	res, _ := (Bash{}).Run(context.Background(), mustCall(t, map[string]any{
		"cmd":        "sleep 5",
		"timeout_ms": 100,
	}), nil)
	if !res.IsError {
		t.Fatal("expected timeout error")
	}
	if !strings.Contains(res.Content[0].Text, "timeout") {
		t.Errorf("output missing timeout: %q", res.Content[0].Text)
	}
}

// A backgrounded child holding the output pipe cannot outlive the
// timeout: killing only sh left Run waiting on the pipe for the child's
// whole life (2026-10-27 H4).
func TestBashTimeoutEndsPipeHolder(t *testing.T) {
	skipNonUnix(t)
	start := time.Now()
	res, _ := (Bash{}).Run(context.Background(), mustCall(t, map[string]any{
		"cmd":        "sleep 30 & wait",
		"timeout_ms": 100,
	}), nil)
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("Run returned after %s; the timeout was 100ms", took)
	}
	if !res.IsError || !strings.Contains(res.Content[0].Text, "timeout") {
		t.Fatalf("expected a timeout error, got %+v", res)
	}
}

// A command that starts a dev server with & and exits has finished: its own
// exit status is the result, with what it printed, even when the timeout
// passes while Bash waits for the output the server still holds.
func TestBashReportsItsOwnExitWithAProgramLeftRunning(t *testing.T) {
	skipNonUnix(t)
	old := bashWaitDelay
	bashWaitDelay = 4 * time.Second
	t.Cleanup(func() { bashWaitDelay = old })
	for name, tc := range map[string]struct {
		cmd       string
		timeoutMs int
		want      string
	}{
		"worked":                     {"sleep 60 & echo $!", 0, ""},
		"failed":                     {"sleep 60 & echo $!; exit 3", 0, "Bash: exit code 3\nOutput:\n"},
		"worked, then timeout spent": {"sleep 60 & echo $!", 3000, ""},
		"failed, then timeout spent": {"sleep 60 & echo $!; exit 3", 3000, "Bash: exit code 3\nOutput:\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, err := (Bash{}).Run(context.Background(), mustCall(t, map[string]any{"cmd": tc.cmd, "timeout_ms": tc.timeoutMs}), nil)
			if err != nil {
				t.Fatal(err)
			}
			got := res.Content[0].Text
			pid := got[strings.LastIndexByte(strings.TrimSpace(got), '\n')+1:]
			childexittest.WantRunning(t, pid)
			if got != tc.want+pid || res.IsError != (tc.want != "") {
				t.Errorf("IsError %v, %q; want %q and the output", res.IsError, got, tc.want)
			}
		})
	}
}

func TestLeadingCommand(t *testing.T) {
	cases := map[string]string{
		"ls -la":            "ls",
		"  cat file":        "cat",
		"echo;hi":           "echo;hi", // not split on `;`, tokenize on whitespace only
		";security delete":  "security",
		"|secret-tool find": "secret-tool",
		"(echo a)":          "echo",
	}
	for in, want := range cases {
		if got := leadingCommand(in); got != want {
			t.Errorf("leadingCommand(%q) = %q, want %q", in, got, want)
		}
	}
}
