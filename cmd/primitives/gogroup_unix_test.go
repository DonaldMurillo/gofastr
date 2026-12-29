//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A go test cut off by the stop budget left its test binary running, for up
// to go test's own ten minutes, and its work directory on disk.
func TestACutOffGoTestLeavesNothingBehind(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("GOTMPDIR", tmp)
	pidFile := filepath.Join(t.TempDir(), "pid")
	root := fixtureRepo(t, map[string]string{
		"go.mod": "module example.test/m\n\ngo 1.24\n",
		"a/a_test.go": fmt.Sprintf(`package a

import (
	"os"
	"strconv"
	"testing"
	"time"
)

func TestA(t *testing.T) {
	os.WriteFile(%[1]q+".new", []byte(strconv.Itoa(os.Getpid())), 0o600)
	os.Rename(%[1]q+".new", %[1]q)
	time.Sleep(time.Minute)
}
`, pidFile),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	found := make(chan int, 1)
	go func() {
		defer cancel()
		found <- waitForPid(pidFile)
	}()
	if _, err := runGoCommand(ctx, root, "test", "./a"); err == nil {
		t.Fatal("the test ran to its end; want it cut off")
	}
	pid := <-found
	if pid == 0 {
		t.Fatal("the test binary never started")
	}
	if !gone(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("the test binary (pid %d) outlived the go test that was cut off", pid)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("go left %v (%v) in its temporary directory", left, err)
	}
}

// Even when a test binary ignores SIGINT so go is SIGKILL'd after WaitDelay,
// the per-command GOTMPDIR is removed after the process group is killed.
func TestACutOffGoTestCleansUpWhenChildIgnoresSIGINT(t *testing.T) {
	prev := goCommandWaitDelay
	goCommandWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { goCommandWaitDelay = prev })

	tmp := t.TempDir()
	t.Setenv("GOTMPDIR", tmp)
	pidFile := filepath.Join(t.TempDir(), "pid")
	root := fixtureRepo(t, map[string]string{
		"go.mod": "module example.test/m\n\ngo 1.24\n",
		"a/a_test.go": fmt.Sprintf(`package a

import (
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestA(t *testing.T) {
	signal.Ignore(syscall.SIGINT)
	os.WriteFile(%[1]q+".new", []byte(strconv.Itoa(os.Getpid())), 0o600)
	os.Rename(%[1]q+".new", %[1]q)
	time.Sleep(time.Minute)
}
`, pidFile),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	found := make(chan int, 1)
	go func() {
		defer cancel()
		found <- waitForPid(pidFile)
	}()
	if _, err := runGoCommand(ctx, root, "test", "./a"); err == nil {
		t.Fatal("the test ran to its end; want it cut off")
	}
	pid := <-found
	if pid == 0 {
		t.Fatal("the test binary never started")
	}
	if !gone(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("the SIGINT-ignoring test binary (pid %d) outlived the cut-off command", pid)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("cut-off command left %v (%v) in its temporary directory", left, err)
	}
}

func waitForPid(file string) int {
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if data, err := os.ReadFile(file); err == nil {
			pid, _ := strconv.Atoi(string(data))
			return pid
		}
	}
	return 0
}

func gone(pid int) bool {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) || isZombie(pid) {
			return true
		}
	}
	return false
}

func isZombie(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	if _, after, ok := strings.Cut(string(data), ") "); ok && strings.HasPrefix(after, "Z") {
		return true
	}
	return false
}

func TestARelativeTempDirThroughASymlinkIsUsedAndCleaned(t *testing.T) {
	mod := fixtureRepo(t, map[string]string{
		"go.mod": "module example.test/m\n\ngo 1.24\n",
		"a/a.go": "package a\n",
	})
	root := t.TempDir()
	for _, dir := range []string{"elsewhere/target", "elsewhere/tmp"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("elsewhere/target", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	t.Setenv("GOTMPDIR", "")
	t.Setenv("GOENV", "off")
	t.Setenv("TMPDIR", "link/../tmp")
	if out, err := runGoCommand(t.Context(), mod, "build", "./..."); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	left, err := os.ReadDir(filepath.Join(root, "elsewhere", "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestCutOffExtraTestCommandWarnsAndKillsDescendants(t *testing.T) {
	root := t.TempDir()
	pidFile := filepath.Join(root, "child.pid")
	script := "#!/bin/sh\nsleep 60 &\nprintf '%s' \"$!\" > \"$1.new\"\nmv \"$1.new\" \"$1\"\nwait\n"
	if err := os.WriteFile(filepath.Join(root, "spawn.sh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	found := make(chan int, 1)
	go func() {
		defer cancel()
		found <- waitForPid(pidFile)
	}()
	problems, warn := runStopExtraCommands(ctx, root, []string{"sh spawn.sh child.pid"}, nil)
	if len(problems) != 0 {
		t.Fatalf("cut-off extra_tests command should warn, not block: problems=%v", problems)
	}
	if !strings.Contains(warn, "did not finish") {
		t.Fatalf("expected timeout warning, got %q", warn)
	}
	pid := <-found
	if pid == 0 {
		t.Fatal("descendant process never started")
	}
	if !gone(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("descendant process (pid %d) outlived cut-off extra_tests command", pid)
	}
}
