package canvaspng_test

import (
	"math"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
)

// drawTurns goes round whole circles and closed curves in every direction.
func drawTurns(c *canvas.Context) {
	const turn = 2 * math.Pi
	c.SetFillStyle(blue)
	for i, arc := range []struct {
		start, end float64
		turn       canvas.Turn
	}{
		{0, turn, canvas.Counterclockwise}, {turn, 0, canvas.Clockwise}, {math.Pi, -math.Pi, canvas.Clockwise},
		{0.5, 0.5 - 5, canvas.Clockwise}, {0.5, 9.5, canvas.Counterclockwise}, {1, 1, canvas.Clockwise},
	} {
		c.BeginPath()
		c.Arc(50+100*float64(i), 50, 40, arc.start, arc.end, arc.turn)
		c.Fill()
	}
	// In 32 bits some of these end a rounding step short of a whole turn.
	for i := range 8 {
		start := 0.37 * float64(i)
		c.BeginPath()
		c.Arc(515+20*float64(i%4), 15+20*float64(i/4), 8, start, start+turn, canvas.Counterclockwise)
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

// drawStyles changes how lines, clips and transforms work.
func drawStyles(c *canvas.Context) {
	c.SetStrokeStyle(red)
	c.SetLineWidth(8)
	for i, limit := range []float64{1, 2, 4, 20} {
		c.SetMiterLimit(limit)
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
	// The line is out of sight and its shadow is not.
	c.SetLineDash(12, 7)
	c.SetShadow(canvas.Shadow{Color: green, X: 700})
	c.StrokeRect(-120, 150, 30, 30)
	c.Restore()

	c.SetFillStyle(canvas.RadialGradient(60, 350, 40, 110, 350, 10, canvas.Stop{At: 0, Color: red}, canvas.Stop{At: 0.5, Color: green}, canvas.Stop{At: 0.5, Color: blue}, canvas.Stop{At: 1, Color: canvas.Primary}))
	c.FillRect(10, 305, 160, 85)
	// The part of the image that is not there is left out.
	c.DrawImageRect("/ramp.png", canvas.Rect{X: -16, Y: -12, W: 64, H: 48}, canvas.Rect{X: 190, Y: 305, W: 112, H: 84})
	c.DrawImageRect("/ramp.png", canvas.Rect{X: 48, Y: 36, W: 64, H: 48}, canvas.Rect{X: 320, Y: 305, W: 112, H: 84})
	c.DrawImage("/ramp.png", 440, 320, 16, 12)
	c.DrawImage("/ramp.png", 460, 320, 128, -12)
}

// corners has a cell of 100 by 100 for each place where a browser ends, joins
// or places a mark in a way of its own.
var corners = []func(*canvas.Context){
	// Only the lines whose dash does not reach its end have an open corner.
	func(c *canvas.Context) {
		c.SetLineDash(45, 10)
		c.StrokeRect(20, 20, 50, 50)
		c.SetLineWidth(8)
		c.MoveTo(-900, 90)
		c.LineTo(90, 90)
		c.Stroke()
	},
	// A shape shorter than its dash has one, but for a rectangle on its own.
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
		// The line is above the picture and half of its width is in it.
		c.MoveTo(-900, -4)
		c.LineTo(900, -4)
		c.Stroke()
	},
	func(c *canvas.Context) { c.SetLineDash(40, 14); c.RoundRect(75, 30, -50, 40, 12); c.Stroke() },
	func(c *canvas.Context) { c.SetLineDash(40, 14); c.RoundRect(75, 70, -50, -40, 90); c.Stroke() },

	// A point is a dot when the path has more than it.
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
	// Dashes leave a point with no dot.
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
	// Longer than a line that is all in the picture may be.
	func(c *canvas.Context) {
		c.SetLineDash(1, 0.6)
		c.SetLineWidth(4)
		c.Translate(-4e5, 0)
		c.Scale(10, 1)
		c.MoveTo(0, 30)
		c.LineTo(8e4, 30)
		c.Stroke()
	},

	// What is left of a path after a shape.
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
	// A ring and a slice end as they would with no corners in them.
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
	// These draw nothing, so they leave what is there.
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

func drawCorners(c *canvas.Context) {
	for i, draw := range corners {
		c.Save()
		c.Translate(float64(i%6)*100, float64(i/6)*100)
		c.Rect(0, 0, 100, 100)
		c.Clip()
		c.SetFillStyle(blue)
		c.SetStrokeStyle(red)
		c.SetLineWidth(16)
		c.BeginPath()
		draw(c)
		c.Restore()
	}
}

// drawWords has text that is squeezed, turned over or has no room.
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
