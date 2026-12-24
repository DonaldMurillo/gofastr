package canvaspng

import (
	"math"
	"slices"
)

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

// flattens keeps the exponents apart, so a large or small scale is not flat.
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
	ad, bc := m.a*m.d, m.b*m.c
	det := ad - bc
	if m.flattens() || !(math.Abs(det) > 0) || math.IsInf(det, 0) {
		return matrix{}, false
	}
	return matrix{
		a: m.d / det, b: -m.b / det, c: -m.c / det, d: m.a / det,
		e: (m.c*m.f - m.d*m.e) / det, f: (m.b*m.e - m.a*m.f) / det,
	}, true
}

func (m matrix) size() float64 { return max(math.Hypot(m.a, m.b), math.Hypot(m.c, m.d)) }

// flatness is how far, in pixels, a drawn line may leave its curve.
const flatness = 0.05

func arcSteps(radius, sweep float64) int {
	if !(radius > flatness) {
		return 4
	}
	return int(min(max(math.Ceil(math.Abs(sweep)/(2*math.Acos(1-flatness/radius))), 1), 1024))
}

// circle has the area of a true circle, so a small dot keeps its shade.
func circle(pixels float64) polygon {
	out := make(polygon, max(3, arcSteps(pixels, 2*math.Pi)))
	turn := 2 * math.Pi / float64(len(out))
	r := math.Sqrt(turn / math.Sin(turn))
	for i := range out {
		sin, cos := math.Sincos(turn * float64(i))
		out[i] = point{r * cos, r * sin}
	}
	return out
}

// along keeps the first and last line short, so caps and corners follow the curve.
func along(steps int, to func(t float64)) {
	const short = 1.0 / 4096
	to(short)
	for i := 1; i < steps; i++ {
		to(float64(i) / float64(steps))
	}
	to(1 - short)
	to(1)
}

func curveSteps(bend float64) int {
	return int(min(max(math.Ceil(math.Sqrt(bend/(8*flatness))), 8), 1024))
}

type subpath struct {
	points     polygon
	closed     bool
	afterClose bool
	curved     bool
	box        bool
}

// path is a list of shapes in picture pixels.
type path struct{ subs []subpath }

func (p *path) moveTo(at point) { p.subs = append(p.subs, subpath{points: polygon{at}}) }

func (p *path) last() *subpath { return &p.subs[len(p.subs)-1] }

func (p *path) lineTo(at point) {
	if len(p.subs) == 0 {
		p.moveTo(at)
		return
	}
	last := p.last()
	last.points = append(last.points, at)
}

func (p *path) close() {
	if len(p.subs) == 0 {
		return
	}
	last := p.last()
	if len(last.points) == 1 {
		if last.afterClose {
			return
		}
		// The browser draws a dot for a point that is closed.
		last.points = append(last.points, last.points[0])
	}
	last.closed = true
	p.subs = append(p.subs, subpath{points: last.points[:1:1], afterClose: true})
}

func (p *path) pen() (at point, ok bool) {
	if len(p.subs) == 0 {
		return point{}, false
	}
	points := p.last().points
	return points[len(points)-1], true
}

func (p *path) curveTo(c1, c2, to point) {
	from, ok := p.pen()
	if !ok {
		p.moveTo(c1)
		from = c1
	}
	bend := max(math.Hypot(from.x-2*c1.x+c2.x, from.y-2*c1.y+c2.y), math.Hypot(c1.x-2*c2.x+to.x, c1.y-2*c2.y+to.y))
	along(curveSteps(6*bend), func(t float64) {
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
		from = c
	}
	third := func(end point) point { return point{(end.x + 2*c.x) / 3, (end.y + 2*c.y) / 3} }
	if !ok {
		p.moveTo(c)
	}
	p.curveTo(third(from), third(to), to)
}

func (p *path) ellipse(m matrix, start, end float64, counterclockwise bool) {
	sweep := end - start
	if counterclockwise {
		sweep = -sweep
	}
	if sweep = min(sweep, 2*math.Pi); sweep < 0 {
		// The long way round, or a whole turn for an end a whole turn behind.
		sweep = 2*math.Pi - math.Mod(-sweep, 2*math.Pi)
	}
	if counterclockwise {
		sweep = -sweep
	}
	// No step turns further than what a line's join takes for a curve.
	steps := max(arcSteps(m.size(), sweep), int(math.Ceil(math.Abs(sweep)/0.13)))
	to := func(t float64) { p.lineTo(m.at(math.Cos(start+sweep*t), math.Sin(start+sweep*t))) }
	to(0)
	along(steps, to)
	p.last().curved = true
}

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
	if w == 0 && h == 0 {
		return
	}
	p.lineTo(m.at(x+w, y))
	p.lineTo(m.at(x+w, y+h))
	p.lineTo(m.at(x, y+h))
	p.last().box = true
	p.close()
}

func (p path) isBox() bool {
	at := slices.IndexFunc(p.subs, func(sub subpath) bool { return len(sub.points) > 1 })
	return at >= 0 && p.subs[at].box && at == len(p.subs)-2 && len(p.subs[at+1].points) == 1
}

// roundRect starts at the top left, and turns the other way if only w or h is < 0.
func (p *path) roundRect(m matrix, x, y, w, h, r float64) {
	to := upright(x, y, w, h)
	m = m.mul(matrix{1, 0, 0, 1, to.X, to.Y})
	r = min(r, to.W/2, to.H/2)
	p.moveTo(m.at(r, 0))
	first := 0
	if (w < 0) != (h < 0) {
		m, to.W, to.H, first = m.mul(matrix{0, 1, 1, 0, 0, 0}), to.H, to.W, 3
	}
	for i := range 4 {
		corner := (first + i) % 4
		center := [4]point{{to.W - r, r}, {to.W - r, to.H - r}, {r, to.H - r}, {r, r}}[corner]
		start := float64(corner-1) * math.Pi / 2
		p.ellipse(m.mul(matrix{r, 0, 0, r, center.x, center.y}), start, start+math.Pi/2, false)
	}
	p.close()
	p.moveTo(m.at(0, 0))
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

// finite is false for a number past float32 too, which is a gap on the page.
func finite(v float64) bool { return math.Abs(v) <= math.MaxFloat32 }
