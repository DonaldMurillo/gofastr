package canvaspng_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/canvaspng"
	"golang.org/x/image/draw"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
)

func small(draw func(*canvas.Context)) canvas.Config {
	return canvas.Config{Width: 40, Height: 20, Label: "Small", ID: "small", Draw: draw}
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
		"clear": {canvaspng.Options{Background: "transparent"}, color.NRGBA{0x18, 0x18, 0x1B, 255}, color.NRGBA{}},
		"twice": {canvaspng.Options{Scale: 2}, color.NRGBA{0x18, 0x18, 0x1B, 255}, color.NRGBA{255, 255, 255, 255}},
	} {
		k := 1
		if tc.opts.Scale == 2 {
			k = 2
		}
		if got := at(t, primary, tc.opts, 9*k, 5*k); got != tc.mark {
			t.Errorf("%s: the mark is %v, want %v", name, got, tc.mark)
		}
		// Erased and never painted are the same: the background goes under.
		for _, x := range []int{12, 30} {
			if got := at(t, primary, tc.opts, x*k, 5*k); got != tc.empty {
				t.Errorf("%s: the empty part at %d is %v, want %v", name, x, got, tc.empty)
			}
		}
	}
}

func TestColors(t *testing.T) {
	for css, want := range map[canvas.Color]color.NRGBA{
		"rebeccapurple":                     {0x66, 0x33, 0x99, 255},
		"RED":                               {255, 0, 0, 255},
		"var(--color-danger)":               {0xB9, 0x1C, 0x1C, 255},
		"var(--brand, #102030)":             {0x10, 0x20, 0x30, 255},
		"currentcolor":                      {0x09, 0x09, 0x0B, 255},
		"rgb(1 2 3 / 1)":                    {1, 2, 3, 255},
		"oklab(1 0 0)":                      {255, 255, 255, 255},
		"transparent":                       {},
		canvas.RGB(200, 0, 0).Alpha(0.2):    {200, 0, 0, 51},
		canvas.Danger.Alpha(0.5).Alpha(0.4): {0xB9, 0x1C, 0x1C, 51},
		"color-mix(in srgb, #ff0000, transparent)":      {255, 0, 0, 128},
		"COLOR-MIX(in oklab,#ff0000 50% , transparent)": {255, 0, 0, 128},
	} {
		got := at(t, small(func(c *canvas.Context) {
			c.SetFillStyle(css)
			c.FillRect(0, 0, 40, 20)
		}), canvaspng.Options{Background: "transparent"}, 5, 5)
		// Four levels of alpha leave a channel this far from its own value.
		for i, pair := range [][2]uint8{{got.R, want.R}, {got.G, want.G}, {got.B, want.B}, {got.A, want.A}} {
			if d := int(pair[0]) - int(pair[1]); d > 3 || d < -3 || want.A == 255 && d != 0 {
				t.Errorf("%s: channel %d is %d, want %d", css, i, pair[0], pair[1])
			}
		}
	}
}

func TestRefusals(t *testing.T) {
	text := func(s string) canvas.Config {
		return small(func(c *canvas.Context) { c.FillText(s, 0, 10) })
	}
	fill := func(p canvas.Paint) canvas.Config {
		return small(func(c *canvas.Context) { c.SetFillStyle(p) })
	}
	fonts := canvaspng.Options{Fonts: []canvaspng.Font{{Data: goregular.TTF}}}
	picture := small(func(c *canvas.Context) { c.DrawImage("/a.png", 0, 0, 5, 5) })
	for name, tc := range map[string]struct {
		cfg  canvas.Config
		opts canvaspng.Options
		want string
	}{
		"text with no font":     {text("a"), canvaspng.Options{}, "Options.Fonts"},
		"no italic file":        {small(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 9, Italic: true}); c.FillText("a", 0, 0) }), fonts, "italic"},
		"a broken font":         {text("a"), canvaspng.Options{Fonts: []canvaspng.Font{{Data: []byte("no")}}}, "Options.Fonts[0]"},
		"a letter it lacks":     {text("a漢"), fonts, "漢"},
		"right to left":         {text("שלום"), fonts, "right to left"},
		"letters that join":     {text("سلام"), fonts, "joined"},
		"image with no source":  {picture, canvaspng.Options{}, "Options.Image"},
		"image that fails":      {picture, canvaspng.Options{Image: func(string) (image.Image, error) { return nil, errors.New("gone") }}, "gone"},
		"image with no end":     {picture, canvaspng.Options{Image: func(string) (image.Image, error) { return image.NewUniform(color.White), nil }}, "/a.png"},
		"image that is long":    {picture, canvaspng.Options{Image: func(string) (image.Image, error) { return image.NewAlpha(image.Rect(0, 0, 65_536, 1)), nil }}, "/a.png"},
		"image that is large":   {picture, canvaspng.Options{Image: func(string) (image.Image, error) { return checks(20_000), nil }}, "/a.png"},
		"image that is nothing": {picture, canvaspng.Options{Image: func(string) (image.Image, error) { return nil, nil }}, "/a.png"},
		"color space":           {fill(canvas.Color("color-mix(in lch, lab(50 0 0), red)")), canvaspng.Options{}, "lab(50 0 0)"},
		"mix of two colors":     {fill(canvas.Color("color-mix(in oklab, red 50%, blue)")), canvaspng.Options{}, "blue"},
		"mix past a whole":      {fill(canvas.Color("color-mix(in oklab, red 150%, transparent)")), canvaspng.Options{}, "150%"},
		"mix below nothing":     {fill(canvas.Color("color-mix(in oklab, red -10%, transparent)")), canvaspng.Options{}, "-10%"},
		"theme with gaps":       {text("a"), canvaspng.Options{Theme: style.Theme{Name: "bare"}}, "--color-background"},
		"token in capitals":     {fill(canvas.Color("var(--Color-Primary)")), canvaspng.Options{}, "--Color-Primary"},
		"token it lacks":        {fill(canvas.Color("var(--nope)")), canvaspng.Options{}, "--nope"},
		"gradient color":        {fill(canvas.LinearGradient(0, 0, 1, 1, canvas.Stop{Color: "var(--nope)"})), canvaspng.Options{}, "--nope"},
		"background":            {text("a"), canvaspng.Options{Background: "var(--nope)"}, "--nope"},
		"too many pixels":       {text("a"), canvaspng.Options{Scale: 200}, "limit"},
		"too long a blur": {canvas.Config{Width: 1, Height: 16384, Label: "x", Draw: func(c *canvas.Context) {
			c.SetShadow(canvas.Shadow{Color: canvas.Text, Blur: 1000})
			c.FillRect(0, 0, 1, 16384)
		}}, canvaspng.Options{Scale: 32}, "blur"},
		"scale below nothing": {text("a"), canvaspng.Options{Scale: -1}, "Scale"},
		"scale not a number":  {text("a"), canvaspng.Options{Scale: math.NaN()}, "Scale"},
	} {
		if _, err := canvaspng.Render(tc.cfg, tc.opts); err == nil || !strings.HasPrefix(err.Error(), "canvaspng: ") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error naming %q", name, err, tc.want)
		}
	}
}

