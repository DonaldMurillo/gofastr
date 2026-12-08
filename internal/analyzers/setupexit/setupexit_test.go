package setupexit_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/setupexit"
)

func TestSetupExit(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), setupexit.Analyzer, "a", "plain", "lib", "noentry")
}
