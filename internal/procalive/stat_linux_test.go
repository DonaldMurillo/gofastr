//go:build linux

package procalive

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestNonPositivePIDIsNotAlive(t *testing.T) {
	for _, pid := range []int{0, -1} {
		if Alive(pid) || Identify(pid).Alive() {
			t.Errorf("pid %d read as alive", pid)
		}
	}
}

// kill(1, 0) fails with EPERM for a user other than root, and pid 1 is running.
func TestAnotherUsersProcessIsAlive(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may signal pid 1")
	}
	if !Alive(1) {
		t.Fatal("pid 1, another user's process, read as gone")
	}
}

// A command name holding ") Z" must not read as the zombie state field.
func TestCommandNameCannotFakeTheState(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	bin := filepath.Join(t.TempDir(), "x) Z y")
	if err := os.Symlink(sleep, bin); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(bin, "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	if !Alive(child.Process.Pid) {
		t.Fatal("a running child named \"x) Z y\" read as gone")
	}
}

// The start value is field 22: a child started later than this process reads a later start.
func TestStartValueIsTheStartTime(t *testing.T) {
	self := startTime(os.Getpid())
	time.Sleep(50 * time.Millisecond)
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	if got := startTime(child.Process.Pid); self == 0 || got <= self {
		t.Fatalf("child start %d, this process %d; want a later child", got, self)
	}
}
