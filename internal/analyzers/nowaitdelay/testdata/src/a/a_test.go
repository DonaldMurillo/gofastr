package a

import (
	"context"
	"os/exec"
)

func outputInTest(ctx context.Context) ([]byte, error) {
	return exec.CommandContext(ctx, "true").Output()
}
