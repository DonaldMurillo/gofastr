// Package canvas draws on an HTML canvas from Go: Render records typed 2D
// drawing calls on the server and a small runtime module replays them.
package canvas

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/internal/look"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/nicenum"
)

const (
	maxSide, maxPixels, lastStep, gapStep, faintest                                                       = 16384, 16777216, math.MaxUint16 - 1, math.MaxUint16, 0.0001
	Primary, PrimaryFg, Secondary, SecondaryFg                                                            = Color("var(--color-primary)"), Color("var(--color-primary-fg)"), Color("var(--color-secondary)"), Color("var(--color-secondary-fg)")
	Background, Surface, SurfaceSoft                                                                      = Color("var(--color-background)"), Color("var(--color-surface)"), Color("var(--color-surface-soft)")
	Text, TextMuted, TextSubtle                                                                           = Color("var(--color-text)"), Color("var(--color-text-muted)"), Color("var(--color-text-subtle)")
	Border, BorderStrong, Danger, DangerFg                                                                = Color("var(--color-border)"), Color("var(--color-border-strong)"), Color("var(--color-danger)"), Color("var(--color-danger-fg)")
	Success, Warning, Info, Accent                                                                        = Color("var(--color-success)"), Color("var(--color-warning)"), Color("var(--color-info)"), Color("var(--color-accent)")
	BodyFont, HeadingFont, MonoFont                                                                       = Family("var(--font-body)"), Family("var(--font-heading)"), Family("var(--font-mono)")
	Clockwise, Counterclockwise                                                                           = Turn(false), Turn(true)
	ButtCap, RoundCap, SquareCap                                                                          = Cap("butt"), Cap("round"), Cap("square")
	MiterJoin, RoundJoin, BevelJoin                                                                       = Join("miter"), Join("round"), Join("bevel")
	AlignStart, AlignEnd, AlignLeft, AlignRight, AlignCenter                                              = Align("start"), Align("end"), Align("left"), Align("right"), Align("center")
	TopBaseline, HangingBaseline, MiddleBaseline, AlphabeticBaseline, IdeographicBaseline, BottomBaseline = Baseline("top"), Baseline("hanging"), Baseline("middle"), Baseline("alphabetic"), Baseline("ideographic"), Baseline("bottom")
	SourceOver, SourceIn, SourceOut, SourceAtop                                                           = Composite("source-over"), Composite("source-in"), Composite("source-out"), Composite("source-atop")
	DestinationOver, DestinationIn, DestinationOut, DestinationAtop                                       = Composite("destination-over"), Composite("destination-in"), Composite("destination-out"), Composite("destination-atop")
	Lighter, Copy, Xor, Multiply, Screen, Overlay, Darken, Lighten                                        = Composite("lighter"), Composite("copy"), Composite("xor"), Composite("multiply"), Composite("screen"), Composite("overlay"), Composite("darken"), Composite("lighten")
	ColorDodge, ColorBurn, HardLight, SoftLight, Difference, Exclusion                                    = Composite("color-dodge"), Composite("color-burn"), Composite("hard-light"), Composite("soft-light"), Composite("difference"), Composite("exclusion")
	Hue, Saturation, ColorBlend, Luminosity                                                               = Composite("hue"), Composite("saturation"), Composite("color"), Composite("luminosity")
)

//go:embed canvas.js
var canvasJS string

//go:embed select.js
var selectJS string

