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

// maxDashes is the most dashes and gaps a line is cut into where it can be
// seen, and fewer when each is tall: a dash takes as long to fill as it has
// rows. Past it the line is solid.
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
	half := pen.width / 2
	s := stroker{
		m: m, pen: pen, half: half, round: circle(half * m.size()), views: views,
		reach: point{half * (math.Abs(m.a) + math.Abs(m.c)), half * (math.Abs(m.b) + math.Abs(m.d))},
	}
	if len(pen.dash)%2 == 1 {
		s.pen.dash = slices.Concat(pen.dash, pen.dash)
	}
	for _, v := range s.pen.dash {
		s.period += v
	}
	for _, v := range views {
		s.rows = max(s.rows, v.hi.y-v.lo.y)
	}
	s.box = p.isBox()
	for _, sub := range p.subs {
		s.curved = sub.curved
		switch points := sub.line(back); {
		case len(points) > 1 && s.dashed(points):
			s.cut(points, sub.closed)
		case len(points) > 1, len(sub.points) > 1 && s.period == 0:
			s.line(points, sub.closed)
		}
		if s.corners > maxCorners {
			return nil, fmt.Errorf("canvaspng: Stroke: the line's outline has over %d corners in the picture: draw fewer points or a thinner line", maxCorners)
		}
	}
	return s.out, nil
}

// hasSize is false for a path that is all in one place, for which the browser
// draws nothing. Such a part of a path that has a size is a dot.
func (p path) hasSize() bool {
	var lines []polygon
	for _, sub := range p.subs {
		if len(sub.points) > 1 {
			lines = append(lines, sub.points)
		}
	}
	b := boxOf(lines...)
	return b.lo.x < b.hi.x || b.lo.y < b.hi.y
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
	// reach is how far, in pixels, the pen's circle goes from its middle.
	reach point
	// period is the length of the pen's dashes and gaps.
	period float64
	// rows is how many rows of pixels a piece can have.
	rows float64
	// box is set for a path that is one rectangle.
	box bool
	// curved is set for a line that has a curve in it.
	curved bool
	// round is a circle of radius 1.
	round   polygon
	views   []box
	out     []polygon
	corners int
	// free is room for the next pieces.
	free    polygon
	turns   []step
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
	if s.dotted && math.Hypot(c.x-s.lastDot.x, c.y-s.lastDot.y) < flatness || !s.seen(box{c, c}.grown(s.reach.x, s.reach.y)) {
		return
	}
	s.dotted, s.lastDot = true, c
	points := make([]point, len(s.round))
	for i, q := range s.round {
		points[i] = point{at.x + s.half*q.x, at.y + s.half*q.y}
	}
	s.add(points...)
}

// step is the way from one point to the next.
type step struct {
	// point is its direction, of length 1.
	point
	long float64
}

func between(a, b point) step {
	long := math.Hypot(b.x-a.x, b.y-a.y)
	return step{point{(b.x - a.x) / long, (b.y - a.y) / long}, long}
}

