//go:build wasm

package framework

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// A WebAssembly host starts no processes, so os/exec refuses a process module
// before any of these matter.

func setChildProcessGroup(*exec.Cmd) {}

func processPgid(int) int { return 0 }

func signalProcessGroup(int, syscall.Signal) error {
	return errors.New("a WebAssembly build runs no processes")
}

func runProbeChildBody(ProbeID) int { return 1 }

func hostUIDString() string { return "" }

func probeFileIdentity(*os.File) (dev, ino uint64, ok bool) { return 0, 0, false }