var (
	_          = registry.RegisterBehavior("canvas", canvasJS, registry.Markers("[data-fui-canvas]"), registry.LazyLoad(registry.LazyIdle))
	_          = registry.RegisterBehavior("canvas-select", selectJS, registry.Markers("[data-fui-canvas-select]"), registry.LazyLoad(registry.LazyIdle))
	selectHelp = i18n.Define("canvas.select_help", "Arrow keys move a box over the drawing, Shift and the arrow keys resize it, Enter chooses what is in it and Escape clears it.")
	selectBox  = i18n.Define("canvas.select_box", "Box from {{left}}% to {{right}}% across, {{top}}% to {{bottom}}% down.")
	areaFields = []string{"x0", "y0", "x1", "y1"}
	caps       = []Cap{ButtCap, RoundCap, SquareCap}
	joins      = []Join{MiterJoin, RoundJoin, BevelJoin}
	aligns     = []Align{AlignStart, AlignEnd, AlignLeft, AlignRight, AlignCenter}
	baselines  = []Baseline{TopBaseline, HangingBaseline, MiddleBaseline, AlphabeticBaseline, IdeographicBaseline, BottomBaseline}
	comp       = []Composite{
		SourceOver, SourceIn, SourceOut, SourceAtop, DestinationOver, DestinationIn, DestinationOut, DestinationAtop,
		Lighter, Copy, Xor, Multiply, Screen, Overlay, Darken, Lighten,
		ColorDodge, ColorBurn, HardLight, SoftLight, Difference, Exclusion, Hue, Saturation, ColorBlend, Luminosity,
	}
	families, keywords = func() (*regexp.Regexp, *regexp.Regexp) {
		const word = `-?[\pL_][\pL\pN_-]*`
		const one = `(?:"[^"\\\n\r\f]+"|'[^'\\\n\r\f]+'|var\(--[\w-]+(?:,[^(){}\[\];!]*)?\)|` + word + `(?: +` + word + `)*)`
		return regexp.MustCompile(`^` + one + `(?: *, *` + one + `)*$`),
			regexp.MustCompile(`(?i)^(?:` + one + ` *, *)*(?:(?:inherit|initial|unset|revert|revert-layer|revert-rule|default) *(?:,|$)|(?:serif|sans-serif|cursive|fantasy|monospace|system-ui|math) +[^ ,])`)
	}()
	argDecoders = map[rune]func(*Context, float64) any{
		'k': func(_ *Context, v float64) any { return v != 0 },
		's': func(c *Context, v float64) any { return c.texts.list[int(v)] },
		'c': func(c *Context, v float64) any { return Color(c.colors.list[int(v)]) },
		'g': func(c *Context, v float64) any { return c.grads.list[int(v)] },
		'f': func(c *Context, v float64) any { return c.faces.list[int(v)] },
		'i': func(c *Context, v float64) any { return ImageURL(c.images.list[int(v)]) },
		'p': func(c *Context, v float64) any { return c.columns[int(v)] },
		'b': func(c *Context, v float64) any { return c.boxes[int(v)].val },
	}
)

type (
	attrs  = map[string]string
	Config struct {

		// Width and Height are the drawing's size in CSS pixels, the units Draw
		// uses. Required. Each is at most 16384, and their product 16777216.
		Width int
		// Width and Height are the drawing's size in CSS pixels, the units Draw
		// uses. Required. Each is at most 16384, and their product 16777216.
		Height int

		// Label says what the drawing shows, for screen readers and for readers without JavaScript. Required.
		Label string
		// DescribedBy is the id of an element that holds the drawing's data as text, such as a table.
		DescribedBy string

		// Fallback is shown instead of Label when JavaScript is off.
		Fallback render.HTML
		// Draw records the drawing. It runs once, during Render. Required.
		Draw       func(*Context)
		Transition time.Duration
		Select     *Select
		ID, Class  string
		// ExtraAttrs go on the root <div>, less class, id and framework attributes.
		ExtraAttrs html.Attrs
	}
	Call struct {
		Name string
		Args []any
	}
	Paint interface{ set(*Context, string) }
	// Color is a CSS color. The constants name theme tokens, which follow the page's theme and color scheme.
	Color string
	Stop  struct {
		At    float64
		Color Color
	}
	// Gradient blends its stops along a line, between two circles or around a
	// point. Reuse one value across calls: it is sent once.
	Gradient struct {
		coords []float64
		stops  []Stop
	}
	// Family is a CSS font-family list, such as `"Exo 2", sans-serif`. A name
	// with a digit or punctuation needs its quotes. The constants name the theme's
	// fonts.
	Family string
	Font   struct {
		// Size is in CSS pixels. Required.
		Size float64
		// Weight is 1 to 1000. 0 is 400.
		Weight int
		Italic bool
		// Family defaults to BodyFont.
		Family Family
	}
	// Shadow is the shadow behind each shape. The zero value draws none.
	Shadow struct {
		Color Color

		// Blur and the offsets X and Y are in CSS pixels; Transform and Scale do not change them.
		Blur float64
		// Blur and the offsets X and Y are in CSS pixels; Transform and Scale do not change them.
		X float64
		// Blur and the offsets X and Y are in CSS pixels; Transform and Scale do not change them.
		Y float64
	}
	Turn      bool
	Cap       string
	Join      string
	Align     string
	Baseline  string
	Composite string
	Rect      struct{ X, Y, W, H float64 }
	ImageURL  string
	LabelText struct {
		Text     string
		Align    Align
		Baseline Baseline
	}
	Select struct {
		// Label says what marking an area does, such as "Choose requests to list". Required.
		Label  string
		Action interactive.Action
		// Area is the area already marked, if any, cut to the drawing. Another one
		// the server took from the reader goes when a new drawing replaces this one,
		// unless the server says it here.
		Area Rect
		// Ctx resolves the text that tells a screen reader user the keys and where the box is; nil uses English.
		Ctx context.Context
	}
	// Scale maps values from Min to Max onto pixels from From to To. To may be below From, as on a y axis.
	Scale  struct{ Min, Max, From, To float64 }
	column struct {
		min, max float64
		steps    []byte
	}
	box struct {
		html render.HTML
		val  any
	}
	index[T comparable] struct {
		at   map[T]int
		list []T
	}
	drawing struct {
		Width   int             `json:"w"`
		Height  int             `json:"h"`
		Millis  int64           `json:"ms,omitempty"`
		Ops     []string        `json:"ops,omitempty"`
		Texts   []string        `json:"str,omitempty"`
		Colors  []string        `json:"col,omitempty"`
		Fonts   []string        `json:"font,omitempty"`
		Stops   [][2][]float64  `json:"grad,omitempty"`
		Columns []column        `json:"cols,omitempty"`
		Run     json.RawMessage `json:"run"`
	}
	// Context records drawing calls. Methods carry the browser's
	// CanvasRenderingContext2D names, and its properties are Set methods.
	//
	// A number that is NaN or infinite drops its call, as in the browser, so a
	// missing reading leaves no mark. A call the browser would refuse, such as a
	// negative radius, panics.
	Context struct {
		id                         string
		width, height              float64
		saved                      int
		run                        []float64
		ops, texts, colors, images index[string]
		faces                      index[Font]
		fonts                      []string
		grads                      index[*Gradient]
		stops                      [][2][]float64
		columns                    [][]float64
		boxes                      []box
	}
)

