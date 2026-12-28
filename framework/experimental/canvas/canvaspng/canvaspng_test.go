package canvaspng_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/canvaspng"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"golang.org/x/image/draw"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
)

type (
	checks  int
	counted struct {
		image.Image
		reads *int
	}
)

func (c checks) ColorModel() color.Model  { return color.AlphaModel }
func (c checks) Bounds() image.Rectangle  { return image.Rect(0, 0, int(c), int(c)) }
func (c checks) At(x, y int) color.Color  { return color.Alpha{A: uint8((x/3 + y/3) % 2 * 255)} }
func (c counted) At(x, y int) color.Color { *c.reads++; return c.Image.At(x, y) }
func imgOpts(img image.Image) canvaspng.Options {
	return canvaspng.Options{Image: func(string) (image.Image, error) { return img, nil }}
}
func small(draw func(*canvas.Context)) canvas.Config {
	return canvas.Config{Width: 40, Height: 20, Label: "Small", ID: "small", Draw: draw}
}

var (
	clearOpts         = canvaspng.Options{Background: "transparent"}
	fontOpts          = canvaspng.Options{Fonts: []canvaspng.Font{{Data: goregular.TTF}}}
	clearFontOpts     = canvaspng.Options{Background: "transparent", Fonts: fontOpts.Fonts}
	everythingItNeeds = canvaspng.Options{Fonts: fontOpts.Fonts, Image: func(string) (image.Image, error) { return ramp(), nil }}
	argument          = map[reflect.Type][]any{
		reflect.TypeFor[string]():           {"a"},
		reflect.TypeFor[render.HTML]():      {render.HTML("<b>x</b>")},
		reflect.TypeFor[canvas.Turn]():      {canvas.Clockwise, canvas.Counterclockwise},
		reflect.TypeFor[canvas.Cap]():       {canvas.ButtCap, canvas.RoundCap, canvas.SquareCap},
		reflect.TypeFor[canvas.Join]():      {canvas.MiterJoin, canvas.RoundJoin, canvas.BevelJoin},
		reflect.TypeFor[canvas.Align]():     {canvas.AlignCenter, canvas.AlignEnd},
		reflect.TypeFor[canvas.Baseline]():  {canvas.TopBaseline, canvas.BottomBaseline},
		reflect.TypeFor[canvas.Composite](): {canvas.SourceOver, canvas.Copy, canvas.Hue},
		reflect.TypeFor[canvas.Font]():      {canvas.Font{Size: 9}, canvas.Font{Size: 1e6}},
		reflect.TypeFor[canvas.Rect]():      {canvas.Rect{W: 5, H: 5}, canvas.Rect{X: -9, Y: 3, W: 1e9, H: -4}},
		reflect.TypeFor[canvas.Shadow]():    {canvas.Shadow{}, canvas.Shadow{Color: canvas.Text, Blur: 3, X: 1}, canvas.Shadow{Color: canvas.Text, X: 1e30}},
		reflect.TypeFor[canvas.Paint]():     {canvas.Text, canvas.LinearGradient(0, 0, 9, 9, canvas.Stop{Color: "red"}), canvas.RadialGradient(0, 0, 1, 0, 0, 1, canvas.Stop{Color: "red"}), canvas.ConicGradient(0, 0, 0, canvas.Stop{Color: "red"})},
		reflect.TypeFor[[]float64]():        {[]float64{1, 2, 3}, []float64{5, math.NaN(), -4}, []float64{0, 1e30, 0}},
	}
)

func mustRender(t *testing.T, w, h int, opts canvaspng.Options, draw func(*canvas.Context)) *image.RGBA {
	t.Helper()
	img, err := canvaspng.Render(canvas.Config{Width: w, Height: h, Label: "x", ID: "x", Draw: draw}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return img
}
func at(t *testing.T, cfg canvas.Config, opts canvaspng.Options, x, y int) color.NRGBA {
	t.Helper()
	var out bytes.Buffer
	if err := canvaspng.Encode(&out, cfg, opts); err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(&out)
	if err != nil {
		t.Fatal(err)
	}
	return color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
}
func paint(img *image.RGBA) float64 {
	sum := 0
	for i := 3; i < len(img.Pix); i += 4 {
		sum += int(img.Pix[i])
	}
	return float64(sum) / 255
}
func allocated(cfg canvas.Config, opts canvaspng.Options) (*image.RGBA, uint64, error) {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	img, err := canvaspng.Render(cfg, opts)
	runtime.ReadMemStats(&b)
	return img, b.TotalAlloc - a.TotalAlloc, err
}
func firstApart(got, want []byte) int {
	for i, v := range want {
		if max(v, got[i])-min(v, got[i]) > 1 {
			return i
		}
	}
	return -1
}
func penLines(c *canvas.Context, w float64, cap canvas.Cap, dash []float64, n int, step, off, x0, x1 float64) {
	c.SetLineWidth(w)
	c.SetLineCap(cap)
	c.SetLineDash(dash...)
	for i := range n {
		y := float64(i)*step + off
		c.MoveTo(x0, y)
		c.LineTo(x1, y)
	}
	c.Stroke()
}

func TestThemeAndBackground(t *testing.T) {
	primary := small(func(c *canvas.Context) {
		c.SetFillStyle(canvas.Primary)
		c.FillRect(0, 0, 20, 20)
		c.SetGlobalComposite(canvas.DestinationOut)
		c.FillRect(10, 0, 10, 20)
	})
	for name, tc := range map[string]struct {
		opts        canvaspng.Options
		mark, empty color.NRGBA
	}{
		"light": {canvaspng.Options{}, color.NRGBA{0x18, 0x18, 0x1B, 255}, color.NRGBA{255, 255, 255, 255}},
		"dark":  {canvaspng.Options{Dark: true}, color.NRGBA{0xFA, 0xFA, 0xFA, 255}, color.NRGBA{0x09, 0x09, 0x0B, 255}},
		"clear": {clearOpts, color.NRGBA{0x18, 0x18, 0x1B, 255}, color.NRGBA{}},
		"twice": {canvaspng.Options{Scale: 2}, color.NRGBA{0x18, 0x18, 0x1B, 255}, color.NRGBA{255, 255, 255, 255}},
	} {
		k := max(1, int(tc.opts.Scale))
		if got := at(t, primary, tc.opts, 9*k, 5*k); got != tc.mark {
			t.Errorf("%s: mark = %v, want %v", name, got, tc.mark)
		}
		for _, x := range []int{12, 30} {
			if got := at(t, primary, tc.opts, x*k, 5*k); got != tc.empty {
				t.Errorf("%s: empty@%d = %v, want %v", name, x, got, tc.empty)
			}
		}
	}
}

func TestColors(t *testing.T) {
	for css, want := range map[canvas.Color]color.NRGBA{
		"rebeccapurple": {0x66, 0x33, 0x99, 255}, "RED": {255, 0, 0, 255}, "var(--color-danger)": {0xB9, 0x1C, 0x1C, 255},
		"var(--brand, #102030)": {0x10, 0x20, 0x30, 255}, "currentcolor": {0x09, 0x09, 0x0B, 255}, "rgb(1 2 3 / 1)": {1, 2, 3, 255},
		"oklab(1 0 0)": {255, 255, 255, 255}, "transparent": {}, canvas.RGB(200, 0, 0).Alpha(0.2): {200, 0, 0, 51},
		canvas.Danger.Alpha(0.5).Alpha(0.4): {0xB9, 0x1C, 0x1C, 51}, "color-mix(in srgb, #ff0000, transparent)": {255, 0, 0, 128},
		"COLOR-MIX(in oklab,#ff0000 50% , transparent)": {255, 0, 0, 128},
	} {
		got := at(t, small(func(c *canvas.Context) { c.SetFillStyle(css); c.FillRect(0, 0, 40, 20) }), clearOpts, 5, 5)
		for i, p := range [][2]uint8{{got.R, want.R}, {got.G, want.G}, {got.B, want.B}, {got.A, want.A}} {
			if d := int(p[0]) - int(p[1]); d > 3 || d < -3 || want.A == 255 && d != 0 {
				t.Errorf("%s ch %d = %d, want %d", css, i, p[0], p[1])
			}
		}
	}
}

func TestRefusals(t *testing.T) {
	text := func(s string) canvas.Config { return small(func(c *canvas.Context) { c.FillText(s, 0, 10) }) }
	fill := func(p canvas.Paint) canvas.Config { return small(func(c *canvas.Context) { c.SetFillStyle(p) }) }
	pic := small(func(c *canvas.Context) { c.DrawImage("/a.png", 0, 0, 5, 5) })
	for name, tc := range map[string]struct {
		cfg  canvas.Config
		opts canvaspng.Options
		want string
	}{
		"no font":   {text("a"), canvaspng.Options{}, "Options.Fonts"},
		"no italic": {small(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 9, Italic: true}); c.FillText("a", 0, 0) }), fontOpts, "italic"},
		"bad font":  {text("a"), canvaspng.Options{Fonts: []canvaspng.Font{{Data: []byte("no")}}}, "Options.Fonts[0]"},
		"missing":   {text("a漢"), fontOpts, "漢"}, "rtl": {text("שלום"), fontOpts, "right to left"}, "join": {text("سلام"), fontOpts, "joined"},
		"no img src":  {pic, canvaspng.Options{}, "Options.Image"},
		"img err":     {pic, canvaspng.Options{Image: func(string) (image.Image, error) { return nil, errors.New("gone") }}, "gone"},
		"img uniform": {pic, imgOpts(image.NewUniform(color.White)), "/a.png"},
		"img wide":    {pic, imgOpts(image.NewAlpha(image.Rect(0, 0, 65_536, 1))), "/a.png"},
		"img huge":    {pic, imgOpts(checks(20_000)), "/a.png"}, "img nil": {pic, imgOpts(nil), "/a.png"},
		"color space": {fill(canvas.Color("color-mix(in lch, lab(50 0 0), red)")), canvaspng.Options{}, "lab(50 0 0)"},
		"mix 2":       {fill(canvas.Color("color-mix(in oklab, red 50%, blue)")), canvaspng.Options{}, "blue"},
		"mix >100":    {fill(canvas.Color("color-mix(in oklab, red 150%, transparent)")), canvaspng.Options{}, "150%"},
		"mix <0":      {fill(canvas.Color("color-mix(in oklab, red -10%, transparent)")), canvaspng.Options{}, "-10%"},
		"bare theme":  {text("a"), canvaspng.Options{Theme: style.Theme{Name: "bare"}}, "--color-background"},
		"caps token":  {fill(canvas.Color("var(--Color-Primary)")), canvaspng.Options{}, "--Color-Primary"},
		"bad token":   {fill(canvas.Color("var(--nope)")), canvaspng.Options{}, "--nope"},
		"grad token":  {fill(canvas.LinearGradient(0, 0, 1, 1, canvas.Stop{Color: "var(--nope)"})), canvaspng.Options{}, "--nope"},
		"bg token":    {text("a"), canvaspng.Options{Background: "var(--nope)"}, "--nope"},
		"too big":     {text("a"), canvaspng.Options{Scale: 200}, "limit"},
		"long blur": {canvas.Config{Width: 1, Height: 16384, Label: "x", Draw: func(c *canvas.Context) {
			c.SetShadow(canvas.Shadow{Color: canvas.Text, Blur: 1000})
			c.FillRect(0, 0, 1, 16384)
		}}, canvaspng.Options{Scale: 32}, "blur"},
		"neg scale": {text("a"), canvaspng.Options{Scale: -1}, "Scale"}, "nan scale": {text("a"), canvaspng.Options{Scale: math.NaN()}, "Scale"},
	} {
		if _, err := canvaspng.Render(tc.cfg, tc.opts); err == nil || !strings.HasPrefix(err.Error(), "canvaspng: ") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestNearestWeight(t *testing.T) {
	fonts := []canvaspng.Font{{Weight: 300, Data: []byte("no")}, {Weight: 700, Data: goregular.TTF}, {Family: canvas.MonoFont, Data: []byte("no")}}
	for w, ok := range map[int]bool{0: false, 499: false, 501: true, 900: true} {
		if _, err := canvaspng.Render(small(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 9, Weight: w}); c.FillText("a", 0, 10) }), canvaspng.Options{Fonts: fonts}); (err == nil) != ok {
			t.Errorf("weight %d: %v", w, err)
		}
	}
}

