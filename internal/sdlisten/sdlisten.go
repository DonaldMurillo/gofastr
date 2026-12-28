// Package sdlisten takes the listening socket systemd's socket activation
// opened for this process.
package sdlisten

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
)

// Marker is a string every binary that links this package holds.
const Marker = "gofastr:systemd-socket-v1"

const firstFD = 3

// Inherited returns the socket passed to this process, or nil when there
// is none, and clears the variables that passed it.
func Inherited() (net.Listener, error) {
	return inherited(os.Getenv, os.Getpid(), func(fd int) *os.File { return os.NewFile(uintptr(fd), marker()) })
}

func marker() string { return Marker }

func inherited(getenv func(string) string, pid int, open func(fd int) *os.File) (net.Listener, error) {
	if getenv("LISTEN_PID") != strconv.Itoa(pid) {
		return nil, nil
	}
	n, err := strconv.Atoi(getenv("LISTEN_FDS"))
	if err != nil || n < 1 {
		return nil, nil
	}
	_ = os.Unsetenv("LISTEN_PID")
	_ = os.Unsetenv("LISTEN_FDS")
	_ = os.Unsetenv("LISTEN_FDNAMES")
	if n > 1 {
		return nil, fmt.Errorf("sdlisten: %d sockets were passed and one is served: give the unit one ListenStream", n)
	}
	f := open(firstFD)
	if f == nil {
		return nil, errors.New("sdlisten: descriptor 3 is not open")
	}
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, fmt.Errorf("sdlisten: descriptor 3 is not a listening socket: %w", err)
	}
	return ln, nil
}
