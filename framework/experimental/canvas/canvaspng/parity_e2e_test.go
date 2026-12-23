package canvaspng_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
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
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/goregular"
)

const goFont canvas.Family = "Go"

var goFonts = []canvaspng.Font{
	{Family: goFont, Data: goregular.TTF},
	{Family: goFont, Weight: 700, Data: gobold.TTF},
	{Family: goFont, Italic: true, Data: goitalic.TTF},
}

// ramp is a picture whose every pixel is different.
func ramp() image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := range 48 {
		for x := range 64 {
			img.Set(x, y, color.NRGBA{R: uint8(x * 4), G: uint8(y * 5), B: 90, A: 255})
		}
	}
	return img
}

var (
	red   = canvas.RGB(220, 40, 40)
	blue  = canvas.RGB(30, 80, 220)
	green = canvas.RGB(20, 160, 90)
)

const sceneW, sceneH = 600, 400

func star(c *canvas.Context, x, y, r float64) {
	c.BeginPath()
	for i := range 5 {
		sin, cos := math.Sincos(float64(i)*4*math.Pi/5 - math.Pi/2)
		c.LineTo(x+r*cos, y+r*sin)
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
	for i, join := range []canvas.Join{canvas.MiterJoin, canvas.RoundJoin, canvas.BevelJoin} {
		c.SetLineJoin(join)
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

var composites = []canvas.Composite{
	canvas.SourceOver, canvas.SourceIn, canvas.SourceOut, canvas.SourceAtop, canvas.DestinationOver, canvas.DestinationIn,
	canvas.DestinationOut, canvas.DestinationAtop, canvas.Lighter, canvas.Copy, canvas.Xor, canvas.Multiply, canvas.Screen,
	canvas.Overlay, canvas.Darken, canvas.Lighten, canvas.ColorDodge, canvas.ColorBurn, canvas.HardLight, canvas.SoftLight,
	canvas.Difference, canvas.Exclusion, canvas.Hue, canvas.Saturation, canvas.ColorBlend, canvas.Luminosity,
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

type screen struct {
	component.ContextOnly
	draw func(*canvas.Context)
}

func scene(draw func(*canvas.Context)) canvas.Config {
	return canvas.Config{Width: sceneW, Height: sceneH, Label: "Scene", Draw: draw}
}

func (s screen) RenderCtx(context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{}, ui.PageHeader(ui.PageHeaderConfig{Title: "Scene"}), canvas.Render(scene(s.draw)))
}

var scenes = map[string]func(*canvas.Context){
	"paths": drawPaths, "paints": drawPaints, "composites": drawComposites, "text": drawText,
	"turns": drawTurns, "styles": drawStyles, "words": drawWords, "corners": drawCorners,
}

type labelPlace struct {
	align    canvas.Align
	baseline canvas.Baseline
}

var labels = map[string]labelPlace{
	"label-top-left":     {canvas.AlignLeft, canvas.TopBaseline},
	"label-middle":       {canvas.AlignCenter, canvas.MiddleBaseline},
	"label-bottom-right": {canvas.AlignRight, canvas.BottomBaseline},
}

type point struct{ X, Y float64 }

func startHost(t *testing.T) string {
	t.Helper()
	site := uiapp.NewApp("canvaspng-e2e").WithTheme(theme.Default())
	for name, draw := range scenes {
		site.RegisterScreen(uiapp.NewScreen("/"+name, &screen{draw: draw}), nil)
	}
	for name, place := range labels {
		site.RegisterScreen(uiapp.NewScreen("/"+name, &screen{draw: drawLabel(place.align, place.baseline)}), nil)
	}
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "canvaspng-e2e"}))
	serve := func(path, mime string, data []byte) {
		app.Router().Get(path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", mime)
			_, _ = w.Write(data)
		}))
	}
	var picture bytes.Buffer
	if err := png.Encode(&picture, ramp()); err != nil {
		t.Fatal(err)
	}
	serve("/ramp.png", "image/png", picture.Bytes())
	for i, f := range goFonts {
		serve(fmt.Sprintf("/font-%d.ttf", i), "font/ttf", f.Data)
	}
	app.Mount(uihost.New(site))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return srv.URL
}

