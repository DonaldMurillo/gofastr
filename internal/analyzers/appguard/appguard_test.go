package appguard_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/appguard"
)

func TestTxMultiWrite(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), appguard.TxMultiWriteAnalyzer, "txmultiwrite")
}

func TestAtomicWrite(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), appguard.AtomicWriteAnalyzer, "atomicwrite")
}

func TestWireOmitEmpty(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), appguard.WireOmitEmptyAnalyzer, "wireomitempty")
}

func TestWallClockDate(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), appguard.WallClockDateAnalyzer, "wallclockdate")
}

func TestGlobalState(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), appguard.GlobalStateAnalyzer, "globalstate")
}
