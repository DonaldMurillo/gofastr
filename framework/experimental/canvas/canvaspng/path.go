package canvaspng

import "math"

// matrix is [a c e; b d f], as in the browser's DOMMatrix.
type matrix struct{ a, b, c, d, e, f float64 }

func (m matrix) mul(n matrix) matrix {
	return matrix{
		a: m.a*n.a + m.c*n.b, b: m.b*n.a + m.d*n.b,
		c: m.a*n.c + m.c*n.d, d: m.b*n.c + m.d*n.d,
		e: m.a*n.e + m.c*n.f + m.e, f: m.b*n.e + m.d*n.f + m.f,
	}
}

func (m matrix) at(x, y float64) point {
	return point{m.a*x + m.c*y + m.e, m.b*x + m.d*y + m.f}
}

func (m matrix) inverse() (matrix, bool) {
	det := m.a*m.d - m.b*m.c
	if det == 0 || math.IsNaN(det) || math.IsInf(det, 0) {
		return matrix{}, false
	}
	return matrix{
		a: m.d / det, b: -m.b / det, c: -m.c / det, d: m.a / det,
		e: (m.c*m.f - m.d*m.e) / det, f: (m.b*m.e - m.a*m.f) / det,
	}, true
}

// size is about how many pixels one unit becomes.
func (m matrix) size() float64 { return max(math.Hypot(m.a, m.b), math.Hypot(m.c, m.d)) }

// flatness is how far, in pixels, a drawn line may leave its curve.
const flatness = 0.05

// arcSteps is how many lines stand for sweep radians of a circle.
func arcSteps(radius, sweep float64) int {
	if !(radius > flatness) {
		return 4
	}
	return int(min(max(math.Ceil(math.Abs(sweep)/(2*math.Acos(1-flatness/radius))), 1), 1024))
}

// circle is a circle of radius 1, with the corners one of pixels needs.
func circle(pixels float64) polygon {
	out := make(polygon, arcSteps(pixels, 2*math.Pi))
	for i := range out {
		sin, cos := math.Sincos(2 * math.Pi * float64(i) / float64(len(out)))
		out[i] = point{cos, sin}
	}
	return out
}

func curveSteps(bend float64) int {
	return int(min(max(math.Ceil(math.Sqrt(bend/(8*flatness))), 8), 1024))
}

type subpath struct {
	points polygon
	closed bool
}

// path is a list of shapes in picture pixels, curves already made of lines.
type path struct{ subs []subpath }

func (p *path) moveTo(at point) { p.subs = append(p.subs, subpath{points: polygon{at}}) }

func (p *path) lineTo(at point) {
	if len(p.subs) == 0 {
		p.moveTo(at)
		return
	}
	last := &p.subs[len(p.subs)-1]
	last.points = append(last.points, at)
}

func (p *path) close() {
	if len(p.subs) == 0 {
		return
	}
	last := &p.subs[len(p.subs)-1]
	if len(last.points) > 1 {
		last.closed = true
		p.moveTo(last.points[0])
	}
}

func (p *path) pen() (at point, ok bool) {
	if len(p.subs) == 0 {
		return point{}, false
	}
	points := p.subs[len(p.subs)-1].points
	return points[len(points)-1], true
}

func (p *path) curveTo(c1, c2, to point) {
	from, ok := p.pen()
	if !ok {
		p.moveTo(c1)
		from = c1
	}
	bend := max(math.Hypot(from.x-2*c1.x+c2.x, from.y-2*c1.y+c2.y), math.Hypot(c1.x-2*c2.x+to.x, c1.y-2*c2.y+to.y))
	steps := curveSteps(6 * bend)
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		u := 1 - t
		p.lineTo(point{
			u*u*u*from.x + 3*u*u*t*c1.x + 3*u*t*t*c2.x + t*t*t*to.x,
			u*u*u*from.y + 3*u*u*t*c1.y + 3*u*t*t*c2.y + t*t*t*to.y,
		})
	}
}