func TestNearestWeight(t *testing.T) {
	// Only the heavy file has text to draw: the light one is broken.
	fonts := []canvaspng.Font{{Weight: 300, Data: []byte("no")}, {Weight: 700, Data: goregular.TTF}, {Family: canvas.MonoFont, Data: []byte("no")}}
	for weight, ok := range map[int]bool{0: false, 499: false, 501: true, 900: true} {
		_, err := canvaspng.Render(small(func(c *canvas.Context) {
			c.SetFont(canvas.Font{Size: 9, Weight: weight})
			c.FillText("a", 0, 10)
		}), canvaspng.Options{Fonts: fonts})
		if (err == nil) != ok {
			t.Errorf("weight %d: %v", weight, err)
		}
	}
}

var argument = map[reflect.Type][]any{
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

// callAny calls method i with arguments from pick, and reports whether the
// Context took them.
func callAny(c *canvas.Context, i int, pick func(n int) int, numbers []float64) (took bool) {
	defer func() { took = recover() == nil }()
	method := reflect.ValueOf(c).Method(i)
	var in []reflect.Value
	for k := range method.Type().NumIn() {
		want := method.Type().In(k)
		if want.Kind() == reflect.Float64 {
			in = append(in, reflect.ValueOf(numbers[pick(len(numbers))]))
			continue
		}
		choices := argument[want]
		if choices == nil {
			panic("no argument for " + want.String())
		}
		in = append(in, reflect.ValueOf(choices[pick(len(choices))]))
	}
	if method.Type().IsVariadic() {
		method.CallSlice(in)
	} else {
		method.Call(in)
	}
	return true
}

var everythingItNeeds = canvaspng.Options{
	Fonts: []canvaspng.Font{{Data: goregular.TTF}},
	Image: func(string) (image.Image, error) { return ramp(), nil },
}

func TestDrawsEveryMethod(t *testing.T) {
	methods := reflect.TypeFor[*canvas.Context]()
	for i := range methods.NumMethod() {
		took := false
		_, err := canvaspng.Render(small(func(c *canvas.Context) {
			c.Save()
			took = callAny(c, i, func(int) int { return 0 }, []float64{4})
			if methods.Method(i).Name != "Restore" {
				c.Restore()
			}
		}), everythingItNeeds)
		if !took || err != nil {
			t.Errorf("%s: called = %v, error %v", methods.Method(i).Name, took, err)
		}
	}
}

func TestADrawingWithNoTokensNeedsNoTheme(t *testing.T) {
	plain := small(func(c *canvas.Context) {
		c.SetFillStyle(red)
		c.FillRect(0, 0, 40, 20)
	})
	if got := at(t, plain, canvaspng.Options{Theme: style.Theme{Name: "bare"}, Background: "white"}, 5, 5); got != (color.NRGBA{220, 40, 40, 255}) {
		t.Errorf("the mark is %v", got)
	}
}

// A label is the page's text over the drawing, whatever is drawn after it.
func TestLabelsGoOverTheDrawing(t *testing.T) {
	img, err := canvaspng.Render(small(func(c *canvas.Context) {
		c.SetFillStyle(red)
		c.Label("H", 4, 0, canvas.AlignLeft, canvas.TopBaseline)
		c.FillRect(0, 0, c.Width(), c.Height())
		c.SetGlobalAlpha(0)
	}), canvaspng.Options{Fonts: []canvaspng.Font{{Data: goregular.TTF}}})
	if err != nil {
		t.Fatal(err)
	}
	ink := 0
	for y := range img.Rect.Dy() {
		for x := range img.Rect.Dx() {
			if img.RGBAAt(x, y).R < 150 {
				ink++
			}
		}
	}
	if ink < 5 {
		t.Errorf("%d pixels of the label show", ink)
	}
}

// kerned is a font file with one pair of letters moved by some of the font's
// units, in a kern table.
func kerned(t *testing.T, file []byte, left, right rune, by int16) []byte {
	t.Helper()
	face, err := sfnt.Parse(file)
	if err != nil {
		t.Fatal(err)
	}
	words := []uint16{0, 1, 0, 20, 1, 1, 6, 0, 0}
	for _, r := range []rune{left, right} {
		index, err := face.GlyphIndex(nil, r)
		if err != nil {
			t.Fatal(err)
		}
		words = append(words, uint16(index))
	}
	var table []byte
	for _, w := range append(words, uint16(by)) {
		table = binary.BigEndian.AppendUint16(table, w)
	}
	count := int(binary.BigEndian.Uint16(file[4:]))
	head, body := bytes.Clone(file[:12]), file[12+16*count:]
	binary.BigEndian.PutUint16(head[4:], uint16(count+1))
	entry := func(name string, at, size int) []byte {
		out := append([]byte(name), 0, 0, 0, 0)
		out = binary.BigEndian.AppendUint32(out, uint32(at))
		return binary.BigEndian.AppendUint32(out, uint32(size))
	}
	pad := make([]byte, -len(file)&3)
	added := false
	for i := range count {
		old := file[12+16*i:][:16]
		if !added && string(old[:4]) > "kern" {
			head, added = append(head, entry("kern", len(file)+16+len(pad), len(table))...), true
		}
		head = append(head, entry(string(old[:4]), int(binary.BigEndian.Uint32(old[8:]))+16, int(binary.BigEndian.Uint32(old[12:])))...)
	}
	return slices.Concat(head, body, pad, table)
}

func TestKerning(t *testing.T) {
	right := func(file []byte) int {
		img, err := canvaspng.Render(canvas.Config{Width: 100, Height: 40, Label: "AV", Draw: func(c *canvas.Context) {
			c.SetFont(canvas.Font{Size: 32})
			c.FillText("AV", 0, 32)
		}}, canvaspng.Options{Background: "transparent", Fonts: []canvaspng.Font{{Data: file}}})
		if err != nil {
			t.Fatal(err)
		}
		for x := img.Rect.Dx() - 1; x >= 0; x-- {
			for y := range img.Rect.Dy() {
				if img.RGBAAt(x, y).A > 0 {
					return x
				}
			}
		}
		return -1
	}
	// Go Regular has 2048 units to an em, so 512 of them are 8 pixels here.
	if plain, close := right(goregular.TTF), right(kerned(t, goregular.TTF, 'A', 'V', -512)); plain-close != 8 {
		t.Errorf("the V ends at %d, and at %d when the pair is 8 pixels closer", plain, close)
	}
}

// allocated is how many bytes drawing takes from the heap in all, which is
// more than it holds at once.
func allocated(cfg canvas.Config, opts canvaspng.Options) (uint64, error) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := canvaspng.Render(cfg, opts)
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc, err
}

func TestOddDrawingsFinish(t *testing.T) {
	methods := reflect.TypeFor[*canvas.Context]().NumMethod()
	numbers := []float64{0, 1, -1, 7.5, 30, 1e-9, 1e30, -1e30, math.Pi}
	for seed := range uint64(150) {
		rng := rand.New(rand.NewPCG(seed, 1))
		cfg := small(func(c *canvas.Context) {
			for range 40 {
				callAny(c, rng.IntN(methods), rng.IntN, numbers)
			}
		})
		cfg.Label = fmt.Sprint("seed ", seed)
		if got, err := allocated(cfg, everythingItNeeds); err != nil || got > 100<<20 {
			t.Errorf("seed %d takes %d MB: %v", seed, got>>20, err)
		}
	}
}

