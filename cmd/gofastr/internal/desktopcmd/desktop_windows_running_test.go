//go:build windows

package desktopcmd

import (
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWindowsBuildKeepsARunningBuild(t *testing.T) {
	const child = "GOFASTR_TEST_RUNNING_BUILD"
	if os.Getenv(child) != "" {
		os.Stdout.WriteString("running")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	out := windowsStage(t, "1", "helper 1")
	exe := filepath.Join(out, "Notes.exe")
	if err := os.WriteFile(exe, program, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestWindowsBuildKeepsARunningBuild$")
	cmd.Env = append(os.Environ(), child+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if _, err := io.ReadFull(stdout, make([]byte, len("running"))); err != nil {
		t.Fatal(err)
	}

	before := treeContents(t, out)
	if err := installWindowsDesktop(windowsStage(t, "2", "helper 2"), out, "Notes"); err == nil {
		t.Fatal("replaced a running executable")
	}
	if !maps.Equal(treeContents(t, out), before) {
		t.Error("the refused build changed the running one")
	}

	stdin.Close()
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := installWindowsDesktop(windowsStage(t, "2", "helper 2"), out, "Notes"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(exe); err != nil || string(got) != "exe 2" {
		t.Fatalf("Notes.exe = %.20q, %v; want the new build once the old one quit", got, err)
	}
}
