package canvaspng

import (
	"fmt"
	"image"
	"math"
	"slices"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
)

type state struct {
	m            matrix
	flat         bool
	clip         *mask
	fill, stroke paint
	alpha        float32
	composite    canvas.Composite
	pen          pen
	shadow       shadow
	font         canvas.Font
	align        canvas.Align
	baseline     canvas.Baseline
}

type shadow struct {
	color      solid
	blur, x, y float64
}

type painter struct {
	state
	labels []label
	saved  []state
	raster rasterizer
	path   path
	out    *image.RGBA
	scale  float64
	base   matrix
	tokens tokens
	faces  faces
	image  func(string) (image.Image, error)
	images map[canvas.ImageURL]image.Image
	resized
}

type args struct {
	n   []float64
	all []any
}

func newArgs(c canvas.Call) args {
	a := args{all: c.Args}
	for _, v := range c.Args {
		if n, ok := v.(float64); ok {
			a.n = append(a.n, n)
		}
	}
	return a
}

func arg[T any](a args, i int) (v T) {
	if i < len(a.all) {
		v, _ = a.all[i].(T)
	}
	return v
}

var does = map[string]func(p *painter, a args) error{
	"save":           plain(func(p *painter, _ args) { p.saved = append(p.saved, p.state) }),
	"restore":        plain((*painter).restore),
	"translate":      plain(func(p *painter, a args) { p.transform(matrix{1, 0, 0, 1, a.n[0], a.n[1]}) }),
	"scale":          plain(func(p *painter, a args) { p.transform(matrix{a.n[0], 0, 0, a.n[1], 0, 0}) }),
	"rotate":         plain((*painter).rotate),
	"transform":      plain(func(p *painter, a args) { p.transform(matrix{a.n[0], a.n[1], a.n[2], a.n[3], a.n[4], a.n[5]}) }),
	"resetTransform": plain(func(p *painter, _ args) { p.m, p.flat = p.base, false }),

	"fillStyle":                func(p *painter, a args) error { return p.setPaint(&p.fill, a) },
	"strokeStyle":              func(p *painter, a args) error { return p.setPaint(&p.stroke, a) },
	"lineWidth":                plain(func(p *painter, a args) { p.pen.width = a.n[0] }),
	"lineCap":                  plain(func(p *painter, a args) { p.pen.cap = canvas.Cap(arg[string](a, 0)) }),
	"lineJoin":                 plain(func(p *painter, a args) { p.pen.join = canvas.Join(arg[string](a, 0)) }),
	"miterLimit":               plain(func(p *painter, a args) { p.pen.miter = a.n[0] }),
	"setLineDash":              plain(func(p *painter, a args) { p.pen.dash = arg[[]float64](a, 0) }),
	"lineDashOffset":           plain(func(p *painter, a args) { p.pen.offset = a.n[0] }),
	"globalAlpha":              plain(func(p *painter, a args) { p.alpha = float32(a.n[0]) }),
	"globalCompositeOperation": plain(func(p *painter, a args) { p.composite = canvas.Composite(arg[string](a, 0)) }),
	"shadowColor":              (*painter).setShadowColor,
	"shadowBlur":               (*painter).setShadowBlur,
	"shadowOffsetX":            plain(func(p *painter, a args) { p.shadow.x = a.n[0] }),
	"shadowOffsetY":            plain(func(p *painter, a args) { p.shadow.y = a.n[0] }),
	"font":                     plain(func(p *painter, a args) { p.font = arg[canvas.Font](a, 0) }),
	"textAlign":                plain(func(p *painter, a args) { p.align = canvas.Align(arg[string](a, 0)) }),
	"textBaseline":             plain(func(p *painter, a args) { p.baseline = canvas.Baseline(arg[string](a, 0)) }),

	"beginPath":        plain(func(p *painter, _ args) { p.path = path{} }),
	"closePath":        plain(func(p *painter, _ args) { p.path.close() }),
	"moveTo":           plain(func(p *painter, a args) { p.path.moveTo(p.m.at(a.n[0], a.n[1])) }),
	"lineTo":           plain(func(p *painter, a args) { p.path.lineTo(p.m.at(a.n[0], a.n[1])) }),
	"quadraticCurveTo": plain(func(p *painter, a args) { p.path.quadTo(p.m.at(a.n[0], a.n[1]), p.m.at(a.n[2], a.n[3])) }),
	"bezierCurveTo": plain(func(p *painter, a args) {
		p.path.curveTo(p.m.at(a.n[0], a.n[1]), p.m.at(a.n[2], a.n[3]), p.m.at(a.n[4], a.n[5]))
	}),
	"arc": plain(func(p *painter, a args) {
		p.ellipse(a.n[0], a.n[1], a.n[2], a.n[2], 0, a.n[3], a.n[4], arg[bool](a, 5))
	}),
	"ellipse": plain(func(p *painter, a args) {
		p.ellipse(a.n[0], a.n[1], a.n[2], a.n[3], a.n[4], a.n[5], a.n[6], arg[bool](a, 7))
	}),
	"arcTo":     plain((*painter).arcTo),
	"rect":      plain(func(p *painter, a args) { p.path.rect(p.m, a.n[0], a.n[1], a.n[2], a.n[3]) }),
	"roundRect": plain(func(p *painter, a args) { p.path.roundRect(p.m, a.n[0], a.n[1], a.n[2], a.n[3], a.n[4]) }),
	"polyline":  plain(func(p *painter, a args) { p.path.polyline(p.m, arg[[]float64](a, 0), arg[[]float64](a, 1)) }),

	"fill":        plain((*painter).fillPath),
	"stroke":      func(p *painter, _ args) error { return p.strokeShape(p.path) },
	"clip":        plain((*painter).clipTo),
	"fillRect":    plain((*painter).fillRect),
	"strokeRect":  func(p *painter, a args) error { return p.strokeShape(p.rect(a)) },
	"clearRect":   plain((*painter).clearRect),
	"fillCircles": plain((*painter).fillCircles),
	"fillText": func(p *painter, a args) error {
		return p.text(a, 0, func(shape path) error {
			p.draw(shape.polygons(), false, p.fill.under(p.m))
			return nil
		})
	},
	"strokeText": func(p *painter, a args) error {
		return p.text(a, p.pen.width/2*max(p.pen.miter, math.Sqrt2), p.strokePath)
	},
	"drawImage": (*painter).drawImage,
	"label": plain(func(p *painter, a args) {
		p.labels = append(p.labels, label{arg[canvas.LabelText](a, 0), p.m.at(a.n[0], a.n[1])})
	}),
	"place": plain(func(*painter, args) {}),
}

