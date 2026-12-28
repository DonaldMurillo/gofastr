// Package canvaspng draws a canvas.Config as a PNG in Go, with no browser and
// no cgo: for an email, a chat message, a link preview or a report.
package canvaspng

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/csscolor"
	"golang.org/x/image/colornames"
	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/text/unicode/norm"
)

const (
	maxPixels, maxResized, maxImageSide, maxImage = 16777216, 4 * 16777216, 65535, 1 << 28
	maxSigma, maxShade, labelSize, labelLead      = 532, 1 << 27, 12.0, 0.2 * 12
	perEm, maxText                                = fixed.Int26_6(1024 << 6), 10_000
)

type (
	Options struct {
		// Theme gives color tokens their values. The zero Theme is theme.Default.
		Theme style.Theme
		Dark  bool
		// Scale is how many pixels one CSS pixel gets each way. 0 is 1.
		Scale float64
		// Background is painted behind the drawing. "" is the theme's background, and "transparent" leaves it clear.
		Background canvas.Color
		Fonts      []Font
		Image      func(src string) (image.Image, error)
	}
	Font struct {
		// Family is the canvas.Family this file stands for, such as
		// canvas.BodyFont. "" stands for every family with no file of its own.
		Family canvas.Family
		Weight int
		Italic bool
		Data   []byte
	}
	args   []any
	tokens map[string]string
	rgba   [4]float32
	solid  rgba
	source interface{ at(x, y int) rgba }
	paint  interface{ under(m matrix) source }
	blend  func(new, old rgba) rgba
	shadow struct {
		color      solid
		blur, x, y float64
	}
	label struct {
		canvas.LabelText
		at point
	}
	face struct {
		*sfnt.Font
		ascent, descent, top, bottom float64
	}
	glyph struct {
		at    float64
		index sfnt.GlyphIndex
	}
	stop struct {
		at    float64
		color [4]float64
	}
	picture struct {
		back matrix
		img  *image.RGBA
	}
	imageSize struct {
		url  canvas.ImageURL
		part image.Rectangle
		to   image.Point
	}
	resized struct {
		kept   map[imageSize]*image.RGBA
		pixels int
	}
	gradient struct {
		back     matrix
		position func(x, y float64) (float64, bool)
		stops    []stop
		oklab    bool
	}
	state struct {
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
	painter struct {
		state
		labels []label
		saved  []state
		raster rasterizer
		path   path
		out    *image.RGBA
		scale  float64
		base   matrix
		tokens tokens
		fonts  []Font
		read   map[int]*face
		buf    sfnt.Buffer
		image  func(string) (image.Image, error)
		images map[canvas.ImageURL]image.Image
		resized
	}
)

var (
	scripts = []*unicode.RangeTable{
		unicode.Latin, unicode.Greek, unicode.Cyrillic, unicode.Armenian, unicode.Georgian,
		unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Bopomofo, unicode.Common,
	}
	fade   = regexp.MustCompile(`(?is)^\s*in\s+(?:oklab|srgb)\s*,(.+?)(?:\s(\d+(?:\.\d+)?)%)?\s*,\s*transparent\s*$`)
	clears = map[canvas.Composite]bool{
		canvas.SourceIn: true, canvas.SourceOut: true, canvas.DestinationIn: true, canvas.DestinationAtop: true, canvas.Copy: true,
	}
	blends = map[canvas.Composite]blend{
		canvas.SourceOver: pd(1, 0, 1, -1), canvas.SourceIn: pd(0, 1, 0, 0),
		canvas.SourceOut: pd(1, -1, 0, 0), canvas.SourceAtop: pd(0, 1, 1, -1),
		canvas.DestinationOver: pd(1, -1, 1, 0), canvas.DestinationIn: pd(0, 0, 0, 1),
		canvas.DestinationOut: pd(0, 0, 1, -1), canvas.DestinationAtop: pd(1, -1, 0, 1),
		canvas.Lighter: pd(1, 0, 1, 0), canvas.Copy: pd(1, 0, 0, 0), canvas.Xor: pd(1, -1, 1, -1),
		canvas.Multiply: channels(func(n, o float32) float32 { return n * o }), canvas.Screen: channels(screen),
		canvas.Overlay: channels(func(n, o float32) float32 { return hardLight(o, n) }),
		canvas.Darken:  channels(func(n, o float32) float32 { return min(n, o) }), canvas.Lighten: channels(func(n, o float32) float32 { return max(n, o) }),
		canvas.ColorDodge: channels(colorDodge), canvas.ColorBurn: channels(func(n, o float32) float32 { return 1 - colorDodge(1-n, 1-o) }),
		canvas.HardLight: channels(hardLight), canvas.SoftLight: channels(softLight),
		canvas.Difference: channels(func(n, o float32) float32 { return max(n-o, o-n) }),
		canvas.Exclusion:  channels(func(n, o float32) float32 { return n + o - 2*n*o }),
		canvas.Hue:        colors(func(n, o [3]float32) [3]float32 { return withLum(withSat(n, sat(o)), lum(o)) }),
		canvas.Saturation: colors(func(n, o [3]float32) [3]float32 { return withLum(withSat(o, sat(n)), lum(o)) }),
		canvas.ColorBlend: colors(func(n, o [3]float32) [3]float32 { return withLum(n, lum(o)) }),
		canvas.Luminosity: colors(func(n, o [3]float32) [3]float32 { return withLum(o, lum(n)) }),
	}
	does = map[string]func(*painter, args) error{
		"save": plain(func(p *painter, _ args) { p.saved = append(p.saved, p.state) }), "restore": plain(func(p *painter, _ args) { n := len(p.saved) - 1; p.state, p.saved = p.saved[n], p.saved[:n] }),
		"translate": plain(func(p *painter, a args) { p.transform(matrix{1, 0, 0, 1, a.f(0), a.f(1)}) }), "scale": plain(func(p *painter, a args) { p.transform(matrix{a.f(0), 0, 0, a.f(1), 0, 0}) }),
		"rotate":         plain(func(p *painter, a args) { s, c := math.Sincos(a.f(0)); p.transform(matrix{c, s, -s, c, 0, 0}) }),
		"transform":      plain(func(p *painter, a args) { p.transform(matrix{a.f(0), a.f(1), a.f(2), a.f(3), a.f(4), a.f(5)}) }),
		"resetTransform": plain(func(p *painter, _ args) { p.m, p.flat = p.base, false }),
		"fillStyle":      func(p *painter, a args) error { return p.setPaint(&p.fill, a[0]) }, "strokeStyle": func(p *painter, a args) error { return p.setPaint(&p.stroke, a[0]) },
		"lineWidth": plain(func(p *painter, a args) { p.pen.width = a.f(0) }), "miterLimit": plain(func(p *painter, a args) { p.pen.miter = a.f(0) }),
		"lineCap": plain(func(p *painter, a args) { p.pen.cap = canvas.Cap(a[0].(string)) }), "lineJoin": plain(func(p *painter, a args) { p.pen.join = canvas.Join(a[0].(string)) }),
		"setLineDash": plain(func(p *painter, a args) { p.pen.dash = a[0].([]float64) }), "lineDashOffset": plain(func(p *painter, a args) { p.pen.offset = a.f(0) }),
		"globalAlpha": plain(func(p *painter, a args) { p.alpha = float32(a.f(0)) }), "globalCompositeOperation": plain(func(p *painter, a args) { p.composite = canvas.Composite(a[0].(string)) }),
		"shadowColor": func(p *painter, a args) (err error) {
			p.shadow.color, err = p.tokens.solid(a[0].(canvas.Color))
			return
		},
		"shadowBlur": (*painter).setShadowBlur, "shadowOffsetX": plain(func(p *painter, a args) { p.shadow.x = a.f(0) }), "shadowOffsetY": plain(func(p *painter, a args) { p.shadow.y = a.f(0) }),
		"font": plain(func(p *painter, a args) { p.font = a[0].(canvas.Font) }), "textAlign": plain(func(p *painter, a args) { p.align = canvas.Align(a[0].(string)) }), "textBaseline": plain(func(p *painter, a args) { p.baseline = canvas.Baseline(a[0].(string)) }),
		"beginPath": plain(func(p *painter, _ args) { p.path = nil }), "closePath": plain(func(p *painter, _ args) { p.path.close() }),
		"moveTo": plain(func(p *painter, a args) { p.path.moveTo(p.pt(a, 0)) }), "lineTo": plain(func(p *painter, a args) { p.path.lineTo(p.pt(a, 0)) }),
		"quadraticCurveTo": plain(func(p *painter, a args) { p.path.quadTo(p.pt(a, 0), p.pt(a, 2)) }),
		"bezierCurveTo":    plain(func(p *painter, a args) { p.path.curveTo(p.pt(a, 0), p.pt(a, 2), p.pt(a, 4)) }),
		"arc":              plain(func(p *painter, a args) { p.ellipse(a.f(0), a.f(1), a.f(2), a.f(2), 0, a.f(3), a.f(4), a[5].(bool)) }),
		"ellipse": plain(func(p *painter, a args) {
			p.ellipse(a.f(0), a.f(1), a.f(2), a.f(3), a.f(4), a.f(5), a.f(6), a[7].(bool))
		}),
		"rect":      plain(func(p *painter, a args) { p.path.rect(p.m, a.f(0), a.f(1), a.f(2), a.f(3)) }),
		"roundRect": plain(func(p *painter, a args) { p.path.roundRect(p.m, a.f(0), a.f(1), a.f(2), a.f(3), a.f(4)) }),
		"polyline":  plain(func(p *painter, a args) { p.path.polyline(p.m, a[0].([]float64), a[1].([]float64)) }),
		"fill":      plain(func(p *painter, a args) { p.fillShape(p.path, len(a) > 0 && a[0] == "evenodd") }), "stroke": func(p *painter, _ args) error { return p.strokeShape(p.path) }, "clip": plain((*painter).clipTo),
		"fillRect": plain(func(p *painter, a args) { p.fillShape(p.rect(a), false) }), "strokeRect": func(p *painter, a args) error { return p.strokeShape(p.rect(a)) }, "clearRect": plain((*painter).clearRect),
		"fillText": func(p *painter, a args) error {
			return p.text(a, 0, func(s path) error { p.draw(s.subsOver(2), false, p.fill.under(p.m)); return nil })
		},
		"strokeText": func(p *painter, a args) error {
			return p.text(a, p.pen.width/2*max(p.pen.miter, math.Sqrt2), p.strokePath)
		},
		"arcTo": plain((*painter).arcTo), "fillCircles": plain((*painter).fillCircles), "drawImage": (*painter).drawImage, "place": plain(func(*painter, args) {}),
		"label": plain(func(p *painter, a args) { p.labels = append(p.labels, label{a[0].(canvas.LabelText), p.pt(a, 1)}) }),
	}
)

// Encode writes the drawing as a PNG.
func Encode(w io.Writer, cfg canvas.Config, opts Options) error {
	img, err := Render(cfg, opts)
	if err != nil {
		return err
	}
	return png.Encode(w, img)
}

// Render draws cfg into an RGBA image.
func Render(cfg canvas.Config, opts Options) (*image.RGBA, error) {
	opts.Scale, opts.Background = cmp.Or(opts.Scale, 1), cmp.Or(opts.Background, canvas.Background)
	if reflect.ValueOf(opts.Theme).IsZero() {
		opts.Theme = theme.Default()
	}
	calls := canvas.Record(cfg)
	w, h := math.Floor(float64(cfg.Width)*opts.Scale), math.Floor(float64(cfg.Height)*opts.Scale)
	if !(w >= 1 && h >= 1 && w*h <= maxPixels) {
		return nil, fmt.Errorf("canvaspng: Scale %v makes %d×%d a picture of %v×%v pixels: the limit is %d", opts.Scale, cfg.Width, cfg.Height, w, h, maxPixels)
	}
	base := matrix{w / float64(cfg.Width), 0, 0, h / float64(cfg.Height), 0, 0}
	first := state{
		m: base, fill: solid{3: 1}, stroke: solid{3: 1}, alpha: 1, composite: canvas.SourceOver,
		pen:  pen{width: 1, miter: 10, cap: canvas.ButtCap, join: canvas.MiterJoin},
		font: canvas.Font{Size: 10, Family: "sans-serif"}, align: canvas.AlignStart, baseline: canvas.AlphabeticBaseline,
	}
	p := &painter{
		state: first, out: image.NewRGBA(image.Rect(0, 0, int(w), int(h))), scale: opts.Scale, base: base,
		tokens: tokensOf(opts.Theme, opts.Dark), fonts: opts.Fonts, read: map[int]*face{},
		image: opts.Image, images: map[canvas.ImageURL]image.Image{},
	}
	bg, err := p.tokens.solid(opts.Background)
	if err != nil {
		return nil, err
	}
	for _, c := range calls {
		do, ok := does[c.Name]
		if !ok {
			return nil, fmt.Errorf("canvaspng: cannot draw %s", c.Name)
		}
		if err := do(p, c.Args); err != nil {
			return nil, err
		}
	}
	if err := p.writeLabels(first); err != nil {
		return nil, err
	}
	for i := 0; i < len(p.out.Pix); i += 4 {
		setPixel(p.out.Pix[i:i+4], blends[canvas.DestinationOver], rgba(bg), 0)
	}
	return p.out, nil
}

func (a args) f(i int) float64 { return a[i].(float64) }
func plain(do func(*painter, args)) func(*painter, args) error {
	return func(p *painter, a args) error { do(p, a); return nil }
}
func (p *painter) pt(a args, i int) point { return p.m.at(a.f(i), a.f(i+1)) }
func (p *painter) blank() bool            { _, ok := p.m.inverse(); return p.flat || !ok }
func (p *painter) transform(by matrix) {
	p.m = p.m.mul(by)
	p.flat = p.flat || by.flattens() || p.m.flattens()
}
func (p *painter) shadowPlace() (float64, float64, float64) {
	return min(p.shadow.blur*p.scale/2, maxSigma), p.shadow.x * p.scale, p.shadow.y * p.scale
}
func upright(x, y, w, h float64) canvas.Rect {
	return canvas.Rect{X: min(x, x+w), Y: min(y, y+h), W: math.Abs(w), H: math.Abs(h)}
}
func ems(v fixed.Int26_6) float64 { return float64(v) / float64(perEm) }
func (p *painter) views() [2]box {
	s, x, y := p.shadowPlace()
	r, q := p.out.Rect, p.out.Rect.Inset(-blurReach(s))
	return [2]box{
		{point{float64(r.Min.X), float64(r.Min.Y)}, point{float64(r.Max.X), float64(r.Max.Y)}},
		{point{float64(q.Min.X) - x, float64(q.Min.Y) - y}, point{float64(q.Max.X) - x, float64(q.Max.Y) - y}},
	}
}
func (p *painter) setPaint(to *paint, v any) (err error) {
	if g, ok := v.(*canvas.Gradient); ok {
		*to, err = p.tokens.gradient(g)
		return err
	}
	*to, err = p.tokens.solid(v.(canvas.Color))
	return err
}
func (p *painter) setShadowBlur(a args) error {
	p.shadow.blur = a.f(0)
	sigma, _, _ := p.shadowPlace()
	if r := p.out.Rect.Inset(-blurReach(sigma)); r.Dx()*r.Dy() > maxShade {
		return fmt.Errorf("canvaspng: SetShadow: a blur of %v in a picture of %v pixels takes in %v: the limit is %d", a.f(0), p.out.Rect.Size(), r.Size(), maxShade)
	}
	return nil
}
func (p *painter) ellipse(x, y, rx, ry, rot, start, end float64, ccw bool) {
	s, c := math.Sincos(rot)
	p.path.ellipse(p.m.mul(matrix{c * rx, s * rx, -s * ry, c * ry, x, y}), start, end, ccw)
}
func (p *painter) arcTo(a args) {
	back, ok := p.m.inverse()
	if p.flat || !ok {
		return
	}
	if from, drawn := p.path.pen(); !drawn {
		p.path.moveTo(p.pt(a, 0))
	} else {
		p.path.arcTo(p.m, back.at(from.x, from.y), point{a.f(0), a.f(1)}, point{a.f(2), a.f(3)}, a.f(4))
	}
}
func (p *painter) rect(a args) (out path) {
	to := upright(a.f(0), a.f(1), a.f(2), a.f(3))
	out.rect(p.m, to.X, to.Y, to.W, to.H)
	return out
}
func (p *painter) fillShape(s path, evenOdd bool) {
	if s.hasSize() {
		p.draw(s.subsOver(2), evenOdd, p.fill.under(p.m))
	}
}
func (p *painter) strokePath(s path) error {
	if p.blank() {
		return nil
	}
	lines, err := s.outline(p.m, p.pen, p.views())
	if err == nil {
		p.draw(lines, false, p.stroke.under(p.m))
	}
	return err
}
func (p *painter) strokeShape(s path) error {
	if !s.hasSize() {
		return nil
	}
	return p.strokePath(s)
}
func (p *painter) clipTo(a args) {
	next := p.raster.cover(p.out.Rect, p.path.subsOver(2), len(a) > 0 && a[0] == "evenodd")
	if p.clip != nil {
		next.mul(p.clip.at)
	}
	p.clip = &next
}
func (p *painter) clearRect(a args) {
	if p.blank() {
		return
	}
	was := p.composite
	p.composite = canvas.DestinationOut
	p.put(p.raster.cover(p.out.Rect, p.rect(a).subsOver(2), false), solid{3: 1}, 1)
	p.composite = was
}
func (p *painter) fillCircles(a args) {
	xs, ys, r := a[0].([]float64), a[1].([]float64), a.f(2)
	unit, last := circle(r*p.m.size()), -1
	shape := make(polygon, len(unit))
	p.path = nil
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
	if p.shadow.color[3] > 0 && (p.shadow.blur > 0 || p.shadow.x != 0 || p.shadow.y != 0) {
		p.drawShadow(shapes, evenOdd, src)
	}
	p.put(p.raster.cover(p.out.Rect, shapes, evenOdd), src, p.alpha)
}
func (p *painter) drawShadow(shapes []polygon, evenOdd bool, src source) {
	sigma, x, y := p.shadowPlace()
	moved := make([]polygon, len(shapes))
	for i, s := range shapes {
		moved[i] = make(polygon, len(s))
		for k, q := range s {
			moved[i][k] = point{q.x + x, q.y + y}
		}
	}
	near, dx, dy := p.out.Rect.Inset(-blurReach(sigma)), wholePixels(x), wholePixels(y)
	shade := p.raster.cover(near, moved, evenOdd)
	shade.mul(func(cx, cy int) float32 { return src.at(cx-dx, cy-dy)[3] })
	if sigma > 0 && !shade.rect.Empty() {
		shade = shade.blurred(sigma, shade.rect.Inset(-blurReach(sigma)).Intersect(near))
	}
	p.put(shade, p.shadow.color, p.alpha)
}
func (p *painter) text(a args, reach float64, draw func(path) error) error {
	fc, err := p.findFace(p.font)
	if err != nil {
		return err
	}
	line, em, err := p.layout(fc, a[0].(string))
	if err != nil {
		return err
	}
	squeeze, width := 1.0, em*p.font.Size
	if len(a) == 4 && width > a.f(3) {
		squeeze, width = max(a.f(3), 0)/width, a.f(3)
	}
	x := a.f(1) - map[canvas.Align]float64{canvas.AlignRight: width, canvas.AlignEnd: width, canvas.AlignCenter: width / 2}[p.align]
	base := map[canvas.Baseline]float64{
		canvas.TopBaseline: -fc.top, canvas.HangingBaseline: -0.8 * fc.ascent,
		canvas.MiddleBaseline: (fc.bottom - fc.top) / 2, canvas.IdeographicBaseline: fc.descent, canvas.BottomBaseline: fc.bottom,
	}[p.baseline]
	m := p.m.mul(matrix{p.font.Size * squeeze, 0, 0, p.font.Size, x, a.f(2) - base*p.font.Size})
	if m.b == 0 && m.c == 0 {
		m.f = math.Round(m.f)
	}
	views, pad := p.views(), p.m.reach(reach)
	for i, v := range views {
		views[i] = v.grown(pad.x, pad.y)
	}
	var shape path
	for _, g := range line {
		if err := p.glyphOutline(&shape, fc, m, g, views); err != nil {
			return err
		}
	}
	return draw(shape)
}
func (p *painter) writeLabels(first state) error {
	if len(p.labels) == 0 {
		return nil
	}
	muted, err := p.tokens.solid(canvas.TextMuted)
	if err != nil {
		return err
	}
	leads := map[canvas.Baseline]float64{canvas.TopBaseline: labelLead, canvas.BottomBaseline: -labelLead}
	for _, l := range p.labels {
		p.state = first
		p.m.e, p.m.f, p.fill, p.font, p.align, p.baseline = l.at.x, l.at.y, muted, canvas.Font{Size: labelSize}, l.Align, l.Baseline
		if err := does["fillText"](p, args{l.Text, 0.0, leads[l.Baseline]}); err != nil {
			return err
		}
	}
	return nil
}
func (p *painter) drawImage(a args) error {
	url := a[0].(canvas.ImageURL)
	img, err := p.picture(url)
	if err != nil {
		return err
	}
	size := img.Bounds().Size()
	from, nums := canvas.Rect{W: float64(size.X), H: float64(size.Y)}, a[1:]
	if len(nums) == 8 {
		from, nums = upright(nums.f(0), nums.f(1), nums.f(2), nums.f(3)), nums[4:]
	}
	to := upright(nums.f(0), nums.f(1), nums.f(2), nums.f(3))
	x0, y0, x1, y1 := max(from.X, 0), max(from.Y, 0), min(from.X+from.W, float64(size.X)), min(from.Y+from.H, float64(size.Y))
	if x0 >= x1 || y0 >= y1 || to.W == 0 || to.H == 0 {
		return nil
	}
	sx, sy := to.W/from.W, to.H/from.H
	var shape path
	shape.rect(p.m, to.X+(x0-from.X)*sx, to.Y+(y0-from.Y)*sy, (x1-x0)*sx, (y1-y0)*sy)
	corners := shape[0].points
	place := boxOf(corners)
	if p.m.b == 0 && p.m.c == 0 && place.hi.x-place.lo.x >= 1 && place.hi.y-place.lo.y >= 1 {
		for i, q := range corners {
			corners[i] = point{math.Floor(q.x + 0.5), math.Floor(q.y + 0.5)}
		}
	}
	src := source(solid{})
	if seenIn(p.views(), place) {
		src = p.newPicture(url, from, to)
	}
	p.draw(shape.subsOver(2), false, src)
	return nil
}
func (p *painter) picture(src canvas.ImageURL) (image.Image, error) {
	if img := p.images[src]; img != nil {
		return img, nil
	}
	if p.image == nil {
		return nil, fmt.Errorf("canvaspng: the drawing uses the image %q: set Options.Image", src)
	}
	img, err := p.image(string(src))
	if err == nil && img == nil {
		err = errors.New("Options.Image returned no image")
	} else if err == nil {
		if sz := img.Bounds().Size(); max(sz.X, sz.Y) > maxImageSide || sz.X*sz.Y > maxImage {
			err = fmt.Errorf("%d×%d pixels: the limit is %d on a side and %d in all", sz.X, sz.Y, maxImageSide, maxImage)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("canvaspng: image %q: %w", src, err)
	}
	p.images[src] = img
	return img, nil
}

func (p *painter) findFace(want canvas.Font) (*face, error) {
	want.Weight, want.Family = cmp.Or(want.Weight, 400), cmp.Or(want.Family, canvas.BodyFont)
	best, gap := -1, math.MaxInt
	for _, family := range [2]canvas.Family{want.Family, ""} {
		for i, file := range p.fonts {
			w := cmp.Or(file.Weight, 400)
			if off := max(w-want.Weight, want.Weight-w); file.Family == family && file.Italic == want.Italic && off < gap {
				best, gap = i, off
			}
		}
		if best >= 0 {
			return p.loadFace(best)
		}
	}
	return nil, fmt.Errorf("canvaspng: the drawing has text in the %sfont %q: add a file for it to Options.Fonts", map[bool]string{true: "italic "}[want.Italic], want.Family)
}
func (p *painter) loadFace(i int) (*face, error) {
	if got := p.read[i]; got != nil {
		return got, nil
	}
	data := p.fonts[i].Data
	parsed, err := sfnt.Parse(data)
	var m font.Metrics
	if err == nil {
		m, err = parsed.Metrics(&p.buf, perEm, font.HintingNone)
	}
	if err != nil {
		return nil, fmt.Errorf("canvaspng: Options.Fonts[%d]: %w", i, err)
	}
	out := &face{parsed, ems(m.Ascent), ems(m.Descent), 0, 0}
	up, down := out.ascent, out.descent
	if tu, td, ok := typographic(data); ok {
		up, down = tu, td
	}
	out.top, out.bottom = up/(up+down), 1-up/(up+down)
	p.read[i] = out
	return out, nil
}
func typographic(data []byte) (up, down float64, ok bool) {
	if len(data) < 12 {
		return 0, 0, false
	}
	for i := range int(binary.BigEndian.Uint16(data[4:])) {
		if entry := 12 + 16*i; entry+16 > len(data) {
			break
		} else if at := uint64(binary.BigEndian.Uint32(data[entry+8:])); string(data[entry:entry+4]) == "OS/2" && at+72 <= uint64(len(data)) {
			up, down = float64(int16(binary.BigEndian.Uint16(data[at+68:]))), -float64(int16(binary.BigEndian.Uint16(data[at+70:])))
			return up, down, up > 0 && down >= 0
		}
	}
	return 0, 0, false
}
func (p *painter) layout(fc *face, text string) (line []glyph, width float64, err error) {
	if n := utf8.RuneCountInString(text); n > maxText {
		return nil, 0, fmt.Errorf("canvaspng: a text of %d characters: the limit is %d", n, maxText)
	}
	var last sfnt.GlyphIndex
	for _, r := range norm.NFC.String(text) {
		if strings.ContainsRune("\u00ad\u034f\u200b\u200c\u200d\u200e\u2060\ufeff", r) {
			continue
		}
		idx, err := p.glyphIndex(fc, r, text)
		if err != nil {
			return nil, 0, err
		}
		if len(line) > 0 {
			if kern, err := fc.Kern(&p.buf, last, idx, perEm, font.HintingNone); err == nil {
				width += ems(kern)
			} else if !errors.Is(err, sfnt.ErrNotFound) {
				return nil, 0, fmt.Errorf("canvaspng: %w", err)
			}
		}
		adv, err := fc.GlyphAdvance(&p.buf, idx, perEm, font.HintingNone)
		if err != nil {
			return nil, 0, fmt.Errorf("canvaspng: %w", err)
		}
		line, width, last = append(line, glyph{width, idx}), width+ems(adv), idx
	}
	return line, width, nil
}
func (p *painter) glyphIndex(fc *face, r rune, text string) (sfnt.GlyphIndex, error) {
	if strings.ContainsRune("\t\n\f\r\v", r) {
		r = ' '
	}
	if !unicode.In(r, scripts...) {
		return 0, fmt.Errorf("canvaspng: cannot draw %q in %q: its script needs letters joined, stacked or set right to left", r, text)
	}
	idx, err := fc.GlyphIndex(&p.buf, r)
	if err != nil {
		return 0, fmt.Errorf("canvaspng: %w", err)
	}
	if idx == 0 {
		return 0, fmt.Errorf("canvaspng: the font has no %q, which %q uses", r, text)
	}
	return idx, nil
}
func (p *painter) glyphOutline(out *path, fc *face, m matrix, g glyph, views [2]box) error {
	shape, err := fc.LoadGlyph(&p.buf, g.index, perEm, nil)
	if err != nil {
		return fmt.Errorf("canvaspng: %w", err)
	}
	at := func(v fixed.Point26_6) point { return m.at(g.at+ems(v.X), ems(v.Y)) }
	b := shape.Bounds()
	c := m.boxCorners(g.at+ems(b.Min.X), ems(b.Min.Y), g.at+ems(b.Max.X), ems(b.Max.Y))
	if !seenIn(views, boxOf(c[:])) {
		return nil
	}
	for _, part := range shape {
		switch part.Op {
		case sfnt.SegmentOpMoveTo:
			out.close()
			out.moveTo(at(part.Args[0]))
		case sfnt.SegmentOpLineTo:
			out.lineTo(at(part.Args[0]))
		case sfnt.SegmentOpQuadTo:
			out.quadTo(at(part.Args[0]), at(part.Args[1]))
		case sfnt.SegmentOpCubeTo:
			out.curveTo(at(part.Args[0]), at(part.Args[1]), at(part.Args[2]))
		}
	}
	out.close()
	return nil
}

func (c rgba) times(f float32) rgba   { return rgba{c[0] * f, c[1] * f, c[2] * f, c[3] * f} }
func (s solid) at(int, int) rgba      { return rgba(s) }
func (s solid) under(m matrix) source { return s }
func premultiply(c [4]float64) rgba {
	return rgba{float32(c[0] * c[3]), float32(c[1] * c[3]), float32(c[2] * c[3]), float32(c[3])}
}
func tokensOf(t style.Theme, dark bool) tokens {
	out := tokens(style.ThemeToTokens(t))
	if dark {
		for name, value := range t.DarkColors {
			out["color-"+name] = value
		}
	}
	return out
}
func (t tokens) solid(c canvas.Color) (solid, error) {
	out, _, err := t.lookup(c)
	return solid(premultiply(out)), err
}
func (t tokens) lookup(c canvas.Color) ([4]float64, bool, error) {
	out, spaced, ok := t.read(string(c), 8)
	if !ok {
		return out, false, fmt.Errorf("canvaspng: cannot read the color %q: use a theme token, a name, hex, rgb(), hsl(), oklab() or oklch()", c)
	}
	return out, spaced, nil
}
func (t tokens) read(s string, depth int) (out [4]float64, spaced, ok bool) {
	s = strings.TrimSpace(s)
	if depth == 0 {
		return out, false, false
	}
	if inner, ok := call(s, "var"); ok {
		name, fallback, _ := strings.Cut(inner, ",")
		value, known := t[strings.TrimPrefix(strings.TrimSpace(name), "--")]
		if !known {
			value = fallback
		}
		return t.read(value, depth-1)
	}
	if inner, ok := call(s, "color-mix"); ok {
		out, ok = t.faded(inner, depth-1)
		return out, true, ok
	}
	switch s = strings.ToLower(s); s {
	case "transparent":
		return out, false, true
	case "currentcolor":
		return t.read(string(canvas.Text), depth-1)
	case "rebeccapurple":
		s = "#663399"
	}
	if named, ok := colornames.Map[s]; ok {
		return [4]float64{float64(named.R) / 255, float64(named.G) / 255, float64(named.B) / 255, 1}, false, true
	}
	out[0], out[1], out[2], out[3], ok = csscolor.Parse(s)
	return out, strings.HasPrefix(s, "okl"), ok
}
func (t tokens) faded(mix string, depth int) (out [4]float64, ok bool) {
	part := fade.FindStringSubmatch(mix)
	if part == nil {
		return out, false
	}
	share := 50.0
	if part[2] != "" {
		share, _ = strconv.ParseFloat(part[2], 64)
	}
	out, _, ok = t.read(part[1], depth)
	if out[3] *= share / 100; out[3] == 0 {
		out = [4]float64{}
	}
	return out, ok && share <= 100
}
func call(s, name string) (string, bool) {
	if open := len(name) + 1; len(s) > open && strings.EqualFold(s[:open], name+"(") {
		return strings.CutSuffix(s[open:], ")")
	}
	return "", false
}
func (t tokens) gradient(g *canvas.Gradient) (gradient, error) {
	out := gradient{position: positionOf(g.Coords())}
	for _, s := range g.Stops() {
		col, spaced, err := t.lookup(s.Color)
		if err != nil {
			return gradient{}, err
		}
		out.stops, out.oklab = append(out.stops, stop{s.At, col}), out.oklab || spaced
	}
	if out.oklab {
		for i, s := range out.stops {
			c := &out.stops[i].color
			c[0], c[1], c[2] = csscolor.OKLab(s.color[0], s.color[1], s.color[2])
		}
	}
	sort.SliceStable(out.stops, func(i, j int) bool { return cmp.Compare(out.stops[i].at, out.stops[j].at) < 0 })
	return out, nil
}
func (g gradient) under(m matrix) source {
	back, ok := m.inverse()
	if !ok || g.position == nil {
		return solid{}
	}
	g.back = back
	return g
}
func positionOf(c []float64) func(x, y float64) (float64, bool) {
	switch len(c) {
	case 3:
		return func(x, y float64) (float64, bool) {
			turn := (math.Atan2(y-c[2], x-c[1]) - c[0]) / (2 * math.Pi)
			return turn - math.Floor(turn), true
		}
	case 4:
		dx, dy := c[2]-c[0], c[3]-c[1]
		if dx == 0 && dy == 0 {
			return nil
		}
		return func(x, y float64) (float64, bool) { return ((x-c[0])*dx + (y-c[1])*dy) / (dx*dx + dy*dy), true }
	}
	return radial(c[0], c[1], c[2], c[3], c[4], c[5])
}
func radial(x0, y0, r0, x1, y1, r1 float64) func(x, y float64) (float64, bool) {
	dx, dy, dr := x1-x0, y1-y0, r1-r0
	if dx == 0 && dy == 0 && dr == 0 {
		return nil
	}
	unit := dx*dx + dy*dy + dr*dr
	a := (dx*dx + dy*dy - dr*dr) / unit
	return func(x, y float64) (float64, bool) {
		px, py := x-x0, y-y0
		b, c := (px*dx+py*dy+r0*dr)/unit, (px*px+py*py-r0*r0)/unit
		if math.Abs(a) < 1e-9 {
			t := c / (2 * b)
			return t, b != 0 && r0+t*dr >= 0
		}
		if u := b*b - a*c; u >= 0 {
			r := math.Sqrt(u)
			lo, hi := min((b+r)/a, (b-r)/a), max((b+r)/a, (b-r)/a)
			if r0+hi*dr >= 0 {
				return hi, true
			}
			return lo, r0+lo*dr >= 0
		}
		return 0, false
	}
}
func (g gradient) at(x, y int) rgba {
	p := g.back.at(float64(x)+0.5, float64(y)+0.5)
	t, ok := g.position(p.x, p.y)
	if !ok {
		return rgba{}
	}
	col := g.stops[len(g.stops)-1].color
	if i := slices.IndexFunc(g.stops, func(s stop) bool { return t < s.at }); i >= 0 {
		col = g.stops[i].color
		if i > 0 {
			a, b := g.stops[i-1], g.stops[i]
			for k := range col {
				col[k] = a.color[k] + (b.color[k]-a.color[k])*(t-a.at)/(b.at-a.at)
			}
		}
	}
	if g.oklab {
		col[0], col[1], col[2] = csscolor.FromOKLab(col[0], col[1], col[2])
	}
	return premultiply(col)
}
func (p *painter) newPicture(url canvas.ImageURL, from, to canvas.Rect) source {
	img := p.images[url]
	from.X, from.Y = from.X+float64(img.Bounds().Min.X), from.Y+float64(img.Bounds().Min.Y)
	part := image.Rect(int(math.Floor(from.X)), int(math.Floor(from.Y)), int(math.Ceil(from.X+from.W)), int(math.Ceil(from.Y+from.H))).Intersect(img.Bounds())
	sx, sy := to.W/from.W, to.H/from.H
	back, ok := p.m.mul(matrix{sx, 0, 0, sy, to.X - from.X*sx, to.Y - from.Y*sy}).inverse()
	if part.Dx()*part.Dy() > maxPixels {
		var corners polygon
		for _, v := range p.views() {
			c := back.boxCorners(v.lo.x, v.lo.y, v.hi.x, v.hi.y)
			corners = append(corners, c[:]...)
		}
		part = part.Intersect(pixelBounds([]polygon{corners}).Inset(-int(math.Ceil(back.size())) - 2))
	}
	if part.Empty() || !ok {
		return solid{}
	}
	size := fit(part.Size(), back)
	small := p.resized.get(img, imageSize{url, part, size})
	sx, sy = float64(size.X)/float64(part.Dx()), float64(size.Y)/float64(part.Dy())
	return picture{matrix{sx, 0, 0, sy, -float64(part.Min.X) * sx, -float64(part.Min.Y) * sy}.mul(back), small}
}
func fit(size image.Point, back matrix) image.Point {
	if by := math.Hypot(back.a, back.c); by > 2 {
		size.X = max(1, int(math.Round(float64(size.X)/by)))
	}
	if by := math.Hypot(back.b, back.d); by > 2 {
		size.Y = max(1, int(math.Round(float64(size.Y)/by)))
	}
	if over := math.Sqrt(float64(size.X) * float64(size.Y) / maxResized); over > 1 {
		size.X, size.Y = int(float64(size.X)/over), int(float64(size.Y)/over)
	}
	return size
}
func (r *resized) get(img image.Image, size imageSize) *image.RGBA {
	if small := r.kept[size]; small != nil {
		return small
	}
	small, pixels := resize(img, size.part, size.to), size.to.X*size.to.Y
	if r.pixels += pixels; r.kept == nil || r.pixels > maxPixels {
		r.kept, r.pixels = map[imageSize]*image.RGBA{}, pixels
	}
	r.kept[size] = small
	return small
}
func flushRow(img *image.RGBA, row int, sum []float32, w float32) {
	if row >= 0 {
		for i, v := range sum {
			img.Pix[row*img.Stride+i] = uint8(uint32(min(v/w+0.5, 65535)) >> 8)
		}
	}
	clear(sum)
}
func resize(img image.Image, part image.Rectangle, to image.Point) *image.RGBA {
	small, line := image.NewRGBA(image.Rectangle{Max: to}), image.NewRGBA64(image.Rect(0, 0, to.X, 1))
	across := draw.BiLinear.NewScaler(to.X, 1, part.Dx(), 1)
	sum, wt, row := [2][]float32{make([]float32, 4*to.X), make([]float32, 4*to.X)}, [2]float32{}, -1
	for y := range part.Dy() {
		across.Scale(line, line.Rect, img, image.Rect(part.Min.X, part.Min.Y+y, part.Max.X, part.Min.Y+y+1), draw.Src, nil)
		at := (float64(y)+0.5)*float64(to.Y)/float64(part.Dy()) - 0.5
		if top := int(math.Floor(at)); top > row {
			flushRow(small, row, sum[0], wt[0])
			sum[0], sum[1], wt[0], wt[1], row = sum[1], sum[0], wt[1], 0, top
		}
		share := float32(at - float64(row))
		for k, w := range [2]float32{1 - share, share} {
			if w != 0 {
				for i := range sum[k] {
					sum[k][i] += w * float32(uint16(line.Pix[2*i])<<8|uint16(line.Pix[2*i+1]))
				}
				wt[k] += w
			}
		}
	}
	flushRow(small, row, sum[0], wt[0])
	return small
}
func (p picture) at(x, y int) (out rgba) {
	at := p.back.at(float64(x)+0.5, float64(y)+0.5)
	at.x, at.y = at.x-0.5, at.y-0.5
	left, top := math.Floor(at.x), math.Floor(at.y)
	fx, fy := float32(at.x-left), float32(at.y-top)
	for i, w := range [4]float32{(1 - fx) * (1 - fy), fx * (1 - fy), (1 - fx) * fy, fx * fy} {
		px, py := min(max(int(left)+i%2, 0), p.img.Rect.Dx()-1), min(max(int(top)+i/2, 0), p.img.Rect.Dy()-1)
		for k, v := range p.img.Pix[p.img.PixOffset(px, py):][:4] {
			out[k] += float32(v) / 255 * w
		}
	}
	return out
}

func pd(fa, fb, ga, gb float32) blend {
	return func(n, o rgba) (out rgba) {
		f, g := fa+fb*o[3], ga+gb*n[3]
		for i := range out {
			out[i] = min(n[i]*f+o[i]*g, 1)
		}
		return out
	}
}
func unpremul(c rgba) (out [3]float32) {
	if c[3] > 0 {
		out = [3]float32{c[0] / c[3], c[1] / c[3], c[2] / c[3]}
	}
	return out
}
func colors(mix func(n, o [3]float32) [3]float32) blend {
	return func(n, o rgba) rgba {
		if n[3] == 0 {
			return o
		}
		mixed, both := mix(unpremul(n), unpremul(o)), n[3]*o[3]
		out := rgba{3: n[3] + o[3] - both}
		for i, v := range mixed {
			out[i] = n[i]*(1-o[3]) + o[i]*(1-n[3]) + both*v
		}
		return out
	}
}
func channels(mix func(n, o float32) float32) blend {
	return colors(func(n, o [3]float32) [3]float32 { return [3]float32{mix(n[0], o[0]), mix(n[1], o[1]), mix(n[2], o[2])} })
}
func screen(n, o float32) float32 { return n + o - n*o }
func lum(c [3]float32) float32    { return 0.3*c[0] + 0.59*c[1] + 0.11*c[2] }
func sat(c [3]float32) float32    { return max(c[0], c[1], c[2]) - min(c[0], c[1], c[2]) }
func blurReach(sigma float64) int { return int(math.Ceil(3 * sigma)) }
func hardLight(n, o float32) float32 {
	if n <= 0.5 {
		return 2 * n * o
	}
	return screen(2*n-1, o)
}
func colorDodge(n, o float32) float32 {
	if o <= 0 {
		return 0
	}
	if n >= 1 {
		return 1
	}
	return min(1, o/(1-n))
}
func softLight(n, o float32) float32 {
	if n <= 0.5 {
		return o - (1-2*n)*o*(1-o)
	}
	d := float32(math.Sqrt(float64(o)))
	if o <= 0.25 {
		d = ((16*o-12)*o + 4) * o
	}
	return o + (2*n-1)*(d-o)
}
func withLum(c [3]float32, l float32) [3]float32 {
	d := l - lum(c)
	c = [3]float32{c[0] + d, c[1] + d, c[2] + d}
	lo, hi := min(c[0], c[1], c[2]), max(c[0], c[1], c[2])
	for i := range c {
		if lo < 0 {
			c[i] = l + (c[i]-l)*l/(l-lo)
		}
		if hi > 1 {
			c[i] = l + (c[i]-l)*(1-l)/(hi-l)
		}
	}
	return c
}
func withSat(c [3]float32, s float32) (out [3]float32) {
	if lo, wide := min(c[0], c[1], c[2]), sat(c); wide > 0 {
		for i, v := range c {
			out[i] = (v - lo) * s / wide
		}
	}
	return out
}
func (p *painter) put(shape mask, src source, alpha float32) {
	op, clear, area := blends[p.composite], clears[p.composite], shape.rect
	if clear {
		area = p.out.Rect
	}
	if p.clip != nil {
		area = area.Intersect(p.clip.rect)
	}
	area = area.Intersect(p.out.Rect)
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			cov := shape.at(x, y)
			if cov == 0 && !clear {
				continue
			}
			var nw rgba
			if cov > 0 {
				nw = src.at(x, y).times(min(cov, 1) * alpha)
			}
			keep := float32(0)
			if p.clip != nil {
				keep = 1 - min(p.clip.at(x, y), 1)
			}
			setPixel(p.out.Pix[p.out.PixOffset(x, y):][:4], op, nw, keep)
		}
	}
}
func setPixel(px []uint8, op blend, nw rgba, keep float32) {
	old := rgba{float32(px[0]) / 255, float32(px[1]) / 255, float32(px[2]) / 255, float32(px[3]) / 255}
	for i, v := range op(nw, old) {
		px[i] = uint8(min(max(v+(old[i]-v)*keep, 0), 1)*255 + 0.5)
	}
}
func (m mask) blurred(sigma float64, rect image.Rectangle) mask {
	out, w, h, ov := newMask(rect), rect.Dx(), rect.Dy(), m.rect.Intersect(rect)
	for y := ov.Min.Y; y < ov.Max.Y; y++ {
		src := (y-m.rect.Min.Y)*m.rect.Dx() + ov.Min.X - m.rect.Min.X
		copy(out.cov[(y-rect.Min.Y)*w+ov.Min.X-rect.Min.X:], m.cov[src:src+ov.Dx()])
	}
	blur := gaussian(sigma)
	if sigma >= 2 {
		blur = boxes(sigma)
	}
	for y := range h {
		blur(out.cov[y*w : (y+1)*w])
	}
	col := make([]float32, h)
	for x := range w {
		for y := range h {
			col[y] = out.cov[y*w+x]
		}
		blur(col)
		for y, v := range col {
			out.cov[y*w+x] = v
		}
	}
	return out
}
func gaussian(sigma float64) func([]float32) {
	reach := blurReach(sigma)
	kernel, sum := make([]float64, 2*reach+1), 0.0
	for i := range kernel {
		d := float64(i - reach)
		kernel[i] = math.Exp(-d * d / (2 * sigma * sigma))
		sum += kernel[i]
	}
	var from []float32
	return func(line []float32) {
		from = append(from[:0], line...)
		for i := range line {
			total := 0.0
			for k, weight := range kernel {
				if at := i + k - reach; at >= 0 && at < len(from) {
					total += weight * float64(from[at])
				}
			}
			line[i] = float32(total / sum)
		}
	}
}
func boxes(sigma float64) func([]float32) {
	size := int(sigma*3*math.Sqrt(2*math.Pi)/4 + 0.5)
	half := size / 2
	windows := [3][2]int{{half, half}, {half, half}, {half, half}}
	if size%2 == 0 {
		windows = [3][2]int{{half, half - 1}, {half - 1, half}, {half, half}}
	}
	var sums []float64
	return func(line []float32) {
		for _, w := range windows {
			sums = append(sums[:0], 0)
			for i, v := range line {
				sums = append(sums, sums[i]+float64(v))
			}
			for i := range line {
				line[i] = float32((sums[min(i+w[1]+1, len(line))] - sums[max(i-w[0], 0)]) / float64(w[0]+w[1]+1))
			}
		}
	}
}
