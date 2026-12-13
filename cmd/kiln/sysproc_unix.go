//go:build unix

package main

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/DonaldMurillo/gofastr/internal/procgroup"
)

func openNoFollowDir(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
}

var newAgentProcGroup = procgroup.New

func prepareAgentGroup(c *exec.Cmd) (func(), error) {
	group, err := newAgentProcGroup()
	if err != nil {
		return nil, err
	}
	group.Join(c)
	c.Cancel = func() error { return group.Signal(syscall.SIGKILL) }
	return func() { group.Release(true) }, nil
}
