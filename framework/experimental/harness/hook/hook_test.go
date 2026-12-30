package hook

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/childexit/childexittest"
)

func skipWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
}
func runSingle(t *testing.T, h Hook) Result {
	t.Helper()
	r := New()
	if err := r.Register(h); err != nil {
		t.Fatal(err)
	}
	return r.Run(context.Background(), h.Event, nil)[0]
}
func TestRunOK(t *testing.T) {
	skipWindows(t)
	if res := runSingle(t, Hook{Event: EventSessionStart, Command: "echo hi", Source: "user"}); res.ExitCode != 0 || res.TimedOut || !strings.Contains(res.Output, "hi") {
		t.Errorf("res = %+v", res)
	}
}
func TestRunNonZeroExit(t *testing.T) {
	skipWindows(t)
	if res := runSingle(t, Hook{Event: EventPostToolUse, Command: "exit 3", Source: "user"}); res.ExitCode != 3 {
		t.Errorf("exit = %d", res.ExitCode)
	}
}
func TestRunReportsItsOwnExitWithAProgramLeftRunning(t *testing.T) {
	skipWindows(t)
	for _, h := range []struct {
		event Event
		exit  int
	}{{EventSessionStart, 0}, {EventSessionStart, 3}, {EventPreToolUse, 0}, {EventPreToolUse, 3}} {
		t.Run(string(h.event)+"/"+strconv.Itoa(h.exit), func(t *testing.T) {
			t.Parallel()
			res := runSingle(t, Hook{Event: h.event, Command: "sleep 60 & echo $!; exit " + strconv.Itoa(h.exit), Source: "user"})
			childexittest.WantRunning(t, res.Output)
			if res.ExitCode != h.exit || res.TimedOut {
				t.Errorf("exit=%d timedOut=%v", res.ExitCode, res.TimedOut)
			}
		})
	}
}
func TestRunTimeout(t *testing.T) {
	skipWindows(t)
	if !runSingle(t, Hook{Event: EventSessionStart, Command: "sleep 5", Timeout: 100 * time.Millisecond, Source: "user"}).TimedOut {
		t.Error("expected TimedOut")
	}
}
func TestProjectHookSkippedByDefault(t *testing.T) {
	r := New()
	if err := r.Register(Hook{Event: EventSessionStart, Command: "echo bad", Source: "project"}); err != nil || len(r.HooksFor(EventSessionStart)) != 0 {
		t.Fatalf("err=%v hooks=%v", err, r.HooksFor(EventSessionStart))
	}
}
func TestProjectHookAllowedWithFlag(t *testing.T) {
	r := New()
	r.AllowProjectHooks = true
	if err := r.Register(Hook{Event: EventSessionStart, Command: "echo ok", Source: "project"}); err != nil || len(r.HooksFor(EventSessionStart)) != 1 {
		t.Fatalf("err=%v hooks=%v", err, r.HooksFor(EventSessionStart))
	}
}
func TestDefaultTimeouts(t *testing.T) {
	for e, secs := range map[Event]int{EventSessionStart: 5, EventUserPromptSubmit: 5, EventStop: 5, EventPreToolUse: 30, EventPostToolUse: 30, EventCompact: 60} {
		if int(DefaultTimeout(e).Seconds()) != secs {
			t.Errorf("DefaultTimeout(%q) != %ds", e, secs)
		}
	}
}
func TestHookRegisterNegativeTimeoutRejected(t *testing.T) {
	if err := New().Register(Hook{Event: EventPreToolUse, Command: "true", Timeout: -time.Second}); err == nil || !strings.Contains(err.Error(), "Timeout") {
		t.Fatalf("err = %v", err)
	}
}
func TestHookRegisterZeroTimeoutKeepsDefault(t *testing.T) {
	r := New()
	if err := r.Register(Hook{Event: EventPreToolUse, Command: "true"}); err != nil || len(r.HooksFor(EventPreToolUse)) != 1 {
		t.Fatalf("err=%v hooks=%d", err, len(r.HooksFor(EventPreToolUse)))
	}
}
func TestRunTimeoutReturnsPromptly(t *testing.T) {
	skipWindows(t)
	start := time.Now()
	if res := runSingle(t, Hook{Event: EventPreToolUse, Command: "sleep 30", Timeout: 100 * time.Millisecond, Source: "user"}); !res.TimedOut || time.Since(start) > 2*time.Second {
		t.Fatalf("res=%+v dur=%s", res, time.Since(start))
	}
}
func TestRunOutputCapped(t *testing.T) {
	skipWindows(t)
	if res := runSingle(t, Hook{Event: EventPreToolUse, Command: "head -c 200000 /dev/zero | tr '\\0' x", Source: "user"}); strings.Count(res.Output, "x") != 64*1024 || strings.Count(res.Output, "[hook output truncated]") != 1 {
		t.Fatalf("x=%d markers=%d", strings.Count(res.Output, "x"), strings.Count(res.Output, "[hook output truncated]"))
	}
}
func TestCappedWriterMarksWriteAfterExactFill(t *testing.T) {
	var buf bytes.Buffer
	w := &cappedWriter{w: &buf, max: 4}
	for _, s := range []string{"abcd", "efgh", "ijkl"} {
		_, _ = w.Write([]byte(s))
	}
	if buf.String() != "abcd\n[hook output truncated]\n" {
		t.Fatalf("got %q", buf.String())
	}
}
func TestRunTimeoutKillsTermIgnoringDescendant(t *testing.T) {
	skipWindows(t)
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("needs /proc")
	}
	pidfile, start := filepath.Join(t.TempDir(), "pid"), time.Now()
	res := runSingle(t, Hook{Event: EventPreToolUse, Command: `trap "" TERM; sleep 30 & echo $! > ` + pidfile + `; wait`, Timeout: 200 * time.Millisecond, Source: "user"})
	if !res.TimedOut || time.Since(start) > 7200*time.Millisecond {
		t.Fatalf("res=%+v elapsed=%v", res, time.Since(start))
	}
	raw, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if p, err := os.FindProcess(pid); err == nil && procAlive(pid) {
			_ = p.Kill()
		}
	})
	for deadline := time.Now().Add(2 * time.Second); procAlive(pid); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("descendant %d outlived timeout", pid)
		}
	}
}
func procAlive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	i := strings.LastIndexByte(string(b), ')')
	return err == nil && i >= 0 && i+2 < len(b) && b[i+2] != 'Z'
}
func TestRunSucceedsWithEmptyPATH(t *testing.T) {
	skipWindows(t)
	t.Setenv("PATH", "")
	if res := runSingle(t, Hook{Event: EventSessionStart, Command: "exit 0", Source: "user"}); res.ExitCode != 0 || res.TimedOut {
		t.Fatalf("res = %+v", res)
	}
}
func TestRunPreservesHolderStartError(t *testing.T) {
	var logs bytes.Buffer
	prevLog, prevFn := slog.Default(), newHookProcGroup
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	newHookProcGroup = func(*exec.Cmd) (*hookGroup, error) { return nil, errors.New("pipe limit reached") }
	t.Cleanup(func() { slog.SetDefault(prevLog); newHookProcGroup = prevFn })
	if res := runSingle(t, Hook{Event: EventSessionStart, Command: "exit 0", Source: "user"}); res.ExitCode != -1 || !strings.Contains(res.Output, "pipe limit reached") || !strings.Contains(logs.String(), "pipe limit reached") {
		t.Fatalf("res=%+v logs=%s", res, logs.String())
	}
}