// A transform that flattens the drawing leaves a determinant of rounding error,
// and which one depends on the processor.
func TestFlattenedDrawingsAreBlank(t *testing.T) {
	for i := range 30 {
		long, turn := math.Pow(10, float64(i)), 0.1+float64(i)/10
		for name, flatten := range map[string]func(*canvas.Context){
			"both sides on one line": func(c *canvas.Context) {
				x, y := long*math.Cos(turn), long*math.Sin(turn)
				c.Transform(x, y, x, y, 0, 0)
			},
			"flat along an edge of the picture": func(c *canvas.Context) {
				x, y := long*math.Cos(turn), long*math.Sin(turn)
				c.Rotate(-turn)
				c.Transform(x, y, 3*x, 3*y, 0, 0)
			},
			"flat between two turns": func(c *canvas.Context) {
				c.Rotate(turn)
				c.Scale(long, 0)
				c.Rotate(1)
			},
			"flat before two turns": func(c *canvas.Context) {
				c.Rotate(turn)
				c.Scale(long, 0)
				c.Rotate(math.Pi / 4)
				c.Rotate(math.Pi / 4)
			},
			"too flat to tell before two turns": func(c *canvas.Context) {
				c.Rotate(turn)
				c.Scale(long*1e9, long*1e-9)
				c.Rotate(math.Pi / 4)
				c.Rotate(math.Pi / 4)
			},
		} {
			img, err := canvaspng.Render(small(func(c *canvas.Context) {
				c.MoveTo(5, 5)
				c.LineTo(30, 15)
				flatten(c)
				c.SetLineJoin(canvas.RoundJoin)
				c.Stroke()
				c.StrokeText("a", 0, 0)
			}), canvaspng.Options{Fonts: everythingItNeeds.Fonts, Background: "transparent"})
			if err != nil {
				t.Errorf("%s, turned by %v, %v long: %v", name, turn, long, err)
			} else if got := paint(img); got != 0 {
				t.Errorf("%s, turned by %v, %v long: %v pixels of paint", name, turn, long, got)
			}
			img, err = canvaspng.Render(small(func(c *canvas.Context) {
				c.FillRect(0, 0, 40, 20)
				flatten(c)
				c.ClearRect(0, 0, 40, 30)
			}), canvaspng.Options{Background: "transparent"})
			if err != nil {
				t.Errorf("%s, turned by %v, %v long: %v", name, turn, long, err)
			} else if got := paint(img); got != 40*20 {
				t.Errorf("%s, turned by %v, %v long: ClearRect leaves %v pixels of 800", name, turn, long, got)
			}
		}
	}
}

func TestFlatnessEndsWithItsTransform(t *testing.T) {
	square := func(before func(*canvas.Context)) float64 {
		img, err := canvaspng.Render(small(func(c *canvas.Context) {
			before(c)
			c.FillRect(5, 5, 10, 10)
		}), canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Fatal(err)
		}
		return paint(img)
	}
	want := square(func(*canvas.Context) {})
	for name, before := range map[string]func(*canvas.Context){
		"Restore":        func(c *canvas.Context) { c.Save(); c.Scale(1, 0); c.Restore() },
		"ResetTransform": func(c *canvas.Context) { c.Scale(1, 0); c.ResetTransform() },
	} {
		if got := square(before); got != want || want == 0 {
			t.Errorf("after %s a square leaves %v pixels of paint, want %v", name, got, want)
		}
	}
}

// The determinant of these overflows or underflows before the matrix does.
func TestUndoneStretchesDraw(t *testing.T) {
	const far = 0x1p100
	for name, by := range map[string][2]float64{
		"larger": {far, far}, "smaller": {1 / far, 1 / far}, "wider": {far, 1 / far},
	} {
		img, err := canvaspng.Render(small(func(c *canvas.Context) {
			c.Rotate(math.Pi / 6)
			for range 6 {
				c.Scale(by[0], by[1])
			}
			for range 6 {
				c.Scale(1/by[0], 1/by[1])
			}
			c.Rotate(-math.Pi / 6)
			c.FillRect(5, 5, 10, 10)
		}), canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if got := paint(img); math.Abs(got-100) > 0.5 {
			t.Errorf("%s and back: a square leaves %v pixels of paint, want 100", name, got)
		}
	}
}

func TestHugeStretchesAreBlank(t *testing.T) {
	for name, draw := range map[string]func(*canvas.Context){
		"FillRect":  func(c *canvas.Context) { c.FillRect(0, 0, 1, 1) },
		"Stroke":    func(c *canvas.Context) { c.LineTo(0, 0); c.LineTo(1, 1); c.Stroke() },
		"ClearRect": func(c *canvas.Context) { c.ClearRect(0, 0, 1, 1) },
	} {
		img, err := canvaspng.Render(small(func(c *canvas.Context) {
			c.FillRect(5, 5, 10, 10)
			for range 6 {
				c.Scale(1e30, 1e30)
			}
			draw(c)
		}), canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if got := paint(img); got != 100 {
			t.Errorf("%s leaves %v pixels of paint, want 100", name, got)
		}
	}
}

func TestNearlyFlatDrawingsAreDrawn(t *testing.T) {
	stroke := func(high float64) float64 {
		img, err := canvaspng.Render(small(func(c *canvas.Context) {
			c.MoveTo(5, 5)
			c.LineTo(30, 15)
			c.Rotate(2)
			c.Scale(3, high)
			c.Rotate(1)
			c.Stroke()
		}), canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Fatal(err)
		}
		return paint(img)
	}
	if got, want := stroke(1e-12), stroke(1e-6); want < 20 || math.Abs(got-want) > 1 {
		t.Errorf("a pen flat to 1e-12 leaves %v pixels of paint, and to 1e-6 %v", got, want)
	}
}

func TestLongTextFinishes(t *testing.T) {
	long, tooLong := strings.Repeat("Hamburgefonts ", 10_000/14), strings.Repeat("W", 10_001)
	for name, draw := range map[string]func(c *canvas.Context, text string){
		"FillText":       func(c *canvas.Context, text string) { c.FillText(text, 0, 50) },
		"StrokeText":     func(c *canvas.Context, text string) { c.StrokeText(text, 0, 50) },
		"FillTextWithin": func(c *canvas.Context, text string) { c.FillTextWithin(text, 0, 50, 800) },
		"Label":          func(c *canvas.Context, text string) { c.Label(text, 0, 50, canvas.AlignLeft, canvas.MiddleBaseline) },
	} {
		drawing := func(text string) canvas.Config {
			return canvas.Config{Width: 800, Height: 400, Label: name, Draw: func(c *canvas.Context) { draw(c, text) }}
		}
		most := uint64(30 << 20)
		if name == "FillTextWithin" {
			most = 100 << 20
		}
		if got, err := allocated(drawing(long), everythingItNeeds); err != nil || got > most {
			t.Errorf("%s of %d characters takes %d MB: %v", name, len(long), got>>20, err)
		}
		if _, err := canvaspng.Render(drawing(tooLong), everythingItNeeds); err == nil || !strings.Contains(err.Error(), "10001 characters") || len(err.Error()) > 200 {
			t.Errorf("%s of %d characters: %.300v", name, len(tooLong), err)
		}
	}
}

// Letters outside the picture are left out, but not what of them reaches in.
func TestTextOutsideThePicture(t *testing.T) {
	for name, draw := range map[string]func(*canvas.Context){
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
		"square ends": func(c *canvas.Context) {
			c.SetLineWidth(24)
			c.SetMiterLimit(1)
			c.SetLineCap(canvas.SquareCap)
			c.SetLineDash(1, 40)
			c.StrokeText("X  W  O  X  A", 0, 40)
		},
	} {
		render := func(width int, left float64) *image.RGBA {
			img, err := canvaspng.Render(canvas.Config{Width: width, Height: 60, Label: name, Draw: func(c *canvas.Context) {
				c.Translate(-left, 0)
				c.SetFont(canvas.Font{Size: 30})
				draw(c)
			}}, everythingItNeeds)
			if err != nil {
				t.Fatal(err)
			}
			return img
		}
		whole := render(300, 0)
		for left := 0; left <= 250; left += 2 {
			part := render(50, float64(left))
			for y := range 60 {
				if want, got := whole.Pix[whole.PixOffset(left, y):whole.PixOffset(left+50, y)], part.Pix[part.PixOffset(0, y):part.PixOffset(50, y)]; !bytes.Equal(want, got) {
					t.Fatalf("%s: row %d of the picture is not as in a wider one that starts %d to the left", name, y, left)
				}
			}
		}
	}
}

// What a stroke holds is in step with what of it is in the picture.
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
		"a noisy line": {func(c *canvas.Context) {
			c.BeginPath()
			c.Polyline(noise(10_000))
			c.Stroke()
		}, 30 << 20},
		"dashes out of sight": {func(c *canvas.Context) {
			c.SetLineDash(1, 2, 3)
			c.SetLineCap(canvas.RoundCap)
			c.Scale(1, 1e6)
			c.BeginPath()
			c.MoveTo(0, 0)
			c.LineTo(1e5, 1)
			c.Stroke()
		}, 60 << 20},
		"dashes on each other": {func(c *canvas.Context) {
			c.SetLineDash(0.01, 0.01)
			c.SetLineCap(canvas.RoundCap)
			c.SetLineWidth(100)
			c.BeginPath()
			c.MoveTo(0, 150)
			c.LineTo(800, 150)
			c.Stroke()
		}, 100 << 20},
		"short lines of a thick pen": {func(c *canvas.Context) {
			c.SetLineDash(0.5, 0.5)
			c.SetLineWidth(280)
			for i := range 40_000 {
				c.MoveTo(float64(i%793), 150)
				c.LineTo(float64(i%793+7), 150)
			}
			c.Stroke()
		}, 100 << 20},
	} {
		cfg := canvas.Config{Width: 800, Height: 300, Label: name, Draw: tc.draw}
		if got, err := allocated(cfg, canvaspng.Options{}); err != nil || got > tc.most {
			t.Errorf("%s takes %d MB, want at most %d: %v", name, got>>20, tc.most>>20, err)
		}
	}
	dots := canvas.Config{Width: 800, Height: 300, Label: "x", Draw: func(c *canvas.Context) {
		c.SetLineJoin(canvas.RoundJoin)
		c.SetLineWidth(100)
		c.BeginPath()
		c.Polyline(noise(200_000))
		c.Stroke()
	}}
	if got, err := allocated(dots, canvaspng.Options{}); err == nil || !strings.Contains(err.Error(), "canvaspng: Stroke") || got > 300<<20 {
		t.Errorf("200,000 wide dots take %d MB: %v, want an error", got>>20, err)
	}
}

