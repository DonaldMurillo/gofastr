//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// killTreeOnCancel starts go test in a process group of its own and kills
// the whole group on cancel, so the test binary it runs dies with it
// instead of running on to its -timeout.
func killTreeOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
