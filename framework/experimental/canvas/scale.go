package canvas

import (
	"math"

	"github.com/DonaldMurillo/gofastr/internal/nicenum"
)

// Scale maps values from Min to Max onto pixels from From to To. To may be
// below From, as on a y axis.
type Scale struct {
	Min, Max float64
	From, To float64
}

// At is the pixel of a value.
func (s Scale) At(v float64) float64 {
	return s.From + (v-s.Min)/(s.Max-s.Min)*(s.To-s.From)
}

// Value is the value at a pixel, the inverse of At.
func (s Scale) Value(pixel float64) float64 {
	return s.Min + (pixel-s.From)/(s.To-s.From)*(s.Max-s.Min)
}

// Ticks are round values from Min to Max, about n of them.
func (s Scale) Ticks(n int) []float64 {
	span := s.Max - s.Min
	if n < 1 || !(span > 0) || math.IsInf(span, 0) {
		return nil
	}
	step := nicenum.Step(span / float64(n))
	first := math.Ceil(s.Min / step)
	count := math.Floor(s.Max/step) - first + 1
	if !(count >= 1 && count <= float64(2*n+1)) {
		return nil
	}
	out := make([]float64, int(count))
	for i := range out {
		out[i] = (first+float64(i))*step + 0
	}
	return out
}
