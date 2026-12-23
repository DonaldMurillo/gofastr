package canvas

import (
	"fmt"
	"slices"
)

// Context records drawing calls. Methods carry the browser's
// CanvasRenderingContext2D names, and its properties are Set methods.
//
// A number that is NaN or infinite drops its call, as in the browser, so a
// missing reading leaves no mark. A call the browser would refuse, such as a
// negative radius, panics.
type Context struct {
	id            string
	width, height float64
	saved         int

	run       []float64
	ops       index
	texts     index
	colors    index
	images    index
	faces     []Font
	faceAt    map[Font]int
	fonts     []string
	gradients []*Gradient
	stops     [][2][]float64
	gradAt    map[*Gradient]int
	columns   [][]float64
	boxes     []box
}

type index struct {
	at   map[string]int
	list []string
}

func (x *index) of(s string) (at float64, added bool) {
	if i, ok := x.at[s]; ok {
		return float64(i), false
	}
	if x.at == nil {
		x.at = map[string]int{}
	}
	i := len(x.list)
	x.at[s] = i
	x.list = append(x.list, s)
	return float64(i), true
}

func (c *Context) op(signature string, args ...float64) {
	if slices.ContainsFunc(args, func(v float64) bool { return !finite(v) }) {
		return
	}
	at, _ := c.ops.of(signature)
	c.run = append(append(c.run, at), args...)
}

func (c *Context) text(s string) float64 {
	at, _ := c.texts.of(s)
	return at
}

func setWord[T ~string](c *Context, property string, known []T, v T) {
	if !slices.Contains(known, v) {
		panic(fmt.Sprintf("canvas: %s: %q is not one of %q", property, v, known))
	}
	c.op("="+property+" s", c.text(string(v)))
}

func setPositive(c *Context, property string, v float64) {
	if finite(v) && float32(v) <= 0 {
		panic(fmt.Sprintf("canvas: %s: %v must be above 0", property, v))
	}
	c.op("="+property+" n", v)
}

func notNegative(method string, values ...float64) {
	for _, v := range values {
		if finite(v) && v < 0 {
			panic(fmt.Sprintf("canvas: %s: %v must not be negative", method, v))
		}
	}
}

// Width is the drawing's width in CSS pixels.
func (c *Context) Width() float64 { return c.width }

// Height is the drawing's height in CSS pixels.
func (c *Context) Height() float64 { return c.height }

// Save remembers the current styles, transform and clip for Restore.
func (c *Context) Save() {
	c.saved++
	c.op("save")
}

// Restore returns to the last Save. It panics when there is none.
func (c *Context) Restore() {
	if c.saved == 0 {
		panic("canvas: Restore without a Save")
	}
	c.saved--
	c.op("restore")
}

// Translate moves the origin by (x, y).
func (c *Context) Translate(x, y float64) { c.op("translate nn", x, y) }

// Rotate turns what follows clockwise by angle radians.
func (c *Context) Rotate(angle float64) { c.op("rotate n", angle) }

// Scale multiplies what follows by x across and y down.
func (c *Context) Scale(x, y float64) { c.op("scale nn", x, y) }

// Transform multiplies the current transform by the matrix [m11 m21 dx; m12 m22 dy].
func (c *Context) Transform(m11, m12, m21, m22, dx, dy float64) {
	c.op("transform nnnnnn", m11, m12, m21, m22, dx, dy)
}

// ResetTransform puts the origin back at the top left, one unit to a CSS pixel.
func (c *Context) ResetTransform() { c.op("resetTransform") }

// SetFillStyle sets what Fill, FillRect and FillText paint with.
func (c *Context) SetFillStyle(p Paint) { p.set(c, "fillStyle") }

// SetStrokeStyle sets what Stroke, StrokeRect and StrokeText paint with.
func (c *Context) SetStrokeStyle(p Paint) { p.set(c, "strokeStyle") }

// SetLineWidth sets the stroke's width, above 0.
func (c *Context) SetLineWidth(width float64) { setPositive(c, "lineWidth", width) }

// SetLineCap sets how lines end.
func (c *Context) SetLineCap(v Cap) { setWord(c, "lineCap", caps, v) }

// SetLineJoin sets how lines meet.
func (c *Context) SetLineJoin(v Join) { setWord(c, "lineJoin", joins, v) }

// SetMiterLimit sets how far a miter join may reach, above 0.
func (c *Context) SetMiterLimit(limit float64) { setPositive(c, "miterLimit", limit) }

// SetLineDash sets alternating lengths of dash and gap. None draws solid lines.
func (c *Context) SetLineDash(segments ...float64) {
	notNegative("SetLineDash", segments...)
	c.op("setLineDash d", append([]float64{float64(len(segments))}, segments...)...)
}

// SetLineDashOffset starts the dash pattern offset pixels in.
func (c *Context) SetLineDashOffset(offset float64) { c.op("=lineDashOffset n", offset) }

// SetGlobalAlpha sets the opacity of what follows, held to 0 to 1.
func (c *Context) SetGlobalAlpha(alpha float64) {
	if finite(alpha) {
		alpha = min(max(alpha, 0), 1)
	}
	c.op("=globalAlpha n", alpha)
}

// SetGlobalComposite sets how what follows combines with what is drawn.
func (c *Context) SetGlobalComposite(v Composite) {
	setWord(c, "globalCompositeOperation", composites, v)
}

// SetShadow sets the shadow of what follows. Shadow{} removes it.
func (c *Context) SetShadow(s Shadow) {
	notNegative("SetShadow", s.Blur)
	if !finite(s.Blur) || !finite(s.X) || !finite(s.Y) {
		return
	}
	if s.Color == "" {
		s.Color = "transparent"
	}
	s.Color.set(c, "shadowColor")
	c.op("=shadowBlur x", s.Blur)
	c.op("=shadowOffsetX x", s.X)
	c.op("=shadowOffsetY x", s.Y)
}

