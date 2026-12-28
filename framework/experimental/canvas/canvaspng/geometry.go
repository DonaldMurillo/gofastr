package canvaspng

import (
	"cmp"
	"fmt"
	"image"
	"math"
	"slices"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
)

const flatness, near, subRows, maxCorners, maxDashed = 0.05, 1e-6, 16, 4_000_000, 1_000_000

type (
	matrix  struct{ a, b, c, d, e, f float64 }
	point   struct{ x, y float64 }
	polygon []point
	box     struct{ lo, hi point }
	mask    struct {
		rect image.Rectangle
		cov  []float32
	}
	edge struct {
		now, x, y, slope float64
		first, last, dir int32
	}
	rasterizer struct{ edges, active []edge }
	subpath    struct {
		points                          polygon
		closed, afterClose, curved, box bool
	}
	path []subpath
	pen  struct {
		width, miter, offset float64
		cap                  canvas.Cap
		join                 canvas.Join
		dash                 []float64
	}
	step struct {
		point
		long float64
	}
	stroker struct {
		m                            matrix
		pen                          pen
		cap                          canvas.Cap
		half, period, shortest, rows float64
		reach, lastDot               point
		crowded, box, curved, dotted bool
		round, free                  polygon
		views                        [2]box
		out                          []polygon
		corners                      int
		turns                        []step
	}
	cutter struct {
		*stroker
		pattern                  []float64
		wide, times, share, left float64
		at                       int
		dash, first              polygon
		hold                     bool
	}
)

func (m matrix) mul(n matrix) matrix {
	return matrix{
		m.a*n.a + m.c*n.b, m.b*n.a + m.d*n.b, m.a*n.c + m.c*n.d,
		m.b*n.c + m.d*n.d, m.a*n.e + m.c*n.f + m.e, m.b*n.e + m.d*n.f + m.f,
	}
}
func (m matrix) at(x, y float64) point { return point{m.a*x + m.c*y + m.e, m.b*x + m.d*y + m.f} }
func (m matrix) size() float64         { return max(math.Hypot(m.a, m.b), math.Hypot(m.c, m.d)) }
func (m matrix) reach(r float64) point {
	return point{r * (math.Abs(m.a) + math.Abs(m.c)), r * (math.Abs(m.b) + math.Abs(m.d))}
}
func (m matrix) boxCorners(x0, y0, x1, y1 float64) [4]point {
	return [4]point{m.at(x0, y0), m.at(x1, y0), m.at(x1, y1), m.at(x0, y1)}
}
func (m matrix) flattens() bool {
	a, i := math.Frexp(m.a)
	b, j := math.Frexp(m.b)
	c, k := math.Frexp(m.c)
	d, l := math.Frexp(m.d)
	ad, bc := a*d, b*c
	if ad == 0 || bc == 0 {
		return ad == bc
	}
	if by := i + l - j - k; by > 0 {
		bc = math.Ldexp(bc, -by)
	} else {
		ad = math.Ldexp(ad, by)
	}
	return !(math.Abs(ad-bc) > 1e-15*max(math.Abs(ad), math.Abs(bc)))
}
func (m matrix) inverse() (matrix, bool) {
	det := m.a*m.d - m.b*m.c
	if m.flattens() || !(math.Abs(det) > 0) || math.IsInf(det, 0) {
		return matrix{}, false
	}
	return matrix{m.d / det, -m.b / det, -m.c / det, m.a / det, (m.c*m.f - m.d*m.e) / det, (m.b*m.e - m.a*m.f) / det}, true
}

