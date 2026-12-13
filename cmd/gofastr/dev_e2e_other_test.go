//go:build !windows

package main

import (
	"context"
	"os/exec"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func watchProcessTree(cmd *exec.Cmd, cancel context.CancelFunc) func() {
	return func() {
		// Kill the entire process group (gofastr dev + child server).
		_ = clitest.KillTestProcessTree(cmd)
		cancel()
		_ = cmd.Wait()
	}
}
