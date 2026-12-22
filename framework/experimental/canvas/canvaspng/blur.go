package canvaspng

import (
	"image"
	"math"
)

// maxSigma is where Chrome stops widening a blur.
const maxSigma = 532

// blurReach is how far a blur carries, in pixels.
func blurReach(sigma float64) int { return int(math.Ceil(3 * sigma)) }

// blurred spreads the coverage over rect with a Gaussian of deviation sigma,
// in pixels.
func (m mask) blurred(sigma float64, rect image.Rectangle) mask {
	out := newMask(rect)
	width, height := rect.Dx(), rect.Dy()
	for y := m.rect.Min.Y; y < m.rect.Max.Y; y++ {
		for x := m.rect.Min.X; x < m.rect.Max.X; x++ {
			if (image.Point{X: x, Y: y}).In(rect) {
				out.cov[(y-rect.Min.Y)*width+x-rect.Min.X] = m.at(x, y)
			}
		}
	}
	blur := gaussian(sigma)
	if sigma >= 2 {
		blur = boxes(sigma)
	}
	for y := range height {
		blur(out.cov[y*width : (y+1)*width])
	}
	column := make([]float32, height)
	for x := range width {
		for y := range column {
			column[y] = out.cov[y*width+x]
		}
		blur(column)
		for y, v := range column {
			out.cov[y*width+x] = v
		}
	}
	return out
}

func gaussian(sigma float64) func(line []float32) {
	reach := blurReach(sigma)
	kernel, sum := make([]float64, 2*reach+1), 0.0
	for i := range kernel {
		d := float64(i - reach)
		kernel[i] = math.Exp(-d * d / (2 * sigma * sigma))
		sum += kernel[i]
	}
	var from []float32
	return func(line []float32) {
		from = append(from[:0], line...)
		for i := range line {
			total := 0.0
			for k, weight := range kernel {
				if at := i + k - reach; at >= 0 && at < len(from) {
					total += weight * float64(from[at])
				}
			}
			line[i] = float32(total / sum)
		}
	}
}

// boxes is a Gaussian by three moving averages, as the CSS filter
// specification describes. Its cost does not grow with sigma.
func boxes(sigma float64) func(line []float32) {
	size := int(sigma*3*math.Sqrt(2*math.Pi)/4 + 0.5)
	half := size / 2
	windows := [3][2]int{{half, half}, {half, half}, {half, half}}
	if size%2 == 0 {
		windows = [3][2]int{{half, half - 1}, {half - 1, half}, {half, half}}
	}
	var sums []float64
	return func(line []float32) {
		for _, w := range windows {
			sums = append(sums[:0], 0)
			for i, v := range line {
				sums = append(sums, sums[i]+float64(v))
			}
			for i := range line {
				from, to := max(i-w[0], 0), min(i+w[1]+1, len(line))
				line[i] = float32((sums[to] - sums[from]) / float64(w[0]+w[1]+1))
			}
		}
	}
}