func TestLinesHaveTheirCorners(t *testing.T) {
	corner := func(dash ...float64) func(*canvas.Context) {
		return func(c *canvas.Context) {
			c.SetLineWidth(4)
			c.SetLineDash(dash...)
			c.BeginPath()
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
		"a point given twice":      {corner(), 21, 2, 255},
		"a dash around the corner": {corner(30), 21, 2, 255},
		"a gap around the corner":  {corner(10, 100), 21, 2, 0},
		"a gap down to the end":    {corner(10, 100), 20, 15, 0},
		"a gap in a line of a million dashes": {func(c *canvas.Context) {
			c.SetLineWidth(4)
			c.SetLineDash(10, 10)
			c.MoveTo(-1e7, 10)
			c.LineTo(1e7, 10)
			c.Stroke()
		}, 15, 10, 0},
		"a gap over the whole line": {func(c *canvas.Context) {
			c.SetLineDashOffset(20)
			corner(10, 100)(c)
		}, 10, 4, 0},
	} {
		if got := at(t, small(tc.draw), canvaspng.Options{Background: "transparent"}, tc.x, tc.y).A; got != tc.ink {
			t.Errorf("%s: the pixel at (%d, %d) has %d ink, want %d", name, tc.x, tc.y, got, tc.ink)
		}
	}
}

// Every line changes places with every other between two rows.
func TestLinesThroughOnePoint(t *testing.T) {
	img, err := canvaspng.Render(canvas.Config{Width: 400, Height: 100, Label: "x", Draw: func(c *canvas.Context) {
		c.BeginPath()
		for i := range 1000 {
			x := float64(i) * 0.4
			c.MoveTo(x, 0)
			c.LineTo(400-x, 100)
		}
		c.SetLineWidth(0.1)
		c.Stroke()
	}}, canvaspng.Options{Background: "transparent"})
	if err != nil {
		t.Fatal(err)
	}
	for y := range 50 {
		for x := range 400 {
			a, b := img.RGBAAt(x, y).A, img.RGBAAt(399-x, 99-y).A
			if d := int(a) - int(b); d > 24 || d < -24 {
				t.Fatalf("the pixel at (%d, %d) has %d ink and the one across the middle %d", x, y, a, b)
			}
		}
	}
}

// A closed curve comes back a rounding step from its start, which is no corner.
func TestClosedCurvesHaveNoSpikes(t *testing.T) {
	for i := range 60 {
		start := float64(i) * 0.21
		img, err := canvaspng.Render(canvas.Config{Width: 200, Height: 200, Label: "x", Draw: func(c *canvas.Context) {
			c.SetLineWidth(12)
			c.BeginPath()
			c.Arc(90.5, 100, 50, start, start+2*math.Pi, canvas.Clockwise)
			c.ClosePath()
			c.Stroke()
		}}, canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Fatal(err)
		}
		if got, most := ink(img), image.Rect(34, 43, 147, 157); !got.In(most) {
			t.Errorf("a ring from %v has ink in %v, outside %v", start, got, most)
		}
	}
}

// A shape with no size leaves the picture alone, as in Chrome, when what is
// drawn replaces the rest.
func TestNothingIsCopied(t *testing.T) {
	for name, nothing := range map[string]func(*canvas.Context){
		"circles":     func(c *canvas.Context) { c.FillCircles([]float64{5}, []float64{5}, 0) },
		"a rectangle": func(c *canvas.Context) { c.FillRect(5, 5, 0, 0) },
	} {
		got := at(t, small(func(c *canvas.Context) {
			c.SetFillStyle(canvas.RGB(255, 0, 0))
			c.FillRect(0, 0, 100, 100)
			c.SetGlobalComposite(canvas.Copy)
			nothing(c)
		}), canvaspng.Options{Background: "transparent"}, 1, 1)
		if want := (color.NRGBA{R: 255, A: 255}); got != want {
			t.Errorf("after %s of no size the picture is %v, want %v", name, got, want)
		}
	}
}

func TestSmallGradientsAreScaledUp(t *testing.T) {
	for name, gradient := range map[string]func(unit float64) *canvas.Gradient{
		"a point to a circle": func(unit float64) *canvas.Gradient {
			return canvas.RadialGradient(5*unit, 5*unit, 0, 5*unit, 5*unit, 5*unit, canvas.Stop{At: 0, Color: canvas.RGB(255, 0, 0)}, canvas.Stop{At: 1, Color: canvas.RGB(0, 0, 255)})
		},
		"circles that touch": func(unit float64) *canvas.Gradient {
			return canvas.RadialGradient(2*unit, 5*unit, 2*unit, 5*unit, 5*unit, 5*unit, canvas.Stop{At: 0, Color: canvas.RGB(255, 0, 0)}, canvas.Stop{At: 1, Color: canvas.RGB(0, 0, 255)})
		},
	} {
		drawn := func(unit float64) color.NRGBA {
			return at(t, small(func(c *canvas.Context) {
				c.Scale(1/unit, 1/unit)
				c.SetFillStyle(gradient(unit))
				c.FillRect(0, 0, 10*unit, 10*unit)
			}), canvaspng.Options{Background: "transparent"}, 7, 5)
		}
		if got, want := drawn(1.0/(1<<20)), drawn(1); got != want || want.A == 0 {
			t.Errorf("%s: a gradient drawn small and scaled up is %v, want %v", name, got, want)
		}
	}
}

func TestShrunkImagesAreAveraged(t *testing.T) {
	stripes := image.NewGray(image.Rect(0, 0, 400, 100))
	for i := range stripes.Pix {
		stripes.Pix[i] = uint8(i % 4 / 3 * 255)
	}
	got := at(t, small(func(c *canvas.Context) { c.DrawImage("/stripes.png", 0, 0, 40, 10) }),
		canvaspng.Options{Image: func(string) (image.Image, error) { return stripes, nil }}, 20, 5)
	if got.R < 56 || got.R > 72 {
		t.Errorf("one white stripe in four shrinks to %v, want a dark gray of 64", got)
	}
}

func TestTextWithNoRoom(t *testing.T) {
	for _, room := range []float64{0, -5} {
		img, err := canvaspng.Render(small(func(c *canvas.Context) { c.FillTextWithin("wide", 5, 15, room) }), canvaspng.Options{Background: "transparent", Fonts: []canvaspng.Font{{Data: goregular.TTF}}})
		if err != nil {
			t.Fatal(err)
		}
		for i := 3; i < len(img.Pix); i += 4 {
			if img.Pix[i] != 0 {
				t.Errorf("text with %v pixels of room shows", room)
				break
			}
		}
	}
}

func TestHugeScalesFinish(t *testing.T) {
	for name, draw := range map[string]func(*canvas.Context){
		"past every number": func(c *canvas.Context) {
			for range 12 {
				c.Scale(1e30, 1e30)
			}
			c.FillCircles([]float64{1}, []float64{1}, 0)
			c.StrokeRect(0, 0, 5, 5)
		},
		"dashes to far outside the picture": func(c *canvas.Context) {
			c.SetLineDash(5, 5)
			for _, far := range []float64{1e12, 1e30} {
				for _, y := range []float64{-100, 5} {
					c.MoveTo(-far, y)
					c.LineTo(far, y)
				}
			}
			c.Stroke()
		},
		// Seen from the pen the line is about as long as a number can be.
		"dashes on a squeezed line": func(c *canvas.Context) {
			c.SetLineDash(5, 5)
			c.MoveTo(0, 0)
			c.LineTo(10, 0)
			c.LineTo(20, 10)
			c.Scale(5/math.MaxFloat64, 1)
			c.Stroke()
		},
		"dashes thinner than a pixel and as tall as the picture": func(c *canvas.Context) {
			c.SetLineWidth(300)
			c.SetLineDash(90, 90)
			c.Scale(1e-5, 1)
			c.MoveTo(0, 150)
			c.LineTo(1.2e8, 150)
			c.Stroke()
		},
		"a line that hardly turns at its 450,000 points": func(c *canvas.Context) {
			const n = 450_000
			for i := range n {
				c.LineTo(float64(i)*800/n, 150+float64(i%2)*1e-5)
			}
			c.Stroke()
		},
	} {
		cfg := canvas.Config{Width: 800, Height: 300, Label: name, Draw: draw}
		done := make(chan error, 1)
		go func() {
			_, err := canvaspng.Render(cfg, canvaspng.Options{})
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: not drawn in 20 seconds", name)
		}
	}
}

// A pixel over many thin dashes is as clear as their gaps are wide, however
// thin and tall they are.
func TestThinDashesKeepTheirShade(t *testing.T) {
	for name, tc := range map[string]struct {
		width, dash, gap float64
		want             int
	}{
		"few enough to draw":   {90, 0.05, 0.05, 127},
		"too many to draw all": {300, 0.01, 0.01, 127},
		"with wider gaps":      {300, 0.004, 0.012, 64},
		"past a million":       {300, 0.0001, 0.0001, 127},
	} {
		img, err := canvaspng.Render(canvas.Config{Width: 800, Height: 300, Label: name, Draw: func(c *canvas.Context) {
			c.SetLineWidth(tc.width)
			c.SetLineDash(tc.dash, tc.gap)
			c.SetLineDashOffset(1e4 + tc.dash/2)
			c.MoveTo(0, 150)
			c.LineTo(400, 150)
			c.MoveTo(400, 150)
			c.LineTo(800, 150)
			c.Stroke()
		}}, canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Fatal(err)
		}
		for x := 5; x < 800; x += 79 {
			if got := int(img.RGBAAt(x, 150).A); max(got-tc.want, tc.want-got) > 8 {
				t.Errorf("%s: the line is %d at %d, want %d", name, got, x, tc.want)
			}
		}
	}
}

func TestDashesThatCanBeSeenKeepTheirLength(t *testing.T) {
	img, err := canvaspng.Render(canvas.Config{Width: 1200, Height: 2000, Label: "x", Draw: func(c *canvas.Context) {
		c.SetLineDash(2, 2)
		c.MoveTo(0, 0.5)
		for i := range 1000 {
			x, y := float64((i+1)%2*1200), float64(2*i)+0.5
			c.LineTo(x, y)
			c.LineTo(x, y+2)
		}
		c.Stroke()
	}}, canvaspng.Options{Background: "transparent"})
	if err != nil {
		t.Fatal(err)
	}
	for x := range 1199 {
		if got, want := img.RGBAAt(x, 1000).A, uint8((x/2+1)%2*255); got != want {
			t.Fatalf("the line is %d at %d, want %d", got, x, want)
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
		"no caps":            {0.5, canvas.ButtCap, []float64{0.1, 0.2, 0.3, 0.1}, 0.5 * 0.4 / 0.7},
		"square caps":        {0.25, canvas.SquareCap, []float64{0.05, 0.4}, 0.25 * 0.3 / 0.45},
		"dots":               {0.5, canvas.RoundCap, []float64{0.05, 0.8}, (0.5*0.05 + math.Pi/16) / 0.85},
		"dots on each other": {0.5, canvas.RoundCap, []float64{0, 0.4}, 0.4398},
		"two kinds of dots":  {0.5, canvas.RoundCap, []float64{0.1, 0.3, 0, 0.45}, 0.4464},
		"millions of dashes": {0.5, canvas.ButtCap, []float64{0.0005, 0.0005}, 0.25},
		"gaps too small":     {1.5, canvas.RoundCap, []float64{0, 0.4}, 1.5},
		"gaps nearly full":   {0.625, canvas.RoundCap, []float64{0, 0.3125}, 0.5979},
	} {
		img, err := canvaspng.Render(canvas.Config{Width: 800, Height: 4 * lines, Label: name, Draw: func(c *canvas.Context) {
			c.SetLineWidth(tc.width)
			c.SetLineCap(tc.cap)
			c.SetLineDash(tc.dash...)
			for i := range lines {
				c.MoveTo(0, float64(4*i)+2.5)
				c.LineTo(800, float64(4*i)+2.5)
			}
			c.Stroke()
		}}, canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Fatal(err)
		}
		if got := paint(img) / (lines * 800); math.Abs(got-tc.want) > 0.02*tc.want {
			t.Errorf("%s: the lines are %.4f, want %.4f", name, got, tc.want)
		}
	}
}

// Drawn as they are, the caps of each of these have more corners than a line may.
func TestManyCapsAreDrawn(t *testing.T) {
	const lines, long = 340, 4000
	for name, tc := range map[string]struct {
		width float64
		cap   canvas.Cap
		dash  []float64
		each  float64
	}{
		"round":  {2, canvas.RoundCap, []float64{3, 3}, 6 + math.Pi},
		"dots":   {3, canvas.RoundCap, []float64{0, 4}, 2.25 * math.Pi},
		"square": {2, canvas.SquareCap, []float64{1, 3}, 6},
	} {
		img, err := canvaspng.Render(canvas.Config{Width: long, Height: 4 * lines, Label: name, Draw: func(c *canvas.Context) {
			c.SetLineWidth(tc.width)
			c.SetLineCap(tc.cap)
			c.SetLineDash(tc.dash...)
			for i := range lines {
				c.MoveTo(0, float64(4*i+2))
				c.LineTo(long, float64(4*i+2))
			}
			c.Stroke()
		}}, canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Error(err)
			continue
		}
		want := lines * long / (tc.dash[0] + tc.dash[1]) * tc.each
		if got := paint(img); math.Abs(got-want) > 0.02*want {
			t.Errorf("%s: %.0f pixels are painted, want %.0f", name, got, want)
		}
	}
}

// paint is how many pixels' worth of paint a picture has.
func paint(img *image.RGBA) float64 {
	sum := 0
	for i := 3; i < len(img.Pix); i += 4 {
		sum += int(img.Pix[i])
	}
	return float64(sum) / 255
}

func TestShortLinesKeepTheirShade(t *testing.T) {
	line := func(long float64) func(c *canvas.Context, x, y float64) {
		return func(c *canvas.Context, x, y float64) {
			c.MoveTo(x+2, y+3)
			c.LineTo(x+2+long, y+3)
		}
	}
	two := func(c *canvas.Context, x, y float64) {
		line(30)(c, x, y)
		line(2.9)(c, x, y+4)
	}
	triangle := func(c *canvas.Context, x, y float64) {
		c.MoveTo(x+2, y+2)
		c.LineTo(x+8, y+2)
		c.LineTo(x+2, y+6)
		c.ClosePath()
	}
	box := func(c *canvas.Context, x, y float64) { c.Rect(x+2, y+2, 6, 4) }
	for name, tc := range map[string]struct {
		shape        func(c *canvas.Context, x, y float64)
		cell         image.Point
		width        float64
		cap          canvas.Cap
		dash         []float64
		offset       float64
		many, within float64
	}{
		"dashes that fit":          {line(6), image.Pt(10, 6), 2, canvas.RoundCap, []float64{3, 3}, 0, 85_000, 0.001},
		"tiny dashes":              {line(6.5), image.Pt(10, 6), 1, canvas.ButtCap, []float64{0.1, 0.1}, 0, 130_000, 0.01},
		"part of a long pattern":   {line(6.5), image.Pt(10, 6), 1, canvas.ButtCap, slices.Repeat([]float64{0.1}, 80), 0, 130_000, 0.01},
		"a dot at both ends":       {line(60.06), image.Pt(64, 6), 1, canvas.SquareCap, []float64{0, 3}, 0, 27_972, 0.01},
		"two dashes each":          {line(6), image.Pt(10, 8), 2, canvas.RoundCap, []float64{1, 4}, 0, 100_000, 0.02},
		"one dash in the second":   {two, image.Pt(34, 10), 2, canvas.RoundCap, []float64{3, 3}, 0, 40_000, 0.02},
		"a gap at the start":       {line(12), image.Pt(16, 6), 1, canvas.RoundCap, []float64{1, 3, 1, 3}, 5.5, 150_000, 0.02},
		"no room for its caps":     {line(6), image.Pt(14, 10), 4, canvas.RoundCap, []float64{1, 3}, 0, 110_000, 0.01},
		"no room in a long line":   {line(17), image.Pt(26, 10), 4, canvas.RoundCap, []float64{1, 3}, 0, 30_000, 0.01},
		"no room after a gap":      {line(17), image.Pt(26, 10), 4, canvas.RoundCap, []float64{1, 3}, 1.5, 30_000, 0.02},
		"no room after a dash":     {line(17), image.Pt(26, 10), 4, canvas.RoundCap, []float64{1, 3}, 0.5, 30_000, 0.01},
		"no room and many lines":   {line(6), image.Pt(14, 10), 4, canvas.RoundCap, []float64{1, 3}, 0.5, 60_000, 0.01},
		"caps that fill the gaps":  {line(41), image.Pt(50, 8), 2.57, canvas.SquareCap, []float64{0.43, 2.41}, 1.25, 31_000, 0.03},
		"a wide gap for two caps":  {box, image.Pt(12, 10), 2, canvas.RoundCap, []float64{0, 3.5}, 0, 80_000, 0.03},
		"a gap for two caps":       {box, image.Pt(12, 10), 2, canvas.RoundCap, []float64{0, 3.3}, 0, 80_000, 0.03},
		"a dash across the corner": {triangle, image.Pt(12, 10), 1, canvas.RoundCap, []float64{3, 2.5}, 0, 90_000, 0.03},
		"a gap at the corner":      {triangle, image.Pt(12, 10), 1, canvas.RoundCap, []float64{2, 2.5}, 3, 90_000, 0.03},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			each := paintOf(t, tc.cell, tc.shape, func(c *canvas.Context) {
				c.SetLineWidth(tc.width)
				c.SetLineCap(tc.cap)
				c.SetLineDash(tc.dash...)
				c.SetLineDashOffset(tc.offset)
			})
			got, want := each(int(tc.many)), each(400)
			t.Logf("a shape has %.3f pixels of paint, alone %.3f", got, want)
			if math.Abs(got-want) > tc.within*want {
				t.Errorf("a shape has %.3f pixels of paint, want %.3f", got, want)
			}
		})
	}
}

