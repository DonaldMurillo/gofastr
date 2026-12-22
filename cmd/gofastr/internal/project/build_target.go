package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// PackageName returns the name of package pkg in dir, as go list reports it.
func PackageName(ctx context.Context, dir, pkg string, waitDelay time.Duration, env ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", "list", "-buildvcs=false", "-f={{.Name}}", pkg)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	cmd.WaitDelay = waitDelay
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			if detail := strings.TrimSpace(string(exitErr.Stderr)); detail != "" {
				return "", errors.New(detail)
			}
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func ValidateBuildTarget(ctx context.Context, pkg string, env ...string) error {
	name, err := PackageName(ctx, "", pkg, 0, env...)
	if err != nil {
		return err
	}
	if name != "main" {
		return fmt.Errorf("package name is %q, want \"main\"", name)
	}
	return nil
}
