package canvaspng

import (
	"cmp"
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

// edge is a side of an outline: from (x, y) below the picture's top, slope
// across for each pixel down, over the sampling lines first to last. now is
// where it meets the current line, in pixels from the mask's left side.
type edge struct {
	now, x, y, slope float64
	first, last      int32
	dir              int32
}

// rasterizer covers outlines a sampling line at a time, so it holds their
// edges and the order the current ones stand in. Reuse one for its memory.
type rasterizer struct {
	edges, active []edge
}

// cover is what is inside the polygons, by the non-zero or the even-odd rule,
// within bounds.
func (r *rasterizer) cover(bounds image.Rectangle, shapes []polygon, evenOdd bool) mask {
	m := newMask(pixelBounds(shapes).Intersect(bounds))
	if m.rect.Empty() {
		return m
	}
	r.collect(m.rect, shapes)
	r.active = r.active[:0]
	next, width := 0, float64(m.rect.Dx())
	for line := range int32(m.rect.Dy() * subRows) {
		start := next
		for next < len(r.edges) && r.edges[next].first == line {
			next++
		}
		r.step(line, width)
		r.join(r.edges[start:next], line, width)
		m.addLine(int(line/subRows), r.active, evenOdd)
	}
	return m
}

// collect lists the edges that meet a sampling line of rect, the highest first.
func (r *rasterizer) collect(rect image.Rectangle, shapes []polygon) {
	corners := 0
	for _, shape := range shapes {
		corners += len(shape)
	}
	r.edges = slices.Grow(r.edges[:0], corners)
	left, top, lines := float64(rect.Min.X), float64(rect.Min.Y), float64(rect.Dy()*subRows)
	for _, shape := range shapes {
		for i, b := range shape {
			a := shape[(i+len(shape)-1)%len(shape)]
			dir := int32(1)
			if a.y > b.y {
				a, b, dir = b, a, -1
			}
			first := max(0, math.Ceil((a.y-top)*subRows-0.5))
			last := min(lines, math.Ceil((b.y-top)*subRows-0.5))
			if first < last {
				r.edges = append(r.edges, edge{x: a.x - left, y: a.y - top, slope: (b.x - a.x) / (b.y - a.y), first: int32(first), last: int32(last), dir: dir})
			}
		}
	}
	slices.SortFunc(r.edges, func(a, b edge) int { return cmp.Compare(a.first, b.first) })
}

func (e *edge) moveTo(line int32, width float64) {
	x := e.x + e.slope*((float64(line)+0.5)/subRows-e.y)
	// Past a side, only the order of the sides matters.
	if !(x > 0) {
		x = 0
	}
	e.now = min(x, width)
}

func byPlace(a, b edge) int { return cmp.Compare(a.now, b.now) }

// step takes the active edges to the next line. Few edges cross between two
// lines, so each goes back into place from where it was.
func (r *rasterizer) step(line int32, width float64) {
	n, moves, most := 0, 0, 8*len(r.active)
	for i := range r.active {
		if r.active[i].last <= line {
			continue
		}
		r.active[n] = r.active[i]
		r.active[n].moveTo(line, width)
		if moves <= most {
			moves += sink(r.active[:n+1])
		}
		n++
	}
	r.active = r.active[:n]
	if moves > most {
		slices.SortFunc(r.active, byPlace)
	}
}

// sink moves the last edge left to its place among the others, and is how far
// that was.
func sink(edges []edge) int {
	last := len(edges) - 1
	at, now := last, edges[last].now
	for at > 0 && edges[at-1].now > now {
		at--
	}
	if at < last {
		e := edges[last]
		copy(edges[at+1:], edges[at:last])
		edges[at] = e
	}
	return last - at
}

// join puts the edges that start at a line among the active ones, from the
// right.
func (r *rasterizer) join(starting []edge, line int32, width float64) {
	for i := range starting {
		starting[i].moveTo(line, width)
	}
	slices.SortFunc(starting, byPlace)
	end := len(r.active)
	r.active = append(r.active, starting...)
	for i := len(starting) - 1; i >= 0; i-- {
		at := end
		for at > 0 && r.active[at-1].now > starting[i].now {
			at--
		}
		copy(r.active[at+i+1:], r.active[at:end])
		r.active[at+i] = starting[i]
		end = at
	}
}

func (m mask) addLine(row int, line []edge, evenOdd bool) {
	winding, start, within := int32(0), 0.0, false
	for i := range line {
		winding += line[i].dir
		inside := winding != 0 && (!evenOdd || winding%2 != 0)
		if inside && !within {
			start = line[i].now
		} else if within && !inside {
			m.addSpan(row, start, line[i].now)
		}
		within = inside
	}
}

// addSpan covers one sampling line of a row, between two places inside the
// mask.
func (m mask) addSpan(row int, from, to float64) {
	if from == to {
		return
	}
	width := m.rect.Dx()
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
	b := boxOf(shapes...)
	return image.Rectangle{
		image.Pt(wholePixels(math.Floor(b.lo.x)), wholePixels(math.Floor(b.lo.y))),
		image.Pt(wholePixels(math.Ceil(b.hi.x)), wholePixels(math.Ceil(b.hi.y))),
	}
}

// box is a rectangle from lo to hi.
type box struct{ lo, hi point }

func (b box) meets(c box) bool {
	return b.lo.x < c.hi.x && c.lo.x < b.hi.x && b.lo.y < c.hi.y && c.lo.y < b.hi.y
}

func (b box) grown(x, y float64) box {
	return box{point{b.lo.x - x, b.lo.y - y}, point{b.hi.x + x, b.hi.y + y}}
}

// within is the part of the line from p to q inside the box, from 0 to 1. It
// ends before it starts when there is none.
func (b box) within(p, q point) (from, to float64) {
	from, to = 0, 1
	for _, side := range [2][4]float64{{p.x, q.x, b.lo.x, b.hi.x}, {p.y, q.y, b.lo.y, b.hi.y}} {
		start, long := side[0], side[1]-side[0]
		if long == 0 {
			if start < side[2] || start > side[3] {
				return 1, 0
			}
			continue
		}
		u, v := (side[2]-start)/long, (side[3]-start)/long
		from, to = max(from, min(u, v)), min(to, max(u, v))
	}
	return from, to
}

func boxOf(shapes ...polygon) box {
	b := box{point{math.Inf(1), math.Inf(1)}, point{math.Inf(-1), math.Inf(-1)}}
	for _, shape := range shapes {
		for _, p := range shape {
			b.lo = point{min(b.lo.x, p.x), min(b.lo.y, p.y)}
			b.hi = point{max(b.hi.x, p.x), max(b.hi.y, p.y)}
		}
	}
	return b
}

// wholePixels rounds v, held to what an image.Rectangle can be moved by.
func wholePixels(v float64) int {
	const far = 1 << 24
	return int(math.Round(min(max(v, -far), far)))
}