// Dashes that leave no gaps are drawn as a solid line, which has the fewest
// corners.
func TestManyShapesWithNoGapsAreDrawn(t *testing.T) {
	for name, tc := range map[string]struct {
		cap   canvas.Cap
		dash  []float64
		many  int
		shape func(c *canvas.Context, x, y float64)
	}{
		"boxes": {canvas.SquareCap, []float64{1, 1}, 110_000, func(c *canvas.Context, x, y float64) { c.Rect(x, y, 18, 18) }},
		"open boxes": {canvas.ButtCap, []float64{1, 0}, 130_000, func(c *canvas.Context, x, y float64) {
			c.Polyline([]float64{x, x + 18, x + 18, x, x}, []float64{y, y, y + 18, y + 18, y + 1})
		}},
	} {
		_, err := canvaspng.Render(canvas.Config{Width: 2000, Height: 2000, Label: name, Draw: func(c *canvas.Context) {
			c.SetLineWidth(2)
			c.SetLineCap(tc.cap)
			c.SetLineDash(tc.dash...)
			for i := range tc.many {
				tc.shape(c, 30+math.Mod(float64(i)*7.31, 1940), 30+math.Mod(float64(i)*3.77, 1940))
			}
			c.Stroke()
		}}, canvaspng.Options{})
		if err != nil {
			t.Error(name, err)
		}
	}
}

