package canvas

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"slices"
)

// FillCircles fills a circle of one radius at each (xs[i], ys[i]). It is
// Arc and Fill for each point, sent in about 5 bytes a point. A point with a
// NaN or infinite coordinate is left out. It starts a new path.
func (c *Context) FillCircles(xs, ys []float64, radius float64) {
	notNegative("FillCircles", radius)
	c.points("FillCircles", "fillCircles ppn", xs, ys, radius)
}

// Polyline adds a line through each (xs[i], ys[i]) to the path. A NaN or
// infinite coordinate breaks the line, so a gap in the data stays a gap.
func (c *Context) Polyline(xs, ys []float64) {
	c.points("Polyline", "polyline pp", xs, ys)
}

func (c *Context) points(method, signature string, xs, ys []float64, rest ...float64) {
	if len(xs) != len(ys) {
		panic(fmt.Sprintf("canvas: %s: %d xs and %d ys", method, len(xs), len(ys)))
	}
	at, before := float64(len(c.columns)), len(c.run)
	c.op(signature, append([]float64{at, at + 1}, rest...)...)
	if len(c.run) > before {
		c.columns = append(c.columns, slices.Clone(xs), slices.Clone(ys))
	}
}

// column is a run of numbers as 16-bit steps between min and max, each
// written as the difference from the one before.
type column struct {
	min, max float64
	steps    []byte
}

const (
	lastStep = math.MaxUint16 - 1
	gapStep  = math.MaxUint16
)

func packColumns(columns [][]float64) []column {
	out := make([]column, len(columns))
	for i, vs := range columns {
		out[i] = packColumn(vs)
	}
	return out
}

func packColumn(vs []float64) column {
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range vs {
		if finite(v) {
			lo, hi = min(lo, v), max(hi, v)
		}
	}
	if lo > hi {
		lo, hi = 0, 0
	}
	steps := make([]byte, 0, 2*len(vs))
	var last uint16
	for _, v := range vs {
		step := uint16(gapStep)
		if finite(v) {
			step = 0
			if hi > lo {
				step = uint16(math.Round((v - lo) / (hi - lo) * lastStep))
			}
		}
		steps = binary.LittleEndian.AppendUint16(steps, step-last)
		last = step
	}
	return column{min: lo, max: hi, steps: steps}
}

func (c column) MarshalJSON() ([]byte, error) {
	return json.Marshal([3]any{c.min, c.max, base64.StdEncoding.EncodeToString(c.steps)})
}