// Render records cfg.Draw and returns the canvas that replays it.
func Render(cfg Config) render.HTML {
	c := record(cfg)
	cols, images := make([]column, len(c.columns)), make([]render.HTML, len(c.images.list))
	for i, vs := range c.columns {
		cols[i] = packColumn(vs)
	}
	for i, src := range c.images.list {
		images[i] = html.Image(html.ImageConfig{Src: src, Alt: ""})
	}
	payload, err := json.Marshal(drawing{
		Width: cfg.Width, Height: cfg.Height, Millis: cfg.Transition.Milliseconds(),
		Ops: c.ops.list, Texts: c.texts.list, Colors: c.colors.list, Fonts: c.fonts,
		Stops: c.stops, Columns: cols, Run: runJSON(c.run),
	})
	if err != nil {
		panic("canvas: encode drawing: " + err.Error())
	}
	ca := attrs{"width": strconv.Itoa(cfg.Width), "height": strconv.Itoa(cfg.Height), "role": "img", "aria-label": cfg.Label, "data-fui-canvas": string(payload)}
	if cfg.DescribedBy != "" {
		ca["aria-describedby"] = cfg.DescribedBy
	}
	parts := []render.HTML{render.Tag("canvas", ca, images...), render.Tag("noscript", nil, cmp.Or(cfg.Fallback, render.Text(cfg.Label)))}
	if cfg.Select != nil {
		parts = append(parts, cfg.Select.render(cfg))
	}
	for _, b := range c.boxes {
		parts = append(parts, render.Tag("div", attrs{"class": look.Style.CanvasBox(), "data-fui-canvas-box": ""}, b.html))
	}
	return look.Style.Scope(html.Div(html.DivConfig{ID: cfg.ID, Class: cfg.Class, ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs)}, parts...))
}

// Record runs cfg.Draw and returns its recorded calls.
func Record(cfg Config) (calls []Call) {
	c := record(cfg)
	for at := 0; at < len(c.run); {
		name, kinds, _ := strings.Cut(c.ops.list[int(c.run[at])], " ")
		at++
		args := make([]any, len(kinds))
		for i, kind := range kinds {
			v := c.run[at]
			at++
			if kind == 'd' {
				args[i], at = c.run[at:at+int(v)], at+int(v)
			} else if fn := argDecoders[kind]; fn != nil {
				args[i] = fn(c, v)
			} else {
				args[i] = v
			}
		}
		calls = append(calls, Call{strings.TrimPrefix(name, "="), args})
	}
	return calls
}

