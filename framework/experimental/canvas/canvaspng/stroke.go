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

const maxCorners = 4_000_000

// maxDashed is about how many corners dashes too short to see may have, and
// fewer when each is tall: a dash takes as long to fill as it has rows. Ones
// that can be seen may have twice as many.
const maxDashed = 1_000_000

// outline is the area a pen covers, in pieces that turn the same way, so the
// non-zero rule fills them as one.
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
	s.shortest = s.shortestPattern(p, back)
	if s.all(p, back) {
		return s.out, nil
	}
	// Dashes with caps have the most corners, so longer ones may do.
	s.crowded, s.out, s.corners, s.dotted = true, nil, 0, false
	if s.period > 0 && s.all(p, back) {
		return s.out, nil
	}
	return nil, fmt.Errorf("canvaspng: Stroke: the line's outline has over %d corners in the picture: draw fewer points, fewer dashes or a thinner line", maxCorners)
}

// all is false for a path with too many corners.
func (s *stroker) all(p path, back matrix) bool {
	for _, sub := range p.subs {
		s.curved, s.cap = sub.curved, s.pen.cap
		points := sub.line(back)
		switch {
		case s.dashed(points, sub.closed):
			s.cut(points, sub.closed)
		case len(points) > 1, len(sub.points) > 1 && s.period == 0:
			s.line(points, sub.closed)
		}
		if s.corners > maxCorners {
			return false
		}
	}
	return true
}

// hasSize is false for a path the browser draws nothing for.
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

// near is how far off its start, in pixels, a closed curve may end.
const near = 1e-6

func (p point) isNear(q point) bool { return math.Abs(p.x-q.x) < near && math.Abs(p.y-q.y) < near }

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
	m        matrix
	pen      pen
	cap      canvas.Cap
	half     float64
	reach    point
	period   float64
	shortest float64
	crowded  bool
	rows     float64
	box      bool
	curved   bool
	round    polygon
	views    []box
	out      []polygon
	corners  int
	free     polygon
	turns    []step
	dotted   bool
	lastDot  point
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

