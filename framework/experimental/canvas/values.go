package canvas

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

// Paint is what fills and strokes draw with: a Color or a *Gradient.
type Paint interface {
	set(c *Context, property string)
}

// Color is a CSS color. The constants name theme tokens, which follow the
// page's theme and color scheme.
type Color string

// The theme's color tokens.
const (
	Primary      Color = "var(--color-primary)"
	PrimaryFg    Color = "var(--color-primary-fg)"
	Secondary    Color = "var(--color-secondary)"
	SecondaryFg  Color = "var(--color-secondary-fg)"
	Background   Color = "var(--color-background)"
	Surface      Color = "var(--color-surface)"
	SurfaceSoft  Color = "var(--color-surface-soft)"
	Text         Color = "var(--color-text)"
	TextMuted    Color = "var(--color-text-muted)"
	TextSubtle   Color = "var(--color-text-subtle)"
	Border       Color = "var(--color-border)"
	BorderStrong Color = "var(--color-border-strong)"
	Danger       Color = "var(--color-danger)"
	DangerFg     Color = "var(--color-danger-fg)"
	Success      Color = "var(--color-success)"
	Warning      Color = "var(--color-warning)"
	Info         Color = "var(--color-info)"
	Accent       Color = "var(--color-accent)"
)

// RGB is an opaque sRGB color.
func RGB(r, g, b uint8) Color {
	return Color(fmt.Sprintf("#%02x%02x%02x", r, g, b))
}

// faintest is an opacity that leaves no mark. A browser reads a color mixed
// down to 0 as black, which a gradient would show on the way there.
const faintest = 0.0001

// Alpha returns the color at opacity a, held to 0 to 1. NaN is 0, so a
// missing reading leaves no mark.
func (col Color) Alpha(a float64) Color {
	if !(a > faintest) {
		a = faintest
	}
	a = min(a, 1)
	return Color("color-mix(in oklab, " + string(col) + " " + strconv.FormatFloat(a*100, 'f', -1, 32) + "%, transparent)")
}

func (col Color) set(c *Context, property string) {
	c.op("="+property+" c", c.color(col))
}

// Stop is one color of a gradient, at a position from 0 to 1.
type Stop struct {
	At    float64
	Color Color
}

// Gradient blends its stops along a line, between two circles or around a
// point. Reuse one value across calls: it is sent once.
type Gradient struct {
	coords []float64
	stops  []Stop
}

// LinearGradient blends along the line from (x0, y0) to (x1, y1).
func LinearGradient(x0, y0, x1, y1 float64, stops ...Stop) *Gradient {
	return newGradient("LinearGradient", []float64{x0, y0, x1, y1}, stops)
}

// RadialGradient blends from the circle at (x0, y0) with radius r0 to the
// circle at (x1, y1) with radius r1.
func RadialGradient(x0, y0, r0, x1, y1, r1 float64, stops ...Stop) *Gradient {
	if r0 < 0 || r1 < 0 {
		panic(fmt.Sprintf("canvas: RadialGradient: radii %v and %v must not be negative", r0, r1))
	}
	return newGradient("RadialGradient", []float64{x0, y0, r0, x1, y1, r1}, stops)
}

// ConicGradient blends clockwise around (x, y), starting at angle radians.
func ConicGradient(angle, x, y float64, stops ...Stop) *Gradient {
	return newGradient("ConicGradient", []float64{angle, x, y}, stops)
}

func newGradient(name string, coords []float64, stops []Stop) *Gradient {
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
		// A place worked out in steps can come out a rounding step below 0.
		at := float64(float32(max(s.At, 0)))
		if !(s.At > -1e-7 && at <= 1) {
			panic(fmt.Sprintf("canvas: %s: stop at %v is not in 0 to 1", name, s.At))
		}
		stops[i].At = at
	}
	return &Gradient{coords: coords, stops: stops}
}

// Coords are the numbers the gradient was made from: 4 for a linear, 6 for a
// radial and 3 for a conic one.
func (g *Gradient) Coords() []float64 { return slices.Clone(g.coords) }

