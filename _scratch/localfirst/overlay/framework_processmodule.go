//go:build js

package framework

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// A browser starts no child processes, so every probe is unreachable.
func runProbeChildBody(id ProbeID) int {
	fmt.Println(probeOutUnreachable + " no child processes in a browser")
	return 0
}

func hostUIDString() string { return "browser" }

func probeFileIdentity(*os.File) (dev, ino uint64, ok bool) { return 0, 0, false }

func setChildProcessGroup(*exec.Cmd) {}

func processPgid(pid int) int { return pid }

func signalProcessGroup(int, syscall.Signal) error {
	return errors.New("framework: no process groups in a browser")
}
