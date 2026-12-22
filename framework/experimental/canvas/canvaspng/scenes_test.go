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
