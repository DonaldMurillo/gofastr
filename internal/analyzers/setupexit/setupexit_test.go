package setupexit_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/setupexit"
)

func TestSetupExit(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), setupexit.Analyzer, "a", "plain", "lib", "noentry", "indirect", "valueref", "direct", "othermain", "testref", "dropped", "litbuild", "splitbuild", "dotos")
}

// Diagnostics come out in source order, so two runs print the same text.
func TestSetupExitReportsInSourceOrder(t *testing.T) {
	for _, r := range analysistest.Run(t, analysistest.TestData(), setupexit.Analyzer, "a") {
		for i := 1; i < len(r.Diagnostics); i++ {
			if r.Diagnostics[i].Pos < r.Diagnostics[i-1].Pos {
				t.Fatalf("diagnostic %d comes before diagnostic %d in the file", i, i-1)
			}
		}
	}
}
