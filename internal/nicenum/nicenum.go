// Package nicenum picks round numbers for chart axes.
package nicenum

import "math"

// Step rounds v up to 1, 2, 2.5 or 5 times a power of ten.
func Step(v float64) float64 {
	base := math.Pow(10, math.Floor(Log10(v)))
	for _, f := range []float64{1, 2, 2.5, 5, 10} {
		if v <= f*base {
			return f * base
		}
	}
	return 10 * base
}

// Log10 is math.Log10 that holds for subnormals too.
func Log10(v float64) float64 {
	if v > 0 && v < 0x1p-1022 {
		return math.Log2(v) * math.Log10(2)
	}
	return math.Log10(v)
}
