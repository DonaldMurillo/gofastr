//go:build unix

package hook

import (
	"os/exec"
	"syscall"

	"github.com/DonaldMurillo/gofastr/internal/procgroup"
)

type hookGroup struct {
	g *procgroup.Group
}

func startProcGroup(cmd *exec.Cmd) (*hookGroup, error) {
	g, err := procgroup.New()
	if err != nil {
		return nil, err
	}
	g.Join(cmd)
	cmd.Cancel = func() error {
		return g.Signal(syscall.SIGTERM)
	}
	return &hookGroup{g: g}, nil
}

func (h *hookGroup) release(sweep bool) {
	if h != nil && h.g != nil {
		h.g.Release(sweep)
	}
}