// SetFont sets the font of FillText and StrokeText.
func (c *Context) SetFont(f Font) {
	at, seen := c.faceAt[f]
	if !seen {
		css := f.css()
		if c.faceAt == nil {
			c.faceAt = map[Font]int{}
		}
		at = len(c.faces)
		c.faceAt[f] = at
		c.faces, c.fonts = append(c.faces, f), append(c.fonts, css)
	}
	c.op("=font f", float64(at))
}

// SetTextAlign sets where text sits across its x.
func (c *Context) SetTextAlign(v Align) { setWord(c, "textAlign", aligns, v) }

// SetTextBaseline sets where text sits on its y.
func (c *Context) SetTextBaseline(v Baseline) { setWord(c, "textBaseline", baselines, v) }

// BeginPath starts a new, empty path.
func (c *Context) BeginPath() { c.op("beginPath") }

// ClosePath draws a line back to where the current shape started.
func (c *Context) ClosePath() { c.op("closePath") }

// MoveTo starts a new shape at (x, y).
func (c *Context) MoveTo(x, y float64) { c.op("moveTo nn", x, y) }

// LineTo adds a line to (x, y).
func (c *Context) LineTo(x, y float64) { c.op("lineTo nn", x, y) }

// QuadraticCurveTo adds a curve to (x, y) pulled towards (cx, cy).
func (c *Context) QuadraticCurveTo(cx, cy, x, y float64) {
	c.op("quadraticCurveTo nnnn", cx, cy, x, y)
}

// BezierCurveTo adds a curve to (x, y) pulled towards (c1x, c1y) then (c2x, c2y).
func (c *Context) BezierCurveTo(c1x, c1y, c2x, c2y, x, y float64) {
	c.op("bezierCurveTo nnnnnn", c1x, c1y, c2x, c2y, x, y)
}

// Arc adds part of the circle around (x, y), from angle start to end in radians.
func (c *Context) Arc(x, y, radius, start, end float64, turn Turn) {
	notNegative("Arc", radius)
	c.op("arc nnnnnk", x, y, radius, start, turn.end(start, end), turn.number())
}

// ArcTo adds a line towards (x1, y1), rounded by radius towards (x2, y2).
func (c *Context) ArcTo(x1, y1, x2, y2, radius float64) {
	notNegative("ArcTo", radius)
	c.op("arcTo nnnnn", x1, y1, x2, y2, radius)
}

// Ellipse adds part of the ellipse around (x, y), turned by rotation, from
// angle start to end. Angles are in radians.
func (c *Context) Ellipse(x, y, radiusX, radiusY, rotation, start, end float64, turn Turn) {
	notNegative("Ellipse", radiusX, radiusY)
	c.op("ellipse nnnnnnnk", x, y, radiusX, radiusY, rotation, start, turn.end(start, end), turn.number())
}

// Rect adds a rectangle.
func (c *Context) Rect(x, y, w, h float64) { c.op("rect nnnn", x, y, w, h) }

// RoundRect adds a rectangle with rounded corners.
func (c *Context) RoundRect(x, y, w, h, radius float64) {
	notNegative("RoundRect", radius)
	c.op("roundRect nnnnn", x, y, w, h, radius)
}

// Fill paints the inside of the path.
func (c *Context) Fill() { c.op("fill") }

// FillEvenOdd is Fill with the even-odd rule, so a shape inside another is a hole.
func (c *Context) FillEvenOdd() { c.op("fill s", c.text("evenodd")) }

// Stroke paints along the path.
func (c *Context) Stroke() { c.op("stroke") }

// Clip keeps what follows inside the path, until Restore.
func (c *Context) Clip() { c.op("clip") }

// ClipEvenOdd is Clip with the even-odd rule.
func (c *Context) ClipEvenOdd() { c.op("clip s", c.text("evenodd")) }

// FillRect paints a rectangle.
func (c *Context) FillRect(x, y, w, h float64) { c.op("fillRect nnnn", x, y, w, h) }

// StrokeRect outlines a rectangle.
func (c *Context) StrokeRect(x, y, w, h float64) { c.op("strokeRect nnnn", x, y, w, h) }

// ClearRect erases a rectangle.
func (c *Context) ClearRect(x, y, w, h float64) { c.op("clearRect nnnn", x, y, w, h) }

// FillText draws text at (x, y).
func (c *Context) FillText(text string, x, y float64) { c.op("fillText snn", c.text(text), x, y) }

// FillTextWithin is FillText, squeezed to fit maxWidth.
func (c *Context) FillTextWithin(text string, x, y, maxWidth float64) {
	c.op("fillText snnn", c.text(text), x, y, maxWidth)
}

// StrokeText outlines text at (x, y).
func (c *Context) StrokeText(text string, x, y float64) {
	c.op("strokeText snn", c.text(text), x, y)
}

// DrawImage draws the image at src into a rectangle once it has loaded. A
// URL html.Image would refuse draws nothing.
func (c *Context) DrawImage(src string, x, y, w, h float64) {
	c.op("drawImage innnn", c.image(src), x, y, w, h)
}

// DrawImageRect draws the part of the image at src inside from, in the
// image's own pixels, into to.
func (c *Context) DrawImageRect(src string, from, to Rect) {
	c.op("drawImage innnnnnnn", c.image(src), from.X, from.Y, from.W, from.H, to.X, to.Y, to.W, to.H)
}

func (c *Context) image(src string) float64 {
	if src == "" {
		panic("canvas: DrawImage: src is required")
	}
	at, _ := c.images.of(src)
	return at
}

func (t Turn) number() float64 {
	if t {
		return 1
	}
	return 0
}
