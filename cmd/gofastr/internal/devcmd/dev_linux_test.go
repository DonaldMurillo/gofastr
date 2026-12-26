//go:build linux

package devcmd

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
)

const orphanHelperEnv = "GOFASTR_TEST_DEV_ORPHAN_HELPER"

func TestDevOrphanHelper(t *testing.T) {
	if os.Getenv(orphanHelperEnv) != "1" {
		t.Skip("helper process")
	}
	app := exec.Command("sleep", "60")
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
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no sleep binary")
	}
	dev := exec.Command(os.Args[0], "-test.run=^TestDevOrphanHelper$")
	dev.Env = append(os.Environ(), orphanHelperEnv+"=1")
	stdout := must(dev.StdoutPipe())(t)
	noErr(t, dev.Start())
	t.Cleanup(func() { _ = dev.Process.Kill(); _ = dev.Wait() })
	line := must(bufio.NewReader(stdout).ReadString('\n'))(t)
	pid := must(strconv.Atoi(strings.TrimSpace(line)))(t)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	_ = dev.Process.Kill()
	_ = dev.Wait()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !processLive(pid) {
			return
		}
	}
	t.Fatalf("app pid %d still runs after SIGKILL", pid)
}

func processLive(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i < 0 || i+2 >= len(s) || s[i+2] != 'Z'
}

func TestBuildAndServeTiesTheAppToTheLoop(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "main.go"), "package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(time.Minute) }\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module devtie\n\ngo 1.21\n")
	rt := must(isolation.Resolve(dir))(t)
	t.Cleanup(func() { _ = os.Remove(DevServerBinaryPath(rt)) })
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", "localhost:0", rt, true, nil)
	mu.Lock()
	app := *cmd
	mu.Unlock()
	defer KillServer(mu, cmd)
	if !ok || app == nil {
		t.Fatal("app did not start")
	}
	if app.SysProcAttr == nil || app.SysProcAttr.Pdeathsig != syscall.SIGTERM {
		t.Errorf("app started without parent-death signal: %+v", app.SysProcAttr)
	}
}
