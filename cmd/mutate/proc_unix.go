//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// stopSignals end a run: each one restores the source and exits 130. A
// hangup or Ctrl-\ reaches mutate but not go test, which runs in a group
// of its own, so mutate has to stop it.
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// processGroup is the process group one go test runs in. A holder process
// leads it and only release reaps the holder, so the group id cannot be
// reused before release, and signal sends nothing after it.
type processGroup struct {
	holder   *exec.Cmd
	mu       sync.Mutex
	released bool
	done     chan struct{}
}

func newProcessGroup() (*processGroup, error) {
	holder := exec.Command("sh", "-c", "read line")
	holder.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// The holder reads its stdin until mutate closes it, so it also ends
	// when mutate dies without a release.
	if _, err := holder.StdinPipe(); err != nil {
		return nil, fmt.Errorf("start the go test's process group: %w", err)
	}
	if err := holder.Start(); err != nil {
		return nil, fmt.Errorf("start the go test's process group: %w", err)
	}
	return &processGroup{holder: holder, done: make(chan struct{})}, nil
}

// adopt starts cmd in the group. On cancel the group gets SIGINT, on
// which go waits for its test binary and removes its work directory; the
// group is killed after killGrace, or at a second stop signal.
func (g *processGroup) adopt(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: g.holder.Process.Pid}
	cmd.Cancel = func() error {
		grace := time.After(killGrace)
		go func() {
			select {
			case <-grace:
			case <-hurry:
			case <-g.done:
				return
			}
			_ = g.signal(syscall.SIGKILL)
		}()
		return g.signal(syscall.SIGINT)
	}
}

func (g *processGroup) signal(sig syscall.Signal) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.released {
		return nil
	}
	return syscall.Kill(-g.holder.Process.Pid, sig)
}

// release runs once the go test's Wait has returned. With sweep it kills
// what is left of the group, such as a process the test started that
// ignores SIGINT; then it reaps the holder and ends a pending delayed
// kill.
func (g *processGroup) release(sweep bool) {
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
