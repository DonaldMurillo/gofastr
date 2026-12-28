package image

import (
	stdimage "image"
	"image/color"
	"math/rand/v2"
	"testing"

	"golang.org/x/image/draw"
)

func premultipliedNoise(w, h int) *stdimage.RGBA {
	rng := rand.New(rand.NewPCG(1, 2))
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			a := uint8([]int{0, 80, 255}[rng.IntN(3)])
			img.Set(x, y, color.NRGBA{R: uint8(rng.IntN(256)), G: uint8(rng.IntN(256)), B: uint8(rng.IntN(256)), A: a})
		}
	}
	return img
}

func worstChannelDiff(got, want []uint8) int {
	worst := 0
	for i := range got {
		worst = max(worst, int(max(got[i], want[i]))-int(min(got[i], want[i])))
	}
	return worst
}

func colourAboveAlpha(pix []uint8) int {
	for i := 0; i < len(pix); i += 4 {
		if max(pix[i], pix[i+1], pix[i+2]) > pix[i+3] {
			return i
		}
	}
	return -1
}

func TestScaleMatchesXImage(t *testing.T) {
	refs := []struct {
		filter Filter
		ref    draw.Interpolator
	}{
		{Nearest, draw.NearestNeighbor},
		{BiLinear, draw.BiLinear},
		{ApproxBiLinear, draw.ApproxBiLinear},
		{CatmullRom, draw.CatmullRom},
	}
	src := premultipliedNoise(23, 17)
	for _, r := range refs {
		for _, size := range [][2]int{{12, 8}, {7, 40}, {60, 41}, {23, 17}} {
			got := stdimage.NewRGBA(stdimage.Rect(0, 0, size[0], size[1]))
			want := stdimage.NewRGBA(got.Bounds())
			r.filter.kind.scaleRGBA(got, src)
			r.ref.Scale(want, want.Bounds(), src, src.Bounds(), draw.Src, nil)
			if worst := worstChannelDiff(got.Pix, want.Pix); worst > 2 {
				t.Errorf("%s to %dx%d: a channel differs from x/image by %d", r.filter.Name(), size[0], size[1], worst)
			}
			if i := colourAboveAlpha(got.Pix); i >= 0 {
				t.Errorf("%s to %dx%d: pixel %d is %v, a colour above its alpha", r.filter.Name(), size[0], size[1], i/4, got.Pix[i:i+4])
			}
		}
	}
}
