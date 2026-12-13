package retainwrite_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/retainwrite"
)

func TestRetainWrite(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), retainwrite.Analyzer, "a", "github.com/DonaldMurillo/gofastr/battery/log")
}
