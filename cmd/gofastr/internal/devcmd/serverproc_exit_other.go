//go:build !windows

package devcmd

import (
	"errors"
	"os"
	"syscall"
)

func processExited(p *os.Process) bool {
	return errors.Is(p.Signal(syscall.Signal(0)), os.ErrProcessDone)
}