func finite(v float64) bool           { return math.Abs(v) <= math.MaxFloat32 }
func wholePixels(v float64) int       { const far = 1 << 24; return int(math.Round(min(max(v, -far), far))) }
func seenIn(views [2]box, b box) bool { return b.meets(views[0]) || b.meets(views[1]) }
func (p point) isNear(q point) bool   { return math.Abs(p.x-q.x) < near && math.Abs(p.y-q.y) < near }
func newMask(r image.Rectangle) mask  { return mask{r, make([]float32, r.Dx()*r.Dy())} }
func (b box) meets(c box) bool {
	return b.lo.x < c.hi.x && c.lo.x < b.hi.x && b.lo.y < c.hi.y && c.lo.y < b.hi.y
}
func (b box) grown(x, y float64) box {
	return box{point{b.lo.x - x, b.lo.y - y}, point{b.hi.x + x, b.hi.y + y}}
}
func (m mask) at(x, y int) float32 {
	if !(image.Point{X: x, Y: y}).In(m.rect) {
		return 0
	}
	return m.cov[(y-m.rect.Min.Y)*m.rect.Dx()+x-m.rect.Min.X]
}
func (m mask) mul(fn func(x, y int) float32) {
	w := m.rect.Dx()
	for i, v := range m.cov {
		if v > 0 {
			m.cov[i] = v * fn(m.rect.Min.X+i%w, m.rect.Min.Y+i/w)
		}
	}
}
func (b box) within(p, q point) (from, to float64) {
	from, to = 0, 1
	for _, s := range [2][4]float64{{p.x, q.x, b.lo.x, b.hi.x}, {p.y, q.y, b.lo.y, b.hi.y}} {
		if long := s[1] - s[0]; long == 0 {
			if s[0] < s[2] || s[0] > s[3] {
				return 1, 0
			}
		} else {
			u, v := (s[2]-s[0])/long, (s[3]-s[0])/long
			from, to = max(from, min(u, v)), min(to, max(u, v))
		}
	}
	return from, to
}
func boxOf(shapes ...polygon) box {
	b := box{point{math.Inf(1), math.Inf(1)}, point{math.Inf(-1), math.Inf(-1)}}
	for _, shape := range shapes {
		for _, p := range shape {
			b.lo, b.hi = point{min(b.lo.x, p.x), min(b.lo.y, p.y)}, point{max(b.hi.x, p.x), max(b.hi.y, p.y)}
		}
	}
	return b
}
func pixelBounds(shapes []polygon) image.Rectangle {
	b := boxOf(shapes...)
	return image.Rectangle{
		image.Pt(wholePixels(math.Floor(b.lo.x)), wholePixels(math.Floor(b.lo.y))),
		image.Pt(wholePixels(math.Ceil(b.hi.x)), wholePixels(math.Ceil(b.hi.y))),
	}
}
func arcSteps(radius, sweep float64) int {
	if !(radius > flatness) {
		return 4
	}
	return int(min(max(math.Ceil(math.Abs(sweep)/(2*math.Acos(1-flatness/radius))), 1), 1024))
}
func circle(pixels float64) polygon {
	out := make(polygon, max(3, arcSteps(pixels, 2*math.Pi)))
	turn := 2 * math.Pi / float64(len(out))
	r := math.Sqrt(turn / math.Sin(turn))
	for i := range out {
		s, c := math.Sincos(turn * float64(i))
		out[i] = point{r * c, r * s}
	}
	return out
}
func along(steps int, to func(float64)) {
	const short = 1.0 / 4096
	to(short)
	for i := 1; i < steps; i++ {
		to(float64(i) / float64(steps))
	}
	to(1 - short)
	to(1)
}

