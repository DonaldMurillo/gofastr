package canvaspng_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/canvaspng"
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
		"color-mix(in srgb, #ff0000, transparent)": {255, 0, 0, 128},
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
		"image that is nothing": {picture, canvaspng.Options{Image: func(string) (image.Image, error) { return nil, nil }}, "/a.png"},
		"color space":           {fill(canvas.Color("color-mix(in lch, lab(50 0 0), red)")), canvaspng.Options{}, "lab(50 0 0)"},
		"token it lacks":        {fill(canvas.Color("var(--nope)")), canvaspng.Options{}, "--nope"},
		"gradient color":        {fill(canvas.LinearGradient(0, 0, 1, 1, canvas.Stop{Color: "var(--nope)"})), canvaspng.Options{}, "--nope"},
		"background":            {text("a"), canvaspng.Options{Background: "var(--nope)"}, "--nope"},
		"too many pixels":       {text("a"), canvaspng.Options{Scale: 200}, "limit"},
		"scale below nothing":   {text("a"), canvaspng.Options{Scale: -1}, "Scale"},
		"scale not a number":    {text("a"), canvaspng.Options{Scale: math.NaN()}, "Scale"},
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

func TestOddDrawingsFinish(t *testing.T) {
	methods := reflect.TypeFor[*canvas.Context]().NumMethod()
	numbers := []float64{0, 1, -1, 7.5, 30, 1e-9, 1e30, -1e30, math.Pi}
	for seed := range uint64(150) {
		rng := rand.New(rand.NewPCG(seed, 1))
		_, err := canvaspng.Render(small(func(c *canvas.Context) {
			for range 40 {
				callAny(c, rng.IntN(methods), rng.IntN, numbers)
			}
		}), everythingItNeeds)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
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
