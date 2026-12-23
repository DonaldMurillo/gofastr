package nicenum

import (
	"math"
	"testing"
)

func TestStep(t *testing.T) {
	for v, want := range map[float64]float64{1: 1, 1.1: 2, 2.2: 2.5, 2.6: 5, 7: 10, 0.03: 0.05, 1200: 2000, 1e300: 1e300} {
		if got := Step(v); math.Abs(got-want) > want*1e-12 {
			t.Errorf("Step(%v) = %v, want %v", v, got, want)
		}
	}
}

func TestLog10(t *testing.T) {
	for v, want := range map[float64]float64{1000: 3, 0.01: -2, math.SmallestNonzeroFloat64: -323.306} {
		if got := Log10(v); math.Abs(got-want) > 1e-3 {
			t.Errorf("Log10(%v) = %v, want %v", v, got, want)
		}
	}
	if got := Log10(0); !math.IsInf(got, -1) {
		t.Errorf("Log10(0) = %v, want -Inf", got)
	}
}
