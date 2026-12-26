package image

import (
	stdimage "image"
	"image/color"
	"testing"

	"golang.org/x/image/draw"
)

func makeTestRGBA(r stdimage.Rectangle) *stdimage.RGBA {
	img := stdimage.NewRGBA(r)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			a := uint8(64 + (x*7+y*13)%192)
			rv := uint8(uint32((x*17+y*3)%256) * uint32(a) / 255)
			gv := uint8(uint32((x*5+y*29)%256) * uint32(a) / 255)
			bv := uint8(uint32((x*31+y*11)%256) * uint32(a) / 255)
			img.SetRGBA(x, y, color.RGBA{R: rv, G: gv, B: bv, A: a})
		}
	}
	return img
}

func makeTestNRGBA(r stdimage.Rectangle) *stdimage.NRGBA {
	img := stdimage.NewNRGBA(r)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x*19 + y*7) % 256),
				G: uint8((x*11 + y*23) % 256),
				B: uint8((x*3 + y*37) % 256),
				A: uint8((x*13 + y*5) % 256),
			})
		}
	}
	return img
}

func makeTestGray(r stdimage.Rectangle) *stdimage.Gray {
	img := stdimage.NewGray(r)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.SetGray(x, y, color.Gray{Y: uint8((x*29 + y*41) % 256)})
		}
	}
	return img
}

func assertScaleMatches(t *testing.T, srcName string, src stdimage.Image, dim [2]int, kerName string, ker *draw.Kernel) {
	t.Helper()
	want := stdimage.NewRGBA(stdimage.Rect(0, 0, dim[0], dim[1]))
	ker.Scale(want, want.Bounds(), src, src.Bounds(), draw.Src, nil)

	got := stdimage.NewRGBA(stdimage.Rect(0, 0, dim[0], dim[1]))
	scaleKernel(got, src, ker)

	for i := range want.Pix {
		if got.Pix[i] != want.Pix[i] {
			t.Fatalf("%s %dx%d %s byte %d: got %d, want %d", srcName, dim[0], dim[1], kerName, i, got.Pix[i], want.Pix[i])
		}
	}
}

func TestScaleKernelMatchesXImageDraw(t *testing.T) {
	sources := []struct {
		name string
		img  stdimage.Image
	}{
		{"rgba-origin", makeTestRGBA(stdimage.Rect(0, 0, 128, 96))},
		{"rgba-offset", makeTestRGBA(stdimage.Rect(5, 7, 73, 61))},
		{"nrgba-alpha", makeTestNRGBA(stdimage.Rect(0, 0, 100, 100))},
		{"gray-generic", makeTestGray(stdimage.Rect(2, 3, 65, 51))},
	}
	targets := [][2]int{
		{32, 32},
		{180, 180},
		{17, 53},
		{53, 17},
		{128, 96},
		{1, 1},
	}
	kernels := []struct {
		name string
		k    *draw.Kernel
	}{
		{"CatmullRom", draw.CatmullRom},
		{"BiLinear", draw.BiLinear},
	}

	for _, src := range sources {
		for _, dim := range targets {
			for _, ker := range kernels {
				assertScaleMatches(t, src.name, src.img, dim, ker.name, ker.k)
			}
		}
	}
}
