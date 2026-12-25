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
