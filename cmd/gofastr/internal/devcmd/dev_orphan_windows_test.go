//go:build windows

package devcmd

import (
	"bufio"
	"fmt"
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

func TestDevOrphanChildHelper(t *testing.T) {
	if os.Getenv(orphanChildHelperEnv) != "1" {
		t.Skip("helper process")
	}
	time.Sleep(time.Minute)
}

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

func TestAppDiesWithKilledDev(t *testing.T) {
	heldDir := t.TempDir()
	dev := exec.Command(os.Args[0], "-test.run=^TestDevOrphanHelper$")
	dev.Env = append(os.Environ(), orphanHelperEnv+"=1", orphanDirEnv+"="+heldDir)
	stdout := must(dev.StdoutPipe())(t)
	noErr(t, dev.Start())
	t.Cleanup(func() { _ = dev.Process.Kill(); _ = dev.Wait() })
	line := must(bufio.NewReader(stdout).ReadString('\n'))(t)
	pid := must(strconv.Atoi(strings.TrimSpace(line)))(t)
	childHandle := must(windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid)))(t)
	t.Cleanup(func() { _ = windows.TerminateProcess(childHandle, 1); _ = windows.CloseHandle(childHandle) })
	_ = dev.Process.Kill()
	_ = dev.Wait()
	if event, err := windows.WaitForSingleObject(childHandle, 5000); err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("app pid %d still runs after kill (event=%d, err=%v)", pid, event, err)
	}
	noErr(t, os.RemoveAll(heldDir))
}