func (p *path) moveTo(at point) { *p = append(*p, subpath{points: polygon{at}}) }
func (p *path) last() *subpath  { return &(*p)[len(*p)-1] }
func (p *path) lineTo(at point) {
	if len(*p) == 0 {
		p.moveTo(at)
		return
	}
	p.last().points = append(p.last().points, at)
}
func (p *path) close() {
	if len(*p) == 0 {
		return
	}
	last := p.last()
	if len(last.points) == 1 {
		if last.afterClose {
			return
		}
		last.points = append(last.points, last.points[0])
	}
	last.closed = true
	*p = append(*p, subpath{points: last.points[:1:1], afterClose: true})
}
func (p *path) pen() (point, bool) {
	if len(*p) == 0 {
		return point{}, false
	}
	pts := p.last().points
	return pts[len(pts)-1], true
}
func (p *path) curveTo(c1, c2, to point) {
	from, ok := p.pen()
	if !ok {
		p.moveTo(c1)
		from = c1
	}
	bend := max(math.Hypot(from.x-2*c1.x+c2.x, from.y-2*c1.y+c2.y), math.Hypot(c1.x-2*c2.x+to.x, c1.y-2*c2.y+to.y))
	along(int(min(max(math.Ceil(math.Sqrt(6*bend/(8*flatness))), 8), 1024)), func(t float64) {
		u := 1 - t
		p.lineTo(point{
			u*u*u*from.x + 3*u*u*t*c1.x + 3*u*t*t*c2.x + t*t*t*to.x,
			u*u*u*from.y + 3*u*u*t*c1.y + 3*u*t*t*c2.y + t*t*t*to.y,
		})
	})
	p.last().curved = true
}
func (p *path) quadTo(c, to point) {
	from, ok := p.pen()
	if !ok {
		p.moveTo(c)
		from = c
	}
	p.curveTo(point{(from.x + 2*c.x) / 3, (from.y + 2*c.y) / 3}, point{(to.x + 2*c.x) / 3, (to.y + 2*c.y) / 3}, to)
}
func (p *path) ellipse(m matrix, start, end float64, ccw bool) {
	sign := 1.0
	if ccw {
		sign = -1
	}
	sweep := min(sign*(end-start), 2*math.Pi)
	if sweep < 0 {
		sweep = 2*math.Pi - math.Mod(-sweep, 2*math.Pi)
	}
	sweep *= sign
	to := func(t float64) { p.lineTo(m.at(math.Cos(start+sweep*t), math.Sin(start+sweep*t))) }
	to(0)
	along(max(arcSteps(m.size(), sweep), int(math.Ceil(math.Abs(sweep)/0.13))), to)
	p.last().curved = true
}
func (p *path) arcTo(m matrix, a, b, c point, r float64) {
	ax, ay, cx, cy := a.x-b.x, a.y-b.y, c.x-b.x, c.y-b.y
	la, lc, cross := math.Hypot(ax, ay), math.Hypot(cx, cy), ax*cy-ay*cx
	if la == 0 || lc == 0 || r == 0 || math.Abs(cross) < 1e-9*la*lc {
		p.lineTo(m.at(b.x, b.y))
		return
	}
	half := math.Atan2(math.Abs(cross), ax*cx+ay*cy) / 2
	reach, bx, by := r/math.Tan(half), ax/la+cx/lc, ay/la+cy/lc
	mid := r / math.Sin(half) / math.Hypot(bx, by)
	center := point{b.x + bx*mid, b.y + by*mid}
	from := math.Atan2(b.y+ay/la*reach-center.y, b.x+ax/la*reach-center.x)
	to := math.Atan2(b.y+cy/lc*reach-center.y, b.x+cx/lc*reach-center.x)
	p.ellipse(m.mul(matrix{r, 0, 0, r, center.x, center.y}), from, to, cross > 0)
}
func (p *path) rect(m matrix, x, y, w, h float64) {
	p.moveTo(m.at(x, y))
	if w == 0 && h == 0 {
		return
	}
	for _, q := range [3]point{{x + w, y}, {x + w, y + h}, {x, y + h}} {
		p.lineTo(m.at(q.x, q.y))
	}
	p.last().box = true
	p.close()
}
func (p *path) roundRect(m matrix, x, y, w, h, r float64) {
	to := upright(x, y, w, h)
	m, r, first := m.mul(matrix{1, 0, 0, 1, to.X, to.Y}), min(r, to.W/2, to.H/2), 0
	p.moveTo(m.at(r, 0))
	if (w < 0) != (h < 0) {
		m, to.W, to.H, first = m.mul(matrix{0, 1, 1, 0, 0, 0}), to.H, to.W, 3
	}
	for i := range 4 {
		corner := (first + i) % 4
		c := [4]point{{to.W - r, r}, {to.W - r, to.H - r}, {r, to.H - r}, {r, r}}[corner]
		start := float64(corner-1) * math.Pi / 2
		p.ellipse(m.mul(matrix{r, 0, 0, r, c.x, c.y}), start, start+math.Pi/2, false)
	}
	p.close()
	p.moveTo(m.at(0, 0))
}
func (p *path) polyline(m matrix, xs, ys []float64) {
	gap := true
	for i := range xs {
		if !finite(xs[i]) || !finite(ys[i]) {
			gap = true
		} else if gap {
			p.moveTo(m.at(xs[i], ys[i]))
			gap = false
		} else {
			p.lineTo(m.at(xs[i], ys[i]))
		}
	}
}
func (p path) subsOver(minPts int) []polygon {
	out := make([]polygon, 0, len(p))
	for _, sub := range p {
		if len(sub.points) > minPts {
			out = append(out, sub.points)
		}
	}
	return out
}
func (p path) hasSize() bool { b := boxOf(p.subsOver(1)...); return b.lo.x < b.hi.x || b.lo.y < b.hi.y }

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
		if start < next {
			r.join(r.edges[start:next], line, width)
		}
		m.addLine(int(line/subRows), r.active, evenOdd)
	}
	return m
}
func (r *rasterizer) collect(rect image.Rectangle, shapes []polygon) {
	corners := 0
	for _, shape := range shapes {
		corners += len(shape)
	}
	r.edges = slices.Grow(r.edges[:0], corners)
	left, top, lines := float64(rect.Min.X), float64(rect.Min.Y), float64(rect.Dy()*subRows)
	for _, shape := range shapes {
		for i, b := range shape {
			a, dir := shape[(i+len(shape)-1)%len(shape)], int32(1)
			if a.y > b.y {
				a, b, dir = b, a, -1
			}
			first, last := max(0, math.Ceil((a.y-top)*subRows-0.5)), min(lines, math.Ceil((b.y-top)*subRows-0.5))
			if first < last {
				r.edges = append(r.edges, edge{x: a.x - left, y: a.y - top, slope: (b.x - a.x) / (b.y - a.y), first: int32(first), last: int32(last), dir: dir})
			}
		}
	}
	slices.SortFunc(r.edges, func(a, b edge) int { return cmp.Compare(a.first, b.first) })
}
func (e *edge) moveTo(line int32, width float64) {
	x := e.x + e.slope*((float64(line)+0.5)/subRows-e.y)
	if !(x > 0) {
		x = 0
	}
	e.now = min(x, width)
}
func byPlace(a, b edge) int { return cmp.Compare(a.now, b.now) }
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
		r.active[at+i], end = starting[i], at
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
func (m mask) addSpan(row int, from, to float64) {
	if from == to {
		return
	}
	w := m.rect.Dx()
	px := m.cov[row*w : (row+1)*w]
	first, last := int(from), min(int(to), w-1)
	if first == last {
		px[first] += float32((to - from) / subRows)
		return
	}
	px[first] += float32((float64(first+1) - from) / subRows)
	for i := first + 1; i < last; i++ {
		px[i] += 1.0 / subRows
	}
	px[last] += float32((to - float64(last)) / subRows)
}

