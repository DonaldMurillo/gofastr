package main

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/verifycmd"
)

// captureVerify runs the command with stdout captured and osExit
// recorded without stopping it, returning the output and the last
// requested exit code.
func captureVerify(t *testing.T, args []string) (string, int) {
	t.Helper()
	// cmd/affected sets it for the sweep, and verify would read the repo's
	// semantic-coverage manifest instead of the fixture's.
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	origExit := cli.OsExit
	code := 0
	cli.OsExit = func(c int) { code = c }
	defer func() { cli.OsExit = origExit }()
	out := clitest.CovT_capStdout(t, func() { verifycmd.RunVerify(args) })
	return out, code
}
