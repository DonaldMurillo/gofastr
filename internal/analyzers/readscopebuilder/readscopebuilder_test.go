package readscopebuilder_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/readscopebuilder"
)

func TestReadScopeBuilder(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), readscopebuilder.Analyzer,
		"github.com/DonaldMurillo/gofastr/framework/crud", "other")
}
