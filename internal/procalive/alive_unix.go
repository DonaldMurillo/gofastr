//go:build !windows

package procalive

import (
	"errors"
	"syscall"
)

// Alive reports whether pid names a running process; EPERM counts as
// running and a zombie as gone.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return !zombie(pid)
}