func callAny(c *canvas.Context, i int, pick func(int) int, nums []float64) (took bool) {
	defer func() { took = recover() == nil }()
	m := reflect.ValueOf(c).Method(i)
	var in []reflect.Value
	for k := range m.Type().NumIn() {
		if want := m.Type().In(k); want.Kind() == reflect.Float64 {
			in = append(in, reflect.ValueOf(nums[pick(len(nums))]))
		} else {
			ch := argument[want]
			if ch == nil {
				panic("no argument for " + want.String())
			}
			in = append(in, reflect.ValueOf(ch[pick(len(ch))]))
		}
	}
	if m.Type().IsVariadic() {
		m.CallSlice(in)
	} else {
		m.Call(in)
	}
	return true
}

func TestDrawsEveryMethod(t *testing.T) {
	ms := reflect.TypeFor[*canvas.Context]()
	for i := range ms.NumMethod() {
		took := false
		_, err := canvaspng.Render(small(func(c *canvas.Context) {
			c.Save()
			took = callAny(c, i, func(int) int { return 0 }, []float64{4})
			if ms.Method(i).Name != "Restore" {
				c.Restore()
			}
		}), everythingItNeeds)
		if !took || err != nil {
			t.Errorf("%s: took=%v err=%v", ms.Method(i).Name, took, err)
		}
	}
}

func TestADrawingWithNoTokensNeedsNoTheme(t *testing.T) {
	if got := at(t, small(func(c *canvas.Context) { c.SetFillStyle(red); c.FillRect(0, 0, 40, 20) }), canvaspng.Options{Theme: style.Theme{Name: "bare"}, Background: "white"}, 5, 5); got != (color.NRGBA{220, 40, 40, 255}) {
		t.Errorf("mark = %v", got)
	}
}

func TestLabelsGoOverTheDrawing(t *testing.T) {
	img := mustRender(t, 40, 20, fontOpts, func(c *canvas.Context) {
		c.SetFillStyle(red)
		c.Label("H", 4, 0, canvas.AlignLeft, canvas.TopBaseline)
		c.FillRect(0, 0, c.Width(), c.Height())
		c.SetGlobalAlpha(0)
	})
	n := 0
	for i := 0; i < len(img.Pix); i += 4 {
		if img.Pix[i] < 150 {
			n++
		}
	}
	if n < 5 {
		t.Errorf("%d label pixels", n)
	}
}

func kerned(t *testing.T, file []byte, left, right rune, by int16) []byte {
	t.Helper()
	face, err := sfnt.Parse(file)
	if err != nil {
		t.Fatal(err)
	}
	words := []uint16{0, 1, 0, 20, 1, 1, 6, 0, 0}
	for _, r := range []rune{left, right} {
		idx, err := face.GlyphIndex(nil, r)
		if err != nil {
			t.Fatal(err)
		}
		words = append(words, uint16(idx))
	}
	var tbl []byte
	for _, w := range append(words, uint16(by)) {
		tbl = binary.BigEndian.AppendUint16(tbl, w)
	}
	count := int(binary.BigEndian.Uint16(file[4:]))
	head, body, pad, added := bytes.Clone(file[:12]), file[12+16*count:], make([]byte, -len(file)&3), false
	binary.BigEndian.PutUint16(head[4:], uint16(count+1))
	entry := func(n string, at, sz int) []byte {
		return binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(append([]byte(n), 0, 0, 0, 0), uint32(at)), uint32(sz))
	}
	for i := range count {
		old := file[12+16*i:][:16]
		if !added && string(old[:4]) > "kern" {
			head, added = append(head, entry("kern", len(file)+16+len(pad), len(tbl))...), true
		}
		head = append(head, entry(string(old[:4]), int(binary.BigEndian.Uint32(old[8:]))+16, int(binary.BigEndian.Uint32(old[12:])))...)
	}
	return slices.Concat(head, body, pad, tbl)
}

func TestKerning(t *testing.T) {
	right := func(file []byte) int {
		img := mustRender(t, 100, 40, canvaspng.Options{Background: "transparent", Fonts: []canvaspng.Font{{Data: file}}}, func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 32}); c.FillText("AV", 0, 32) })
		return ink(img).Max.X
	}
	if a, b := right(goregular.TTF), right(kerned(t, goregular.TTF, 'A', 'V', -512)); a-b != 8 {
		t.Errorf("AV right = %d vs %d", a, b)
	}
}

func TestOddDrawingsFinish(t *testing.T) {
	ms, nums := reflect.TypeFor[*canvas.Context]().NumMethod(), []float64{0, 1, -1, 7.5, 30, 1e-9, 1e30, -1e30, math.Pi}
	for seed := range uint64(150) {
		rng := rand.New(rand.NewPCG(seed, 1))
		cfg := small(func(c *canvas.Context) {
			for range 40 {
				callAny(c, rng.IntN(ms), rng.IntN, nums)
			}
		})
		if _, got, err := allocated(cfg, everythingItNeeds); err != nil || got > 100<<20 {
			t.Errorf("seed %d: %d MB (%v)", seed, got>>20, err)
		}
	}
}

func TestFlattenedDrawingsAreBlank(t *testing.T) {
	for i := range 30 {
		long, turn := math.Pow(10, float64(i)), 0.1+float64(i)/10
		x, y := long*math.Cos(turn), long*math.Sin(turn)
		for name, flat := range map[string]func(*canvas.Context){
			"one line":   func(c *canvas.Context) { c.Transform(x, y, x, y, 0, 0) },
			"along edge": func(c *canvas.Context) { c.Rotate(-turn); c.Transform(x, y, 3*x, 3*y, 0, 0) },
			"between":    func(c *canvas.Context) { c.Rotate(turn); c.Scale(long, 0); c.Rotate(1) },
			"before": func(c *canvas.Context) {
				c.Rotate(turn)
				c.Scale(long, 0)
				c.Rotate(math.Pi / 4)
				c.Rotate(math.Pi / 4)
			},
			"near flat": func(c *canvas.Context) {
				c.Rotate(turn)
				c.Scale(long*1e9, long*1e-9)
				c.Rotate(math.Pi / 4)
				c.Rotate(math.Pi / 4)
			},
		} {
			if got := paint(mustRender(t, 40, 20, clearFontOpts, func(c *canvas.Context) {
				c.MoveTo(5, 5)
				c.LineTo(30, 15)
				flat(c)
				c.SetLineJoin(canvas.RoundJoin)
				c.Stroke()
				c.StrokeText("a", 0, 0)
			})); got != 0 {
				t.Errorf("%s (%v): %v px", name, long, got)
			}
			if got := paint(mustRender(t, 40, 20, clearOpts, func(c *canvas.Context) { c.FillRect(0, 0, 40, 20); flat(c); c.ClearRect(0, 0, 40, 30) })); got != 800 {
				t.Errorf("%s (%v): ClearRect left %v", name, long, got)
			}
		}
	}
}