func record(cfg Config) *Context {
	checkConfig(cfg)
	c := &Context{id: cfg.ID, width: float64(cfg.Width), height: float64(cfg.Height)}
	cfg.Draw(c)
	return c
}
func runJSON(run []float64) json.RawMessage {
	out := []byte{'['}
	for i, v := range run {
		if i > 0 {
			out = append(out, ',')
		}
		out = strconv.AppendFloat(out, v, 'g', -1, 32)
	}
	return append(out, ']')
}
func checkConfig(cfg Config) {
	switch {
	case cfg.Label == "":
		panic("canvas: Config.Label is required: it is all a screen reader gets from a canvas")
	case cfg.Draw == nil:
		panic("canvas: Config.Draw is required")
	case cfg.Width < 1 || cfg.Width > maxSide || cfg.Height < 1 || cfg.Height > maxSide:
		panic(fmt.Sprintf("canvas: Config is %d×%d: each side is 1 to %d CSS pixels", cfg.Width, cfg.Height, maxSide))
	case cfg.Width*cfg.Height > maxPixels:
		panic(fmt.Sprintf("canvas: Config is %d×%d: browsers draw nothing past %d pixels", cfg.Width, cfg.Height, maxPixels))
	case cfg.Transition < 0:
		panic(fmt.Sprintf("canvas: Config.Transition %v must not be negative", cfg.Transition))
	case cfg.Transition > 0 && cfg.ID == "":
		panic("canvas: Config.Transition needs Config.ID, which names the drawing to move on from")
	case cfg.Select == nil:
	case cfg.ID == "":
		panic("canvas: Config.Select needs Config.ID, which finds the drawing again after an update")
	case cfg.Select.Label == "":
		panic("canvas: Select.Label is required: it is the area's name for a screen reader")
	case cfg.Select.Action.Attrs()["data-cui-rpc-method"] != http.MethodGet:
		panic("canvas: Select.Action must be an interactive.Get")
	case cfg.Select.Action.Attrs()["data-cui-confirm"] != "":
		panic("canvas: Select.Action cannot have WithConfirm: it would ask after every drag")
	}
}

func (x *index[T]) add(v T, onNew func()) float64 {
	if i, ok := x.at[v]; ok {
		return float64(i)
	}
	if onNew != nil {
		onNew()
	}
	if x.at == nil {
		x.at = map[T]int{}
	}
	i := len(x.list)
	x.at[v], x.list = i, append(x.list, v)
	return float64(i)
}
func finite(v float64) bool { f := float64(float32(v)); return !math.IsNaN(f) && !math.IsInf(f, 0) }
func (c *Context) op(sig string, args ...float64) {
	if !slices.ContainsFunc(args, func(v float64) bool { return !finite(v) }) {
		c.run = append(append(c.run, c.ops.add(sig, nil)), args...)
	}
}
func (c *Context) s(s string) float64 { return c.texts.add(s, nil) }
func word[T ~string](c *Context, prop string, known []T, v T) {
	if !slices.Contains(known, v) {
		panic(fmt.Sprintf("canvas: %s: %q is not one of %q", prop, v, known))
	}
	c.op("="+prop+" s", c.s(string(v)))
}
func pos(c *Context, prop string, v float64) {
	if finite(v) && float32(v) <= 0 {
		panic(fmt.Sprintf("canvas: %s: %v must be above 0", prop, v))
	}
	c.op("="+prop+" n", v)
}
func notNeg(method string, values ...float64) {
	for _, v := range values {
		if finite(v) && v < 0 {
			panic(fmt.Sprintf("canvas: %s: %v must not be negative", method, v))
		}
	}
}

func (c *Context) Width() float64         { return c.width }
func (c *Context) Height() float64        { return c.height }
func (c *Context) Save()                  { c.saved++; c.op("save") }
func (c *Context) Translate(x, y float64) { c.op("translate nn", x, y) }
func (c *Context) Rotate(angle float64)   { c.op("rotate n", angle) }
func (c *Context) Scale(x, y float64)     { c.op("scale nn", x, y) }

// Transform multiplies the current transform by the matrix [m11 m21 dx; m12 m22 dy].
func (c *Context) Transform(a, b, e, d, x, y float64) { c.op("transform nnnnnn", a, b, e, d, x, y) }
func (c *Context) ResetTransform()                    { c.op("resetTransform") }
func (c *Context) SetFillStyle(p Paint)               { p.set(c, "fillStyle") }
func (c *Context) SetStrokeStyle(p Paint)             { p.set(c, "strokeStyle") }
func (c *Context) SetLineWidth(w float64)             { pos(c, "lineWidth", w) }
func (c *Context) SetLineCap(v Cap)                   { word(c, "lineCap", caps, v) }
func (c *Context) SetLineJoin(v Join)                 { word(c, "lineJoin", joins, v) }