// The dashes of a flat drawing are of one length in its own units, and not in
// pixels.
func TestShortLinesOfAFlatDrawingKeepTheirShade(t *testing.T) {
	bent := func(c *canvas.Context, x, y float64) {
		c.MoveTo(x+2, 10*(y+2))
		c.LineTo(x+22, 10*(y+2))
		c.LineTo(x+22, 10*(y+9))
	}
	each := paintOf(t, image.Pt(25, 11), bent, func(c *canvas.Context) {
		c.SetLineDash(1, 2)
		c.Scale(1, 0.1)
	})
	if got, want := each(60_000), each(400); math.Abs(got-want) > 0.02*want {
		t.Errorf("a shape has %.3f pixels of paint, want %.3f", got, want)
	}
}

// paintOf is what one of many shapes next to each other paints, in pixels.
func paintOf(t *testing.T, cell image.Point, shape func(c *canvas.Context, x, y float64), pen func(*canvas.Context)) func(shapes int) float64 {
	return func(shapes int) float64 {
		t.Helper()
		across := 4000 / cell.X
		img, err := canvaspng.Render(canvas.Config{Width: 4000, Height: cell.Y * (shapes/across + 1), Label: "x", Draw: func(c *canvas.Context) {
			pen(c)
			for i := range shapes {
				shape(c, float64(cell.X*(i%across)), float64(cell.Y*(i/across)))
			}
			c.Stroke()
		}}, canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Fatal(err)
		}
		return paint(img) / float64(shapes)
	}
}

