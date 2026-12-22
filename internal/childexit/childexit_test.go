package childexit

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/childexit/childexittest"
)

func shell(t *testing.T, ctx context.Context, script string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Stdout = &out
	return cmd, &out
}

// A child that leaves a program holding its output ended the way its own
// exit status says, and what it printed is kept.
func TestALeftRunningProgramDoesNotChangeTheExit(t *testing.T) {
	for exit, want := range map[string]int{"0": 0, "3": 3} {
		cmd, out := shell(t, context.Background(), "sleep 60 & echo $!; exit "+exit)
		exited := Watch(cmd)
		err := cmd.Run()
		childexittest.WantRunning(t, out.String())
		if exit == "0" && !errors.Is(err, exec.ErrWaitDelay) {
			t.Fatalf("Run = %v, want exec.ErrWaitDelay: the program left running did not hold the output", err)
		}
		code := 0
		if exitErr := (*exec.ExitError)(nil); errors.As(Err(err), &exitErr) {
			code = exitErr.ExitCode()
		} else if Err(err) != nil {
			t.Errorf("exit %s: Err(%v) = %v", exit, err, Err(err))
		}
		if code != want || !exited() {
			t.Errorf("exit %s: code %d, exited %v", exit, code, exited())
		}
	}
}

func TestAStoppedChildDidNotExitByItself(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cmd, _ := shell(t, ctx, "exec sleep 60")
	exited := Watch(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := Err(cmd.Wait()); err == nil || exited() {
		t.Errorf("Wait = %v, exited %v; the context stopped the child", err, exited())
	}

	cmd, _ = shell(t, ctx, "exit 0")
	exited = Watch(cmd)
	if err := Err(cmd.Run()); !errors.Is(err, context.Canceled) || exited() {
		t.Errorf("Run = %v, exited %v; the child never started", err, exited())
	}
}
