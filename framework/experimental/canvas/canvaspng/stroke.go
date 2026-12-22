package canvaspng

import (
	"math"
	"slices"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
)

type pen struct {
	width, miter float64
	cap          canvas.Cap
	join         canvas.Join
	dash         []float64
	offset       float64
}

// maxDashes is the most dashes a path is cut into. Past it the line is solid,
// as in Chrome.
const maxDashes = 1_000_000

// outline is the area a pen covers along the path. The pen has its shape
// before m, so a stretched drawing has a stretched line. The pieces overlap
// and all turn the same way: fill them with the non-zero rule.
func (p path) outline(m matrix, pen pen) []polygon {
	back, ok := m.inverse()
	if !ok {
		return nil
	}
	s := stroker{m: m, pen: pen, half: pen.width / 2, round: circle(pen.width / 2 * m.size())}
	for _, sub := range p.subs {
		points := sub.line(back)
		if len(points) < 2 {
			continue
		}
		lines := dashes(points, pen.dash, pen.offset)
		if lines == nil {
			s.line(points, sub.closed)
		}
		for _, line := range lines {
			s.line(line, false)
		}
	}
	return s.out
}

// line is the subpath's points through m with no point twice in a row, and
// back at its start when it is closed.
func (sub subpath) line(m matrix) polygon {
	points := make(polygon, 0, len(sub.points)+1)
	for _, q := range sub.points {
		if at := m.at(q.x, q.y); len(points) == 0 || points[len(points)-1] != at {
			points = append(points, at)
		}
	}
	if sub.closed && len(points) > 1 && points[0] != points[len(points)-1] {
		points = append(points, points[0])
	}
	return points
}

type stroker struct {
	m    matrix
	pen  pen
	half float64
	// round is a circle of radius 1.
	round polygon
	out   []polygon
}

func (s *stroker) add(points ...point) {
	shape := make(polygon, len(points))
	area := 0.0
	for i, p := range points {
		shape[i] = s.m.at(p.x, p.y)
	}
	for i, b := range shape {
		a := shape[(i+len(shape)-1)%len(shape)]
		area += a.x*b.y - b.x*a.y
	}
	if area < 0 {
		slices.Reverse(shape)
	}
	s.out = append(s.out, shape)
}

func (s *stroker) dot(at point) {
	points := make([]point, len(s.round))
	for i, q := range s.round {
		points[i] = point{at.x + s.half*q.x, at.y + s.half*q.y}
	}
	s.add(points...)
}

func direction(a, b point) point {
	long := math.Hypot(b.x-a.x, b.y-a.y)
	return point{(b.x - a.x) / long, (b.y - a.y) / long}
}

func (s *stroker) line(points polygon, closed bool) {
	turns := make([]point, len(points)-1)
	for i := range turns {
		a, b := points[i], points[i+1]
		d := direction(a, b)
		turns[i] = d
		x, y := -d.y*s.half, d.x*s.half
		s.add(point{a.x + x, a.y + y}, point{b.x + x, b.y + y}, point{b.x - x, b.y - y}, point{a.x - x, a.y - y})
		if i > 0 {
			s.join(a, turns[i-1], d)
		}
	}
	last := len(points) - 1
	if closed {
		s.join(points[0], turns[last-1], turns[0])
		return
	}
	s.end(points[0], point{-turns[0].x, -turns[0].y})
	s.end(points[last], turns[last-1])
}

// end caps a line that arrives at p along d.
func (s *stroker) end(p, d point) {
	switch s.pen.cap {
	case canvas.RoundCap:
		s.dot(p)
	case canvas.SquareCap:
		x, y := -d.y*s.half, d.x*s.half
		q := point{p.x + d.x*s.half, p.y + d.y*s.half}
		s.add(point{p.x + x, p.y + y}, point{q.x + x, q.y + y}, point{q.x - x, q.y - y}, point{p.x - x, p.y - y})
	}
}

// join fills the outside of the corner at p, between the directions d and e.
func (s *stroker) join(p, d, e point) {
	cross, dot := d.x*e.y-d.y*e.x, d.x*e.x+d.y*e.y
	if cross == 0 && dot > 0 {
		return
	}
	// A corner this slight is a step along a curve.
	slight := dot > 0.99
	if s.pen.join == canvas.RoundJoin && !slight {
		s.dot(p)
		return
	}
	side := -math.Copysign(s.half, cross)
	a, b := point{p.x - d.y*side, p.y + d.x*side}, point{p.x - e.y*side, p.y + e.x*side}
	if slight || s.pen.join == canvas.MiterJoin && 2 <= s.pen.miter*s.pen.miter*(1+dot) {
		s.add(p, a, point{p.x + (a.x+b.x-2*p.x)/(1+dot), p.y + (a.y+b.y-2*p.y)/(1+dot)}, b)
		return
	}
	s.add(p, a, b)
}

// dashes cuts a line by the pattern. It is nil for a solid line.
func dashes(points polygon, pattern []float64, offset float64) []polygon {
	if len(pattern)%2 == 1 {
		pattern = append(slices.Clone(pattern), pattern...)
	}
	var period, long float64
	for _, v := range pattern {
		period += v
	}
	for i := 1; i < len(points); i++ {
		long += math.Hypot(points[i].x-points[i-1].x, points[i].y-points[i-1].y)
	}
	if !(period > 0) || long/period*float64(len(pattern)) > maxDashes {
		return nil
	}
	at, left := patternAt(pattern, period, offset)
	return cut(points, pattern, at, left)
}

// patternAt is the piece of the pattern at an offset, and what is left of it.
func patternAt(pattern []float64, period, offset float64) (at int, left float64) {
	into := math.Mod(offset, period)
	if into < 0 {
		into += period
	}
	for into > pattern[at] || into == pattern[at] && into > 0 {
		into -= pattern[at]
		at = (at + 1) % len(pattern)
	}
	return at, pattern[at] - into
}

func cut(points polygon, pattern []float64, at int, left float64) []polygon {
	out := []polygon{}
	var dash polygon
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		d, rest := direction(a, b), math.Hypot(b.x-a.x, b.y-a.y)
		if at%2 == 0 && dash == nil {
			dash = polygon{a}
		}
		for rest > left {
			a = point{a.x + d.x*left, a.y + d.y*left}
			rest -= left
			if at%2 == 0 {
				out = append(out, finish(dash, a, d))
				dash = nil
			} else {
				dash = polygon{a}
			}
			at = (at + 1) % len(pattern)
			left = pattern[at]
		}
		left -= rest
		if dash != nil && dash[len(dash)-1] != b {
			dash = append(dash, b)
		}
	}
	if len(dash) > 1 {
		out = append(out, dash)
	}
	return out
}

// finish ends a dash at p. One of no length still has a direction, for its caps.
func finish(dash polygon, p, d point) polygon {
	if dash[len(dash)-1] != p {
		return append(dash, p)
	}
	if len(dash) == 1 {
		return polygon{p, {p.x + d.x*1e-6, p.y + d.y*1e-6}}
	}
	return dash
}
