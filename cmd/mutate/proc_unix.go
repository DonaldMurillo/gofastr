//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/procgroup"
)

// stopSignals end a run: each one restores the source and exits 130. A
// hangup or Ctrl-\ reaches mutate but not go test, which runs in a group
// of its own, so mutate has to stop it.
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// processGroup is the process group one go test runs in, backed by
// internal/procgroup's holder process.
type processGroup struct {
	*procgroup.Group
}

func newProcessGroup() (*processGroup, error) {
	g, err := procgroup.New()
	if err != nil {
		return nil, fmt.Errorf("start the go test's process group: %w", err)
	}
	return &processGroup{Group: g}, nil
}

// adopt starts cmd in the group. On cancel the group gets SIGINT, on
// which go waits for its test binary and removes its work directory; the
// group is killed after killGrace, or at a second stop signal.
func (g *processGroup) adopt(cmd *exec.Cmd) {
	g.Join(cmd)
	cmd.Cancel = func() error {
		grace := time.After(killGrace)
		go func() {
			select {
			case <-grace:
			case <-hurry:
			case <-g.Done():
				return
			}
			_ = g.Signal(syscall.SIGKILL)
		}()
		return g.Signal(syscall.SIGINT)
	}
}

func (g *processGroup) signal(sig syscall.Signal) error { return g.Signal(sig) }
func (g *processGroup) release(sweep bool)              { g.Release(sweep) }