// SetMiterLimit sets how far a miter join may reach, above 0.
func (c *Context) SetMiterLimit(limit float64)         { pos(c, "miterLimit", limit) }
func (c *Context) SetLineDashOffset(o float64)         { c.op("=lineDashOffset n", o) }
func (c *Context) SetGlobalComposite(v Composite)      { word(c, "globalCompositeOperation", comp, v) }
func (c *Context) SetTextAlign(v Align)                { word(c, "textAlign", aligns, v) }
func (c *Context) SetTextBaseline(v Baseline)          { word(c, "textBaseline", baselines, v) }
func (c *Context) BeginPath()                          { c.op("beginPath") }
func (c *Context) ClosePath()                          { c.op("closePath") }
func (c *Context) MoveTo(x, y float64)                 { c.op("moveTo nn", x, y) }
func (c *Context) LineTo(x, y float64)                 { c.op("lineTo nn", x, y) }
func (c *Context) QuadraticCurveTo(a, b, x, y float64) { c.op("quadraticCurveTo nnnn", a, b, x, y) }
func (c *Context) Rect(x, y, w, h float64)             { c.op("rect nnnn", x, y, w, h) }
func (c *Context) Fill()                               { c.op("fill") }

// FillEvenOdd is Fill with the even-odd rule, so a shape inside another is a hole.
func (c *Context) FillEvenOdd() { c.op("fill s", c.s("evenodd")) }
func (c *Context) Stroke()      { c.op("stroke") }

// Clip keeps what follows inside the path, until Restore.
func (c *Context) Clip()                                    { c.op("clip") }
func (c *Context) ClipEvenOdd()                             { c.op("clip s", c.s("evenodd")) }
func (c *Context) FillRect(x, y, w, h float64)              { c.op("fillRect nnnn", x, y, w, h) }
func (c *Context) StrokeRect(x, y, w, h float64)            { c.op("strokeRect nnnn", x, y, w, h) }
func (c *Context) ClearRect(x, y, w, h float64)             { c.op("clearRect nnnn", x, y, w, h) }
func (c *Context) FillText(t string, x, y float64)          { c.op("fillText snn", c.s(t), x, y) }
func (c *Context) FillTextWithin(t string, x, y, w float64) { c.op("fillText snnn", c.s(t), x, y, w) }
func (c *Context) StrokeText(t string, x, y float64)        { c.op("strokeText snn", c.s(t), x, y) }

// DrawImage draws the image at src into a rectangle once it has loaded. A
// URL html.Image would refuse draws nothing.
func (c *Context) DrawImage(s string, x, y, w, h float64) {
	c.op("drawImage innnn", c.img(s), x, y, w, h)
}
func (c *Context) Polyline(xs, ys []float64) { c.points("Polyline", "polyline pp", xs, ys) }
func (c *Context) Place(h render.HTML, x, y, w, hi float64) {
	c.over(box{h, h}, "place bnnnn", x, y, w, hi)
}
func (c *Context) BezierCurveTo(a, b, e, d, x, y float64) {
	c.op("bezierCurveTo nnnnnn", a, b, e, d, x, y)
}
func (c *Context) DrawImageRect(s string, a, b Rect) {
	c.op("drawImage innnnnnnn", c.img(s), a.X, a.Y, a.W, a.H, b.X, b.Y, b.W, b.H)
}

// Restore returns to the last Save. It panics when there is none.
func (c *Context) Restore() {
	if c.saved == 0 {
		panic("canvas: Restore without a Save")
	}
	c.saved--
	c.op("restore")
}
func (c *Context) SetFont(f Font) {
	c.op("=font f", c.faces.add(f, func() { c.fonts = append(c.fonts, f.css()) }))
}
func (c *Context) SetGlobalAlpha(a float64) {
	if finite(a) {
		a = min(max(a, 0), 1)
	}
	c.op("=globalAlpha n", a)
}
func (c *Context) SetLineDash(s ...float64) {
	notNeg("SetLineDash", s...)
	c.op("setLineDash d", append([]float64{float64(len(s))}, s...)...)
}
func (c *Context) SetShadow(s Shadow) {
	notNeg("SetShadow", s.Blur)
	if !finite(s.Blur) || !finite(s.X) || !finite(s.Y) {
		return
	}
	cmp.Or(s.Color, Color("transparent")).set(c, "shadowColor")
	c.op("=shadowBlur x", s.Blur)
	c.op("=shadowOffsetX x", s.X)
	c.op("=shadowOffsetY x", s.Y)
}

