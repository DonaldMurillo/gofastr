//go:build unix

package devcmd

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/procgroup"
)

func TestInterruptKillsBuildChildren(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	build := exec.Command("sh", "-c", `sleep 30 & echo $! > "$1"; wait`, "sh", pidFile)
	interrupt := make(chan struct{})
	go func() {
		for range 200 {
			if b, _ := os.ReadFile(pidFile); len(b) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		close(interrupt)
	}()
	if err := RunBuildWithHeartbeat(build, "test", interrupt); !errors.Is(err, ErrBuildInterrupted) {
		t.Fatalf("want ErrBuildInterrupted, got %v", err)
	}
	pid := must(strconv.Atoi(strings.TrimSpace(string(must(os.ReadFile(pidFile))(t)))))(t)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	for deadline := time.Now().Add(3 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("build child pid %d outlived interrupt", pid)
		}
	}
}

func TestBuildUsesHeldGroup(t *testing.T) {
	build := exec.Command("sh", "-c", "ps -o pgid= -p $$; echo $$")
	var out bytes.Buffer
	build.Stdout = &out
	noErr(t, RunBuildWithHeartbeat(build, "test", make(chan struct{})))
	ids := strings.Fields(out.String())
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("unexpected group/child IDs: %q", out.String())
	}
	pgid := must(strconv.Atoi(ids[0]))(t)
	if err := syscall.Kill(pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("group holder %d survived: %v", pgid, err)
	}
}

func TestBuildStartFailureReleasesHeldGroup(t *testing.T) {
	build := exec.Command(filepath.Join(t.TempDir(), "missing-build"))
	if err := RunBuildWithHeartbeat(build, "test", make(chan struct{})); err == nil {
		t.Fatal("missing build started")
	}
	if build.SysProcAttr == nil || build.SysProcAttr.Pgid <= 0 {
		t.Fatal("build never joined held process group")
	}
	if err := syscall.Kill(build.SysProcAttr.Pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("group holder %d survived failed Start: %v", build.SysProcAttr.Pgid, err)
	}
}

func TestBuildWithoutInterruptKeepsTerminalGroup(t *testing.T) {
	build := exec.Command("sh", "-c", "ps -o pgid= -p $$")
	var out bytes.Buffer
	build.Stdout = &out
	noErr(t, RunBuildWithHeartbeat(build, "test", nil))
	pgid := must(strconv.Atoi(strings.TrimSpace(out.String())))(t)
	parentGroup := must(strconv.Atoi(strings.TrimSpace(string(must(exec.Command("ps", "-o", "pgid=", "-p", strconv.Itoa(os.Getpid())).Output())(t)))))(t)
	if pgid != parentGroup {
		t.Fatalf("group %d, want parent's %d", pgid, parentGroup)
	}
}

func TestBuildGroupSetupFailureReturnsError(t *testing.T) {
	prev := newBuildProcGroup
	sentinel := errors.New("holder fork failed")
	newBuildProcGroup = func() (*procgroup.Group, error) { return nil, sentinel }
	t.Cleanup(func() { newBuildProcGroup = prev })
	build := exec.Command("sh", "-c", "exit 0")
	if err := RunBuildWithHeartbeat(build, "test", make(chan struct{})); !errors.Is(err, sentinel) || build.Process != nil {
		t.Fatalf("err=%v proc=%v", err, build.Process)
	}
}
