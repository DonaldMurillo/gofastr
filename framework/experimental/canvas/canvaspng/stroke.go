package canvaspng

import (
	"fmt"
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

// maxCorners is the most corners an outline may have in the picture. Each
// takes 16 bytes, and up to 96 more while it is filled.
const maxCorners = 4_000_000

// outline is the area a pen covers along the path. The pen has its shape
// before m, so a stretched drawing has a stretched line. The pieces overlap
// and all turn the same way: fill them with the non-zero rule. A piece outside
// all the views is left out.
func (p path) outline(m matrix, pen pen, views []box) ([]polygon, error) {
	back, ok := m.inverse()
	if !ok {
		return nil, nil
	}
	s := stroker{m: m, pen: pen, half: pen.width / 2, round: circle(pen.width / 2 * m.size()), views: views}
	for _, sub := range p.subs {
		points := sub.line(back)
		if len(points) < 2 {
			continue
		}
		if !dashes(points, pen.dash, pen.offset, func(dash polygon) { s.line(dash, false) }) {
			s.line(points, sub.closed)
		}
		if s.corners > maxCorners {
			return nil, fmt.Errorf("canvaspng: Stroke: the line's outline has over %d corners in the picture: draw fewer points or a thinner line", maxCorners)
		}
	}
	return s.out, nil
}

// near is how close two points of a path are one, in pixels. A closed curve
// comes back to its start a rounding step off.
const near = 1e-6

func (p point) isNear(q point) bool { return math.Abs(p.x-q.x) < near && math.Abs(p.y-q.y) < near }

// line is the subpath's points through m with no point twice in a row, and
// back at its start when it is closed.
func (sub subpath) line(m matrix) polygon {
	points := make(polygon, 0, len(sub.points)+1)
	var last point
	for _, q := range sub.points {
		if len(points) == 0 || !q.isNear(last) {
			points = append(points, m.at(q.x, q.y))
			last = q
		}
	}
	if sub.closed && len(points) > 1 {
		if last.isNear(sub.points[0]) {
			points = points[:len(points)-1]
		}
		points = append(points, points[0])
	}
	return points
}

type stroker struct {
	m    matrix
	pen  pen
	half float64
	// round is a circle of radius 1.
	round   polygon
	views   []box
	out     []polygon
	corners int
	// free is room for the next pieces.
	free    polygon
	turns   []point
	dotted  bool
	lastDot point
}

func (s *stroker) seen(b box) bool { return slices.ContainsFunc(s.views, b.meets) }

func (s *stroker) add(points ...point) {
	if s.corners > maxCorners {
		return
	}
	if len(s.free) < len(points) {
		s.free = make(polygon, max(4096, len(points)))
	}
	shape := s.free[:len(points):len(points)]
	area := 0.0
	for i, p := range points {
		shape[i] = s.m.at(p.x, p.y)
	}
	if !s.seen(boxOf(shape)) {
		return
	}
	for i, b := range shape {
		a := shape[(i+len(shape)-1)%len(shape)]
		area += a.x*b.y - b.x*a.y
	}
	if area < 0 {
		slices.Reverse(shape)
	}
	s.free = s.free[len(points):]
	s.corners += len(shape)
	s.out = append(s.out, shape)
}

// dot draws the pen's circle, unless it is out of sight or another is there.
func (s *stroker) dot(at point) {
	c := s.m.at(at.x, at.y)
	x, y := s.half*(math.Abs(s.m.a)+math.Abs(s.m.c)), s.half*(math.Abs(s.m.b)+math.Abs(s.m.d))
	if s.dotted && math.Hypot(c.x-s.lastDot.x, c.y-s.lastDot.y) < flatness || !s.seen(box{point{c.x - x, c.y - y}, point{c.x + x, c.y + y}}) {
		return
	}
	s.dotted, s.lastDot = true, c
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
	turns := slices.Grow(s.turns[:0], len(points)-1)[:len(points)-1]
	s.turns = turns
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

// dashes cuts a line by the pattern. It draws nothing and is false for a solid
// line.
func dashes(points polygon, pattern []float64, offset float64, draw func(polygon)) bool {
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
		return false
	}
	at, left := patternAt(pattern, period, offset)
	cut(points, pattern, at, left, draw)
	return true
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

// cut draws each dash. The dash is good until draw returns.
func cut(points polygon, pattern []float64, at int, left float64, draw func(polygon)) {
	var dash polygon
	if at%2 == 0 {
		dash = append(dash, points[0])
	}
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		d, rest := direction(a, b), math.Hypot(b.x-a.x, b.y-a.y)
		for rest > left {
			a = point{a.x + d.x*left, a.y + d.y*left}
			rest -= left
			if at%2 == 0 {
				draw(finish(dash, a, d))
				dash = dash[:0]
			} else {
				dash = append(dash[:0], a)
			}
			at = (at + 1) % len(pattern)
			left = pattern[at]
		}
		left -= rest
		if len(dash) > 0 && dash[len(dash)-1] != b {
			dash = append(dash, b)
		}
	}
	if len(dash) > 1 {
		draw(dash)
	}
}

// finish ends a dash at p. One of no length still has a direction, for its caps.
func finish(dash polygon, p, d point) polygon {
	if dash[len(dash)-1] != p {
		return append(dash, p)
	}
	if len(dash) == 1 {
		return append(dash, point{p.x + d.x*1e-6, p.y + d.y*1e-6})
	}
	return dash
}
