package migratecmd

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// The removed `gofastr migrate diff` printed its refusal and exited 0, so
// a deploy script running it carried on as if the schema had been
// reconciled (2026-10-31 bug hunt S64).
func TestRemovedMigrateDiffExitsNonZero(t *testing.T) {
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunMigrate([]string{"diff"}) })
	})
	if code != 2 {
		t.Fatalf("`gofastr migrate diff` exit code = %d, want 2", code)
	}
	if !strings.Contains(out, "migrate generate") {
		t.Fatalf("`gofastr migrate diff` output did not name migrate generate:\n%s", out)
	}
}