func TestManyDashesKeepTheEndsOfTheLine(t *testing.T) {
	for _, dash := range [][]float64{{1e-4, 1e-4}, {0.1, 1.4}} {
		img, err := canvaspng.Render(canvas.Config{Width: 1040, Height: 2400, Label: "x", Draw: func(c *canvas.Context) {
			c.SetLineWidth(16)
			c.SetLineCap(canvas.RoundCap)
			c.SetLineDash(dash...)
			for i := range 100 {
				c.MoveTo(20, float64(24*i+12))
				c.LineTo(1020, float64(24*i+12))
			}
			c.Stroke()
		}}, canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Fatal(err)
		}
		if left, right := img.RGBAAt(14, 12).A, img.RGBAAt(1025, 12).A; left != 255 || right != 255 {
			t.Errorf("with dashes of %v the ends are %d and %d", dash, left, right)
		}
	}
}

func TestManyCapsOfALineWithTurns(t *testing.T) {
	_, err := canvaspng.Render(canvas.Config{Width: 1200, Height: 6200, Label: "x", Draw: func(c *canvas.Context) {
		c.SetLineWidth(2)
		c.SetLineCap(canvas.RoundCap)
		c.SetLineJoin(canvas.RoundJoin)
		c.SetLineDash(9, 1)
		for i := range 123_000 {
			c.LineTo(float64(6*min(i%400, 399-i%400)), float64(i/200*10+i%2*8))
		}
		c.Stroke()
	}}, canvaspng.Options{Background: "transparent"})
	if err != nil {
		t.Error(err)
	}
}