// Arc adds part of the circle around (x, y), from angle start to end in radians.
func (c *Context) Arc(x, y, r, s, e float64, t Turn) {
	notNeg("Arc", r)
	c.arcOp("arc nnnnnk", t, s, e, x, y, r)
}
func (c *Context) Ellipse(x, y, rx, ry, rot, s, e float64, t Turn) {
	notNeg("Ellipse", rx, ry)
	c.arcOp("ellipse nnnnnnnk", t, s, e, x, y, rx, ry, rot)
}
func (c *Context) arcOp(sig string, t Turn, s, e float64, pre ...float64) {
	ahead, num := 2*math.Pi, 0.0
	if t == Counterclockwise {
		ahead, num = -ahead, 1
	}
	if turns := (e - s) / ahead; turns < -0.5 && math.Abs(turns-math.Round(turns)) < 1e-6 {
		e = s + ahead
	}
	c.op(sig, append(pre, s, e, num)...)
}
func (c *Context) ArcTo(a, b, e, d, r float64) {
	notNeg("ArcTo", r)
	c.op("arcTo nnnnn", a, b, e, d, r)
}
func (c *Context) RoundRect(x, y, w, h, r float64) {
	notNeg("RoundRect", r)
	c.op("roundRect nnnnn", x, y, w, h, r)
}

// FillCircles fills a circle of one radius at each (xs[i], ys[i]). It is
// Arc and Fill for each point, sent in about 5 bytes a point. A point with a
// NaN or infinite coordinate is left out. It starts a new path.
func (c *Context) FillCircles(xs, ys []float64, r float64) {
	notNeg("FillCircles", r)
	c.points("FillCircles", "fillCircles ppn", xs, ys, r)
}
func (c *Context) img(src string) float64 {
	if src == "" {
		panic("canvas: DrawImage: src is required")
	}
	return c.images.add(src, nil)
}

func (c *Context) points(method, sig string, xs, ys []float64, rest ...float64) {
	if len(xs) != len(ys) {
		panic(fmt.Sprintf("canvas: %s: %d xs and %d ys", method, len(xs), len(ys)))
	}
	at, before := float64(len(c.columns)), len(c.run)
	c.op(sig, append([]float64{at, at + 1}, rest...)...)
	if len(c.run) > before {
		c.columns = append(c.columns, slices.Clone(xs), slices.Clone(ys))
	}
}
func packColumn(vs []float64) column {
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range vs {
		if finite(v) {
			lo, hi = min(lo, v), max(hi, v)
		}
	}
	if lo > hi {
		lo, hi = 0, 0
	}
	steps, last := make([]byte, 0, 2*len(vs)), uint16(0)
	for _, v := range vs {
		step := uint16(gapStep)
		if finite(v) {
			step = 0
			if hi > lo {
				step = uint16(math.Round((v - lo) / (hi - lo) * lastStep))
			}
		}
		steps, last = binary.LittleEndian.AppendUint16(steps, step-last), step
	}
	return column{lo, hi, steps}
}
func (c column) MarshalJSON() ([]byte, error) {
	return json.Marshal([3]any{c.min, c.max, base64.StdEncoding.EncodeToString(c.steps)})
}

func (c *Context) over(b box, sig string, at ...float64) {
	before := len(c.run)
	c.op(sig, append([]float64{float64(len(c.boxes))}, at...)...)
	if len(c.run) > before {
		c.boxes = append(c.boxes, b)
	}
}

