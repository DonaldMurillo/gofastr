//go:build unix

package main

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

// stopSignals end a run: each one restores the source and exits 130. A
// hangup or Ctrl-\ reaches mutate but not go test, which runs in a group
// of its own, so mutate has to stop it.
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// killTreeOnCancel starts go test in a process group of its own. On
// cancel the group gets SIGINT, on which go waits for its test binary and
// removes its work directory; a group whose go is still running after
// killGrace, or at a second stop signal, is killed.
func killTreeOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		group := -cmd.Process.Pid
		go func() {
			select {
			case <-time.After(killGrace):
			case <-hurry:
			}
			if cmd.Process.Signal(syscall.Signal(0)) == nil {
				_ = syscall.Kill(group, syscall.SIGKILL)
			}
		}()
		return syscall.Kill(group, syscall.SIGINT)
	}
}
