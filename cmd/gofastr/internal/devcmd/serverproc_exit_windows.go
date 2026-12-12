//go:build windows

package devcmd

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func processExited(p *os.Process) bool {
	if isProcessDone(p) {
		return true
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(p.Pid))
	if err != nil {
		return isProcessDone(p) || errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer windows.CloseHandle(h)
	event, err := windows.WaitForSingleObject(h, 0)
	return isProcessDone(p) || (err == nil && event == windows.WAIT_OBJECT_0)
}

func isProcessDone(p *os.Process) bool {
	err := p.Signal(syscall.Signal(0))
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.EINVAL)
}