func TestResultSummaryAndTrimmedOutput(t *testing.T) {
	for _, tc := range []struct {
		r    Result
		want string
	}{
		{Result{Event: "PreToolUse", Duration: 2 * time.Second, TimedOut: true, ExitCode: -1}, "hook PreToolUse timed out after 2s"},
		{Result{Event: "PreToolUse", Duration: 30 * time.Millisecond, ExitCode: 3}, "hook PreToolUse exit 3 after 30ms"},
		{Result{Event: "Stop", Duration: time.Millisecond}, "hook Stop ok in 1ms"},
	} {
		if got := tc.r.Summary(); got != tc.want {
			t.Errorf("Summary = %q, want %q", got, tc.want)
		}
	}
	r := Result{Output: "abcdef"}
	if r.TrimOutput(6) != "abcdef" || r.TrimOutput(3) != "abc…" || r.TrimOutput(0) != "…" {
		t.Errorf("TrimOutput = %q, %q, %q", r.TrimOutput(6), r.TrimOutput(3), r.TrimOutput(0))
	}
	runner := New()
	for _, h := range []Hook{{Command: "true"}, {Event: "Stop"}} {
		if err := runner.Register(h); err == nil || err.Error() != "hook: Event and Command are required" || len(runner.HooksFor(h.Event)) != 0 {
			t.Errorf("Register(%+v) = %v, want it refused and nothing registered", h, err)
		}
	}
}