func plain(do func(*painter, args)) func(*painter, args) error {
	return func(p *painter, a args) error {
		do(p, a)
		return nil
	}
}

func (p *painter) restore(args) {
	p.state = p.saved[len(p.saved)-1]
	p.saved = p.saved[:len(p.saved)-1]
}

func (p *painter) rotate(a args) {
	sin, cos := math.Sincos(a.n[0])
	p.transform(matrix{cos, sin, -sin, cos, 0, 0})
}

func (p *painter) transform(by matrix) {
	p.m = p.m.mul(by)
	p.flat = p.flat || by.flattens() || p.m.flattens()
}

func (p *painter) blank() bool {
	_, ok := p.m.inverse()
	return p.flat || !ok
}

func (p *painter) setPaint(to *paint, a args) (err error) {
	if g := arg[*canvas.Gradient](a, 0); g != nil {
		*to, err = p.tokens.gradient(g)
		return err
	}
	c, err := p.tokens.color(arg[canvas.Color](a, 0))
	*to = solid(premultiply(c))
	return err
}

func (p *painter) setShadowColor(a args) error {
	c, err := p.tokens.color(arg[canvas.Color](a, 0))
	p.shadow.color = solid(premultiply(c))
	return err
}

func (p *painter) setShadowBlur(a args) error {
	p.shadow.blur = a.n[0]
	sigma, _, _ := p.shadowPlace()
	if r := p.out.Rect.Inset(-blurReach(sigma)); r.Dx()*r.Dy() > maxShade {
		return fmt.Errorf("canvaspng: SetShadow: a blur of %v in a picture of %v pixels takes in %v: the limit is %d", a.n[0], p.out.Rect.Size(), r.Size(), maxShade)
	}
	return nil
}

func (p *painter) ellipse(x, y, rx, ry, rotation, start, end float64, counterclockwise bool) {
	sin, cos := math.Sincos(rotation)
	p.path.ellipse(p.m.mul(matrix{cos * rx, sin * rx, -sin * ry, cos * ry, x, y}), start, end, counterclockwise)
}

func (p *painter) arcTo(a args) {
	b, c := point{a.n[0], a.n[1]}, point{a.n[2], a.n[3]}
	back, ok := p.m.inverse()
	if p.flat || !ok {
		return
	}
	from, drawn := p.path.pen()
	if !drawn {
		p.path.moveTo(p.m.at(b.x, b.y))
		return
	}
	p.path.arcTo(p.m, back.at(from.x, from.y), b, c, a.n[4])
}