func TestFlatnessEndsWithItsTransform(t *testing.T) {
	sq := func(fn func(*canvas.Context)) float64 {
		return paint(mustRender(t, 40, 20, clearOpts, func(c *canvas.Context) { fn(c); c.FillRect(5, 5, 10, 10) }))
	}
	want := sq(func(*canvas.Context) {})
	for name, fn := range map[string]func(*canvas.Context){
		"Restore":        func(c *canvas.Context) { c.Save(); c.Scale(1, 0); c.Restore() },
		"ResetTransform": func(c *canvas.Context) { c.Scale(1, 0); c.ResetTransform() },
	} {
		if got := sq(fn); got != want || want == 0 {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

func TestUndoneStretchesDraw(t *testing.T) {
	const far = 0x1p100
	for name, by := range map[string][2]float64{"larger": {far, far}, "smaller": {1 / far, 1 / far}, "wider": {far, 1 / far}} {
		got := paint(mustRender(t, 40, 20, clearOpts, func(c *canvas.Context) {
			c.Rotate(math.Pi / 6)
			for range 6 {
				c.Scale(by[0], by[1])
			}
			for range 6 {
				c.Scale(1/by[0], 1/by[1])
			}
			c.Rotate(-math.Pi / 6)
			c.FillRect(5, 5, 10, 10)
		}))
		if math.Abs(got-100) > 0.5 {
			t.Errorf("%s: %v, want 100", name, got)
		}
	}
}

func TestHugeStretchesAreBlank(t *testing.T) {
	for name, fn := range map[string]func(*canvas.Context){
		"FillRect":  func(c *canvas.Context) { c.FillRect(0, 0, 1, 1) },
		"Stroke":    func(c *canvas.Context) { c.LineTo(0, 0); c.LineTo(1, 1); c.Stroke() },
		"ClearRect": func(c *canvas.Context) { c.ClearRect(0, 0, 1, 1) },
	} {
		got := paint(mustRender(t, 40, 20, clearOpts, func(c *canvas.Context) {
			c.FillRect(5, 5, 10, 10)
			for range 6 {
				c.Scale(1e30, 1e30)
			}
			fn(c)
		}))
		if got != 100 {
			t.Errorf("%s: %v, want 100", name, got)
		}
	}
}

func TestNearlyFlatDrawingsAreDrawn(t *testing.T) {
	stroke := func(h float64) float64 {
		return paint(mustRender(t, 40, 20, clearOpts, func(c *canvas.Context) {
			c.MoveTo(5, 5)
			c.LineTo(30, 15)
			c.Rotate(2)
			c.Scale(3, h)
			c.Rotate(1)
			c.Stroke()
		}))
	}
	if a, b := stroke(1e-12), stroke(1e-6); b < 20 || math.Abs(a-b) > 1 {
		t.Errorf("flat stroke: %v vs %v", a, b)
	}
}

func TestLongTextFinishes(t *testing.T) {
	long, tooLong := strings.Repeat("Hamburgefonts ", 10_000/14), strings.Repeat("W", 10_001)
	for name, fn := range map[string]func(*canvas.Context, string){
		"FillText":       func(c *canvas.Context, s string) { c.FillText(s, 0, 50) },
		"StrokeText":     func(c *canvas.Context, s string) { c.StrokeText(s, 0, 50) },
		"FillTextWithin": func(c *canvas.Context, s string) { c.FillTextWithin(s, 0, 50, 800) },
		"Label":          func(c *canvas.Context, s string) { c.Label(s, 0, 50, canvas.AlignLeft, canvas.MiddleBaseline) },
	} {
		cfg := func(s string) canvas.Config {
			return canvas.Config{Width: 800, Height: 400, Label: name, Draw: func(c *canvas.Context) { fn(c, s) }}
		}
		most := uint64(30 << 20)
		if name == "FillTextWithin" {
			most = 100 << 20
		}
		if _, got, err := allocated(cfg(long), everythingItNeeds); err != nil || got > most {
			t.Errorf("%s: %d MB (%v)", name, got>>20, err)
		}
		if _, err := canvaspng.Render(cfg(tooLong), everythingItNeeds); err == nil || !strings.Contains(err.Error(), "10001 characters") || len(err.Error()) > 200 {
			t.Errorf("%s too long: %.200v", name, err)
		}
	}
}

func TestTextOutsideThePicture(t *testing.T) {
	for name, fn := range map[string]func(*canvas.Context){
		"fill": func(c *canvas.Context) { c.FillText("AWAY from here", 0, 40) },
		"shadow": func(c *canvas.Context) {
			c.SetShadow(canvas.Shadow{Color: canvas.Accent, Blur: 6, X: 70, Y: 5})
			c.FillText("AWAY from here", 0, 40)
		},
		"stroke": func(c *canvas.Context) { c.SetLineWidth(12); c.StrokeText("AW Y  V", 0, 40) },
		"turned": func(c *canvas.Context) { c.Rotate(0.2); c.StrokeText("AWAY from here", 0, 20) },
		"steep":  func(c *canvas.Context) { c.Rotate(0.8); c.FillText("AWAY from here", 0, 10) },
		"wide pen": func(c *canvas.Context) {
			c.Scale(4, 1)
			c.SetLineWidth(6)
			c.SetMiterLimit(1)
			c.StrokeText("A Y", 0, 40)
		},
		"square": func(c *canvas.Context) {
			c.SetLineWidth(24)
			c.SetMiterLimit(1)
			c.SetLineCap(canvas.SquareCap)
			c.SetLineDash(1, 40)
			c.StrokeText("X  W  O  X  A", 0, 40)
		},
	} {
		ren := func(w int, left float64) *image.RGBA {
			return mustRender(t, w, 60, everythingItNeeds, func(c *canvas.Context) { c.Translate(-left, 0); c.SetFont(canvas.Font{Size: 30}); fn(c) })
		}
		whole := ren(300, 0)
		for left := 0; left <= 250; left += 2 {
			part := ren(50, float64(left))
			for y := range 60 {
				if !bytes.Equal(whole.Pix[whole.PixOffset(left, y):whole.PixOffset(left+50, y)], part.Pix[part.PixOffset(0, y):part.PixOffset(50, y)]) {
					t.Fatalf("%s: mismatch at left=%d y=%d", name, left, y)
				}
			}
		}
	}
}

func TestStrokesStaySmall(t *testing.T) {
	noise := func(n int) (xs, ys []float64) {
		rng := rand.New(rand.NewPCG(1, 1))
		for i := range n {
			xs, ys = append(xs, float64(i)*800/float64(n)), append(ys, rng.Float64()*300)
		}
		return xs, ys
	}
	for name, tc := range map[string]struct {
		draw func(*canvas.Context)
		most uint64
	}{
		"noisy": {func(c *canvas.Context) { c.BeginPath(); c.Polyline(noise(10_000)); c.Stroke() }, 30 << 20},
		"off-view": {func(c *canvas.Context) {
			c.SetLineDash(1, 2, 3)
			c.SetLineCap(canvas.RoundCap)
			c.Scale(1, 1e6)
			c.MoveTo(0, 0)
			c.LineTo(1e5, 1)
			c.Stroke()
		}, 60 << 20},
		"dense": {func(c *canvas.Context) {
			c.SetLineDash(0.01, 0.01)
			c.SetLineCap(canvas.RoundCap)
			c.SetLineWidth(100)
			c.MoveTo(0, 150)
			c.LineTo(800, 150)
			c.Stroke()
		}, 100 << 20},
		"thick": {func(c *canvas.Context) {
			c.SetLineDash(0.5, 0.5)
			c.SetLineWidth(280)
			for i := range 40_000 {
				c.MoveTo(float64(i%793), 150)
				c.LineTo(float64(i%793+7), 150)
			}
			c.Stroke()
		}, 100 << 20},
	} {
		if _, got, err := allocated(canvas.Config{Width: 800, Height: 300, Label: name, Draw: tc.draw}, canvaspng.Options{}); err != nil || got > tc.most {
			t.Errorf("%s: %d MB (%v)", name, got>>20, err)
		}
	}
	dots := canvas.Config{Width: 800, Height: 300, Label: "x", Draw: func(c *canvas.Context) {
		c.SetLineJoin(canvas.RoundJoin)
		c.SetLineWidth(100)
		c.Polyline(noise(200_000))
		c.Stroke()
	}}
	if _, got, err := allocated(dots, canvaspng.Options{}); err == nil || !strings.Contains(err.Error(), "canvaspng: Stroke") || got > 300<<20 {
		t.Errorf("200k dots: %d MB (%v)", got>>20, err)
	}
}

func TestLinesHaveTheirCorners(t *testing.T) {
	corner := func(dash ...float64) func(*canvas.Context) {
		return func(c *canvas.Context) {
			c.SetLineWidth(4)
			c.SetLineDash(dash...)
			c.MoveTo(2, 4)
			c.LineTo(20, 4)
			c.LineTo(20, 4)
			c.LineTo(20, 20)
			c.Stroke()
		}
	}
	for name, tc := range map[string]struct {
		draw func(*canvas.Context)
		x, y int
		ink  uint8
	}{
		"dup pt": {corner(), 21, 2, 255}, "dash corner": {corner(30), 21, 2, 255},
		"gap corner": {corner(10, 100), 21, 2, 0}, "gap end": {corner(10, 100), 20, 15, 0},
		"million": {func(c *canvas.Context) {
			c.SetLineWidth(4)
			c.SetLineDash(10, 10)
			c.MoveTo(-1e7, 10)
			c.LineTo(1e7, 10)
			c.Stroke()
		}, 15, 10, 0},
		"offset": {func(c *canvas.Context) { c.SetLineDashOffset(20); corner(10, 100)(c) }, 10, 4, 0},
	} {
		if got := at(t, small(tc.draw), clearOpts, tc.x, tc.y).A; got != tc.ink {
			t.Errorf("%s@(%d,%d) = %d, want %d", name, tc.x, tc.y, got, tc.ink)
		}
	}
}

func TestLinesThroughOnePoint(t *testing.T) {
	img := mustRender(t, 400, 100, clearOpts, func(c *canvas.Context) {
		for i := range 1000 {
			x := float64(i) * 0.4
			c.MoveTo(x, 0)
			c.LineTo(400-x, 100)
		}
		c.SetLineWidth(0.1)
		c.Stroke()
	})
	for y := range 50 {
		for x := range 400 {
			if a, b := int(img.RGBAAt(x, y).A), int(img.RGBAAt(399-x, 99-y).A); max(a-b, b-a) > 24 {
				t.Fatalf("(%d,%d)=%d vs %d", x, y, a, b)
			}
		}
	}
}

func TestClosedCurvesHaveNoSpikes(t *testing.T) {
	for i := range 60 {
		s := float64(i) * 0.21
		img := mustRender(t, 200, 200, clearOpts, func(c *canvas.Context) {
			c.SetLineWidth(12)
			c.Arc(90.5, 100, 50, s, s+2*math.Pi, canvas.Clockwise)
			c.ClosePath()
			c.Stroke()
		})
		if got, most := ink(img), image.Rect(34, 43, 147, 157); !got.In(most) {
			t.Errorf("start %v: %v outside %v", s, got, most)
		}
	}
}

func TestNothingIsCopied(t *testing.T) {
	for name, fn := range map[string]func(*canvas.Context){
		"circles": func(c *canvas.Context) { c.FillCircles([]float64{5}, []float64{5}, 0) },
		"rect":    func(c *canvas.Context) { c.FillRect(5, 5, 0, 0) },
	} {
		if got := at(t, small(func(c *canvas.Context) {
			c.SetFillStyle(canvas.RGB(255, 0, 0))
			c.FillRect(0, 0, 100, 100)
			c.SetGlobalComposite(canvas.Copy)
			fn(c)
		}), clearOpts, 1, 1); got != (color.NRGBA{R: 255, A: 255}) {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestSmallGradientsAreScaledUp(t *testing.T) {
	stops := []canvas.Stop{{At: 0, Color: canvas.RGB(255, 0, 0)}, {At: 1, Color: canvas.RGB(0, 0, 255)}}
	for name, grad := range map[string]func(u float64) *canvas.Gradient{
		"point": func(u float64) *canvas.Gradient { return canvas.RadialGradient(5*u, 5*u, 0, 5*u, 5*u, 5*u, stops...) },
		"touch": func(u float64) *canvas.Gradient { return canvas.RadialGradient(2*u, 5*u, 2*u, 5*u, 5*u, 5*u, stops...) },
	} {
		drawn := func(u float64) color.NRGBA {
			return at(t, small(func(c *canvas.Context) { c.Scale(1/u, 1/u); c.SetFillStyle(grad(u)); c.FillRect(0, 0, 10*u, 10*u) }), clearOpts, 7, 5)
		}
		if a, b := drawn(1.0/(1<<20)), drawn(1); a != b || b.A == 0 {
			t.Errorf("%s: %v vs %v", name, a, b)
		}
	}
}

func TestShrunkImagesAreAveraged(t *testing.T) {
	stripes := image.NewGray(image.Rect(0, 0, 400, 100))
	for i := range stripes.Pix {
		stripes.Pix[i] = uint8(i % 4 / 3 * 255)
	}
	if got := at(t, small(func(c *canvas.Context) { c.DrawImage("/s.png", 0, 0, 40, 10) }), imgOpts(stripes), 20, 5); got.R < 56 || got.R > 72 {
		t.Errorf("got %v, want ~64", got)
	}
}

func TestTextWithNoRoom(t *testing.T) {
	for _, room := range []float64{0, -5} {
		if got := paint(mustRender(t, 40, 20, clearFontOpts, func(c *canvas.Context) { c.FillTextWithin("wide", 5, 15, room) })); got != 0 {
			t.Errorf("room %v drew %v px", room, got)
		}
	}
}

func TestHugeScalesFinish(t *testing.T) {
	for name, fn := range map[string]func(*canvas.Context){
		"overflow": func(c *canvas.Context) {
			for range 12 {
				c.Scale(1e30, 1e30)
			}
			c.FillCircles([]float64{1}, []float64{1}, 0)
			c.StrokeRect(0, 0, 5, 5)
		},
		"far dashes": func(c *canvas.Context) {
			c.SetLineDash(5, 5)
			for _, far := range []float64{1e12, 1e30} {
				for _, y := range []float64{-100, 5} {
					c.MoveTo(-far, y)
					c.LineTo(far, y)
				}
			}
			c.Stroke()
		},
		"squeezed": func(c *canvas.Context) {
			c.SetLineDash(5, 5)
			c.MoveTo(0, 0)
			c.LineTo(10, 0)
			c.LineTo(20, 10)
			c.Scale(5/math.MaxFloat64, 1)
			c.Stroke()
		},
		"subpixel": func(c *canvas.Context) {
			c.SetLineWidth(300)
			c.SetLineDash(90, 90)
			c.Scale(1e-5, 1)
			c.MoveTo(0, 150)
			c.LineTo(1.2e8, 150)
			c.Stroke()
		},
		"450k pts": func(c *canvas.Context) {
			for i := range 450_000 {
				c.LineTo(float64(i)*800/450_000, 150+float64(i%2)*1e-5)
			}
			c.Stroke()
		},
	} {
		done := make(chan error, 1)
		go func() {
			_, err := canvaspng.Render(canvas.Config{Width: 800, Height: 300, Label: name, Draw: fn}, canvaspng.Options{})
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: timeout", name)
		}
	}
}

func TestThinDashesKeepTheirShade(t *testing.T) {
	for name, tc := range map[string]struct {
		width, dash, gap float64
		want             int
	}{
		"few": {90, 0.05, 0.05, 127}, "many": {300, 0.01, 0.01, 127}, "wide gaps": {300, 0.004, 0.012, 64}, "million": {300, 0.0001, 0.0001, 127},
	} {
		img := mustRender(t, 800, 300, clearOpts, func(c *canvas.Context) {
			c.SetLineWidth(tc.width)
			c.SetLineDash(tc.dash, tc.gap)
			c.SetLineDashOffset(1e4 + tc.dash/2)
			c.MoveTo(0, 150)
			c.LineTo(400, 150)
			c.MoveTo(400, 150)
			c.LineTo(800, 150)
			c.Stroke()
		})
		for x := 5; x < 800; x += 79 {
			if got := int(img.RGBAAt(x, 150).A); max(got-tc.want, tc.want-got) > 8 {
				t.Errorf("%s@%d = %d, want %d", name, x, got, tc.want)
			}
		}
	}
}

func TestDashesThatCanBeSeenKeepTheirLength(t *testing.T) {
	img := mustRender(t, 1200, 2000, clearOpts, func(c *canvas.Context) {
		c.SetLineDash(2, 2)
		c.MoveTo(0, 0.5)
		for i := range 1000 {
			x, y := float64((i+1)%2*1200), float64(2*i)+0.5
			c.LineTo(x, y)
			c.LineTo(x, y+2)
		}
		c.Stroke()
	})
	for x := range 1199 {
		if got, want := img.RGBAAt(x, 1000).A, uint8((x/2+1)%2*255); got != want {
			t.Fatalf("x=%d: %d, want %d", x, got, want)
		}
	}
}

func TestCapsKeepTheirShade(t *testing.T) {
	const lines = 400
	for name, tc := range map[string]struct {
		width float64
		cap   canvas.Cap
		dash  []float64
		want  float64
	}{
		"butt": {0.5, canvas.ButtCap, []float64{0.1, 0.2, 0.3, 0.1}, 0.5 * 0.4 / 0.7}, "square": {0.25, canvas.SquareCap, []float64{0.05, 0.4}, 0.25 * 0.3 / 0.45},
		"dots": {0.5, canvas.RoundCap, []float64{0.05, 0.8}, (0.5*0.05 + math.Pi/16) / 0.85}, "dense dots": {0.5, canvas.RoundCap, []float64{0, 0.4}, 0.4398},
		"two dots": {0.5, canvas.RoundCap, []float64{0.1, 0.3, 0, 0.45}, 0.4464}, "millions": {0.5, canvas.ButtCap, []float64{0.0005, 0.0005}, 0.25},
		"tiny gap": {1.5, canvas.RoundCap, []float64{0, 0.4}, 1.5}, "nearly full": {0.625, canvas.RoundCap, []float64{0, 0.3125}, 0.5979},
	} {
		img := mustRender(t, 800, 4*lines, clearOpts, func(c *canvas.Context) { penLines(c, tc.width, tc.cap, tc.dash, lines, 4, 2.5, 0, 800) })
		if got := paint(img) / (lines * 800); math.Abs(got-tc.want) > 0.02*tc.want {
			t.Errorf("%s: %.4f, want %.4f", name, got, tc.want)
		}
	}
}

func TestManyCapsAreDrawn(t *testing.T) {
	const lines, long = 340, 4000
	for name, tc := range map[string]struct {
		width float64
		cap   canvas.Cap
		dash  []float64
		each  float64
	}{
		"round": {2, canvas.RoundCap, []float64{3, 3}, 6 + math.Pi}, "dots": {3, canvas.RoundCap, []float64{0, 4}, 2.25 * math.Pi}, "square": {2, canvas.SquareCap, []float64{1, 3}, 6},
	} {
		img := mustRender(t, long, 4*lines, clearOpts, func(c *canvas.Context) { penLines(c, tc.width, tc.cap, tc.dash, lines, 4, 2, 0, long) })
		if got, want := paint(img), lines*long/(tc.dash[0]+tc.dash[1])*tc.each; math.Abs(got-want) > 0.02*want {
			t.Errorf("%s: %.0f, want %.0f", name, got, want)
		}
	}
}

func paintOf(t *testing.T, cell image.Point, shape func(*canvas.Context, float64, float64), pen func(*canvas.Context)) func(int) float64 {
	return func(shapes int) float64 {
		t.Helper()
		across := 4000 / cell.X
		img := mustRender(t, 4000, cell.Y*(shapes/across+1), clearOpts, func(c *canvas.Context) {
			pen(c)
			for i := range shapes {
				shape(c, float64(cell.X*(i%across)), float64(cell.Y*(i/across)))
			}
			c.Stroke()
		})
		return paint(img) / float64(shapes)
	}
}

func TestShortLinesKeepTheirShade(t *testing.T) {
	line := func(l float64) func(*canvas.Context, float64, float64) {
		return func(c *canvas.Context, x, y float64) { c.MoveTo(x+2, y+3); c.LineTo(x+2+l, y+3) }
	}
	two := func(c *canvas.Context, x, y float64) { line(30)(c, x, y); line(2.9)(c, x, y+4) }
	tri := func(c *canvas.Context, x, y float64) {
		c.MoveTo(x+2, y+2)
		c.LineTo(x+8, y+2)
		c.LineTo(x+2, y+6)
		c.ClosePath()
	}
	box := func(c *canvas.Context, x, y float64) { c.Rect(x+2, y+2, 6, 4) }
	for name, tc := range map[string]struct {
		shape        func(*canvas.Context, float64, float64)
		cell         image.Point
		width        float64
		cap          canvas.Cap
		dash         []float64
		offset       float64
		many, within float64
	}{
		"fit":          {line(6), image.Pt(10, 6), 2, canvas.RoundCap, []float64{3, 3}, 0, 85_000, 0.001},
		"tiny":         {line(6.5), image.Pt(10, 6), 1, canvas.ButtCap, []float64{0.1, 0.1}, 0, 130_000, 0.01},
		"long pat":     {line(6.5), image.Pt(10, 6), 1, canvas.ButtCap, slices.Repeat([]float64{0.1}, 80), 0, 130_000, 0.01},
		"both ends":    {line(60.06), image.Pt(64, 6), 1, canvas.SquareCap, []float64{0, 3}, 0, 27_972, 0.01},
		"two dashes":   {line(6), image.Pt(10, 8), 2, canvas.RoundCap, []float64{1, 4}, 0, 100_000, 0.02},
		"second dash":  {two, image.Pt(34, 10), 2, canvas.RoundCap, []float64{3, 3}, 0, 40_000, 0.02},
		"start gap":    {line(12), image.Pt(16, 6), 1, canvas.RoundCap, []float64{1, 3, 1, 3}, 5.5, 150_000, 0.02},
		"no cap room":  {line(6), image.Pt(14, 10), 4, canvas.RoundCap, []float64{1, 3}, 0, 110_000, 0.01},
		"long no room": {line(17), image.Pt(26, 10), 4, canvas.RoundCap, []float64{1, 3}, 0, 30_000, 0.01},
		"after gap":    {line(17), image.Pt(26, 10), 4, canvas.RoundCap, []float64{1, 3}, 1.5, 30_000, 0.02},
		"after dash":   {line(17), image.Pt(26, 10), 4, canvas.RoundCap, []float64{1, 3}, 0.5, 30_000, 0.01},
		"many no room": {line(6), image.Pt(14, 10), 4, canvas.RoundCap, []float64{1, 3}, 0.5, 60_000, 0.01},
		"fill gaps":    {line(41), image.Pt(50, 8), 2.57, canvas.SquareCap, []float64{0.43, 2.41}, 1.25, 31_000, 0.03},
		"wide 2 caps":  {box, image.Pt(12, 10), 2, canvas.RoundCap, []float64{0, 3.5}, 0, 80_000, 0.03},
		"gap 2 caps":   {box, image.Pt(12, 10), 2, canvas.RoundCap, []float64{0, 3.3}, 0, 80_000, 0.03},
		"dash corner":  {tri, image.Pt(12, 10), 1, canvas.RoundCap, []float64{3, 2.5}, 0, 90_000, 0.03},
		"gap corner":   {tri, image.Pt(12, 10), 1, canvas.RoundCap, []float64{2, 2.5}, 3, 90_000, 0.03},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			each := paintOf(t, tc.cell, tc.shape, func(c *canvas.Context) {
				c.SetLineWidth(tc.width)
				c.SetLineCap(tc.cap)
				c.SetLineDash(tc.dash...)
				c.SetLineDashOffset(tc.offset)
			})
			if got, want := each(int(tc.many)), each(400); math.Abs(got-want) > tc.within*want {
				t.Errorf("%.3f vs %.3f", got, want)
			}
		})
	}
}

func TestManyShapesWithNoGapsAreDrawn(t *testing.T) {
	for name, tc := range map[string]struct {
		cap   canvas.Cap
		dash  []float64
		many  int
		shape func(*canvas.Context, float64, float64)
	}{
		"boxes": {canvas.SquareCap, []float64{1, 1}, 110_000, func(c *canvas.Context, x, y float64) { c.Rect(x, y, 18, 18) }},
		"open": {canvas.ButtCap, []float64{1, 0}, 130_000, func(c *canvas.Context, x, y float64) {
			c.Polyline([]float64{x, x + 18, x + 18, x, x}, []float64{y, y, y + 18, y + 18, y + 1})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			mustRender(t, 2000, 2000, canvaspng.Options{}, func(c *canvas.Context) {
				c.SetLineWidth(2)
				c.SetLineCap(tc.cap)
				c.SetLineDash(tc.dash...)
				for i := range tc.many {
					tc.shape(c, 30+math.Mod(float64(i)*7.31, 1940), 30+math.Mod(float64(i)*3.77, 1940))
				}
				c.Stroke()
			})
		})
	}
}

func TestShortLinesOfAFlatDrawingKeepTheirShade(t *testing.T) {
	each := paintOf(t, image.Pt(25, 11), func(c *canvas.Context, x, y float64) {
		c.MoveTo(x+2, 10*(y+2))
		c.LineTo(x+22, 10*(y+2))
		c.LineTo(x+22, 10*(y+9))
	},
		func(c *canvas.Context) { c.SetLineDash(1, 2); c.Scale(1, 0.1) })
	if got, want := each(60_000), each(400); math.Abs(got-want) > 0.02*want {
		t.Errorf("%.3f vs %.3f", got, want)
	}
}

func TestManyDashesKeepTheEndsOfTheLine(t *testing.T) {
	for _, dash := range [][]float64{{1e-4, 1e-4}, {0.1, 1.4}} {
		img := mustRender(t, 1040, 2400, clearOpts, func(c *canvas.Context) { penLines(c, 16, canvas.RoundCap, dash, 100, 24, 12, 20, 1020) })
		if l, r := img.RGBAAt(14, 12).A, img.RGBAAt(1025, 12).A; l != 255 || r != 255 {
			t.Errorf("%v: ends = %d, %d", dash, l, r)
		}
	}
}

func TestManyCapsOfALineWithTurns(t *testing.T) {
	mustRender(t, 1200, 6200, clearOpts, func(c *canvas.Context) {
		c.SetLineWidth(2)
		c.SetLineCap(canvas.RoundCap)
		c.SetLineJoin(canvas.RoundJoin)
		c.SetLineDash(9, 1)
		for i := range 123_000 {
			c.LineTo(float64(6*min(i%400, 399-i%400)), float64(i/200*10+i%2*8))
		}
		c.Stroke()
	})
}

func longestRun(img *image.RGBA, area image.Rectangle) (most int) {
	run := 0
	for x := area.Min.X; x < area.Max.X; x++ {
		shade := uint8(0)
		for y := area.Min.Y; y < area.Max.Y; y++ {
			shade = max(shade, img.RGBAAt(x, y).A)
		}
		if run++; shade < 40 {
			run = 0
		}
		most = max(most, run)
	}
	return most
}

func TestDashesOfAFlatDrawing(t *testing.T) {
	for end, want := range map[canvas.Cap][2]int{canvas.ButtCap: {1, 3}, canvas.SquareCap: {40, 40}} {
		img := mustRender(t, 800, 1000, clearOpts, func(c *canvas.Context) {
			c.SetLineCap(end)
			c.Scale(1, 0.01)
			c.SetLineWidth(50)
			c.SetLineDash(2, 2)
			for i := range 8 {
				for j := range 40 {
					c.LineTo(float64(100*i+50), float64((i+j)%2*80_000+10_000))
				}
			}
			c.Stroke()
		})
		for i := range 7 {
			if m := longestRun(img, image.Rect(100*i+80, 99, 100*i+120, 101).Add(image.Pt(0, (i+1)%2*800))); m < want[0] || m > want[1] {
				t.Errorf("%s: run=%d, want %v", end, m, want)
			}
		}
	}
}

func TestStrokeRectStartsAtItsTopLeft(t *testing.T) {
	img := mustRender(t, 40, 20, clearOpts, func(c *canvas.Context) { c.SetLineDash(5, 100); c.StrokeRect(30, 15, -20, -10) })
	if got, want := ink(img), image.Rect(10, 4, 15, 6); got != want {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestLargeImagesAreCropped(t *testing.T) {
	const side = 16_000
	opts := canvaspng.Options{Background: "transparent", Image: func(string) (image.Image, error) { return checks(side), nil }}
	for name, turn := range map[string]func(*canvas.Context){
		"level":  func(*canvas.Context) {},
		"turned": func(c *canvas.Context) { c.Rotate(0.3); c.Scale(1.5, 0.7) },
		"near":   func(c *canvas.Context) { c.Scale(3, 3); c.Translate(-1, -1) },
		"shadow": func(c *canvas.Context) {
			c.SetShadow(canvas.Shadow{Color: canvas.Text, X: 30, Y: 10, Blur: 3})
			c.SetGlobalComposite(canvas.DestinationOver)
		},
	} {
		t.Run(name, func(t *testing.T) {
			whole, mem, err := allocated(small(func(c *canvas.Context) {
				turn(c)
				c.DrawImageRect("/a.png", canvas.Rect{X: 600, Y: 1200, W: 15_000, H: 14_000}, canvas.Rect{X: -8495, Y: -7895, W: 15_000, H: 14_000})
			}), opts)
			if err != nil || mem > 10<<20 {
				t.Fatalf("alloc %d MB (%v)", mem>>20, err)
			}
			part := mustRender(t, 40, 20, opts, func(c *canvas.Context) {
				turn(c)
				c.DrawImageRect("/a.png", canvas.Rect{X: 8900, Y: 8900, W: 400, H: 400}, canvas.Rect{X: -195, Y: -195, W: 400, H: 400})
			})
			if i := firstApart(whole.Pix, part.Pix); i >= 0 {
				t.Fatalf("byte %d: %d vs %d", i, whole.Pix[i], part.Pix[i])
			}
		})
	}
	reads := 0
	mustRender(t, 40, 20, imgOpts(counted{checks(side), &reads}), func(c *canvas.Context) { c.DrawImage("/a.png", -2000, -2000, side/4, side/4) })
	if reads < 40*20*16 || reads > 100_000 {
		t.Errorf("reads = %d", reads)
	}
}

func TestResizeIsBilinear(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	for range 50 {
		img := image.NewNRGBA(image.Rect(3, 4, 5+rng.IntN(100), 6+rng.IntN(100)))
		for i := range img.Pix {
			img.Pix[i] = uint8(rng.UintN(256))
		}
		part := image.Rect(4, 5, img.Rect.Max.X, img.Rect.Max.Y)
		got := canvaspng.Resize(img, part, image.Pt(1+rng.IntN(part.Dx()), 1+rng.IntN(part.Dy())))
		want := image.NewRGBA(got.Rect)
		draw.BiLinear.Scale(want, want.Rect, img, part, draw.Src, nil)
		if i := firstApart(got.Pix, want.Pix); i >= 0 {
			t.Fatalf("%v->%v byte %d: %d vs %d", part, got.Rect.Max, i, got.Pix[i], want.Pix[i])
		}
	}
}

func TestWhiteStaysWhite(t *testing.T) {
	w := image.NewGray(image.Rect(0, 0, 40, 4096))
	for i := range w.Pix {
		w.Pix[i] = 255
	}
	for i, v := range canvaspng.Resize(w, w.Rect, image.Pt(40, 4)).Pix {
		if v != 255 {
			t.Fatalf("byte %d = %d", i, v)
		}
	}
}

func TestLongImagesAreReadByTheRow(t *testing.T) {
	tall := image.NewGray(image.Rect(0, 0, 64, 60_000))
	for i := range tall.Pix {
		tall.Pix[i] = uint8(i / 64 * 256 / 60_000)
	}
	got, mem, err := allocated(small(func(c *canvas.Context) { c.DrawImage("/a.png", 0, 0, 40, 20) }), imgOpts(tall))
	if err != nil || mem > 50<<20 {
		t.Fatalf("60k rows: %d MB (%v)", mem>>20, err)
	}
	for y := range 20 {
		if v := int(got.RGBAAt(20, y).G); v < y*255/20 || v > (y+1)*255/20 {
			t.Errorf("row %d = %d", y, v)
		}
	}
}

func TestResizedImagesHaveALimit(t *testing.T) {
	const turn = math.Sqrt2 / 2
	for _, tc := range [][5]int{{5793, 5793, 1, 5793, 5793}, {16_384, 16_384, 1, 8192, 8192}, {65_535, 4096, 1, 32_767, 2048}, {60_000, 4000, 4, 15_000, 1000}} {
		by := turn * float64(tc[2])
		if w, h := canvaspng.Fit(tc[0], tc[1], by, -by, by, by); w != tc[3] || h != tc[4] {
			t.Errorf("%v -> %d×%d", tc, w, h)
		}
	}
}

func TestImagesAreResizedOnce(t *testing.T) {
	const side = 300
	reads := 0
	opts := imgOpts(counted{image.NewGray(image.Rect(0, 0, side, side)), &reads})
	readsOf := func(times int, x float64) int {
		reads = 0
		mustRender(t, 40, 20, opts, func(c *canvas.Context) {
			for i := range times {
				c.DrawImage("/a.png", x+float64(i%5), 2, 15, 15+float64(i%2))
			}
		})
		return reads
	}
	if twice, many := readsOf(2, -9), readsOf(50, -9); twice < 2*side*side || many != twice {
		t.Errorf("reads: twice=%d many=%d", twice, many)
	}
	if away := readsOf(1, 500); away != 0 {
		t.Errorf("off-view reads = %d", away)
	}
}

func TestKeptImagesHaveALimit(t *testing.T) {
	img := image.NewAlpha(image.Rect(0, 0, 4096, 2049))
	if a, b := canvaspng.Kept(img, image.Pt(4096, 2048)), canvaspng.Kept(img, image.Pt(4096, 2048), image.Pt(4096, 2049)); a != 4096*2048 || b != 4096*2049 {
		t.Errorf("kept = %d, %d", a, b)
	}
}

func TestImagesMayStartAnywhere(t *testing.T) {
	whole := image.NewGray(image.Rect(0, 0, 60, 60))
	for i := range whole.Pix {
		whole.Pix[i] = uint8(i % 251)
	}
	drawn := func(img image.Image, from canvas.Rect) []byte {
		return mustRender(t, 40, 20, imgOpts(img), func(c *canvas.Context) { c.DrawImageRect("/a.png", from, canvas.Rect{W: 40, H: 20}) }).Pix
	}
	if !bytes.Equal(drawn(whole.SubImage(image.Rect(10, 20, 50, 50)), canvas.Rect{X: 5, Y: 3, W: 20, H: 10}), drawn(whole, canvas.Rect{X: 15, Y: 23, W: 20, H: 10})) {
		t.Error("subimage origin mismatch")
	}
}

func TestHugeBlurFinishes(t *testing.T) {
	if got := at(t, small(func(c *canvas.Context) {
		c.SetShadow(canvas.Shadow{Color: canvas.RGB(0, 0, 0), Blur: 1e30})
		c.FillRect(0, 0, 10, 10)
	}), canvaspng.Options{Scale: 10}, 390, 190); got.R < 230 {
		t.Errorf("got %v", got)
	}
}

const (
	goFont         canvas.Family = "Go"
	sceneW, sceneH               = 600, 400
)

type (
	point  struct{ X, Y float64 }
	screen struct {
		component.ContextOnly
		draw func(*canvas.Context)
	}
	labelPlace struct {
		align    canvas.Align
		baseline canvas.Baseline
	}
)

var (
	red, blue, green = canvas.RGB(220, 40, 40), canvas.RGB(30, 80, 220), canvas.RGB(20, 160, 90)
	goFonts          = []canvaspng.Font{{Family: goFont, Data: goregular.TTF}, {Family: goFont, Weight: 700, Data: gobold.TTF}, {Family: goFont, Italic: true, Data: goitalic.TTF}}
	tileLimits       = map[string]float64{"text": 0.008, "composites": 0.0015}
	labels           = map[string]labelPlace{
		"label-top-left": {canvas.AlignLeft, canvas.TopBaseline}, "label-middle": {canvas.AlignCenter, canvas.MiddleBaseline}, "label-bottom-right": {canvas.AlignRight, canvas.BottomBaseline},
	}
	composites = []canvas.Composite{
		canvas.SourceOver, canvas.SourceIn, canvas.SourceOut, canvas.SourceAtop, canvas.DestinationOver, canvas.DestinationIn,
		canvas.DestinationOut, canvas.DestinationAtop, canvas.Lighter, canvas.Copy, canvas.Xor, canvas.Multiply, canvas.Screen,
		canvas.Overlay, canvas.Darken, canvas.Lighten, canvas.ColorDodge, canvas.ColorBurn, canvas.HardLight, canvas.SoftLight,
		canvas.Difference, canvas.Exclusion, canvas.Hue, canvas.Saturation, canvas.ColorBlend, canvas.Luminosity,
	}
	scenes = map[string]func(*canvas.Context){
		"paths": drawPaths, "paints": drawPaints, "composites": drawComposites, "text": drawText,
		"turns": drawTurns, "styles": drawStyles, "words": drawWords, "corners": drawCorners,
	}
	corners = []func(*canvas.Context){
		func(c *canvas.Context) {
			c.SetLineDash(45, 10)
			c.StrokeRect(20, 20, 50, 50)
			c.SetLineWidth(8)
			c.MoveTo(-900, 90)
			c.LineTo(90, 90)
			c.Stroke()
		},
		func(c *canvas.Context) {
			c.SetLineDash(1e4, 10)
			c.StrokeRect(15, 60, 25, 25)
			c.MoveTo(50, 15)
			c.LineTo(90, 20)
			c.LineTo(80, 85)
			c.ClosePath()
			c.Stroke()
			c.BeginPath()
			c.Rect(15, 15, 20, 20)
			c.MoveTo(30, 30)
			c.Stroke()
		},
		func(c *canvas.Context) { c.SetLineDash(40, 14); c.StrokeRect(75, 75, -50, -40) },
		func(c *canvas.Context) {
			c.SetLineDash(40, 14)
			c.Rect(75, 30, -50, 40)
			c.MoveTo(-900, -4)
			c.LineTo(900, -4)
			c.Stroke()
		},
		func(c *canvas.Context) { c.SetLineDash(40, 14); c.RoundRect(75, 30, -50, 40, 12); c.Stroke() },
		func(c *canvas.Context) { c.SetLineDash(40, 14); c.RoundRect(75, 70, -50, -40, 90); c.Stroke() },
		func(c *canvas.Context) {
			c.SetLineCap(canvas.RoundCap)
			c.MoveTo(20, 20)
			c.LineTo(20, 20)
			c.MoveTo(50, 50)
			c.ClosePath()
			c.ClosePath()
			c.Polyline([]float64{80, 80, math.NaN(), 20}, []float64{80, 80, 0, 80})
			c.Rect(80, 20, 0, 0)
			c.Stroke()
		},
		func(c *canvas.Context) {
			c.Rotate(0.2)
			c.SetLineCap(canvas.SquareCap)
			c.Arc(40, 30, 0, 0, 5, canvas.Clockwise)
			c.MoveTo(80, 60)
			c.LineTo(80, 60)
			c.Stroke()
		},
		func(c *canvas.Context) {
			c.SetLineJoin(canvas.BevelJoin)
			c.SetLineWidth(60)
			c.Arc(50, 50, 4, 0.4, 0.4+math.Pi, canvas.Clockwise)
			c.Stroke()
			c.BeginPath()
			c.SetLineWidth(16)
			c.SetLineCap(canvas.RoundCap)
			c.SetLineDash(3, 5)
			c.MoveTo(20, 20)
			c.LineTo(20, 20)
			c.MoveTo(80, 80)
			c.LineTo(80, 80)
			c.Stroke()
		},
		func(c *canvas.Context) {
			c.SetLineJoin(canvas.BevelJoin)
			c.SetLineCap(canvas.RoundCap)
			c.MoveTo(20, 20)
			c.LineTo(80, 30)
			c.LineTo(40, 80)
			c.ClosePath()
			c.ClosePath()
			c.Stroke()
			c.BeginPath()
			c.MoveTo(50, 50)
			c.LineTo(50, 50)
			c.Stroke()
		},
		func(c *canvas.Context) {
			c.SetLineCap(canvas.SquareCap)
			c.SetLineDash(0, 30)
			c.MoveTo(10, 20)
			c.LineTo(90, 80)
			c.Stroke()
			c.BeginPath()
			c.SetLineDash(20, 30)
			c.SetLineDashOffset(20)
			c.MoveTo(10, 60)
			c.LineTo(50, 90)
			c.Stroke()
		},
		func(c *canvas.Context) {
			c.SetLineDash(1, 0.6)
			c.SetLineWidth(4)
			c.Translate(-4e5, 0)
			c.Scale(10, 1)
			c.MoveTo(0, 30)
			c.LineTo(8e4, 30)
			c.Stroke()
		},
		func(c *canvas.Context) { c.RoundRect(75, 75, -50, -50, 12); c.LineTo(50, 50); c.Stroke() },
		func(c *canvas.Context) {
			c.SetLineWidth(24)
			c.FillCircles([]float64{20, math.MaxFloat64, 50}, []float64{20, 20, 50}, 30)
			c.Stroke()
		},
		func(c *canvas.Context) {
			c.Polyline([]float64{10, 40, 50, 60, 90}, []float64{50, 50, math.MaxFloat64, 50, 50})
			c.Stroke()
		},
		func(c *canvas.Context) {
			c.SetLineWidth(40)
			c.Arc(50, 50, 25, 0.4, 0.4+2*math.Pi, canvas.Clockwise)
			c.Stroke()
		},
		func(c *canvas.Context) {
			c.SetLineWidth(17)
			c.MoveTo(20, 80)
			c.LineTo(20, 40)
			c.Arc(50, 40, 30, -2.6, 0.3, canvas.Clockwise)
			c.ClosePath()
			c.Stroke()
		},
		func(c *canvas.Context) {
			c.MoveTo(20, 20)
			c.ArcTo(60, 20, 80, 20, 30)
			c.LineTo(80, 60)
			c.ArcTo(80, 80, 80, 80, 30)
			c.Stroke()
		},
		func(c *canvas.Context) { c.DrawImage("/ramp.png", 10.4, 10.6, 75.3, 60.3) },
		func(c *canvas.Context) { c.DrawImage("/ramp.png", 90.5, 80.5, -75.3, -0.4) },
		func(c *canvas.Context) {
			c.SetFont(canvas.Font{Size: 30, Weight: 700, Family: goFont})
			c.FillText("HEH", 12, 40.45)
			c.FillText("HEH", 12, 80.55)
		},
		func(c *canvas.Context) {
			c.FillRect(0, 0, 100, 100)
			c.SetGlobalComposite(canvas.Copy)
			c.SetFont(canvas.Font{Size: 30, Family: goFont})
			c.StrokeText(" ", 20, 50)
			c.SetGlobalComposite(canvas.SourceOver)
			c.FillRect(10, 10, 80, 80)
			c.SetGlobalAlpha(0.3)
			c.ClearRect(80, 80, -60, -60)
		},
		func(c *canvas.Context) {
			c.FillRect(10, 10, 80, 80)
			c.SetGlobalComposite(canvas.Copy)
			c.BeginPath()
			c.Fill()
			c.MoveTo(50, 50)
			c.LineTo(50, 50)
			c.Stroke()
			c.DrawImageRect("/ramp.png", canvas.Rect{X: 64, W: 16, H: 16}, canvas.Rect{X: 30, Y: 30, W: 20, H: 20})
		},
		func(c *canvas.Context) {
			c.SetFillStyle(canvas.LinearGradient(10, 0, 90, 0, canvas.Stop{Color: "oklab(0.45 -0.03 -0.15)"}, canvas.Stop{At: 1, Color: "oklch(0.88 0.15 100)"}))
			c.Rect(10, 10, 80, 80)
			c.Fill()
			c.SetFillStyle(blue)
			c.Scale(0, 1)
			c.Fill()
			c.Stroke()
		},
	}
)

func ramp() image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := range 48 {
		for x := range 64 {
			img.Set(x, y, color.NRGBA{R: uint8(x * 4), G: uint8(y * 5), B: 90, A: 255})
		}
	}
	return img
}
func star(c *canvas.Context, x, y, r float64) {
	c.BeginPath()
	for i := range 5 {
		s, cs := math.Sincos(float64(i)*4*math.Pi/5 - math.Pi/2)
		c.LineTo(x+r*cs, y+r*s)
	}
	c.ClosePath()
}
func zigzag(c *canvas.Context, x, y float64) {
	c.BeginPath()
	c.MoveTo(x, y)
	c.LineTo(x+60, y+50)
	c.LineTo(x+80, y)
	c.LineTo(x+90, y+50)
}
func scene(draw func(*canvas.Context)) canvas.Config {
	return canvas.Config{Width: sceneW, Height: sceneH, Label: "Scene", Draw: draw}
}
func drawLabel(a canvas.Align, b canvas.Baseline) func(*canvas.Context) {
	return func(c *canvas.Context) { c.Label("H", 300, 200, a, b) }
}
func (s screen) RenderCtx(context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{}, ui.PageHeader(ui.PageHeaderConfig{Title: "Scene"}), canvas.Render(scene(s.draw)))
}

func drawPaths(c *canvas.Context) {
	c.SetFillStyle(blue)
	star(c, 70, 70, 60)
	c.Fill()
	star(c, 200, 70, 60)
	c.FillEvenOdd()
	c.BeginPath()
	c.Arc(330, 70, 50, 0.3, 4, canvas.Counterclockwise)
	c.Fill()
	c.BeginPath()
	c.Ellipse(460, 70, 60, 30, 0.5, 0, 2*math.Pi, canvas.Clockwise)
	c.RoundRect(530, 20, 50, 100, 18)
	c.Fill()
	c.SetStrokeStyle(red)
	c.SetLineWidth(9)
	for i, j := range []canvas.Join{canvas.MiterJoin, canvas.RoundJoin, canvas.BevelJoin} {
		c.SetLineJoin(j)
		c.SetLineCap([]canvas.Cap{canvas.ButtCap, canvas.RoundCap, canvas.SquareCap}[i])
		zigzag(c, 30+140*float64(i), 160)
		c.Stroke()
	}
	c.Save()
	c.SetLineWidth(5)
	c.SetLineDash(14, 6, 2)
	c.SetLineDashOffset(3)
	c.BeginPath()
	c.RoundRect(460, 160, 110, 60, 20)
	c.Stroke()
	c.Restore()
	c.SetLineWidth(3)
	c.BeginPath()
	c.MoveTo(30, 360)
	c.QuadraticCurveTo(90, 240, 150, 360)
	c.BezierCurveTo(180, 420, 200, 230, 280, 300)
	c.ArcTo(340, 380, 380, 260, 25)
	c.LineTo(380, 260)
	c.Stroke()
	c.Save()
	c.Translate(480, 310)
	c.Scale(2, 0.6)
	c.Rotate(0.4)
	c.StrokeRect(-30, -30, 60, 60)
	c.Restore()
}

func drawPaints(c *canvas.Context) {
	stops := []canvas.Stop{{At: 0, Color: red}, {At: 0.4, Color: green.Alpha(0.5)}, {At: 1, Color: blue}}
	c.SetFillStyle(canvas.LinearGradient(20, 20, 180, 120, stops...))
	c.FillRect(10, 10, 180, 120)
	c.SetFillStyle(canvas.RadialGradient(280, 70, 10, 300, 70, 60, stops...))
	c.FillRect(210, 10, 180, 120)
	c.SetFillStyle(canvas.ConicGradient(0.5, 500, 70, stops...))
	c.FillRect(410, 10, 180, 120)
	c.Save()
	c.Translate(100, 210)
	c.Rotate(0.3)
	c.SetFillStyle(canvas.LinearGradient(-60, 0, 60, 0, stops...))
	c.FillRect(-70, -40, 140, 80)
	c.Restore()
	c.SetFillStyle(canvas.Primary)
	c.SetShadow(canvas.Shadow{Color: canvas.RGB(0, 0, 0).Alpha(0.5), Blur: 12, X: 6, Y: 8})
	c.FillRect(230, 170, 100, 70)
	c.SetShadow(canvas.Shadow{Color: red, X: 200})
	c.FillRect(390, 170, 40, 40)
	c.SetShadow(canvas.Shadow{})
	c.DrawImage("/ramp.png", 20, 290, 128, 96)
	c.DrawImageRect("/ramp.png", canvas.Rect{X: 16, Y: 12, W: 32, H: 24}, canvas.Rect{X: 170, Y: 290, W: 128, H: 96})
	c.Save()
	c.BeginPath()
	c.Arc(380, 330, 45, 0, 2*math.Pi, canvas.Clockwise)
	c.Clip()
	c.SetFillStyle(green)
	c.FillRect(330, 280, 100, 60)
	c.Rotate(0)
	c.BeginPath()
	c.Rect(360, 280, 100, 100)
	c.Clip()
	c.SetFillStyle(red)
	c.FillRect(330, 300, 100, 100)
	c.Restore()
	xs, ys := make([]float64, 200), make([]float64, 200)
	for i := range xs {
		xs[i], ys[i] = 460+float64(i)*0.6, 330+40*math.Sin(float64(i)/12)
	}
	xs[90] = math.NaN()
	c.SetFillStyle(blue.Alpha(0.3))
	c.FillCircles(xs, ys, 3)
	c.SetStrokeStyle(canvas.Text)
	c.BeginPath()
	c.Polyline(xs, ys)
	c.Stroke()
	c.ClearRect(480.5, 300, 10, 60)
}

func drawComposites(c *canvas.Context) {
	for i, op := range composites {
		c.Save()
		c.Translate(float64(i%7)*85+5, float64(i/7)*98+4)
		c.BeginPath()
		c.Rect(0, 0, 80, 92)
		c.Clip()
		c.SetFillStyle(canvas.LinearGradient(0, 0, 60, 0, canvas.Stop{At: 0, Color: canvas.RGB(250, 180, 20)}, canvas.Stop{At: 1, Color: canvas.RGB(40, 90, 60)}))
		c.FillRect(5, 5, 50, 55)
		c.SetGlobalComposite(op)
		c.SetGlobalAlpha(0.8)
		c.SetFillStyle(canvas.RGB(60, 120, 230))
		c.FillRect(25, 30, 50, 55)
		c.Restore()
	}
}

func drawText(c *canvas.Context) {
	c.SetFillStyle(canvas.Text)
	for i, b := range []canvas.Baseline{canvas.TopBaseline, canvas.HangingBaseline, canvas.MiddleBaseline, canvas.AlphabeticBaseline, canvas.IdeographicBaseline, canvas.BottomBaseline} {
		c.SetFont(canvas.Font{Size: 18, Family: goFont})
		c.SetTextBaseline(b)
		c.FillText("Tygé AV", 20+95*float64(i), 40)
	}
	c.SetTextBaseline(canvas.AlphabeticBaseline)
	for i, a := range []canvas.Align{canvas.AlignLeft, canvas.AlignCenter, canvas.AlignRight, canvas.AlignEnd} {
		c.SetTextAlign(a)
		c.SetFont(canvas.Font{Size: 13, Family: goFont})
		c.FillText("Requests per second: 1,204", 300, 90+22*float64(i))
	}
	c.SetTextAlign(canvas.AlignStart)
	c.SetFont(canvas.Font{Size: 42, Weight: 700, Family: goFont})
	c.FillText("Revenue Ångström", 20, 220)
	c.SetFont(canvas.Font{Size: 42, Italic: true, Family: goFont})
	c.SetStrokeStyle(red)
	c.StrokeText("Outline", 420, 220)
	c.SetFont(canvas.Font{Size: 28, Family: goFont})
	c.FillTextWithin("Squeezed into two hundred pixels", 20, 280, 200)
	c.Translate(420, 320)
	c.Rotate(-0.3)
	c.FillText("Latency (ms)", 0, 0)
}

func drawTurns(c *canvas.Context) {
	const turn = 2 * math.Pi
	c.SetFillStyle(blue)
	for i, a := range []struct {
		s, e float64
		t    canvas.Turn
	}{
		{0, turn, canvas.Counterclockwise}, {turn, 0, canvas.Clockwise}, {math.Pi, -math.Pi, canvas.Clockwise},
		{0.5, 0.5 - 5, canvas.Clockwise}, {0.5, 9.5, canvas.Counterclockwise}, {1, 1, canvas.Clockwise},
	} {
		c.BeginPath()
		c.Arc(50+100*float64(i), 50, 40, a.s, a.e, a.t)
		c.Fill()
	}
	for i := range 8 {
		s := 0.37 * float64(i)
		c.BeginPath()
		c.Arc(515+20*float64(i%4), 15+20*float64(i/4), 8, s, s+turn, canvas.Counterclockwise)
		c.Fill()
	}
	c.BeginPath()
	c.Arc(50, 150, 40, 0, turn, canvas.Clockwise)
	c.ClosePath()
	c.Ellipse(50, 150, 25, 15, 0, 0, turn, canvas.Counterclockwise)
	c.Fill()
	c.SetStrokeStyle(red)
	c.SetLineWidth(10)
	for i := range 15 {
		c.Save()
		c.Translate(150+float64(i%5)*100, 150+float64(i/5)*90)
		c.Rotate(float64(i) * 0.37)
		c.BeginPath()
		switch i % 3 {
		case 0:
			c.RoundRect(-30, -20, 60, 40, 20)
		case 1:
			c.Arc(0, 0, 25, 0.3*float64(i), 0.3*float64(i)+turn, canvas.Clockwise)
			c.ClosePath()
		case 2:
			c.MoveTo(-30, 0)
			c.BezierCurveTo(-30, -40, 30, -40, 30, 0)
			c.BezierCurveTo(30, 40, -30, 40, -30, 0)
			c.ClosePath()
		}
		c.Stroke()
		c.Restore()
	}
}

func drawStyles(c *canvas.Context) {
	c.SetStrokeStyle(red)
	c.SetLineWidth(8)
	for i, l := range []float64{1, 2, 4, 20} {
		c.SetMiterLimit(l)
		zigzag(c, 20+140*float64(i), 20)
		c.Stroke()
	}
	c.SetLineDash(25, 5, 3)
	c.SetLineDashOffset(-17)
	c.StrokeRect(20, 100, 120, 70)
	c.SetLineDash(0, 15)
	c.SetLineDashOffset(0)
	c.SetLineCap(canvas.RoundCap)
	c.StrokeRect(170, 100, 120, 70)
	c.SetLineDash()
	c.SetLineCap(canvas.SquareCap)
	c.BeginPath()
	c.MoveTo(330, 110)
	c.LineTo(330, 160)
	c.LineTo(360, 160)
	c.Stroke()
	c.Save()
	star(c, 480, 140, 60)
	c.ClipEvenOdd()
	c.SetFillStyle(blue)
	c.FillRect(400, 60, 160, 160)
	c.Restore()
	c.Save()
	c.Transform(1.2, 0.3, -0.5, 0.9, 80, 220)
	c.SetFillStyle(green)
	c.FillRect(0, 0, 80, 60)
	c.Scale(3, 0.5)
	c.ResetTransform()
	c.FillRect(180, 220, 80, 60)
	c.Restore()
	c.Save()
	c.SetShadow(canvas.Shadow{Color: canvas.RGB(0, 0, 0), X: 15, Y: 10, Blur: 6})
	c.SetFillStyle(blue.Alpha(0.4))
	c.FillRect(300, 220, 70, 60)
	c.SetGlobalAlpha(0.5)
	c.SetFillStyle(canvas.LinearGradient(400, 0, 470, 0, canvas.Stop{At: 1, Color: red}, canvas.Stop{At: 0, Color: red.Alpha(0)}))
	c.FillRect(400, 220, 70, 60)
	c.SetFillStyle(canvas.LinearGradient(0, 200, 0, 220, canvas.Stop{At: 0, Color: "color-mix(in oklab, red 0%, transparent)"}, canvas.Stop{At: 1, Color: red}))
	c.FillRect(400, 200, 70, 20)
	c.Rotate(0.1)
	c.StrokeRect(520, 180, 50, 50)
	c.SetLineDash(12, 7)
	c.SetShadow(canvas.Shadow{Color: green, X: 700})
	c.StrokeRect(-120, 150, 30, 30)
	c.Restore()
	c.SetFillStyle(canvas.RadialGradient(60, 350, 40, 110, 350, 10, canvas.Stop{At: 0, Color: red}, canvas.Stop{At: 0.5, Color: green}, canvas.Stop{At: 0.5, Color: blue}, canvas.Stop{At: 1, Color: canvas.Primary}))
	c.FillRect(10, 305, 160, 85)
	c.DrawImageRect("/ramp.png", canvas.Rect{X: -16, Y: -12, W: 64, H: 48}, canvas.Rect{X: 190, Y: 305, W: 112, H: 84})
	c.DrawImageRect("/ramp.png", canvas.Rect{X: 48, Y: 36, W: 64, H: 48}, canvas.Rect{X: 320, Y: 305, W: 112, H: 84})
	c.DrawImage("/ramp.png", 440, 320, 16, 12)
	c.DrawImage("/ramp.png", 460, 320, 128, -12)
}

func drawCorners(c *canvas.Context) {
	for i, fn := range corners {
		c.Save()
		c.Translate(float64(i%6)*100, float64(i/6)*100)
		c.Rect(0, 0, 100, 100)
		c.Clip()
		c.SetFillStyle(blue)
		c.SetStrokeStyle(red)
		c.SetLineWidth(16)
		c.BeginPath()
		fn(c)
		c.Restore()
	}
}

func drawWords(c *canvas.Context) {
	c.SetFillStyle(canvas.Text)
	c.SetFont(canvas.Font{Size: 24, Family: goFont})
	c.FillText("soft\u00adhyphen, tab\there\nline", 20, 40)
	c.FillTextWithin("no room", 20, 80, 0)
	c.FillTextWithin("less than none", 20, 80, -5)
	for i, a := range []canvas.Align{canvas.AlignLeft, canvas.AlignRight, canvas.AlignCenter} {
		c.SetTextAlign(a)
		c.FillTextWithin("Squeezed to one side", 300, 120+40*float64(i), 100)
	}
	c.SetTextAlign(canvas.AlignLeft)
	c.SetLineWidth(3)
	c.StrokeText("WMAV", 20, 260)
	c.Save()
	c.Scale(-1, 1.5)
	c.FillText("mirror", -200, 230)
	c.Restore()
	c.FillText("  spaces  and   more ", 300, 350)
}

func startHost(t *testing.T) string {
	t.Helper()
	site, app := uiapp.NewApp("canvaspng-e2e").WithTheme(theme.Default()), framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "canvaspng-e2e"}))
	for name, fn := range scenes {
		site.RegisterScreen(uiapp.NewScreen("/"+name, &screen{draw: fn}), nil)
	}
	for name, pl := range labels {
		site.RegisterScreen(uiapp.NewScreen("/"+name, &screen{draw: drawLabel(pl.align, pl.baseline)}), nil)
	}
	serve := func(path, mime string, data []byte) {
		app.Router().Get(path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", mime)
			_, _ = w.Write(data)
		}))
	}
	var pic bytes.Buffer
	if err := png.Encode(&pic, ramp()); err != nil {
		t.Fatal(err)
	}
	serve("/ramp.png", "image/png", pic.Bytes())
	for i, f := range goFonts {
		serve(fmt.Sprintf("/font-%d.ttf", i), "font/ttf", f.Data)
	}
	app.Mount(uihost.New(site))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return srv.URL
}