func (p *path) quadTo(c, to point) {
	from, ok := p.pen()
	if !ok {
		from = c
	}
	third := func(end point) point { return point{(end.x + 2*c.x) / 3, (end.y + 2*c.y) / 3} }
	if !ok {
		p.moveTo(c)
	}
	p.curveTo(third(from), third(to), to)
}

// ellipse adds the arc from angle start to end around the origin of m, on a
// circle of radius 1.
func (p *path) ellipse(m matrix, start, end float64, counterclockwise bool) {
	sweep := end - start
	if counterclockwise {
		sweep = -sweep
	}
	if sweep = min(sweep, 2*math.Pi); sweep < 0 {
		// An end behind the start is reached the long way round, and one a
		// whole turn behind by a whole turn.
		sweep = 2*math.Pi - math.Mod(-sweep, 2*math.Pi)
	}
	if counterclockwise {
		sweep = -sweep
	}
	// A wide line shows the corners of a small arc, so no step turns far.
	steps := max(arcSteps(m.size(), sweep), int(math.Ceil(math.Abs(sweep)/0.13)))
	for i := range steps + 1 {
		angle := start + sweep*float64(i)/float64(steps)
		p.lineTo(m.at(math.Cos(angle), math.Sin(angle)))
	}
}

// arcTo rounds the corner at b, between a and c, with a circle of radius r.
// The points are in m's units.
func (p *path) arcTo(m matrix, a, b, c point, r float64) {
	ax, ay, cx, cy := a.x-b.x, a.y-b.y, c.x-b.x, c.y-b.y
	la, lc := math.Hypot(ax, ay), math.Hypot(cx, cy)
	cross := ax*cy - ay*cx
	if la == 0 || lc == 0 || r == 0 || math.Abs(cross) < 1e-9*la*lc {
		p.lineTo(m.at(b.x, b.y))
		return
	}
	half := math.Atan2(math.Abs(cross), ax*cx+ay*cy) / 2
	reach := r / math.Tan(half)
	bx, by := ax/la+cx/lc, ay/la+cy/lc
	middle := r / math.Sin(half) / math.Hypot(bx, by)
	center := point{b.x + bx*middle, b.y + by*middle}
	from := math.Atan2(b.y+ay/la*reach-center.y, b.x+ax/la*reach-center.x)
	to := math.Atan2(b.y+cy/lc*reach-center.y, b.x+cx/lc*reach-center.x)
	p.ellipse(m.mul(matrix{r, 0, 0, r, center.x, center.y}), from, to, cross > 0)
}

func (p *path) rect(m matrix, x, y, w, h float64) {
	p.moveTo(m.at(x, y))
	p.lineTo(m.at(x+w, y))
	p.lineTo(m.at(x+w, y+h))
	p.lineTo(m.at(x, y+h))
	p.close()
}

func (p *path) roundRect(m matrix, x, y, w, h, r float64) {
	m = m.mul(matrix{math.Copysign(1, w), 0, 0, math.Copysign(1, h), x, y})
	w, h = math.Abs(w), math.Abs(h)
	r = min(r, w/2, h/2)
	if r == 0 {
		p.rect(m, 0, 0, w, h)
		return
	}
	p.moveTo(m.at(r, 0))
	for i, corner := range []point{{w - r, r}, {w - r, h - r}, {r, h - r}, {r, r}} {
		start := float64(i-1) * math.Pi / 2
		p.ellipse(m.mul(matrix{r, 0, 0, r, corner.x, corner.y}), start, start+math.Pi/2, false)
	}
	p.close()
}

func (p *path) polyline(m matrix, xs, ys []float64) {
	gap := true
	for i := range xs {
		switch missing := !finite(xs[i]) || !finite(ys[i]); {
		case missing:
			gap = true
		case gap:
			p.moveTo(m.at(xs[i], ys[i]))
			gap = false
		default:
			p.lineTo(m.at(xs[i], ys[i]))
		}
	}
}

func (p path) polygons() []polygon {
	out := make([]polygon, 0, len(p.subs))
	for _, sub := range p.subs {
		if len(sub.points) > 2 {
			out = append(out, sub.points)
		}
	}
	return out
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