// inChrome is the canvas as Chrome draws it.
func inChrome(t *testing.T, tab context.Context, url string) image.Image {
	t.Helper()
	var data string
	chromedptest.MustDo(t, tab, chromedp.Navigate(url), chromedptest.EvalInto(`(async () => {
		const faces = [new FontFace('Go', 'url(/font-0.ttf)', { weight: '400' }), new FontFace('Go', 'url(/font-1.ttf)', { weight: '700' }), new FontFace('Go', 'url(/font-2.ttf)', { style: 'italic' })];
		for (const face of await Promise.all(faces.map((f) => f.load()))) document.fonts.add(face);
		const canvas = document.querySelector('canvas');
		const frame = () => new Promise(requestAnimationFrame);
		while (!canvas.style.width || [...document.images].some((i) => !i.complete)) await frame();
		document.fonts.dispatchEvent(new Event('loadingdone'));
		await frame(); await frame();
		return canvas.toDataURL();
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

// apart is the mean difference of two pictures' channels.
func apart(t *testing.T, a, b image.Image) (mean float64) {
	t.Helper()
	if a.Bounds() != b.Bounds() {
		t.Fatalf("sizes %v and %v", a.Bounds(), b.Bounds())
	}
	pixels := float64(a.Bounds().Dx() * a.Bounds().Dy())
	for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y++ {
		for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x++ {
			var p, q [4]uint32
			p[0], p[1], p[2], p[3] = a.At(x, y).RGBA()
			q[0], q[1], q[2], q[3] = b.At(x, y).RGBA()
			for i := range p {
				mean += math.Abs(float64(p[i])-float64(q[i])) / 65535 / 4 / pixels
			}
		}
	}
	return mean
}

// worst is the tile of a picture whose colors are furthest from another's, on
// average.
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

// drawLabel writes one H, whose ink ends on the baseline and is even on both
// sides.
func drawLabel(align canvas.Align, baseline canvas.Baseline) func(*canvas.Context) {
	return func(c *canvas.Context) { c.Label("H", 300, 200, align, baseline) }
}

// ink is the smallest rectangle around what a picture on a clear background
// shows.
func ink(img *image.RGBA) image.Rectangle {
	dark := image.Rectangle{}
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
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	for name, place := range labels {
		var want point
		inChrome(t, tab, base+"/"+name)
		chromedptest.MustDo(t, tab, chromedptest.EvalInto(`(() => {
			const label = document.querySelector('.canvas-label'), foot = document.createElement('i');
			label.style.fontFamily = 'Go';
			const box = label.getBoundingClientRect();
			foot.style.display = 'inline-block';
			label.append(foot);
			const root = document.querySelector('canvas').getBoundingClientRect();
			return { x: box.x + box.width / 2 - root.x, y: foot.getBoundingClientRect().bottom - root.y };
		})()`, &want))
		const scale = 4
		img, err := canvaspng.Render(scene(drawLabel(place.align, place.baseline)), canvaspng.Options{Scale: scale, Background: "transparent", Fonts: goFonts[:1]})
		if err == nil || !strings.Contains(err.Error(), "font") {
			t.Fatalf("a label drew with no font for its family: %v", err)
		}
		img, err = canvaspng.Render(scene(drawLabel(place.align, place.baseline)), canvaspng.Options{Scale: scale, Background: "transparent", Fonts: []canvaspng.Font{{Data: goregular.TTF}}})
		if err != nil {
			t.Fatal(err)
		}
		dark := ink(img)
		got := point{float64(dark.Min.X+dark.Max.X) / 2 / scale, float64(dark.Max.Y) / scale}
		if math.Abs(got.X-want.X) > 0.75 || math.Abs(got.Y-want.Y) > 0.75 {
			t.Errorf("%s: the H stands at %v, on the page at %v", name, got, want)
		}
	}
}

// tileLimits are how far off a tile may be, 0.005 where a scene has none. A
// wrong blend changes a tile of flat color by little.
var tileLimits = map[string]float64{"text": 0.008, "composites": 0.0015}

// limits are how far off a scene may be on average, and a tile of it.
func limits(name, hinting string) (mean, tile float64) {
	if hinting == "hintslight" {
		return 0.002, 0.0125
	}
	return 0.0012, cmp.Or(tileLimits[name], 0.005)
}

func closeTo(t *testing.T, scale, mean, tile float64, want, got image.Image) {
	t.Helper()
	all := apart(t, want, got)
	at, most := worst(t, want, got, int(50*scale))
	t.Logf("%.3f%% off on average, %.2f%% in the tile at %v", all*100, most*100, at)
	if all > mean || most > tile {
		t.Errorf("%.3f%% off on average, want %.2f%%, and %.2f%% in the tile at %v, want %.2f%%", all*100, mean*100, most*100, at, tile*100)
	}
}

// withHinting is a Chrome that fits small text to the pixels as a system with
// this fontconfig hintstyle does: hintnone draws a font's outlines as they are
// in its file, and hintslight is what Ubuntu has.
func withHinting(t *testing.T, style string) chromedptest.Option {
	t.Helper()
	file := filepath.Join(t.TempDir(), "fonts.conf")
	if err := os.WriteFile(file, []byte(`<?xml version="1.0"?>
<!DOCTYPE fontconfig SYSTEM "urn:fontconfig:fonts.dtd">
<fontconfig>
	<include ignore_missing="yes">/etc/fonts/fonts.conf</include>
	<match target="pattern">
		<edit name="hinting" mode="assign"><bool>true</bool></edit>
		<edit name="hintstyle" mode="assign"><const>`+style+`</const></edit>
		<edit name="autohint" mode="assign"><bool>false</bool></edit>
		<edit name="rgba" mode="assign"><const>none</const></edit>
	</match>
</fontconfig>`), 0o600); err != nil {
		t.Fatal(err)
	}
	return chromedptest.AllocatorOptions(chromedp.Env("FONTCONFIG_FILE=" + file))
}

func TestLooksLikeChrome(t *testing.T) {
	base := startHost(t)
	for _, hinting := range []string{"hintnone", "hintslight"} {
		t.Run(hinting, func(t *testing.T) { looksLikeChrome(t, base, hinting) })
	}
}

func looksLikeChrome(t *testing.T, base, hinting string) {
	tab := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), withHinting(t, hinting))
	for name, draw := range scenes {
		for _, scale := range []float64{1, 2} {
			t.Run(fmt.Sprintf("%s at %v", name, scale), func(t *testing.T) {
				chromedptest.MustDo(t, tab, chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 900 + int64(scale), Height: 700, DeviceScaleFactor: scale}),
					chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "light"}}}))
				want := inChrome(t, tab, base+"/"+name)
				got, err := canvaspng.Render(scene(draw), canvaspng.Options{
					Scale: scale, Background: "transparent", Fonts: goFonts,
					Image: func(string) (image.Image, error) { return ramp(), nil },
				})
				if err != nil {
					t.Fatal(err)
				}
				mean, tile := limits(name, hinting)
				closeTo(t, scale, mean, tile, want, got)
				keep(t, fmt.Sprintf("%s-%v-%s-chrome.png", name, scale, hinting), want)
				keep(t, fmt.Sprintf("%s-%v-go.png", name, scale), got)
			})
		}
	}
}

// keep writes a picture to the folder CANVASPNG_OUT names, for looking at.
func keep(t *testing.T, name string, img image.Image) {
	t.Helper()
	dir := os.Getenv("CANVASPNG_OUT")
	if dir == "" {
		return
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}
