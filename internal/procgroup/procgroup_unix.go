//go:build unix

// Package procgroup holds a Unix process group open via a lightweight holder
// process so its PGID cannot be reused by the OS before Release sweeps and
// reaps the group.
package procgroup

import (
	"fmt"
	"os/exec"
	"sync"
	"syscall"
)

// Group is a Unix process group led by a holder shell process reading its
// stdin pipe. Only Release reaps the holder, so the group ID stays reserved
// until Release finishes and Signal sends nothing after Release.
type Group struct {
	holder   *exec.Cmd
	mu       sync.Mutex
	released bool
	done     chan struct{}
}

// New starts a holder process in its own process group. Closing the parent
// process also closes the holder's stdin pipe, so the holder exits even if
// the parent crashes without calling Release.
func New() (*Group, error) {
	holder := exec.Command("/bin/sh", "-c", "read line")
	holder.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if _, err := holder.StdinPipe(); err != nil {
		return nil, fmt.Errorf("procgroup: start holder: %w", err)
	}
	if err := holder.Start(); err != nil {
		return nil, fmt.Errorf("procgroup: start holder: %w", err)
	}
	return &Group{holder: holder, done: make(chan struct{})}, nil
}

// PGID returns the holder's process ID, which is the process group ID.
func (g *Group) PGID() int {
	return g.holder.Process.Pid
}

// Done is closed once Release has reaped the holder.
func (g *Group) Done() <-chan struct{} {
	return g.done
}

// Join configures cmd to run inside g's process group.
func (g *Group) Join(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = g.holder.Process.Pid
}

// Signal sends sig to g's process group, or does nothing after Release.
func (g *Group) Signal(sig syscall.Signal) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.released {
		return nil
	}
	return syscall.Kill(-g.holder.Process.Pid, sig)
}

// Release sweeps any remaining members with SIGKILL when sweep is true (or
// kills only the holder otherwise), reaps the holder so the PGID is freed,
// and closes Done. Calling Release more than once is a no-op.
func (g *Group) Release(sweep bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.released {
		return
	}
	if sweep {
		_ = syscall.Kill(-g.holder.Process.Pid, syscall.SIGKILL)
	} else {
		_ = g.holder.Process.Kill()
	}
	_ = g.holder.Wait()
	g.released = true
	close(g.done)
}

// KillHolder terminates the holder without reaping it, leaving it as a zombie
// that still reserves the PGID until Release; used by tests.
func (g *Group) KillHolder() error {
	return g.holder.Process.Kill()
}
