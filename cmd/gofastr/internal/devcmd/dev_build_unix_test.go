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

// Interrupting a build killed `go` alone. The compiler, the linker and
// cgo's C toolchain run as its children and kept running, holding the
// output pipe and the CPU. The build runs in a group of its own, and
// the interrupt kills the group.
func TestInterruptKillsBuildChildren(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	// A stand-in for go build: a child that outlives a kill of its parent.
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
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	// Orphaned, the child is reaped by init once it dies.
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the build's child (pid %d) outlived the interrupt", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestBuildUsesHeldGroup(t *testing.T) {
	build := exec.Command("sh", "-c", "ps -o pgid= -p $$; echo $$")
	var out bytes.Buffer
	build.Stdout = &out
	if err := RunBuildWithHeartbeat(build, "test", make(chan struct{})); err != nil {
		t.Fatal(err)
	}
	ids := strings.Fields(out.String())
	if len(ids) != 2 {
		t.Fatalf("build reported %q; want group and child IDs", out.String())
	}
	if ids[0] == ids[1] {
		t.Fatalf("build leads group %s without a holder to reserve it after Wait", ids[0])
	}
	pgid, err := strconv.Atoi(ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("group holder %d survived build cleanup: %v", pgid, err)
	}
}

func TestBuildStartFailureReleasesHeldGroup(t *testing.T) {
	build := exec.Command(filepath.Join(t.TempDir(), "missing-build"))
	if err := RunBuildWithHeartbeat(build, "test", make(chan struct{})); err == nil {
		t.Fatal("missing build unexpectedly started")
	}
	if build.SysProcAttr == nil || build.SysProcAttr.Pgid <= 0 {
		t.Fatal("build never joined a held process group")
	}
	if err := syscall.Kill(build.SysProcAttr.Pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("group holder %d survived failed Start: %v", build.SysProcAttr.Pgid, err)
	}
}

func TestBuildWithoutInterruptKeepsTerminalGroup(t *testing.T) {
	build := exec.Command("sh", "-c", "ps -o pgid= -p $$")
	var out bytes.Buffer
	build.Stdout = &out
	if err := RunBuildWithHeartbeat(build, "test", nil); err != nil {
		t.Fatal(err)
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil {
		t.Fatal(err)
	}
	parent, err := exec.Command("ps", "-o", "pgid=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		t.Fatal(err)
	}
	parentGroup, err := strconv.Atoi(strings.TrimSpace(string(parent)))
	if err != nil {
		t.Fatal(err)
	}
	if pgid != parentGroup {
		t.Fatalf("build without signal owner used group %d, want parent's %d", pgid, parentGroup)
	}
}

func TestBuildGroupSetupFailureReturnsError(t *testing.T) {
	prev := newBuildProcGroup
	sentinel := errors.New("holder fork failed")
	newBuildProcGroup = func() (*procgroup.Group, error) { return nil, sentinel }
	t.Cleanup(func() { newBuildProcGroup = prev })

	build := exec.Command("sh", "-c", "exit 0")
	err := RunBuildWithHeartbeat(build, "test", make(chan struct{}))
	if !errors.Is(err, sentinel) {
		t.Fatalf("RunBuildWithHeartbeat = %v, want %v", err, sentinel)
	}
	if build.Process != nil {
		t.Fatalf("build started with pid %d despite group setup failure", build.Process.Pid)
	}
}