// Label writes small, muted text at (x, y) as HTML over the drawing. Unlike
// FillText it keeps its size when the canvas shrinks to fit a phone. Screen
// readers skip it: Config.Label and DescribedBy say what the drawing shows.
func (c *Context) Label(text string, x, y float64, align Align, baseline Baseline) {
	a, ok := map[Align]string{AlignLeft: "", AlignCenter: " " + look.Style.CanvasLabelCenter(), AlignRight: " " + look.Style.CanvasLabelRight()}[align]
	if !ok {
		panic(fmt.Sprintf("canvas: Label: align %q is not left, center or right", align))
	}
	b, ok := map[Baseline]string{TopBaseline: "", MiddleBaseline: " " + look.Style.CanvasLabelMiddle(), BottomBaseline: " " + look.Style.CanvasLabelBottom()}[baseline]
	if !ok {
		panic(fmt.Sprintf("canvas: Label: baseline %q is not top, middle or bottom", baseline))
	}
	c.over(box{
		render.Tag("span", attrs{"class": look.Style.CanvasLabel() + a + b, "aria-hidden": "true"}, render.Text(text)),
		LabelText{text, align, baseline},
	}, "label bnn", x, y)
}
func (c *Context) Link(href, label string, x, y, w, h float64) {
	if label == "" {
		panic("canvas: Link: label is required: it is the link's text")
	}
	if c.id == "" {
		panic("canvas: Link needs Config.ID, which its tooltip's id is made from")
	}
	c.Place(ui.Tooltip(
		ui.TooltipConfig{Text: label, ID: c.id + "-tip-" + strconv.Itoa(len(c.boxes))},
		html.Link(html.LinkConfig{Href: href, Text: label, Class: look.Style.CanvasLink()}),
	), x, y, w, h)
}

func (s *Select) render(cfg Config) render.HTML {
	helpID, values := cfg.ID+"-select-help", [4]string{}
	x0, y0, x1, y1 := max(s.Area.X, 0), max(s.Area.Y, 0), min(s.Area.X+s.Area.W, float64(cfg.Width)), min(s.Area.Y+s.Area.H, float64(cfg.Height))
	if x0 < x1 && y0 < y1 {
		for i, v := range [4]float64{x0, y0, x1, y1} {
			values[i] = strconv.FormatFloat(v, 'f', -1, 32)
		}
	}
	fields := make([]render.HTML, 4)
	for i, name := range areaFields {
		fields[i] = render.VoidTag("input", attrs{"type": "hidden", "name": name, "value": values[i]})
	}
	return render.Tag("div", attrs{"class": look.Style.CanvasForm(), "data-fui-canvas-select": fmt.Sprintf("%d %d", cfg.Width, cfg.Height)},
		render.Tag("div", attrs{"class": look.Style.CanvasArea(), "id": cfg.ID + "-select", "role": "application", "tabindex": "0", "aria-label": s.Label, "aria-describedby": helpID}, render.Tag("span", attrs{"hidden": ""})),
		render.Tag("p", attrs{"id": helpID, "hidden": ""}, render.Text(selectHelp.Text(s.Ctx))),
		render.Tag("p", attrs{"class": look.Style.CanvasStatus(), "role": "status", "data-fui-canvas-select-text": selectBox.Text(s.Ctx)}),
		render.Tag("template", nil, interactive.OnSubmit(render.Tag("form", attrs{"hidden": ""}, fields...), s.Action)),
	)
}

// SelectedArea reads the area a Select sent, in the drawing's CSS pixels. It is
// the zero Rect when the reader cleared a box the server had. An area that is
// missing, empty or not made of finite numbers is a 400.
func SelectedArea(r *http.Request) (Rect, error) {
	q := r.URL.Query()
	if !slices.ContainsFunc(areaFields, func(k string) bool { return !q.Has(k) || q.Get(k) != "" }) {
		return Rect{}, nil
	}
	var v [4]float64
	noArea := handler.Fail(http.StatusBadRequest, handler.ReasonInvalidParams, map[string]any{"detail": "x0, y0, x1 and y1 must mark an area"})
	for i, k := range areaFields {
		f, err := strconv.ParseFloat(q.Get(k), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return Rect{}, noArea
		}
		v[i] = f
	}
	area := Rect{min(v[0], v[2]), min(v[1], v[3]), math.Abs(v[2] - v[0]), math.Abs(v[3] - v[1])}
	if area.W == 0 || area.H == 0 || math.IsInf(area.W, 0) || math.IsInf(area.H, 0) {
		return Rect{}, noArea
	}
	return area, nil
}