func (p *painter) rect(a args) path {
	var out path
	to := upright(a.n[0], a.n[1], a.n[2], a.n[3])
	out.rect(p.m, to.X, to.Y, to.W, to.H)
	return out
}

func (p *painter) fillPath(a args) {
	if p.path.hasSize() {
		p.draw(p.path.polygons(), arg[string](a, 0) == "evenodd", p.fill.under(p.m))
	}
}

func (p *painter) fillRect(a args) {
	if shape := p.rect(a); shape.hasSize() {
		p.draw(shape.polygons(), false, p.fill.under(p.m))
	}
}

func (p *painter) views() []box {
	sigma, x, y := p.shadowPlace()
	return []box{boxAt(p.out.Rect, 0, 0), boxAt(p.out.Rect.Inset(-blurReach(sigma)), -x, -y)}
}

func (p *painter) strokePath(shape path) error {
	if p.blank() {
		return nil
	}
	lines, err := shape.outline(p.m, p.pen, p.views())
	if err == nil {
		p.draw(lines, false, p.stroke.under(p.m))
	}
	return err
}

func (p *painter) strokeShape(shape path) error {
	if !shape.hasSize() {
		return nil
	}
	return p.strokePath(shape)
}

func boxAt(r image.Rectangle, x, y float64) box {
	return box{point{float64(r.Min.X) + x, float64(r.Min.Y) + y}, point{float64(r.Max.X) + x, float64(r.Max.Y) + y}}
}

func (p *painter) clipTo(a args) {
	next := p.raster.cover(p.out.Rect, p.path.polygons(), arg[string](a, 0) == "evenodd")
	if p.clip != nil {
		i := 0
		for y := next.rect.Min.Y; y < next.rect.Max.Y; y++ {
			for x := next.rect.Min.X; x < next.rect.Max.X; x++ {
				next.cov[i] *= p.clip.at(x, y)
				i++
			}
		}
	}
	p.clip = &next
}

func (p *painter) clearRect(a args) {
	if p.blank() {
		return
	}
	was := p.composite
	p.composite = canvas.DestinationOut
	p.put(p.raster.cover(p.out.Rect, p.rect(a).polygons(), false), solid{3: 1}, 1)
	p.composite = was
}

func (p *painter) fillCircles(a args) {
	xs, ys, r := arg[[]float64](a, 0), arg[[]float64](a, 1), a.n[0]
	unit := circle(r * p.m.size())
	shape := make(polygon, len(unit))
	p.path = path{}
	last := -1
	for i := range xs {
		if !finite(xs[i]) || !finite(ys[i]) {
			continue
		}
		last = i
		for k, q := range unit {
			shape[k] = p.m.at(xs[i]+r*q.x, ys[i]+r*q.y)
		}
		if r > 0 {
			p.draw([]polygon{shape}, false, p.fill.under(p.m))
		}
	}
	if last >= 0 {
		p.path.ellipse(p.m.mul(matrix{r, 0, 0, r, xs[last], ys[last]}), 0, 2*math.Pi, false)
	}
}

func (p *painter) draw(shapes []polygon, evenOdd bool, src source) {
	if p.blank() {
		return
	}
	if p.hasShadow() {
		p.drawShadow(shapes, evenOdd, src)
	}
	p.put(p.raster.cover(p.out.Rect, shapes, evenOdd), src, p.alpha)
}

func (p *painter) hasShadow() bool {
	return p.shadow.color[3] > 0 && (p.shadow.blur > 0 || p.shadow.x != 0 || p.shadow.y != 0)
}

func (p *painter) shadowPlace() (sigma, x, y float64) {
	return min(p.shadow.blur*p.scale/2, maxSigma), p.shadow.x * p.scale, p.shadow.y * p.scale
}

func (p *painter) drawShadow(shapes []polygon, evenOdd bool, src source) {
	sigma, x, y := p.shadowPlace()
	moved := make([]polygon, len(shapes))
	for i, shape := range shapes {
		moved[i] = make(polygon, len(shape))
		for k, q := range shape {
			moved[i][k] = point{q.x + x, q.y + y}
		}
	}
	near := p.out.Rect.Inset(-blurReach(sigma))
	shade := p.raster.cover(near, moved, evenOdd)
	dx, dy := wholePixels(x), wholePixels(y)
	i := 0
	for row := shade.rect.Min.Y; row < shade.rect.Max.Y; row++ {
		for col := shade.rect.Min.X; col < shade.rect.Max.X; col++ {
			if shade.cov[i] > 0 {
				shade.cov[i] *= src.at(col-dx, row-dy)[3]
			}
			i++
		}
	}
	if sigma > 0 && !shade.rect.Empty() {
		shade = shade.blurred(sigma, shade.rect.Inset(-blurReach(sigma)).Intersect(near))
	}
	p.put(shade, p.shadow.color, p.alpha)
}