// Stops are the gradient's colors.
func (g *Gradient) Stops() []Stop { return slices.Clone(g.stops) }

func (g *Gradient) set(c *Context, property string) {
	if g == nil || len(g.stops) == 0 {
		panic("canvas: " + property + ": make a Gradient with LinearGradient, RadialGradient or ConicGradient")
	}
	at, seen := c.gradAt[g]
	if !seen {
		stops := make([]float64, 0, 2*len(g.stops))
		for _, s := range g.stops {
			stops = append(stops, s.At, c.color(s.Color))
		}
		at = len(c.gradients)
		c.gradients = append(c.gradients, g)
		c.stops = append(c.stops, [2][]float64{g.coords, stops})
		if c.gradAt == nil {
			c.gradAt = map[*Gradient]int{}
		}
		c.gradAt[g] = at
	}
	c.op("="+property+" g", float64(at))
}

// Family is a CSS font-family list, such as `"Exo 2", sans-serif`. A name
// with a digit or punctuation needs its quotes. The constants name the theme's
// fonts.
type Family string

// families matches such a list, and keywords one with a name that is a word of
// CSS or starts with a family CSS names, for which the browser ignores the
// whole font.
var families, keywords = func() (*regexp.Regexp, *regexp.Regexp) {
	const word = `-?[\pL_][\pL\pN_-]*`
	const one = `(?:"[^"\\\n\r\f]+"|'[^'\\\n\r\f]+'|var\(--[\w-]+(?:,[^(){}\[\];!]*)?\)|` + word + `(?: +` + word + `)*)`
	return regexp.MustCompile(`^` + one + `(?: *, *` + one + `)*$`),
		regexp.MustCompile(`(?i)^(?:` + one + ` *, *)*(?:(?:inherit|initial|unset|revert|revert-layer|revert-rule|default) *(?:,|$)|(?:serif|sans-serif|cursive|fantasy|monospace|system-ui|math) +[^ ,])`)
}()

// The theme's font tokens.
const (
	BodyFont    Family = "var(--font-body)"
	HeadingFont Family = "var(--font-heading)"
	MonoFont    Family = "var(--font-mono)"
)

// Font is the font text is drawn in.
type Font struct {
	// Size is in CSS pixels. Required.
	Size float64
	// Weight is 1 to 1000. 0 is 400.
	Weight int
	Italic bool
	// Family defaults to BodyFont.
	Family Family
}

func (f Font) css() string {
	if !finite(f.Size) || float32(f.Size) <= 0 {
		panic(fmt.Sprintf("canvas: SetFont: Size %v must be a positive number", f.Size))
	}
	if f.Weight == 0 {
		f.Weight = 400
	}
	if f.Weight < 1 || f.Weight > 1000 {
		panic(fmt.Sprintf("canvas: SetFont: Weight %d is not in 1 to 1000", f.Weight))
	}
	if f.Family == "" {
		f.Family = BodyFont
	}
	if !families.MatchString(string(f.Family)) || keywords.MatchString(string(f.Family)) {
		panic(fmt.Sprintf("canvas: SetFont: Family %s is not a CSS font-family list: quote a name with a digit or punctuation, as in \"Exo 2\", sans-serif", f.Family))
	}
	css := fmt.Sprintf("%d %spx %s", f.Weight, strconv.FormatFloat(f.Size, 'f', -1, 32), f.Family)
	if f.Italic {
		css = "italic " + css
	}
	return css
}

// Shadow is the shadow behind each shape. The zero value draws none.
type Shadow struct {
	Color Color
	// Blur and the offsets X and Y are in CSS pixels; Transform and Scale do
	// not change them.
	Blur, X, Y float64
}

// Turn is the way round an arc is drawn.
type Turn bool

// The two ways round.
const (
	Clockwise        Turn = false
	Counterclockwise Turn = true
)

