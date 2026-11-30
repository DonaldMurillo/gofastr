package divlimit_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/divlimit"
)

func TestDivLimit(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), divlimit.Analyzer, "a", "b", "c", "d", "e")
}

// TestDivLimitGuardDivergesOnlyWhenBothIfBranchesLeave: a guard whose
// body ends in an if with only a diverging then-branch does not guard;
// one ending in an if/else whose branches both diverge does.
func TestDivLimitGuardDivergesOnlyWhenBothIfBranchesLeave(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), divlimit.Analyzer, "diverges")
}
