package canvaspng

import (
	"image"
	"math"
	"slices"
)

type point struct{ x, y float64 }

// polygon is a closed outline in picture pixels.
type polygon []point

// mask is how much of each pixel in rect a shape covers, from 0 to 1.
type mask struct {
	rect image.Rectangle
	cov  []float32
}

func newMask(rect image.Rectangle) mask {
	return mask{rect: rect, cov: make([]float32, rect.Dx()*rect.Dy())}
}

func (m mask) at(x, y int) float32 {
	if !(image.Point{X: x, Y: y}).In(m.rect) {
		return 0
	}
	return m.cov[(y-m.rect.Min.Y)*m.rect.Dx()+x-m.rect.Min.X]
}

// subRows is how many lines sample each pixel row. Along a line the coverage
// is exact.
const subRows = 16

type crossing struct {
	x   float64
	dir int
}

// rasterize covers what is inside the polygons, by the non-zero or the
// even-odd rule, within bounds.
func rasterize(bounds image.Rectangle, shapes []polygon, evenOdd bool) mask {
	m := newMask(pixelBounds(shapes).Intersect(bounds))
	if m.rect.Empty() {
		return m
	}
	ends := make([]int, m.rect.Dy()*subRows+1)
	eachCrossing(m.rect, shapes, func(line int, _ float64, _ int) { ends[line+1]++ })
	for i := 1; i < len(ends); i++ {
		ends[i] += ends[i-1]
	}
	all := make([]crossing, ends[len(ends)-1])
	next := slices.Clone(ends)
	eachCrossing(m.rect, shapes, func(line int, x float64, dir int) {
		all[next[line]] = crossing{x, dir}
		next[line]++
	})
	for line := range len(ends) - 1 {
		m.addLine(line/subRows, all[ends[line]:ends[line+1]], evenOdd)
	}
	return m
}

// eachCrossing reports where every edge meets every sampling line.
func eachCrossing(rect image.Rectangle, shapes []polygon, found func(line int, x float64, dir int)) {
	top, lines := float64(rect.Min.Y), float64(rect.Dy()*subRows)
	for _, shape := range shapes {
		for i, b := range shape {
			a := shape[(i+len(shape)-1)%len(shape)]
			dir := 1
			if a.y > b.y {
				a, b, dir = b, a, -1
			}
			first := max(0, math.Ceil((a.y-top)*subRows-0.5))
			last := min(lines, math.Ceil((b.y-top)*subRows-0.5))
			for line := first; line < last; line++ {
				y := top + (line+0.5)/subRows
				found(int(line), a.x+(b.x-a.x)*(y-a.y)/(b.y-a.y), dir)
			}
		}
	}
}

func (m mask) addLine(row int, line []crossing, evenOdd bool) {
	slices.SortFunc(line, func(a, b crossing) int {
		switch {
		case a.x < b.x:
			return -1
		case a.x > b.x:
			return 1
		}
		return 0
	})
	winding := 0
	for i, c := range line {
		winding += c.dir
		if inside := winding != 0 && (!evenOdd || winding%2 != 0); inside && i+1 < len(line) {
			m.addSpan(row, c.x, line[i+1].x)
		}
	}
}

func (m mask) addSpan(row int, from, to float64) {
	width := m.rect.Dx()
	from = max(from-float64(m.rect.Min.X), 0)
	to = min(to-float64(m.rect.Min.X), float64(width))
	if !(from < to) {
		return
	}
	pixels := m.cov[row*width : (row+1)*width]
	first, last := int(from), min(int(to), width-1)
	if first == last {
		pixels[first] += float32((to - from) / subRows)
		return
	}
	pixels[first] += float32((float64(first+1) - from) / subRows)
	for i := first + 1; i < last; i++ {
		pixels[i] += 1.0 / subRows
	}
	pixels[last] += float32((to - float64(last)) / subRows)
}

// pixelBounds is the rectangle of pixels the polygons touch.
func pixelBounds(shapes []polygon) image.Rectangle {
	lo, hi := point{math.Inf(1), math.Inf(1)}, point{math.Inf(-1), math.Inf(-1)}
	for _, shape := range shapes {
		for _, p := range shape {
			lo = point{min(lo.x, p.x), min(lo.y, p.y)}
			hi = point{max(hi.x, p.x), max(hi.y, p.y)}
		}
	}
	if !(lo.x <= hi.x && lo.y <= hi.y) {
		return image.Rectangle{}
	}
	return image.Rect(wholePixels(math.Floor(lo.x)), wholePixels(math.Floor(lo.y)), wholePixels(math.Ceil(hi.x)), wholePixels(math.Ceil(hi.y)))
}

// wholePixels rounds v, held to what an image.Rectangle can be moved by.
func wholePixels(v float64) int {
	const far = 1 << 24
	return int(math.Round(min(max(v, -far), far)))
}