// longestRun is the most columns next to each other with paint in the area.
func longestRun(img *image.RGBA, area image.Rectangle) int {
	run, most := 0, 0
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

// drawFlat goes down and up in eight places. It is a hundredth as high, so its
// dashes are too short to see on the way down and not on the way across.
func drawFlat(c *canvas.Context) {
	c.Scale(1, 0.01)
	c.SetLineWidth(50)
	c.SetLineDash(2, 2)
	for i := range 8 {
		for j := range 40 {
			c.LineTo(float64(100*i+50), float64((i+j)%2*80_000+10_000))
		}
	}
	c.Stroke()
}

func TestDashesOfAFlatDrawing(t *testing.T) {
	for end, want := range map[canvas.Cap][2]int{canvas.ButtCap: {1, 3}, canvas.SquareCap: {40, 40}} {
		img, err := canvaspng.Render(canvas.Config{Width: 800, Height: 1000, Label: "x", Draw: func(c *canvas.Context) {
			c.SetLineCap(end)
			drawFlat(c)
		}}, canvaspng.Options{Background: "transparent"})
		if err != nil {
			t.Fatal(err)
		}
		for i := range 7 {
			across := image.Rect(100*i+80, 99, 100*i+120, 101).Add(image.Pt(0, (i+1)%2*800))
			if most := longestRun(img, across); most < want[0] || most > want[1] {
				t.Errorf("with %s caps the longest dash across is %d, want %d", end, most, want)
			}
		}
	}
}

// The browser starts at the top left of the rectangle and goes right, also when
// its size is negative.
func TestStrokeRectStartsAtItsTopLeft(t *testing.T) {
	img, err := canvaspng.Render(small(func(c *canvas.Context) {
		c.SetLineDash(5, 100)
		c.StrokeRect(30, 15, -20, -10)
	}), canvaspng.Options{Background: "transparent"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ink(img), image.Rect(10, 4, 15, 6); got != want {
		t.Errorf("the dash is at %v, want %v", got, want)
	}
}

// firstApart is the first place where two pictures differ by more than rounding.
func firstApart(got, want []byte) int {
	for i, v := range want {
		if max(v, got[i])-min(v, got[i]) > 1 {
			return i
		}
	}
	return -1
}

// Of an image over the limit for a picture only what can be seen is resized,
// and it is where the same part of the image goes when that is drawn alone.
func TestLargeImagesAreCropped(t *testing.T) {
	const side = 16_000
	opts := canvaspng.Options{Background: "transparent", Image: func(string) (image.Image, error) { return checks(side), nil }}
	for name, turn := range map[string]func(*canvas.Context){
		"level":  func(c *canvas.Context) {},
		"turned": func(c *canvas.Context) { c.Rotate(0.3); c.Scale(1.5, 0.7) },
		"near":   func(c *canvas.Context) { c.Scale(3, 3); c.Translate(-1, -1) },
		"in a shadow": func(c *canvas.Context) {
			c.SetShadow(canvas.Shadow{Color: canvas.Text, X: 30, Y: 10, Blur: 3})
			c.SetGlobalComposite(canvas.DestinationOver)
		},
	} {
		t.Run(name, func(t *testing.T) {
			drawn := func(draw func(*canvas.Context)) *image.RGBA {
				got, err := canvaspng.Render(small(func(c *canvas.Context) { turn(c); draw(c) }), opts)
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			whole := drawn(func(c *canvas.Context) {
				c.DrawImageRect("/a.png", canvas.Rect{X: 600, Y: 1200, W: 15_000, H: 14_000}, canvas.Rect{X: -8495, Y: -7895, W: 15_000, H: 14_000})
			})
			if runtime.ReadMemStats(&after); after.TotalAlloc-before.TotalAlloc > 10<<20 {
				t.Errorf("a picture of 40 by 20 pixels takes %d MB", (after.TotalAlloc-before.TotalAlloc)>>20)
			}
			part := drawn(func(c *canvas.Context) {
				c.DrawImageRect("/a.png", canvas.Rect{X: 8900, Y: 8900, W: 400, H: 400}, canvas.Rect{X: -195, Y: -195, W: 400, H: 400})
			})
			if at := firstApart(whole.Pix, part.Pix); at >= 0 {
				t.Fatalf("byte %d is %d, want %d", at, whole.Pix[at], part.Pix[at])
			}
		})
	}
	reads := 0
	_, err := canvaspng.Render(small(func(c *canvas.Context) { c.DrawImage("/a.png", -2000, -2000, side/4, side/4) }), canvaspng.Options{Image: func(string) (image.Image, error) {
		return counted{checks(side), &reads}, nil
	}})
	if err != nil || reads < 40*20*16 || reads > 100_000 {
		t.Errorf("40 by 20 pixels of a quarter of the size take %d reads: %v", reads, err)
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
		if at := firstApart(got.Pix, want.Pix); at >= 0 {
			t.Fatalf("%v to %v: byte %d is %d, want %d", part, got.Rect.Max, at, got.Pix[at], want.Pix[at])
		}
	}
}

func TestWhiteStaysWhite(t *testing.T) {
	white := image.NewGray(image.Rect(0, 0, 40, 4096))
	for i := range white.Pix {
		white.Pix[i] = 255
	}
	for i, v := range canvaspng.Resize(white, white.Rect, image.Pt(40, 4)).Pix {
		if v != 255 {
			t.Fatalf("byte %d is %d", i, v)
		}
	}
}

func TestLongImagesAreReadByTheRow(t *testing.T) {
	tall := image.NewGray(image.Rect(0, 0, 64, 60_000))
	for i := range tall.Pix {
		tall.Pix[i] = uint8(i / 64 * 256 / 60_000)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := canvaspng.Render(small(func(c *canvas.Context) { c.DrawImage("/a.png", 0, 0, 40, 20) }), canvaspng.Options{Image: func(string) (image.Image, error) { return tall, nil }})
	if err != nil {
		t.Fatal(err)
	}
	// The race detector empties the pool that the buffers come from.
	if runtime.ReadMemStats(&after); after.TotalAlloc-before.TotalAlloc > 50<<20 {
		t.Errorf("an image of 60,000 rows takes %d MB", (after.TotalAlloc-before.TotalAlloc)>>20)
	}
	for y := range 20 {
		if v := int(got.RGBAAt(20, y).G); v < y*255/20 || v > (y+1)*255/20 {
			t.Errorf("row %d is %d", y, v)
		}
	}
}

func TestResizedImagesHaveALimit(t *testing.T) {
	const turn = math.Sqrt2 / 2
	for _, tc := range []struct{ w, h, by, wantW, wantH int }{
		{5793, 5793, 1, 5793, 5793},
		{16_384, 16_384, 1, 8192, 8192},
		{65_535, 4096, 1, 32_767, 2048},
		{60_000, 4000, 4, 15_000, 1000},
	} {
		by := turn * float64(tc.by)
		if w, h := canvaspng.Fit(tc.w, tc.h, by, -by, by, by); w != tc.wantW || h != tc.wantH {
			t.Errorf("%d×%d, turned and %d times as small, is %d×%d, want %d×%d", tc.w, tc.h, tc.by, w, h, tc.wantW, tc.wantH)
		}
	}
}

// checks is a picture of white squares of 3 pixels, with nothing between them.
type checks int

func (c checks) ColorModel() color.Model { return color.AlphaModel }
func (c checks) Bounds() image.Rectangle { return image.Rect(0, 0, int(c), int(c)) }
func (c checks) At(x, y int) color.Color { return color.Alpha{A: uint8((x/3 + y/3) % 2 * 255)} }

// counted is an image that counts how often a pixel of it is read.
type counted struct {
	image.Image
	reads *int
}

func (c counted) At(x, y int) color.Color {
	*c.reads++
	return c.Image.At(x, y)
}

func TestImagesAreResizedOnce(t *testing.T) {
	const side = 300
	reads := 0
	opts := canvaspng.Options{Image: func(string) (image.Image, error) {
		return counted{image.NewGray(image.Rect(0, 0, side, side)), &reads}, nil
	}}
	stamp := func(times int, x float64) canvas.Config {
		return small(func(c *canvas.Context) {
			for i := range times {
				c.DrawImage("/a.png", x+float64(i%5), 2, 15, 15+float64(i%2))
			}
		})
	}
	readsOf := func(cfg canvas.Config) int {
		reads = 0
		if _, err := canvaspng.Render(cfg, opts); err != nil {
			t.Fatal(err)
		}
		return reads
	}
	// The left edge cuts each of these at another place.
	twice := readsOf(stamp(2, -9))
	if many := readsOf(stamp(50, -9)); twice < 2*side*side || many != twice {
		t.Errorf("drawn at two sizes an image of %d pixels is read %d times, drawn 25 times at each %d", side*side, twice, many)
	}
	if away := readsOf(stamp(1, 500)); away != 0 {
		t.Errorf("an image outside the picture is read %d times", away)
	}
}

func TestKeptImagesHaveALimit(t *testing.T) {
	img := image.NewAlpha(image.Rect(0, 0, 4096, 2049))
	if one, two := canvaspng.Kept(img, image.Pt(4096, 2048)), canvaspng.Kept(img, image.Pt(4096, 2048), image.Pt(4096, 2049)); one != 4096*2048 || two != 4096*2049 {
		t.Errorf("%d pixels are kept, and %d after another image", one, two)
	}
}

func TestImagesMayStartAnywhere(t *testing.T) {
	whole := image.NewGray(image.Rect(0, 0, 60, 60))
	for i := range whole.Pix {
		whole.Pix[i] = uint8(i % 251)
	}
	drawn := func(img image.Image, from canvas.Rect) []byte {
		got, err := canvaspng.Render(small(func(c *canvas.Context) {
			c.DrawImageRect("/a.png", from, canvas.Rect{W: 40, H: 20})
		}), canvaspng.Options{Image: func(string) (image.Image, error) { return img, nil }})
		if err != nil {
			t.Fatal(err)
		}
		return got.Pix
	}
	part := whole.SubImage(image.Rect(10, 20, 50, 50))
	if !bytes.Equal(drawn(part, canvas.Rect{X: 5, Y: 3, W: 20, H: 10}), drawn(whole, canvas.Rect{X: 15, Y: 23, W: 20, H: 10})) {
		t.Error("a part of an image is not drawn from its own corner")
	}
}

func TestHugeBlurFinishes(t *testing.T) {
	got := at(t, small(func(c *canvas.Context) {
		c.SetShadow(canvas.Shadow{Color: canvas.RGB(0, 0, 0), Blur: 1e30})
		c.FillRect(0, 0, 10, 10)
	}), canvaspng.Options{Scale: 10}, 390, 190)
	if got.R < 230 {
		t.Errorf("a shadow blurred away leaves %v", got)
	}
}