func (p path) outline(m matrix, pen pen, views [2]box) ([]polygon, error) {
	back, ok := m.inverse()
	if !ok {
		return nil, nil
	}
	if len(pen.dash)%2 == 1 {
		pen.dash = slices.Concat(pen.dash, pen.dash)
	}
	at, half := slices.IndexFunc(p, func(sub subpath) bool { return len(sub.points) > 1 }), pen.width/2
	s := stroker{
		m: m, pen: pen, half: half, round: circle(half * m.size()), views: views, reach: m.reach(half),
		rows: max(views[0].hi.y-views[0].lo.y, views[1].hi.y-views[1].lo.y),
		box:  at >= 0 && p[at].box && at == len(p)-2 && len(p[at+1].points) == 1,
	}
	for _, v := range s.pen.dash {
		s.period += v
	}
	s.shortest = s.shortestPattern(p, back)
	if s.all(p, back) {
		return s.out, nil
	}
	if s.crowded, s.out, s.corners, s.dotted = true, nil, 0, false; s.period > 0 && s.all(p, back) {
		return s.out, nil
	}
	return nil, fmt.Errorf("canvaspng: Stroke: the line's outline has over %d corners in the picture: draw fewer points, fewer dashes or a thinner line", maxCorners)
}
func (s *stroker) all(p path, back matrix) bool {
	for _, sub := range p {
		s.curved, s.cap = sub.curved, s.pen.cap
		pts := sub.line(back)
		if times, ok := s.dashed(pts, sub.closed); ok {
			s.cut(pts, sub.closed, times)
		} else if len(pts) > 1 || len(sub.points) > 1 && s.period == 0 {
			s.line(pts, sub.closed)
		}
		if s.corners > maxCorners {
			return false
		}
	}
	return true
}
func (sub subpath) line(m matrix) polygon {
	pts := make(polygon, 0, len(sub.points)+1)
	var last point
	for _, q := range sub.points {
		if len(pts) == 0 || !q.isNear(last) {
			pts, last = append(pts, m.at(q.x, q.y)), q
		}
	}
	if sub.closed && len(pts) > 1 {
		if last.isNear(sub.points[0]) {
			pts = pts[:len(pts)-1]
		}
		pts = append(pts, pts[0])
	}
	return pts
}
func (s *stroker) add(points ...point) {
	if s.corners > maxCorners {
		return
	}
	if len(s.free) < len(points) {
		s.free = make(polygon, max(4096, len(points)))
	}
	shape, area := s.free[:len(points):len(points)], 0.0
	for i, p := range points {
		shape[i] = s.m.at(p.x, p.y)
	}
	if !seenIn(s.views, boxOf(shape)) {
		return
	}
	for i, b := range shape {
		a := shape[(i+len(shape)-1)%len(shape)]
		area += a.x*b.y - b.x*a.y
	}
	if area < 0 {
		slices.Reverse(shape)
	}
	s.free, s.corners, s.out = s.free[len(points):], s.corners+len(shape), append(s.out, shape)
}
func (s *stroker) bar(a, b, d point) {
	x, y := -d.y*s.half, d.x*s.half
	s.add(point{a.x + x, a.y + y}, point{b.x + x, b.y + y}, point{b.x - x, b.y - y}, point{a.x - x, a.y - y})
}
func (s *stroker) dot(at point) {
	c := s.m.at(at.x, at.y)
	if s.dotted && math.Hypot(c.x-s.lastDot.x, c.y-s.lastDot.y) < flatness || !seenIn(s.views, box{c, c}.grown(s.reach.x, s.reach.y)) {
		return
	}
	s.dotted, s.lastDot = true, c
	pts := make([]point, len(s.round))
	for i, q := range s.round {
		pts[i] = point{at.x + s.half*q.x, at.y + s.half*q.y}
	}
	s.add(pts...)
}
func between(a, b point) step {
	long := math.Hypot(b.x-a.x, b.y-a.y)
	return step{point{(b.x - a.x) / long, (b.y - a.y) / long}, long}
}
func (s *stroker) line(pts polygon, closed bool) {
	if len(pts) == 1 {
		s.end(pts[0], point{1, 0})
		s.end(pts[0], point{-1, 0})
		return
	}
	turns := slices.Grow(s.turns[:0], len(pts)-1)[:len(pts)-1]
	s.turns = turns
	for i := range turns {
		a, b := pts[i], pts[i+1]
		d := between(a, b)
		turns[i] = d
		s.bar(a, b, d.point)
		if i > 0 {
			s.join(a, turns[i-1], d)
		}
	}
	last := len(pts) - 1
	if closed {
		s.join(pts[0], turns[last-1], turns[0])
		return
	}
	s.end(pts[0], point{-turns[0].x, -turns[0].y})
	s.end(pts[last], turns[last-1].point)
}
func (s *stroker) end(p, d point) {
	if s.cap == canvas.RoundCap {
		s.dot(p)
	} else if s.cap == canvas.SquareCap {
		s.bar(p, point{p.x + d.x*s.half, p.y + d.y*s.half}, d)
	}
}
func (s *stroker) join(p point, d, e step) {
	cross, dot := d.x*e.y-d.y*e.x, d.x*e.x+d.y*e.y
	if cross == 0 && dot > 0 {
		return
	}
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
		across := func(q point) point { return point{2*p.x - q.x, 2*p.y - q.y} }
		s.add(p, across(a), across(tip), across(b))
	}
}
func (s *stroker) shortestPattern(p path, back matrix) float64 {
	if !(s.period > 0) {
		return 0
	}
	seen := 0.0
	for _, sub := range p {
		pts := sub.line(back)
		for i := 1; i < len(pts); i++ {
			from, to := s.sight(pts[i-1], pts[i])
			seen += max(0, to-from) * s.pixels(pts[i-1], pts[i])
		}
	}
	return seen * float64(2*len(s.pen.dash)) * (1 + min(s.rows, 2*s.reach.y+1)/10) / maxDashed
}
func (s *stroker) dashed(pts polygon, closed bool) (float64, bool) {
	if len(pts) < 2 || !(s.period > 0) {
		return 0, false
	}
	times := 0.0
	for i, b := range pts[1:] {
		times += between(pts[i], b).long / s.period
	}
	if !(times < 1e12) {
		return times, false
	}
	if (s.crowded || s.period*s.m.size() < s.shortest) && (closed || s.pen.cap == canvas.ButtCap || times >= 100) {
		for i := 1; i < len(s.pen.dash); i += 2 {
			if g := s.pen.dash[i]; g-s.capped(g) > 0.02*g {
				return times, true
			}
		}
		return times, false
	}
	return times, true
}
func (s *stroker) capped(gap float64) float64 {
	if s.pen.cap == canvas.RoundCap {
		x := min(gap/2, s.half)
		return (x*math.Sqrt(s.half*s.half-x*x) + s.half*s.half*math.Asin(x/s.half)) / s.half
	}
	if s.pen.cap == canvas.SquareCap {
		return min(gap, s.pen.width)
	}
	return 0
}
func (s *stroker) pixels(a, b point) float64 {
	x, y := b.x-a.x, b.y-a.y
	return math.Hypot(s.m.a*x+s.m.c*y, s.m.b*x+s.m.d*y)
}
func (s *stroker) sight(a, b point) (from, to float64) {
	from, to, p, q := 1.0, 0.0, s.m.at(a.x, a.y), s.m.at(b.x, b.y)
	for _, v := range s.views {
		if in, out := v.grown(2*s.reach.x, 2*s.reach.y).within(p, q); in <= out {
			from, to = min(from, in), max(to, out)
		}
	}
	return min(from, to), to
}
func (s *stroker) start() (at int, left float64) {
	dash, into := s.pen.dash, math.Mod(s.pen.offset, s.period)
	if into < 0 {
		into += s.period
	}
	for into > dash[at] || into == dash[at] && into > 0 {
		into -= dash[at]
		at = (at + 1) % len(dash)
	}
	return at, dash[at] - into
}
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
		long, on := wide*c.period, wide*c.period*c.share
		if c.cap = canvas.ButtCap; c.share > 1 {
			c.cap, on = c.pen.cap, min(long, on-c.capped(math.Inf(1)))
		}
		c.pattern, c.at = []float64{on, long - on}, c.at%2
	}
	if was > 0 {
		c.left *= c.pattern[c.at] / was
	}
}
func (s *stroker) painted(times float64, closed bool) float64 {
	part := func(at int, left float64) float64 {
		if at%2 == 0 {
			return left
		}
		return s.capped(s.pen.dash[at])
	}
	each := 0.0
	for i, v := range s.pen.dash {
		each += part(i, v)
	}
	first, left := s.start()
	ends := math.Inf(1)
	if closed {
		ends = left * float64(first%2)
	}
	whole := max(0, math.Ceil(times)-1)
	sum, rest, at := whole*each-float64(first%2)*s.capped(s.pen.dash[first]), (times-whole)*s.period, first
	for rest > left {
		sum, rest, at = sum+part(at, left), rest-left, (at+1)%len(s.pen.dash)
		left = s.pen.dash[at]
	}
	if at%2 == 0 {
		sum += rest
	} else {
		ends += rest
	}
	return (sum + s.capped(ends)) / (times * s.period)
}
func (s *stroker) cut(pts polygon, closed bool, times float64) {
	c := cutter{stroker: s, pattern: s.pen.dash, times: times, share: s.painted(times, closed)}
	c.at, c.left = s.start()
	if c.times < 100 {
		long := 0.0
		for i, b := range pts[1:] {
			long += s.pixels(pts[i], b)
		}
		c.widen(long / c.times)
		if c.wide > 0 && c.share > 1 {
			c.at, c.left = 0, c.pattern[0]
		}
	}
	c.hold = closed && c.at%2 == 0
	c.begin(pts[0])
	for i, b := range pts[1:] {
		c.along(pts[i], b)
	}
	if c.hold {
		s.line(pts, s.box)
	} else if len(c.first) > 0 {
		if len(c.dash) > 0 {
			c.first = append(c.dash, c.first[1:]...)
		}
		s.line(c.first, false)
	} else if len(c.dash) > 1 {
		s.line(c.dash, false)
	}
}
func (c *cutter) along(a, b point) {
	d := between(a, b)
	if c.times >= 100 {
		c.widen(c.period * c.pixels(a, b) / d.long)
	}
	from, to := c.sight(a, b)
	done := 0.0
	place := func() point { return point{a.x + d.x*done, a.y + d.y*done} }
	for d.long-done > c.left {
		done += c.left
		p := place()
		if c.goTo(p); c.hold {
			c.first, c.hold = slices.Clone(c.dash), false
		} else if len(c.dash) > 0 {
			c.line(c.dash, false)
		}
		c.at = (c.at + 1) % len(c.pattern)
		c.left = c.pattern[c.at]
		c.begin(p)
		hidden := from*d.long - done
		if done > to*d.long {
			hidden = d.long - done
		}
		if hidden > c.period {
			done += math.Floor(hidden/c.period) * c.period
			c.begin(place())
		}
	}
	c.left -= d.long - done
	c.goTo(b)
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
