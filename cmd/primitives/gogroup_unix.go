//go:build unix

package main

import (
	"os/exec"
	"syscall"

	"github.com/DonaldMurillo/gofastr/internal/procgroup"
)

func ownGoGroup(cmd *exec.Cmd) (release func()) {
	group, err := procgroup.New()
	if err != nil {
		return func() {}
	}
	group.Join(cmd)
	cmd.Cancel = func() error { return group.Signal(syscall.SIGINT) }
	return func() { group.Release(true) }
}
