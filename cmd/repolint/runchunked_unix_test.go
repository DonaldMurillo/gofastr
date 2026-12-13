//go:build !windows

package main

import (
	"os"
	"syscall"
)

// dieAsIfKilledByTerm ends the recorder the way a tool killed by SIGTERM
// ends, which the shell reports as 128 plus the signal number.
func dieAsIfKilledByTerm() {
	_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	os.Exit(143)
}