func inChrome(t *testing.T, tab context.Context, url string) image.Image {
	t.Helper()
	var data string
	chromedptest.MustDo(t, tab, chromedp.Navigate(url), chromedptest.EvalInto(`(async () => {
		const faces = [new FontFace('Go', 'url(/font-0.ttf)', { weight: '400' }), new FontFace('Go', 'url(/font-1.ttf)', { weight: '700' }), new FontFace('Go', 'url(/font-2.ttf)', { style: 'italic' })];
		for (const f of await Promise.all(faces.map((f) => f.load()))) document.fonts.add(f);
		const c = document.querySelector('canvas'), frame = () => new Promise(requestAnimationFrame);
		while (!c.style.width || [...document.images].some((i) => !i.complete)) await frame();
		document.fonts.dispatchEvent(new Event('loadingdone'));
		await frame(); await frame();
		return c.toDataURL();
	})()`, &data, chromedp.EvalAwaitPromise))
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(data, "data:image/png;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func apart(t *testing.T, a, b image.Image) (mean float64) {
	t.Helper()
	if a.Bounds() != b.Bounds() {
		t.Fatalf("sizes %v vs %v", a.Bounds(), b.Bounds())
	}
	px := float64(a.Bounds().Dx() * a.Bounds().Dy())
	for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y++ {
		for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x++ {
			var p, q [4]uint32
			p[0], p[1], p[2], p[3] = a.At(x, y).RGBA()
			q[0], q[1], q[2], q[3] = b.At(x, y).RGBA()
			for i := range p {
				mean += math.Abs(float64(p[i])-float64(q[i])) / 65535 / 4 / px
			}
		}
	}
	return mean
}

func worst(t *testing.T, a, b image.Image, size int) (at image.Point, mean float64) {
	t.Helper()
	type part interface {
		SubImage(image.Rectangle) image.Image
	}
	for y := 0; y < a.Bounds().Dy(); y += size {
		for x := 0; x < a.Bounds().Dx(); x += size {
			tile := image.Rect(x, y, x+size, y+size)
			if off := apart(t, a.(part).SubImage(tile), b.(part).SubImage(tile)); off > mean {
				at, mean = tile.Min, off
			}
		}
	}
	return at, mean
}

func ink(img *image.RGBA) (dark image.Rectangle) {
	for y := range img.Rect.Dy() {
		for x := range img.Rect.Dx() {
			if img.RGBAAt(x, y).A > 127 {
				dark = dark.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return dark
}

func TestLabelsSitWhereThePageHasThem(t *testing.T) {
	base, tab := startHost(t), chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	for name, pl := range labels {
		var want point
		inChrome(t, tab, base+"/"+name)
		chromedptest.MustDo(t, tab, chromedptest.EvalInto(`(() => { const l = document.querySelector('.canvas-label'), f = document.createElement('i'); l.style.fontFamily = 'Go'; const b = l.getBoundingClientRect(); f.style.display = 'inline-block'; l.append(f); const r = document.querySelector('canvas').getBoundingClientRect(); return { x: b.x + b.width / 2 - r.x, y: f.getBoundingClientRect().bottom - r.y }; })()`, &want))
		const scale = 4
		if _, err := canvaspng.Render(scene(drawLabel(pl.align, pl.baseline)), canvaspng.Options{Scale: scale, Background: "transparent", Fonts: goFonts[:1]}); err == nil || !strings.Contains(err.Error(), "font") {
			t.Fatalf("expected font error, got %v", err)
		}
		img := mustRender(t, sceneW, sceneH, canvaspng.Options{Scale: scale, Background: "transparent", Fonts: fontOpts.Fonts}, drawLabel(pl.align, pl.baseline))
		dark := ink(img)
		if got := (point{float64(dark.Min.X+dark.Max.X) / 2 / scale, float64(dark.Max.Y) / scale}); math.Abs(got.X-want.X) > 0.75 || math.Abs(got.Y-want.Y) > 0.75 {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
}

func withHinting(t *testing.T, hs string) chromedptest.Option {
	t.Helper()
	file := filepath.Join(t.TempDir(), "fonts.conf")
	cfg := `<?xml version="1.0"?><!DOCTYPE fontconfig SYSTEM "urn:fontconfig:fonts.dtd"><fontconfig><include ignore_missing="yes">/etc/fonts/fonts.conf</include><match target="pattern"><edit name="hinting" mode="assign"><bool>true</bool></edit><edit name="hintstyle" mode="assign"><const>` + hs + `</const></edit><edit name="autohint" mode="assign"><bool>false</bool></edit><edit name="rgba" mode="assign"><const>none</const></edit></match></fontconfig>`
	if err := os.WriteFile(file, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return chromedptest.AllocatorOptions(chromedp.Env("FONTCONFIG_FILE=" + file))
}

func savePNG(t *testing.T, dir, name string, im image.Image) {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func compareScene(t *testing.T, tab context.Context, base, hinting, name string, scale float64, fn func(*canvas.Context)) {
	chromedptest.MustDo(t, tab,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 900 + int64(scale), Height: 700, DeviceScaleFactor: scale}),
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "light"}}}))
	want := inChrome(t, tab, base+"/"+name)
	got := mustRender(t, sceneW, sceneH, canvaspng.Options{Scale: scale, Background: "transparent", Fonts: goFonts, Image: func(string) (image.Image, error) { return ramp(), nil }}, fn)
	mean, tile := 0.0012, cmp.Or(tileLimits[name], 0.005)
	if hinting == "hintslight" {
		mean, tile = 0.002, 0.0125
	}
	all, at, most := apart(t, want, got), image.Point{}, 0.0
	if at, most = worst(t, want, got, int(50*scale)); all > mean || most > tile {
		t.Errorf("avg %.3f%% (max %.2f%%), tile@%v %.2f%% (max %.2f%%)", all*100, mean*100, at, most*100, tile*100)
	}
	if dir := os.Getenv("CANVASPNG_OUT"); dir != "" {
		savePNG(t, dir, fmt.Sprintf("%s-%v-%s-chrome.png", name, scale, hinting), want)
		savePNG(t, dir, fmt.Sprintf("%s-%v-go.png", name, scale), got)
	}
}

func TestLooksLikeChrome(t *testing.T) {
	base := startHost(t)
	for _, hinting := range []string{"hintnone", "hintslight"} {
		t.Run(hinting, func(t *testing.T) {
			tab := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), withHinting(t, hinting))
			for name, fn := range scenes {
				for _, scale := range []float64{1, 2} {
					t.Run(fmt.Sprintf("%s at %v", name, scale), func(t *testing.T) { compareScene(t, tab, base, hinting, name, scale, fn) })
				}
			}
		})
	}
}

func BenchmarkRender(b *testing.B) {
	xs, ys := make([]float64, 100_000), make([]float64, 100_000)
	for i := range xs {
		xs[i], ys[i] = math.Mod(float64(i)*7.31, 1600), 400+300*math.Sin(float64(i)/900)
	}
	for name, fn := range map[string]func(*canvas.Context){
		"text":        drawText,
		"100k points": func(c *canvas.Context) { c.SetFillStyle(canvas.Primary.Alpha(0.2)); c.FillCircles(xs, ys, 3) },
		"shadow": func(c *canvas.Context) {
			c.SetShadow(canvas.Shadow{Color: canvas.Text, Blur: 48})
			c.FillRect(100, 100, 1400, 600)
		},
	} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if _, err := canvaspng.Render(canvas.Config{Width: 1600, Height: 800, Label: "x", Draw: fn}, canvaspng.Options{Fonts: goFonts}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