type step struct {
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

func (s *stroker) end(p, d point) {
	switch s.cap {
	case canvas.RoundCap:
		s.dot(p)
	case canvas.SquareCap:
		x, y := -d.y*s.half, d.x*s.half
		q := point{p.x + d.x*s.half, p.y + d.y*s.half}
		s.add(point{p.x + x, p.y + y}, point{q.x + x, q.y + y}, point{q.x - x, q.y - y}, point{p.x - x, p.y - y})
	}
}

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

// shortestPattern is how many pixels of a line a pattern under one pixel takes
// for no more dashes than maxDashed.
func (s *stroker) shortestPattern(p path, back matrix) float64 {
	if !(s.period > 0) {
		return 0
	}
	seen := 0.0
	for _, sub := range p.subs {
		points := sub.line(back)
		for i := 1; i < len(points); i++ {
			from, to := s.sight(points[i-1], points[i])
			seen += max(0, to-from) * s.pixels(points[i-1], points[i])
		}
	}
	tall := min(s.rows, 2*s.reach.y+1)
	return seen * float64(2*len(s.pen.dash)) * (1 + tall/10) / maxDashed
}

// dashed is false for a line with no gaps to see, or more than float64 can
// place.
func (s *stroker) dashed(points polygon, closed bool) bool {
	if len(points) < 2 || !(s.period > 0) {
		return false
	}
	times := 0.0
	for i, b := range points[1:] {
		times += between(points[i], b).long / s.period
	}
	short := s.crowded || s.period*s.m.size() < s.shortest
	// A line of few dashes with caps is shorter than the solid one when it starts
	// in a gap.
	solid := closed || s.pen.cap == canvas.ButtCap || times >= 100
	return times < 1e12 && !(short && solid && s.filled())
}

// filled is true when the caps of the dashes fill the gaps, or nearly.
func (s *stroker) filled() bool {
	for i := 1; i < len(s.pen.dash); i += 2 {
		gap := s.pen.dash[i]
		if gap-s.capped(gap) > 0.02*gap {
			return false
		}
	}
	return true
}

// capped is how much of a gap the caps on both sides of it are worth.
func (s *stroker) capped(gap float64) float64 {
	switch s.pen.cap {
	case canvas.RoundCap:
		x := min(gap/2, s.half)
		return (x*math.Sqrt(s.half*s.half-x*x) + s.half*s.half*math.Asin(x/s.half)) / s.half
	case canvas.SquareCap:
		return min(gap, s.pen.width)
	}
	return 0
}

func (s *stroker) pixels(a, b point) float64 {
	x, y := b.x-a.x, b.y-a.y
	return math.Hypot(s.m.a*x+s.m.c*y, s.m.b*x+s.m.d*y)
}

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

// start is where in the pattern the line begins, and what is left there.
func (s *stroker) start() (at int, left float64) {
	dash := s.pen.dash
	into := math.Mod(s.pen.offset, s.period)
	if into < 0 {
		into += s.period
	}
	for into > dash[at] || into == dash[at] && into > 0 {
		into -= dash[at]
		at = (at + 1) % len(dash)
	}
	return at, dash[at] - into
}

type cutter struct {
	*stroker
	// pattern is the pen's. Where that is too short it is one dash and one gap,
	// wide times as long, and the line holds it a whole number of times.
	pattern []float64
	wide    float64
	times   float64
	share   float64
	at      int
	left    float64
	dash    polygon
	// first waits to be drawn as the end of the last dash.
	first polygon
	hold  bool
}

// widen draws the pattern longer, for the same shade, where it takes too few
// pixels. The caps are then part of the dashes.
func (c *cutter) widen(pixels float64) {
	shortest := c.shortest
	if pixels >= 1 {
		shortest /= 2
	}
	wide := math.Ceil(shortest / pixels)
	if c.crowded {
		wide = max(wide, 2)
	}
	if !(wide > 1) || c.times*float64(len(c.pen.dash)) <= 2 {
		wide = 0
	} else if wide = c.times / max(1, math.Floor(c.times/wide)); c.share > 1 {
		wide = c.times
	}
	if wide == c.wide {
		return
	}
	was := c.pattern[c.at]
	c.wide, c.cap, c.pattern = wide, c.pen.cap, c.pen.dash
	if wide > 0 {
		long := wide * c.period
		on := long * c.share
		if c.cap = canvas.ButtCap; c.share > 1 {
			// The paint does not fit in the line, so its caps stay.
			c.cap, on = c.pen.cap, min(long, on-c.capped(math.Inf(1)))
		}
		c.pattern, c.at = []float64{on, long - on}, c.at%2
	}
	if was > 0 {
		c.left *= c.pattern[c.at] / was
	}
}

// painted is how many times its pattern a line has, and what the dashes and
// their caps paint as a share of it.
func (s *stroker) painted(points polygon, closed bool) (times, share float64) {
	for i, b := range points[1:] {
		times += between(points[i], b).long / s.period
	}
	each := 0.0
	for i, v := range s.pen.dash {
		each += s.part(i, v)
	}
	first, left := s.start()
	// How long the gap is that the caps at the ends are in.
	ends := math.Inf(1)
	if closed {
		ends = left * float64(first%2)
	}
	whole := max(0, math.Ceil(times)-1)
	sum, rest := whole*each, (times-whole)*s.period
	if first%2 == 1 {
		// Only one cap is in the gap a line starts with.
		sum -= s.capped(s.pen.dash[first])
	}
	at := first
	for rest > left {
		sum += s.part(at, left)
		rest -= left
		at = (at + 1) % len(s.pen.dash)
		left = s.pen.dash[at]
	}
	if at%2 == 0 {
		sum += rest
	} else {
		ends += rest
	}
	return times, (sum + s.capped(ends)) / (times * s.period)
}

// part is how much is painted of a dash with this much left, or of a gap.
func (s *stroker) part(at int, left float64) float64 {
	if at%2 == 0 {
		return left
	}
	return s.capped(s.pen.dash[at])
}

func (s *stroker) cut(points polygon, closed bool) {
	c := cutter{stroker: s, pattern: s.pen.dash}
	c.at, c.left = s.start()
	if c.times, c.share = s.painted(points, closed); c.times < 100 {
		// A line this short has its pattern a whole number of times only when each
		// is as wide.
		long := 0.0
		for i, b := range points[1:] {
			long += s.pixels(points[i], b)
		}
		c.widen(long / c.times)
		if c.wide > 0 && c.share > 1 {
			// One dash from the start of the line, wherever its pattern began.
			c.at, c.left = 0, c.pattern[0]
		}
	}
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

func (c *cutter) along(a, b point) {
	d := between(a, b)
	long := d.long
	if c.times >= 100 {
		c.widen(c.period * c.pixels(a, b) / long)
	}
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
		if hidden > c.period {
			done += math.Floor(hidden/c.period) * c.period
			c.begin(place())
		}
	}
	c.left -= long - done
	c.goTo(b)
}

func (c *cutter) turn(p point) {
	if c.goTo(p); c.hold {
		c.first, c.hold = slices.Clone(c.dash), false
	} else if len(c.dash) > 0 {
		c.line(c.dash, false)
	}
	c.at = (c.at + 1) % len(c.pattern)
	c.left = c.pattern[c.at]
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
