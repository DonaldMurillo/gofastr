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
	// 0.6/0.2 is a little under 3. A tick this near an end is on it.
	const slack = 1e-9
	first := math.Ceil(s.Min/step - slack)
	count := math.Floor(s.Max/step+slack) - first + 1
	if !(count >= 1 && count <= float64(2*n+1) && math.Abs(first) < 1<<52) {
		return nil
	}
	// 3/5 is 0.6, and 3*0.2 is a little more.
	parts := math.Round(1 / step)
	out := make([]float64, int(count))
	for i := range out {
		at := first + float64(i)
		if out[i] = at * step; parts > 1 && !math.IsInf(parts, 0) {
			out[i] = at / parts
		}
	}
	return out
}
