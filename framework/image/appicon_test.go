package image_test

import (
	"bytes"
	"errors"
	stdimage "image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/internal/pngtest"
)

// orientedIconJPEG is a 64x64 JPEG whose stored top-left quadrant is red
// (the rest blue), tagged EXIF orientation 6: "rotate 90 CW to display".
// Displayed upright, the red quadrant is top-right.
func orientedIconJPEG(t *testing.T) []byte {
	t.Helper()
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			c := color.RGBA{0, 0, 255, 255}
			if x < 32 && y < 32 {
				c = color.RGBA{255, 0, 0, 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	tiff := []byte{
		'I', 'I', 0x2A, 0x00, 0x08, 0x00, 0x00, 0x00,
		0x01, 0x00,
		0x12, 0x01, 0x03, 0x00, 0x01, 0x00, 0x00, 0x00, 0x06, 0x00, 0x00, 0x00, // Orientation = 6
		0x00, 0x00, 0x00, 0x00,
	}
	exif := append([]byte("Exif\x00\x00"), tiff...)
	segLen := len(exif) + 2
	out := append([]byte{0xFF, 0xD8, 0xFF, 0xE1, byte(segLen >> 8), byte(segLen)}, exif...)
	return append(out, buf.Bytes()[2:]...)
}

func TestAppIconsFollowsOrientation(t *testing.T) {
	icons := fwimage.AppIcons(orientedIconJPEG(t))
	raw := icons[32]
	if len(raw) == 0 {
		t.Fatal("no 32px icon generated")
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("icon does not decode: %v", err)
	}
	red := func(x, y int) bool {
		r, _, b, _ := img.At(x, y).RGBA()
		return r > b
	}
	if !red(24, 8) || red(8, 8) {
		t.Errorf("icon is not upright: red at top-right=%v top-left=%v, want true/false", red(24, 8), red(8, 8))
	}
}

func TestAppIconsCropsNotStretches(t *testing.T) {
	src := stdimage.NewNRGBA(stdimage.Rect(0, 0, 300, 100))
	for y := range 100 {
		for x := range 300 {
			c := color.NRGBA{B: 255, A: 255}
			if x >= 100 && x < 200 {
				c = color.NRGBA{R: 255, A: 255}
			}
			src.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	icons := fwimage.AppIcons(buf.Bytes())
	icon, err := png.Decode(bytes.NewReader(icons[32]))
	if err != nil {
		t.Fatal(err)
	}
	if r, _, b, _ := icon.At(1, 16).RGBA(); r < b {
		t.Fatal("the icon's left edge is not the source's red centre: the source was stretched, not centre-cropped")
	}
}

func TestAppIconsSquaresNonSquareSource(t *testing.T) {
	src := pngtest.Solid(t, 640, 320, color.NRGBA{R: 30, G: 90, B: 200, A: 255})
	icons := fwimage.AppIcons(src)
	for _, size := range []int{32, 180, 192, 512} {
		raw := icons[size]
		if len(raw) == 0 {
			t.Fatalf("missing %dpx icon", size)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%dpx not a PNG: %v", size, err)
		}
		if b := img.Bounds(); b.Dx() != size || b.Dy() != size {
			t.Errorf("%dpx icon has bounds %dx%d, want %dx%d", size, b.Dx(), b.Dy(), size, size)
		}
	}
}

func TestAppIconsInvalidSourceReturnsNil(t *testing.T) {
	if got := fwimage.AppIcons([]byte("not an image")); got != nil {
		t.Fatalf("AppIcons(invalid) = %v, want nil", got)
	}
	small := pngtest.Solid(t, 32, 32, color.NRGBA{A: 255})
	if _, err := fwimage.DeriveAppIcons(small, 0); err == nil {
		t.Fatal("DeriveAppIcons(size=0) returned nil error, want refusal")
	}
	if _, err := fwimage.DeriveAppIcons(small, 10000); !errors.Is(err, fwimage.ErrTargetTooLarge) {
		t.Fatalf("DeriveAppIcons(size=10000) err = %v, want ErrTargetTooLarge", err)
	}
}
