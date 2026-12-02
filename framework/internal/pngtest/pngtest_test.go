package pngtest

import (
	"bytes"
	"image/color"
	"image/png"
	"testing"
)

func TestSolidDecodesToItsSizeAndColor(t *testing.T) {
	for _, c := range []color.Color{
		color.RGBA{R: 10, G: 200, B: 30, A: 255},
		color.NRGBA{R: 200, G: 100, B: 50, A: 255},
		color.Gray{Y: 77},
	} {
		img, err := png.Decode(bytes.NewReader(Solid(t, 3, 2, c)))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if b := img.Bounds(); b.Dx() != 3 || b.Dy() != 2 {
			t.Fatalf("bounds = %v, want 3x2", b)
		}
		wr, wg, wb, wa := c.RGBA()
		for y := range 2 {
			for x := range 3 {
				r, g, b, a := img.At(x, y).RGBA()
				if r != wr || g != wg || b != wb || a != wa {
					t.Fatalf("pixel (%d,%d) = %v, want %v", x, y, img.At(x, y), c)
				}
			}
		}
	}
}