func (s *stroker) line(points polygon, closed bool) {
	if len(points) == 1 {
		// A dot has no direction, so its caps are level.
		s.end(points[0], point{1, 0})
		s.end(points[0], point{-1, 0})
		return
	}
	turns := slices.Grow(s.turns[:0], len(points)-1)[:len(points)-1]
	s.turns = turns
	for i := range turns {
		a, b := points[i], points[i+1]
		d := between(a, b)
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
	s.end(points[last], turns[last-1].point)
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

// join fills the outside of the corner at p, between the steps d and e.
func (s *stroker) join(p point, d, e step) {
	cross, dot := d.x*e.y-d.y*e.x, d.x*e.x+d.y*e.y
	if cross == 0 && dot > 0 {
		return
	}
	// A corner this slight, 0.14 or less, is a step along a curve.
	slight := dot > 0.99
	if s.pen.join == canvas.RoundJoin && !slight {
		s.dot(p)
		return
	}
	side := -math.Copysign(s.half, cross)
	a, b := point{p.x - d.y*side, p.y + d.x*side}, point{p.x - e.y*side, p.y + e.x*side}
	if !slight && (s.pen.join != canvas.MiterJoin || 2 > s.pen.miter*s.pen.miter*(1+dot)) {
		s.add(p, a, b)
		return
	}
	tip := point{p.x + (a.x+b.x-2*p.x)/(1+dot), p.y + (a.y+b.y-2*p.y)/(1+dot)}
	s.add(p, a, tip, b)
	if slight && s.curved && s.half*math.Abs(cross) > min(d.long, e.long) {
		// The curve is tighter than the pen, which goes past its middle.
		across := func(q point) point { return point{2*p.x - q.x, 2*p.y - q.y} }
		s.add(p, across(a), across(tip), across(b))
	}
}

// dashed reports whether the pen cuts the line, and into few enough dashes.
func (s *stroker) dashed(points polygon) bool {
	if !(s.period > 0) {
		return false
	}
	pieces := 0.0
	for i, b := range points[1:] {
		a := points[i]
		long := between(a, b).long / s.period
		if !(long < 1e12) {
			// Too long to know where a dash is.
			return false
		}
		from, to := s.sight(a, b)
		down := s.m.b*(b.x-a.x) + s.m.d*(b.y-a.y)
		tall := min(s.rows, 2*s.reach.y+math.Abs(down)/long)
		pieces += min(long, (to-from)*long+2) * float64(len(s.pen.dash)) * (1 + tall/10)
	}
	return pieces <= maxDashes
}

// sight is the part of the line from a to b that may be seen, from 0 to 1.
func (s *stroker) sight(a, b point) (from, to float64) {
	from, to = 1, 0
	p, q := s.m.at(a.x, a.y), s.m.at(b.x, b.y)
	for _, v := range s.views {
		// A square cap reaches further than the pen's circle.
		if in, out := v.grown(2*s.reach.x, 2*s.reach.y).within(p, q); in <= out {
			from, to = min(from, in), max(to, out)
		}
	}
	return min(from, to), to
}

// pattern is the place in the pen's pattern at its offset, and what is left
// of that dash or gap.
func (s *stroker) pattern() (at int, left float64) {
	into := math.Mod(s.pen.offset, s.period)
	if into < 0 {
		into += s.period
	}
	dash := s.pen.dash
	for into > dash[at] || into == dash[at] && into > 0 {
		into -= dash[at]
		at = (at + 1) % len(dash)
	}
	return at, dash[at] - into
}

// cutter draws the dashes of a line one by one.
type cutter struct {
	*stroker
	// at is the place in the pen's pattern, and left what is left of that dash
	// or gap.
	at   int
	left float64
	// dash has no points in a gap.
	dash polygon
	// first is the first dash of a closed line. It is held back, to be drawn as
	// the end of the last.
	first polygon
	hold  bool
}

func (s *stroker) cut(points polygon, closed bool) {
	c := cutter{stroker: s}
	c.at, c.left = s.pattern()
	c.hold = closed && c.at%2 == 0
	c.begin(points[0])
	for i, b := range points[1:] {
		c.along(points[i], b)
	}
	switch {
	case c.hold:
		// The browser joins the ends of a dash as long as the whole line only on
		// a rectangle that is on its own.
		s.line(points, s.box)
	case len(c.first) > 0 && len(c.dash) > 0:
		s.line(append(c.dash, c.first[1:]...), false)
	case len(c.first) > 0:
		s.line(c.first, false)
	case len(c.dash) > 1:
		s.line(c.dash, false)
	}
}

// along goes on from a to b, over what is out of sight in one step.
func (c *cutter) along(a, b point) {
	d := between(a, b)
	long := d.long
	from, to := c.sight(a, b)
	done := 0.0
	place := func() point { return point{a.x + d.x*done, a.y + d.y*done} }
	for long-done > c.left {
		done += c.left
		c.turn(place())
		hidden := from*long - done
		if done > to*long {
			hidden = long - done
		}
		if periods := math.Floor(hidden / c.period); periods > 0 {
			done += periods * c.period
			c.begin(place())
		}
	}
	c.left -= long - done
	c.goTo(b)
}

// turn ends the dash or the gap at p and begins the next.
func (c *cutter) turn(p point) {
	if c.goTo(p); c.hold {
		c.first, c.hold = slices.Clone(c.dash), false
	} else if len(c.dash) > 0 {
		c.line(c.dash, false)
	}
	c.at = (c.at + 1) % len(c.pen.dash)
	c.left = c.pen.dash[c.at]
	c.begin(p)
}

func (c *cutter) begin(p point) {
	if c.dash = c.dash[:0]; c.at%2 == 0 {
		c.dash = append(c.dash, p)
	}
}

func (c *cutter) goTo(p point) {
	if n := len(c.dash); n > 0 && c.dash[n-1] != p {
		c.dash = append(c.dash, p)
	}
}
