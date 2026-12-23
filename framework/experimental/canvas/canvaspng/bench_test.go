package canvaspng_test

import (
	"math"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/canvaspng"
)

func BenchmarkRender(b *testing.B) {
	xs, ys := make([]float64, 100_000), make([]float64, 100_000)
	for i := range xs {
		xs[i], ys[i] = math.Mod(float64(i)*7.31, 1600), 400+300*math.Sin(float64(i)/900)
	}
	for name, draw := range map[string]func(*canvas.Context){
		"text": drawText,
		"100k points": func(c *canvas.Context) {
			c.SetFillStyle(canvas.Primary.Alpha(0.2))
			c.FillCircles(xs, ys, 3)
		},
		"shadow": func(c *canvas.Context) {
			c.SetShadow(canvas.Shadow{Color: canvas.Text, Blur: 48})
			c.FillRect(100, 100, 1400, 600)
		},
	} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if _, err := canvaspng.Render(canvas.Config{Width: 1600, Height: 800, Label: "x", Draw: draw}, canvaspng.Options{Fonts: goFonts}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