func (s Scale) At(v float64) float64     { return s.From + (v-s.Min)/(s.Max-s.Min)*(s.To-s.From) }
func (s Scale) Value(px float64) float64 { return s.Min + (px-s.From)/(s.To-s.From)*(s.Max-s.Min) }
func (s Scale) Ticks(n int) []float64 {
	span := s.Max - s.Min
	if n < 1 || !(span > 0) || math.IsInf(span, 0) {
		return nil
	}
	step := nicenum.Step(span / float64(n))
	const slack = 1e-9
	first := math.Ceil(s.Min/step - slack)
	count := math.Floor(s.Max/step+slack) - first + 1
	if !(count >= 1 && count <= float64(2*n+1) && math.Abs(first) < 1<<52) {
		return nil
	}
	parts, out := math.Round(1/step), make([]float64, int(count))
	for i := range out {
		at := first + float64(i)
		if out[i] = at * step; parts > 1 && !math.IsInf(parts, 0) {
			out[i] = at / parts
		}
	}
	return out
}

func RGB(r, g, b uint8) Color                 { return Color(fmt.Sprintf("#%02x%02x%02x", r, g, b)) }
func (col Color) set(c *Context, prop string) { c.op("="+prop+" c", c.color(col)) }
func (g *Gradient) Coords() []float64         { return slices.Clone(g.coords) }
func (g *Gradient) Stops() []Stop             { return slices.Clone(g.stops) }
func LinearGradient(a, b, c, d float64, s ...Stop) *Gradient {
	return grad("LinearGradient", s, a, b, c, d)
}
func ConicGradient(a, x, y float64, s ...Stop) *Gradient { return grad("ConicGradient", s, a, x, y) }
func RadialGradient(a, b, r0, c, d, r1 float64, s ...Stop) *Gradient {
	if r0 < 0 || r1 < 0 {
		panic(fmt.Sprintf("canvas: RadialGradient: radii %v and %v must not be negative", r0, r1))
	}
	return grad("RadialGradient", s, a, b, r0, c, d, r1)
}

// Alpha returns the color at opacity a, held to 0 to 1. NaN is 0, so a missing reading leaves no mark.
func (col Color) Alpha(a float64) Color {
	if !(a > faintest) {
		a = faintest
	}
	return Color("color-mix(in oklab, " + string(col) + " " + strconv.FormatFloat(min(a, 1)*100, 'f', -1, 32) + "%, transparent)")
}
func grad(name string, stops []Stop, coords ...float64) *Gradient {
	if len(stops) == 0 {
		panic("canvas: " + name + ": a gradient with no stops draws nothing")
	}
	for _, v := range coords {
		if !finite(v) {
			panic(fmt.Sprintf("canvas: %s: %v is not a finite number", name, v))
		}
	}
	stops = slices.Clone(stops)
	for i, s := range stops {
		if at := float64(float32(max(s.At, 0))); !(s.At > -1e-7 && at <= 1) {
			panic(fmt.Sprintf("canvas: %s: stop at %v is not in 0 to 1", name, s.At))
		} else {
			stops[i].At = at
		}
	}
	return &Gradient{coords, stops}
}
func (g *Gradient) set(c *Context, prop string) {
	if g == nil || len(g.stops) == 0 {
		panic("canvas: " + prop + ": make a Gradient with LinearGradient, RadialGradient or ConicGradient")
	}
	c.op("="+prop+" g", c.grads.add(g, func() {
		stops := make([]float64, 0, 2*len(g.stops))
		for _, s := range g.stops {
			stops = append(stops, s.At, c.color(s.Color))
		}
		c.stops = append(c.stops, [2][]float64{g.coords, stops})
	}))
}
func (f Font) css() string {
	if !finite(f.Size) || float32(f.Size) <= 0 {
		panic(fmt.Sprintf("canvas: SetFont: Size %v must be a positive number", f.Size))
	}
	f.Weight, f.Family = cmp.Or(f.Weight, 400), cmp.Or(f.Family, BodyFont)
	if f.Weight < 1 || f.Weight > 1000 {
		panic(fmt.Sprintf("canvas: SetFont: Weight %d is not in 1 to 1000", f.Weight))
	}
	if !families.MatchString(string(f.Family)) || keywords.MatchString(string(f.Family)) {
		panic(fmt.Sprintf("canvas: SetFont: Family %s is not a CSS font-family list: quote a name with a digit or punctuation, as in \"Exo 2\", sans-serif", f.Family))
	}
	css := fmt.Sprintf("%d %spx %s", f.Weight, strconv.FormatFloat(f.Size, 'f', -1, 32), f.Family)
	if f.Italic {
		return "italic " + css
	}
	return css
}
func (c *Context) color(col Color) float64 {
	return c.colors.add(string(col), func() {
		if err := style.ValidateColorValue(string(col)); err != nil {
			panic(fmt.Sprintf("canvas: color %q: %v", col, err))
		}
	})
}
