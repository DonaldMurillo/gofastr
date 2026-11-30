package jpegcost

import (
	"math"
	"testing"
)

func TestScanBudgetSaturates(t *testing.T) {
	if got := (Limits{MaxPixels: math.MaxInt64 / 2}).withDefaults().MaxScanPixels; got != math.MaxInt64 {
		t.Fatalf("budget %d, want MaxInt64", got)
	}
	if got := (Limits{MaxPixels: 100}).withDefaults().MaxScanPixels; got != 1000 {
		t.Fatalf("budget %d, want ten walks of the pixel cap", got)
	}
}

func TestScanCountSkipsFillBytes(t *testing.T) {
	d := []byte{0xFF, 0xD8, 0xFF, 0xFF, 0xDA, 0x00, 0x02, 0xFF, 0xD9}
	if got := CountScans(d); got != 1 {
		t.Fatalf("scans %d, want 1", got)
	}
}
