//go:build unix

package devcmd

import (
	"os/exec"
	"syscall"

	"github.com/DonaldMurillo/gofastr/internal/procgroup"
)

func ownBuildGroup(c *exec.Cmd) (stop, release func(), err error) {
	group, err := procgroup.New()
	if err != nil {
		return nil, nil, err
	}
	group.Join(c)
	return func() {
		_ = group.Signal(syscall.SIGKILL)
		_ = c.Process.Kill()
	}, func() { group.Release(true) }, nil
}
