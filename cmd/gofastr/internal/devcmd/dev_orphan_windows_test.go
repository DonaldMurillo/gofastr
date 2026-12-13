//go:build windows

package devcmd

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const (
	orphanHelperEnv      = "GOFASTR_TEST_DEV_ORPHAN_HELPER"
	orphanChildHelperEnv = "GOFASTR_TEST_DEV_ORPHAN_CHILD"
	orphanDirEnv         = "GOFASTR_TEST_DEV_ORPHAN_DIR"
)

// TestDevOrphanChildHelper stands in for the compiled app started by gofastr dev.
func TestDevOrphanChildHelper(t *testing.T) {
	if os.Getenv(orphanChildHelperEnv) != "1" {
		t.Skip("helper process")
	}
	time.Sleep(time.Minute)
}

// TestDevOrphanHelper stands in for gofastr dev: it ties a child app running
// with cwd in orphanDirEnv to itself through TieToParent, prints the child's
// pid, and waits to be killed.
func TestDevOrphanHelper(t *testing.T) {
	if os.Getenv(orphanHelperEnv) != "1" {
		t.Skip("helper process")
	}
	app := exec.Command(os.Args[0], "-test.run=^TestDevOrphanChildHelper$")
	app.Dir = os.Getenv(orphanDirEnv)
	app.Env = append(os.Environ(), orphanChildHelperEnv+"=1")
	TieToParent(app)
	if err := app.Start(); err != nil {
		fmt.Println("start:", err)
		os.Exit(1)
	}
	fmt.Println(app.Process.Pid)
	go func() { _ = app.Wait() }()
	time.Sleep(time.Minute)
}

// On Windows, killing gofastr dev directly (Process.Kill / TerminateProcess)
// leaves the app it started running and holding its project directory unless
// TieToParent places the tree in a KILL_ON_JOB_CLOSE Job Object.
func TestAppDiesWithKilledDev(t *testing.T) {
	heldDir := t.TempDir()
	dev := exec.Command(os.Args[0], "-test.run=^TestDevOrphanHelper$")
	dev.Env = append(os.Environ(), orphanHelperEnv+"=1", orphanDirEnv+"="+heldDir)
	stdout, err := dev.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := dev.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dev.Process.Kill(); _ = dev.Wait() })

	pid, err := readHelperPID(stdout)
	if err != nil {
		t.Fatal(err)
	}
	childHandle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open child pid %d: %v", pid, err)
	}
	t.Cleanup(func() {
		_ = windows.TerminateProcess(childHandle, 1)
		_ = windows.CloseHandle(childHandle)
	})

	_ = dev.Process.Kill()
	_ = dev.Wait()

	event, err := windows.WaitForSingleObject(childHandle, 5000)
	if err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("app pid %d still runs after its gofastr dev was killed (event=%d, err=%v)", pid, event, err)
	}
	if err := os.RemoveAll(heldDir); err != nil {
		t.Fatalf("project dir still held after child exited: %v", err)
	}
}

func readHelperPID(r io.Reader) (int, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil {
		return 0, fmt.Errorf("helper printed no pid: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		return 0, fmt.Errorf("helper pid %q: %w", line, err)
	}
	return pid, nil
}