// end puts the end of a whole turn on the side the arc goes to. On the other
// side the browser may read it a rounding step short, and draw nothing.
func (t Turn) end(start, end float64) float64 {
	ahead := 2 * math.Pi
	if t == Counterclockwise {
		ahead = -ahead
	}
	if turns := (end - start) / ahead; turns < -0.5 && math.Abs(turns-math.Round(turns)) < 1e-6 {
		return start + ahead
	}
	return end
}

// Cap is how a line ends.
type Cap string

// The line caps. ButtCap is the default.
const (
	ButtCap   Cap = "butt"
	RoundCap  Cap = "round"
	SquareCap Cap = "square"
)

// Join is how two lines meet.
type Join string

// The line joins. MiterJoin is the default.
const (
	MiterJoin Join = "miter"
	RoundJoin Join = "round"
	BevelJoin Join = "bevel"
)

// Align is where text sits across its x.
type Align string

// The text alignments. AlignStart is the default; it and AlignEnd follow the
// page's reading direction.
const (
	AlignStart  Align = "start"
	AlignEnd    Align = "end"
	AlignLeft   Align = "left"
	AlignRight  Align = "right"
	AlignCenter Align = "center"
)

// Baseline is where text sits on its y.
type Baseline string

// The text baselines. AlphabeticBaseline is the default.
const (
	TopBaseline         Baseline = "top"
	HangingBaseline     Baseline = "hanging"
	MiddleBaseline      Baseline = "middle"
	AlphabeticBaseline  Baseline = "alphabetic"
	IdeographicBaseline Baseline = "ideographic"
	BottomBaseline      Baseline = "bottom"
)

// Composite is how new marks combine with what is already drawn.
type Composite string

// The composite operations. SourceOver is the default.
const (
	SourceOver      Composite = "source-over"
	SourceIn        Composite = "source-in"
	SourceOut       Composite = "source-out"
	SourceAtop      Composite = "source-atop"
	DestinationOver Composite = "destination-over"
	DestinationIn   Composite = "destination-in"
	DestinationOut  Composite = "destination-out"
	DestinationAtop Composite = "destination-atop"
	Lighter         Composite = "lighter"
	Copy            Composite = "copy"
	Xor             Composite = "xor"
	Multiply        Composite = "multiply"
	Screen          Composite = "screen"
	Overlay         Composite = "overlay"
	Darken          Composite = "darken"
	Lighten         Composite = "lighten"
	ColorDodge      Composite = "color-dodge"
	ColorBurn       Composite = "color-burn"
	HardLight       Composite = "hard-light"
	SoftLight       Composite = "soft-light"
	Difference      Composite = "difference"
	Exclusion       Composite = "exclusion"
	Hue             Composite = "hue"
	Saturation      Composite = "saturation"
	ColorBlend      Composite = "color"
	Luminosity      Composite = "luminosity"
)

var (
	caps       = []Cap{ButtCap, RoundCap, SquareCap}
	joins      = []Join{MiterJoin, RoundJoin, BevelJoin}
	aligns     = []Align{AlignStart, AlignEnd, AlignLeft, AlignRight, AlignCenter}
	baselines  = []Baseline{TopBaseline, HangingBaseline, MiddleBaseline, AlphabeticBaseline, IdeographicBaseline, BottomBaseline}
	composites = []Composite{
		SourceOver, SourceIn, SourceOut, SourceAtop,
		DestinationOver, DestinationIn, DestinationOut, DestinationAtop,
		Lighter, Copy, Xor, Multiply, Screen, Overlay, Darken, Lighten,
		ColorDodge, ColorBurn, HardLight, SoftLight, Difference, Exclusion,
		Hue, Saturation, ColorBlend, Luminosity,
	}
)

// Rect is a rectangle by its top left corner and size.
type Rect struct{ X, Y, W, H float64 }

func finite(v float64) bool {
	f := float64(float32(v))
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

func (c *Context) color(col Color) float64 {
	at, added := c.colors.of(string(col))
	if added {
		if err := style.ValidateColorValue(string(col)); err != nil {
			panic(fmt.Sprintf("canvas: color %q: %v", col, err))
		}
	}
	return at
}