// text leaves out the letters that end further than reach from the picture.
func (p *painter) text(a args, reach float64, draw func(path) error) error {
	face, err := p.faces.find(p.font)
	if err != nil {
		return err
	}
	line, ems, err := p.faces.layout(face, arg[string](a, 0))
	if err != nil {
		return err
	}
	squeeze, width := 1.0, ems*p.font.Size
	if len(a.n) == 3 && width > a.n[2] {
		squeeze = max(a.n[2], 0) / width
		width = a.n[2]
	}
	x := a.n[0]
	switch p.align {
	case canvas.AlignRight, canvas.AlignEnd:
		x -= width
	case canvas.AlignCenter:
		x -= width / 2
	}
	y := a.n[1] - face.baseline(p.baseline)*p.font.Size
	m := p.m.mul(matrix{p.font.Size * squeeze, 0, 0, p.font.Size, x, y})
	if m.b == 0 && m.c == 0 {
		// Browsers put level text on a whole pixel.
		m.f = math.Round(m.f)
	}
	views := p.views()
	for i, v := range views {
		views[i] = v.grown(reach*(math.Abs(p.m.a)+math.Abs(p.m.c)), reach*(math.Abs(p.m.b)+math.Abs(p.m.d)))
	}
	var shape path
	for _, g := range line {
		if err := p.faces.outline(&shape, face, m, g, views); err != nil {
			return err
		}
	}
	return draw(shape)
}

// The default theme's --text-xs, and half of what its --leading-snug adds.
const labelSize, labelLead = 12.0, 0.2 * 12

type label struct {
	canvas.LabelText
	at point
}

func (p *painter) writeLabels(first state) error {
	if len(p.labels) == 0 {
		return nil
	}
	muted, err := p.tokens.color(canvas.TextMuted)
	if err != nil {
		return err
	}
	for _, l := range p.labels {
		p.state = first
		p.m.e, p.m.f = l.at.x, l.at.y
		p.fill = solid(premultiply(muted))
		p.font = canvas.Font{Size: labelSize}
		p.align, p.baseline = l.Align, l.Baseline
		lead := map[canvas.Baseline]float64{canvas.TopBaseline: labelLead, canvas.BottomBaseline: -labelLead}[l.Baseline]
		if err := does["fillText"](p, args{n: []float64{0, lead}, all: []any{l.Text}}); err != nil {
			return err
		}
	}
	return nil
}

func (p *painter) drawImage(a args) error {
	img, err := p.picture(arg[canvas.ImageURL](a, 0))
	if err != nil {
		return err
	}
	size := img.Bounds().Size()
	from := canvas.Rect{W: float64(size.X), H: float64(size.Y)}
	if len(a.n) == 8 {
		from = upright(a.n[0], a.n[1], a.n[2], a.n[3])
		a.n = a.n[4:]
	}
	to := upright(a.n[0], a.n[1], a.n[2], a.n[3])
	x0, y0 := max(from.X, 0), max(from.Y, 0)
	x1, y1 := min(from.X+from.W, float64(size.X)), min(from.Y+from.H, float64(size.Y))
	if x0 >= x1 || y0 >= y1 || to.W == 0 || to.H == 0 {
		return nil
	}
	sx, sy := to.W/from.W, to.H/from.H
	var shape path
	shape.rect(p.m, to.X+(x0-from.X)*sx, to.Y+(y0-from.Y)*sy, (x1-x0)*sx, (y1-y0)*sy)
	corners := shape.subs[0].points
	place := boxOf(corners)
	if p.m.b == 0 && p.m.c == 0 && place.hi.x-place.lo.x >= 1 && place.hi.y-place.lo.y >= 1 {
		// Browsers put a level image on whole pixels, but for a thin one.
		for i, q := range corners {
			corners[i] = point{math.Floor(q.x + 0.5), math.Floor(q.y + 0.5)}
		}
	}
	src := source(solid{})
	if slices.ContainsFunc(p.views(), place.meets) {
		src = p.newPicture(arg[canvas.ImageURL](a, 0), from, to)
	}
	p.draw(shape.polygons(), false, src)
	return nil
}

func upright(x, y, w, h float64) canvas.Rect {
	return canvas.Rect{X: min(x, x+w), Y: min(y, y+h), W: math.Abs(w), H: math.Abs(h)}
}
