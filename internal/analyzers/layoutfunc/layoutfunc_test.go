package layoutfunc_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/layoutfunc"
)

// The fixture imports stubs at the framework's own import paths, as an app in
// any module does.
func TestLayoutFuncReadingMatchOutsideAreaIsFlagged(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), layoutfunc.Analyzer, "a")
}
