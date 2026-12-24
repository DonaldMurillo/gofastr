package freeze

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/childexit"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

const generateWaitDelay = 2 * time.Second

// FreezeAndGenerate writes gofastr.yml and world.json under dir and runs gofastr generate app.
func FreezeAndGenerate(ctx context.Context, w *world.World, dir, pkgPath string) error {
	if err := Freeze(w, dir); err != nil {
		return err
	}
	bin, err := exec.LookPath("gofastr")
	if err != nil {
		return fmt.Errorf("freeze: generate: %w", LookForGofastr())
	}
	args := []string{"generate", "app", "gofastr.yml"}
	if pkgPath != "" {
		args = append(args, "--out="+pkgPath)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.WaitDelay = generateWaitDelay
	output, err := cmd.CombinedOutput()
	if err := childexit.Err(err); err != nil {
		return fmt.Errorf("freeze: gofastr generate: %w\n%s", err, output)
	}
	return nil
}

// LookForGofastr reports whether the gofastr binary is reachable on PATH.
func LookForGofastr() error {
	if _, err := exec.LookPath("gofastr"); err != nil {
		return errors.New("gofastr binary not on PATH; run `go install ./cmd/gofastr` from the framework root")
	}
	return nil
}
