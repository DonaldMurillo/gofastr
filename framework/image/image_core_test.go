package image

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	stdimage "image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func solidRGBA(w, h int, c color.RGBA) *stdimage.RGBA {
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func gradient(w, h int) *stdimage.RGBA {
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 255 / max(w-1, 1)), G: uint8(y * 255 / max(h-1, 1)), B: 64, A: 255})
		}
	}
	return img
}

func distinctPixels(w, h int) *stdimage.RGBA {
	m := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.Set(x, y, color.RGBA{uint8(x*40 + 1), uint8(y*40 + 1), 7, 255})
		}
	}
	return m
}

func encodePNG(t *testing.T, img stdimage.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func encodeJPEG(t *testing.T, img stdimage.Image, q int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	return buf.Bytes()
}

func makeAnimGIF(t *testing.T, frames, w, h int, step uint8) []byte {
	t.Helper()
	g := &gif.GIF{}
	for i := range frames {
		f := stdimage.NewPaletted(stdimage.Rect(0, 0, w, h), color.Palette{color.RGBA{0, 0, 0, 255}, color.RGBA{uint8(i) * step, 50, 50, 255}})
		g.Image = append(g.Image, f)
		g.Delay = append(g.Delay, 1)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatalf("gif.EncodeAll: %v", err)
	}
	return buf.Bytes()
}

func insertExifAPP1(jpegBytes []byte, orientation int) []byte {
	tiff := []byte{
		'I', 'I', 0x2A, 0x00, 0x08, 0x00, 0x00, 0x00, 0x01, 0x00,
		0x12, 0x01, 0x03, 0x00, 0x01, 0x00, 0x00, 0x00, byte(orientation), 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
	}
	exif := append([]byte("Exif\x00\x00"), tiff...)
	segLen := len(exif) + 2
	out := append(append([]byte{}, jpegBytes[:2]...), 0xFF, 0xE1, byte(segLen>>8), byte(segLen))
	return append(append(out, exif...), jpegBytes[2:]...)
}

func sameColor(a, b color.Color) bool {
	r1, g1, b1, a1 := a.RGBA()
	r2, g2, b2, a2 := b.RGBA()
	return r1 == r2 && g1 == g2 && b1 == b2 && a1 == a2
}

func assertImagesEqual(t *testing.T, got, want stdimage.Image) {
	t.Helper()
	b := want.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if !sameColor(got.At(x, y), want.At(x, y)) {
				t.Fatalf("pixel (%d,%d) mismatch", x, y)
			}
		}
	}
}

func assertMapped(t *testing.T, name string, src *stdimage.RGBA, got *Image, to func(x, y int) (int, int)) {
	t.Helper()
	b := src.Bounds()
	for y := range b.Dy() {
		for x := range b.Dx() {
			dx, dy := to(x, y)
			if got.GoImage().At(dx, dy) != color.Color(src.RGBAAt(x, y)) {
				t.Fatalf("%s: source (%d,%d) not at (%d,%d)", name, x, y, dx, dy)
			}
		}
	}
}

func assertEncodersEqual(t *testing.T, a, b *Encoder, wantEqual bool, what string) {
	t.Helper()
	x, err1 := a.Bytes()
	y, err2 := b.Bytes()
	if err1 != nil || err2 != nil || bytes.Equal(x, y) != wantEqual {
		t.Errorf("%s: errors %v %v, equal=%v want %v", what, err1, err2, bytes.Equal(x, y), wantEqual)
	}
}

func memDelta(t *testing.T, fn func()) int64 {
	t.Helper()
	debug.SetGCPercent(-1)
	defer debug.SetGCPercent(100)
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	fn()
	runtime.ReadMemStats(&m1)
	return int64(m1.TotalAlloc) - int64(m0.TotalAlloc)
}

func TestSniffDetectsEachFormat(t *testing.T) {
	for _, c := range []struct {
		name string
		data []byte
		want Format
	}{
		{"jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0, 0, 0, 0, 0, 0, 0}, FormatJPEG},
		{"png", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x00"), FormatPNG},
		{"gif87", []byte("GIF87a\x00\x00\x00\x00\x00\x00"), FormatGIF},
		{"gif89", []byte("GIF89a\x00\x00\x00\x00\x00\x00"), FormatGIF},
		{"bmp", []byte("BM\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"), FormatBMP},
		{"tiff-le", []byte{0x49, 0x49, 0x2A, 0x00, 0, 0, 0, 0, 0, 0, 0, 0}, FormatTIFF},
		{"tiff-be", []byte{0x4D, 0x4D, 0x00, 0x2A, 0, 0, 0, 0, 0, 0, 0, 0}, FormatTIFF},
		{"webp", append(append([]byte("RIFF"), 0, 0, 0, 0), []byte("WEBP")...), FormatWebP},
		{"unknown", []byte("not an image"), FormatUnknown},
		{"short", []byte{0xFF}, FormatUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Sniff(c.data); got != c.want {
				t.Fatalf("Sniff = %v, want %v", got, c.want)
			}
		})
	}
}

func TestSniffBoundaryShortInputs(t *testing.T) {
	for n := range 12 {
		if got := Sniff(bytes.Repeat([]byte{0xFF}, n)); got != FormatUnknown {
			t.Errorf("Sniff(%d-byte) = %v, want FormatUnknown", n, got)
		}
	}
}

func TestSweepImageSniffNeedsAWholeRIFFHeader(t *testing.T) {
	for _, d := range [][]byte{[]byte("RIFF"), []byte("RIFF\x00\x00\x00\x00WAVEfmt ")} {
		if got := Sniff(d); got != FormatUnknown {
			t.Fatalf("Sniff(%q) = %v, want unknown", d, got)
		}
	}
}

func TestSweepImageFormatMIME(t *testing.T) {
	for f, m := range map[Format]string{
		FormatJPEG: "image/jpeg", FormatPNG: "image/png", FormatGIF: "image/gif", FormatBMP: "image/bmp",
		FormatTIFF: "image/tiff", FormatWebP: "image/webp", FormatUnknown: "application/octet-stream",
	} {
		if got := f.MIME(); got != m {
			t.Errorf("%v.MIME() = %q, want %q", f, got, m)
		}
	}
}

func TestDecodeBytesRoundTripPNG(t *testing.T) {
	img, err := DecodeBytes(encodePNG(t, gradient(32, 24)))
	if err != nil || img.Format() != FormatPNG || img.Bounds().Dx() != 32 || img.Bounds().Dy() != 24 {
		t.Fatalf("decode PNG: err=%v fmt=%v bounds=%v", err, img.Format(), img.Bounds())
	}
}

func TestResizePreservesAspectWithHeightZero(t *testing.T) {
	if b := FromImage(gradient(100, 50), FormatPNG).Resize(40, 0).Bounds(); b.Dx() != 40 || b.Dy() != 20 {
		t.Fatalf("Bounds = %v, want 40x20", b)
	}
}

func TestResizeFitInside(t *testing.T) {
	if b := FromImage(gradient(100, 50), FormatPNG).Resize(60, 60, WithFit(FitInside)).Bounds(); b.Dx() != 60 || b.Dy() != 30 {
		t.Fatalf("Bounds = %v, want 60x30", b)
	}
}

func TestResizeWithoutEnlargementNoOp(t *testing.T) {
	if b := FromImage(gradient(50, 50), FormatPNG).Resize(200, 200, WithoutEnlargement()).Bounds(); b.Dx() != 50 || b.Dy() != 50 {
		t.Fatalf("Bounds = %v, want 50x50", b)
	}
}

func TestSweepImageWithoutEnlargementOnEitherAxis(t *testing.T) {
	img := FromImage(distinctPixels(10, 10), FormatPNG)
	if got := img.Resize(20, 5, WithoutEnlargement()); got != img {
		t.Fatalf("20x5 resized to %v", got.Bounds())
	}
}

func TestSweepImageResizeOfEmptyImageIsIdentity(t *testing.T) {
	img := FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 0, 5)), FormatPNG)
	if got := img.Resize(10, 0); got != img {
		t.Fatalf("0x5 returned %v", got.Bounds())
	}
}

func TestResizeNegativeBehaviour(t *testing.T) {
	img := FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 100, 80)), FormatPNG)
	for _, c := range []struct{ w, h, wantW, wantH int }{
		{0, 0, 100, 80}, {-1, -1, 100, 80}, {-1, 0, 100, 80}, {0, -1, 100, 80},
		{50, -1, 50, 40}, {-1, 50, 62, 50}, {50, 0, 50, 40}, {0, 50, 62, 50},
	} {
		out := img.Resize(c.w, c.h)
		if b := out.Bounds(); b.Dx() != c.wantW || b.Dy() != c.wantH || (c.wantW == 100 && out != img) {
			t.Errorf("Resize(%d,%d) = %dx%d same=%v, want %dx%d", c.w, c.h, b.Dx(), b.Dy(), out == img, c.wantW, c.wantH)
		}
	}
}

func TestFitPreservesExactLimitingWidth(t *testing.T) {
	src := FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 7, 7)), FormatPNG)
	for _, tc := range []struct {
		fit    Fit
		height int
	}{{FitInside, 100}, {FitOutside, 40}} {
		if got := src.Resize(61, tc.height, WithFit(tc.fit)).Bounds(); got.Dx() != 61 || got.Dy() != 61 {
			t.Errorf("fit %v: got %v, want 61x61", tc.fit, got)
		}
	}
}

func TestRotate90Dimensions(t *testing.T) {
	if b := FromImage(gradient(20, 10), FormatPNG).Rotate(90).Bounds(); b.Dx() != 10 || b.Dy() != 20 {
		t.Fatalf("Bounds = %v, want 10x20", b)
	}
}

func TestRotate180SamePixels(t *testing.T) {
	src := solidRGBA(4, 4, color.RGBA{128, 64, 32, 255})
	out := FromImage(src, FormatPNG).Rotate(180)
	for y := range 4 {
		for x := range 4 {
			if !sameColor(out.GoImage().At(x, y), src.At(3-x, 3-y)) {
				t.Fatalf("pixel (%d,%d) mismatch", x, y)
			}
		}
	}
}

func TestFlipFlopReturnsToSource(t *testing.T) {
	src := gradient(8, 6)
	assertImagesEqual(t, FromImage(src, FormatPNG).Flip().Flip().Flop().Flop().GoImage(), src)
}

func TestChain100Allocations(t *testing.T) {
	img := FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 16, 16)), FormatPNG)
	delta := memDelta(t, func() {
		for range 100 {
			img = img.Resize(1, 1).Rotate(0).Flip().Flop().Modulate(Modulation{})
		}
	})
	if b := img.Bounds(); b.Dx() != 1 || b.Dy() != 1 || delta > 200_000 {
		t.Fatalf("bounds=%v alloc=%d", b, delta)
	}
}

func TestModulateZeroIsIdentity(t *testing.T) {
	src := gradient(8, 8)
	assertImagesEqual(t, FromImage(src, FormatPNG).Modulate(Modulation{}).GoImage(), src)
}

func TestModulateNaNNoOps(t *testing.T) {
	src := gradient(8, 8)
	assertImagesEqual(t, FromImage(src, FormatPNG).Modulate(Modulation{Brightness: Float64(math.NaN()), Saturation: Float64(math.NaN())}).GoImage(), src)
}

func TestModulateInfBrightnessClampsCorrectly(t *testing.T) {
	inf := Modulation{Brightness: Float64(math.Inf(1))}
	r, g, b, _ := FromImage(solidRGBA(2, 2, color.RGBA{100, 50, 10, 255}), FormatPNG).Modulate(inf).GoImage().At(0, 0).RGBA()
	if r>>8 != 255 || g>>8 != 255 || b>>8 != 255 {
		t.Errorf("non-zero * +Inf = %d/%d/%d", r>>8, g>>8, b>>8)
	}
	r, g, b, _ = FromImage(solidRGBA(2, 2, color.RGBA{0, 0, 0, 255}), FormatPNG).Modulate(inf).GoImage().At(0, 0).RGBA()
	if r != 0 || g != 0 || b != 0 {
		t.Errorf("0 * +Inf = %d/%d/%d", r>>8, g>>8, b>>8)
	}
}

func TestModulateGrayscaleLiteralZero(t *testing.T) {
	src := FromImage(gradient(4, 4), FormatPNG).Modulate(Modulation{Saturation: Float64(0)})
	for y := range 4 {
		for x := range 4 {
			if r, g, b, _ := src.GoImage().At(x, y).RGBA(); r != g || g != b {
				t.Fatalf("(%d,%d) not gray: %d/%d/%d", x, y, r>>8, g>>8, b>>8)
			}
		}
	}
}

func TestModulateGrayscale(t *testing.T) {
	src := FromImage(gradient(4, 4), FormatPNG).Modulate(Modulation{Saturation: Float64(0.0001)})
	for y := range 4 {
		for x := range 4 {
			r, g, b, _ := src.GoImage().At(x, y).RGBA()
			if d1, d2 := int(r)-int(g), int(g)-int(b); d1 < -256 || d1 > 256 || d2 < -256 || d2 > 256 {
				t.Fatalf("(%d,%d) not near-gray: %d/%d/%d", x, y, r>>8, g>>8, b>>8)
			}
		}
	}
}

func TestModulateYCbCrFastPathAllocsBounded(t *testing.T) {
	src := stdimage.NewYCbCr(stdimage.Rect(0, 0, 64, 64), stdimage.YCbCrSubsampleRatio420)
	for i := range src.Y {
		src.Y[i] = uint8(i)
	}
	for i := range src.Cb {
		src.Cb[i], src.Cr[i] = 128, 128
	}
	wrapped := FromImage(src, FormatJPEG)
	if allocs := testing.AllocsPerRun(3, func() { _ = wrapped.Modulate(Modulation{Brightness: Float64(1.4)}) }); allocs > 50 {
		t.Errorf("YCbCr Modulate allocs=%v, want <=50", allocs)
	}
}

func TestModulateNRGBAFastPathAllocsBounded(t *testing.T) {
	src := stdimage.NewNRGBA(stdimage.Rect(0, 0, 128, 128))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = uint8(i/4%256), 100, 200, 255
	}
	wrapped := FromImage(src, FormatPNG)
	if allocs := testing.AllocsPerRun(3, func() { _ = wrapped.Modulate(Modulation{Brightness: Float64(1.4)}) }); allocs > 50 {
		t.Errorf("NRGBA Modulate allocs=%v, want <=50", allocs)
	}
}

type opaqueImage struct{ stdimage.Image }

func TestSweepImageModulateFastPathsMatchGeneric(t *testing.T) {
	nrgba, rgba := stdimage.NewNRGBA(stdimage.Rect(0, 0, 8, 4)), stdimage.NewRGBA(stdimage.Rect(0, 0, 8, 4))
	ycc := stdimage.NewYCbCr(stdimage.Rect(0, 0, 8, 4), stdimage.YCbCrSubsampleRatio444)
	for y := range 4 {
		for x := range 8 {
			c := color.NRGBA{uint8(x * 30), uint8(y * 60), uint8(200 - x*20), uint8(255 - y*70)}
			nrgba.SetNRGBA(x, y, c)
			rgba.Set(x, y, c)
			yi, ci := ycc.YOffset(x, y), ycc.COffset(x, y)
			ycc.Y[yi], ycc.Cb[ci], ycc.Cr[ci] = color.RGBToYCbCr(c.R, c.G, c.B)
		}
	}
	m := Modulation{Brightness: Float64(1.3), Saturation: Float64(0.4)}
	for name, src := range map[string]stdimage.Image{"nrgba": nrgba, "rgba": rgba, "ycbcr": ycc} {
		fast := FromImage(src, FormatPNG).Modulate(m).GoImage().(*stdimage.RGBA)
		slow := FromImage(opaqueImage{src}, FormatPNG).Modulate(m).GoImage().(*stdimage.RGBA)
		for i := range fast.Pix {
			if d := int(fast.Pix[i]) - int(slow.Pix[i]); d > 3 || d < -3 {
				t.Fatalf("%s byte %d: fast=%d slow=%d", name, i, fast.Pix[i], slow.Pix[i])
			}
		}
	}
}

func TestSweepImageModulateIdentityAndNaN(t *testing.T) {
	img := FromImage(distinctPixels(4, 4), FormatPNG)
	if img.Modulate(Modulation{Brightness: Float64(1), Saturation: Float64(1)}) != img {
		t.Fatal("identity modulation allocated")
	}
	gray := img.Modulate(Modulation{Saturation: Float64(0)}).GoImage().(*stdimage.RGBA)
	nan := img.Modulate(Modulation{Brightness: Float64(math.NaN()), Saturation: Float64(0)}).GoImage().(*stdimage.RGBA)
	if !bytes.Equal(gray.Pix, nan.Pix) {
		t.Fatal("NaN brightness altered saturation-only modulation")
	}
}

func TestPNGRejectsInvalidCompressionLevel(t *testing.T) {
	src := FromImage(gradient(8, 8), FormatPNG)
	for _, bad := range []png.CompressionLevel{99, -4} {
		if _, err := src.PNG(PNGOptions{Compression: bad}).Bytes(); err == nil {
			t.Errorf("accepted CompressionLevel %d", bad)
		}
	}
	for _, lvl := range []png.CompressionLevel{png.DefaultCompression, png.NoCompression, png.BestSpeed, png.BestCompression} {
		if _, err := src.PNG(PNGOptions{Compression: lvl}).Bytes(); err != nil {
			t.Errorf("level %d failed: %v", lvl, err)
		}
	}
}

func TestPNGCompressionInvalid(t *testing.T) {
	if _, err := FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 8, 8)), FormatPNG).PNG(PNGOptions{Compression: 99}).Bytes(); err == nil || !strings.Contains(err.Error(), "out of valid range") {
		t.Errorf("err=%v, want out of valid range", err)
	}
}

func TestJPEGQualityExtremes(t *testing.T) {
	img := FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 8, 8)), FormatJPEG)
	for _, q := range []int{-1, 0, 200, 1_000_000, math.MaxInt32, math.MinInt32} {
		t.Run(fmt.Sprintf("Q=%d", q), func(t *testing.T) {
			if data, err := img.JPEG(JPEGOptions{Quality: q}).Bytes(); err != nil || len(data) == 0 {
				t.Fatalf("JPEG q=%d: len=%d err=%v", q, len(data), err)
			}
		})
	}
}

func TestEncodersAllRoundTrip(t *testing.T) {
	src := FromImage(gradient(16, 12), FormatPNG)
	for _, e := range []*Encoder{src.JPEG(JPEGOptions{Quality: 90}), src.PNG(), src.GIF(), src.BMP(), src.TIFF()} {
		t.Run(e.MIME(), func(t *testing.T) {
			data, err := e.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			img, err := DecodeBytes(data)
			if err != nil || img.Bounds().Dx() != 16 || img.Bounds().Dy() != 12 {
				t.Fatalf("decode %s: err=%v bounds=%v", e.MIME(), err, img.Bounds())
			}
		})
	}
}

func TestEncodersTakeTheFirstOption(t *testing.T) {
	img := FromImage(gradient(16, 16), FormatPNG)
	assertEncodersEqual(t, img.GIF(), img.GIF(GIFOptions{NumColors: 256}), true, "GIF default")
	assertEncodersEqual(t, img.GIF(GIFOptions{NumColors: 4}, GIFOptions{NumColors: 256}), img.GIF(GIFOptions{NumColors: 4}), true, "GIF first opt")
	assertEncodersEqual(t, img.JPEG(JPEGOptions{Quality: 20}, JPEGOptions{Quality: 90}), img.JPEG(JPEGOptions{Quality: 20}), true, "JPEG first opt")
	assertEncodersEqual(t, img.PNG(PNGOptions{Compression: -2}, PNGOptions{Compression: 7}), img.PNG(PNGOptions{Compression: -2}), true, "PNG first opt")
	assertEncodersEqual(t, img.TIFF(), img.TIFF(TIFFOptions{}), true, "TIFF default")
	assertEncodersEqual(t, img.WebP(WebPOptions{}, WebPOptions{Lossy: true}), img.WebP(), true, "WebP first opt")
	assertEncodersEqual(t, img.GIF(GIFOptions{NumColors: 4}), img.GIF(), false, "GIF honors opt")
	assertEncodersEqual(t, img.JPEG(JPEGOptions{Quality: 20}), img.JPEG(), false, "JPEG honors opt")
	if e := img.BMP(); e.Format() != FormatBMP {
		t.Errorf("BMP format %v", e.Format())
	} else if _, err := e.Bytes(); err != nil {
		t.Errorf("BMP: %v", err)
	}
}

func TestSweepImageEncoderOptionDefaultsAndClamps(t *testing.T) {
	img := FromImage(gradient(32, 32), FormatPNG)
	assertEncodersEqual(t, img.JPEG(), img.JPEG(JPEGOptions{Quality: 80}), true, "JPEG default 80")
	assertEncodersEqual(t, img.JPEG(JPEGOptions{Quality: 500}), img.JPEG(JPEGOptions{Quality: 100}), true, "JPEG clamp 100")
	assertEncodersEqual(t, img.GIF(GIFOptions{NumColors: 1000}), img.GIF(GIFOptions{NumColors: 256}), true, "GIF clamp 256")
}

func TestWebPLossyReturnsErrFormatUnsupported(t *testing.T) {
	if _, err := FromImage(gradient(8, 8), FormatPNG).WebP(WebPOptions{Lossy: true}).Bytes(); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("err=%v, want format unsupported", err)
	}
}

func TestWebPZeroValueOptionsIsLossless(t *testing.T) {
	data, err := FromImage(gradient(16, 12), FormatPNG).WebP(WebPOptions{}).Bytes()
	if err != nil || Sniff(data) != FormatWebP {
		t.Fatalf("WebP zero opts: err=%v sniff=%v", err, Sniff(data))
	}
}

func TestWebPLosslessRoundTrips(t *testing.T) {
	data, err := FromImage(gradient(24, 16), FormatPNG).WebP(WebPOptions{}).Bytes()
	if err != nil || Sniff(data) != FormatWebP {
		t.Fatalf("WebP encode: err=%v sniff=%v", err, Sniff(data))
	}
	if dec, err := DecodeBytes(data); err != nil || dec.Bounds().Dx() != 24 || dec.Bounds().Dy() != 16 {
		t.Fatalf("re-decode: err=%v bounds=%v", err, dec.Bounds())
	}
}

func TestEncoderMemoizesTerminalCalls(t *testing.T) {
	calls := 0
	enc := FromImage(gradient(32, 16), FormatPNG).PNG()
	inner := enc.encode
	enc.encode = func(w io.Writer, img stdimage.Image) error { calls++; return inner(w, img) }
	if _, err := enc.Bytes(); err != nil {
		t.Fatal(err)
	}
	if _, err := enc.Bytes(); err != nil {
		t.Fatal(err)
	}
	if _, err := enc.Base64(); err != nil {
		t.Fatal(err)
	}
	if _, err := enc.DataURL(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("encode called %d times, want 1", calls)
	}
}

func TestEncoderBytesConcurrentSafe(t *testing.T) {
	var calls atomic.Int32
	enc := FromImage(gradient(64, 48), FormatPNG).PNG()
	inner := enc.encode
	enc.encode = func(w io.Writer, img stdimage.Image) error { calls.Add(1); return inner(w, img) }
	const N = 32
	results, errs := make([][]byte, N), make([]error, N)
	var wg sync.WaitGroup
	for i := range N {
		wg.Go(func() { results[i], errs[i] = enc.Bytes() })
	}
	wg.Wait()
	for i := range N {
		if errs[i] != nil || !bytes.Equal(results[0], results[i]) {
			t.Fatalf("goroutine %d: err=%v mismatch", i, errs[i])
		}
	}
	if calls.Load() != 1 {
		t.Errorf("encode called %d times, want 1", calls.Load())
	}
}

func TestEncoderBytesReturnsIndependentSlice(t *testing.T) {
	enc := FromImage(gradient(16, 16), FormatPNG).PNG()
	first, err := enc.Bytes()
	if err != nil || len(first) == 0 {
		t.Fatalf("Bytes #1: len=%d err=%v", len(first), err)
	}
	orig := first[0]
	first[0] ^= 0xFF
	second, err := enc.Bytes()
	if err != nil || second[0] != orig || &first[0] == &second[0] {
		t.Fatalf("cache corruption or aliased backing array: err=%v", err)
	}
}

func TestEncoderDataURL(t *testing.T) {
	if durl, err := FromImage(gradient(4, 4), FormatPNG).PNG().DataURL(); err != nil || !strings.HasPrefix(durl, "data:image/png;base64,") {
		t.Fatalf("DataURL: err=%v prefix=%.30q", err, durl)
	}
}

type shortImageWriter struct{}

func (shortImageWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestEncoderReportsShortWrite(t *testing.T) {
	if err := FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 2, 2)), FormatPNG).PNG().Write(shortImageWriter{}); !errors.Is(err, io.ErrShortWrite) {
		t.Errorf("got %v, want io.ErrShortWrite", err)
	}
}

func TestPlaceholderReturnsDataURL(t *testing.T) {
	durl, err := FromImage(gradient(200, 150), FormatPNG).Placeholder()
	if err != nil || !strings.HasPrefix(durl, "data:image/jpeg;base64,") || len(durl) > 4000 {
		t.Fatalf("Placeholder: err=%v len=%d", err, len(durl))
	}
}

func TestSweepImagePlaceholderQuality(t *testing.T) {
	img := FromImage(gradient(64, 64), FormatPNG)
	def, err1 := img.Placeholder()
	q40, err2 := img.Resize(16, 0).JPEG(JPEGOptions{Quality: 40}).DataURL()
	q90, err3 := img.Placeholder(PlaceholderOptions{Quality: 90})
	if err1 != nil || err2 != nil || err3 != nil || def != q40 || q90 == def {
		t.Fatalf("placeholder quality mismatch: %v %v %v", err1, err2, err3)
	}
}

func TestNewGradientCornersMatchStops(t *testing.T) {
	img, err := NewGradient(64, 64, "#FF0000", "#0000FF")
	if err != nil || img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
		t.Fatalf("NewGradient: %v", err)
	}
	r, _, _, _ := img.GoImage().At(0, 0).RGBA()
	_, _, bl, _ := img.GoImage().At(63, 63).RGBA()
	if r>>8 < 240 || bl>>8 < 240 {
		t.Errorf("corners r=%d b=%d", r>>8, bl>>8)
	}
}

func TestNewGradientRejectsBadInput(t *testing.T) {
	if _, err := NewGradient(0, 64, "#FF0000", "#0000FF"); err == nil {
		t.Error("zero width accepted")
	}
	for _, stop := range []string{"red", "#F00", "#12345g", "#12 345", "#12345 "} {
		if _, err := NewGradient(2, 2, "#FF0000", stop); err == nil {
			t.Errorf("accepted malformed stop %q", stop)
		}
	}
}

func TestSweepImageGradientEdges(t *testing.T) {
	if _, err := NewGradient(2, 2, "x112233", "#445566"); err == nil {
		t.Fatal("stop without # accepted")
	}
	if one, err := NewGradient(1, 1, "#102030", "#ffffff"); err != nil || one.GoImage().At(0, 0) != color.Color(color.NRGBA{0x10, 0x20, 0x30, 255}) {
		t.Fatalf("1x1 gradient: %v", err)
	}
	if mid, err := NewGradient(3, 1, "#000000", "#ff0000"); err != nil || mid.GoImage().At(1, 0).(color.NRGBA).R != 128 {
		t.Fatalf("midpoint: %v", err)
	}
}

func TestMultiFrameGIF(t *testing.T) {
	pal1 := color.Palette{color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 0, 255}}
	pal2 := color.Palette{color.RGBA{0, 255, 0, 255}, color.RGBA{0, 0, 0, 255}}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{
		Image: []*stdimage.Paletted{stdimage.NewPaletted(stdimage.Rect(0, 0, 4, 4), pal1), stdimage.NewPaletted(stdimage.Rect(0, 0, 4, 4), pal2)},
		Delay: []int{10, 10},
	}); err != nil {
		t.Fatal(err)
	}
	img, err := DecodeBytes(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b, _ := img.GoImage().At(0, 0).RGBA(); r != 0xffff || g != 0 || b != 0 {
		t.Fatalf("pixel=(%d,%d,%d), want red", r, g, b)
	}
}

func TestAnimatedGIFSurfacesFrameCount(t *testing.T) {
	img, err := DecodeBytes(makeAnimGIF(t, 2, 4, 4, 200))
	if err != nil || img.Metadata().FrameCount != 2 {
		t.Fatalf("FrameCount=%d err=%v, want 2", img.Metadata().FrameCount, err)
	}
}

func TestAnimatedGIFFrameCountIsCheap(t *testing.T) {
	raw := makeAnimGIF(t, 100, 64, 64, 2)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	img, err := DecodeBytes(raw)
	runtime.ReadMemStats(&after)
	if err != nil || img.Metadata().FrameCount != 100 {
		t.Fatalf("FrameCount=%d err=%v", img.Metadata().FrameCount, err)
	}
	if delta := after.TotalAlloc - before.TotalAlloc; delta > 200_000 {
		t.Errorf("FrameCount allocated %d bytes, want <=200k", delta)
	}
}

func TestDerivePreservesFrameCount(t *testing.T) {
	img, err := DecodeBytes(makeAnimGIF(t, 3, 8, 8, 80))
	if err != nil || img.Metadata().FrameCount != 3 {
		t.Fatalf("initial FrameCount=%d err=%v", img.Metadata().FrameCount, err)
	}
	for _, step := range []struct {
		name string
		fn   func(*Image) *Image
	}{
		{"AutoOrient", func(i *Image) *Image { return i.AutoOrient() }},
		{"Resize", func(i *Image) *Image { return i.Resize(8, 0) }},
		{"Rotate", func(i *Image) *Image { return i.Rotate(0) }},
		{"Flip", func(i *Image) *Image { return i.Flip() }},
		{"Modulate", func(i *Image) *Image { return i.Modulate(Modulation{Brightness: Float64(1.0)}) }},
	} {
		t.Run(step.name, func(t *testing.T) {
			if got := step.fn(img).Metadata().FrameCount; got != 3 {
				t.Errorf("%s.FrameCount = %d, want 3", step.name, got)
			}
		})
	}
}

func TestRejectAnimatedAfterChainStep(t *testing.T) {
	img, err := DecodeBytes(makeAnimGIF(t, 2, 8, 8, 200))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (VariantSet{RejectAnimated: true, Variants: []Variant{{Width: 8, Format: FormatPNG, Suffix: "a"}}}).Process(img.AutoOrient()); err == nil {
		t.Error("RejectAnimated should fire after AutoOrient")
	}
}

func TestFromImageHasNoOrientation(t *testing.T) {
	if md := FromImage(gradient(8, 8), FormatJPEG).Metadata(); md.Orientation != 0 {
		t.Errorf("orientation=%d want 0", md.Orientation)
	}
}

func TestHasAlphaDetectsInteriorPixel(t *testing.T) {
	rect, pal := stdimage.Rect(0, 0, 16, 16), color.Palette{color.White, color.Transparent}
	for _, tc := range []struct {
		name  string
		img   draw.Image
		alpha color.Color
	}{
		{"NRGBA", stdimage.NewNRGBA(rect), color.NRGBA{A: 250}},
		{"paletted", stdimage.NewPaletted(rect, pal), color.Transparent},
		{"16-bit", stdimage.NewNRGBA64(rect), color.Transparent},
		{"generic", struct{ draw.Image }{stdimage.NewRGBA(rect)}, color.Transparent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draw.Draw(tc.img, rect, stdimage.NewUniform(color.White), stdimage.Point{}, draw.Src)
			w := FromImage(tc.img, FormatPNG)
			if w.Metadata().HasAlpha {
				t.Fatal("opaque image reports alpha")
			}
			tc.img.Set(5, 5, tc.alpha)
			if !w.Metadata().HasAlpha {
				t.Error("missed interior alpha pixel")
			}
		})
	}
}

func TestMetadataFindsInteriorAlphaInNRGBA64(t *testing.T) {
	src := stdimage.NewNRGBA64(stdimage.Rect(0, 0, 6, 6))
	for y := range 6 {
		for x := range 6 {
			src.SetNRGBA64(x, y, color.NRGBA64{A: 0xffff})
		}
	}
	src.SetNRGBA64(1, 2, color.NRGBA64{A: 0x8000})
	if !FromImage(src, FormatPNG).Metadata().HasAlpha {
		t.Error("missed interior translucent pixel")
	}
}

func TestHasAlphaIgnoresOutOfBoundsForSubImage(t *testing.T) {
	parent := stdimage.NewNRGBA(stdimage.Rect(0, 0, 16, 16))
	for y := 6; y < 10; y++ {
		for x := 6; x < 10; x++ {
			parent.SetNRGBA(x, y, color.NRGBA{200, 200, 200, 0xFF})
		}
	}
	if FromImage(parent.SubImage(stdimage.Rect(6, 6, 10, 10)), FormatPNG).Metadata().HasAlpha {
		t.Error("opaque SubImage reported HasAlpha=true")
	}
}

func TestMetadataReflectsDimensions(t *testing.T) {
	if m := FromImage(gradient(40, 30), FormatPNG).Metadata(); m.Width != 40 || m.Height != 30 || m.Format != FormatPNG {
		t.Fatalf("Metadata = %+v", m)
	}
}

func TestEXIFOrientationParsedFromJPEG(t *testing.T) {
	img, err := DecodeBytes(insertExifAPP1(encodeJPEG(t, solidRGBA(4, 4, color.RGBA{10, 20, 30, 255}), 85), 6))
	if err != nil || img.Metadata().Orientation != 6 || img.AutoOrient().Metadata().Orientation != 0 {
		t.Fatalf("EXIF orientation failed: err=%v", err)
	}
}

func TestOrientationAfterFillBytes(t *testing.T) {
	t.Parallel()
	plain := encodeJPEG(t, solidRGBA(4, 4, color.RGBA{10, 20, 30, 255}), 85)
	for _, fill := range []int{1, 3} {
		withExif := insertExifAPP1(plain, 6)
		padded := append(append(bytes.Clone(withExif[:2]), bytes.Repeat([]byte{0xFF}, fill)...), withExif[2:]...)
		if _, err := DecodeBytes(padded); err != nil {
			t.Fatalf("padded JPEG decode: %v", err)
		}
		if got := readJPEGOrientation(padded); got != 6 {
			t.Errorf("%d fill byte(s): orientation=%d want 6", fill, got)
		}
	}
}

func TestSweepImageOrientationsMapPixels(t *testing.T) {
	const w, h = 3, 2
	src := distinctPixels(w, h)
	want := map[int]func(x, y int) (int, int){
		1: func(x, y int) (int, int) { return x, y },
		2: func(x, y int) (int, int) { return w - 1 - x, y },
		3: func(x, y int) (int, int) { return w - 1 - x, h - 1 - y },
		4: func(x, y int) (int, int) { return x, h - 1 - y },
		5: func(x, y int) (int, int) { return y, x },
		6: func(x, y int) (int, int) { return h - 1 - y, x },
		7: func(x, y int) (int, int) { return h - 1 - y, w - 1 - x },
		8: func(x, y int) (int, int) { return y, w - 1 - x },
	}
	for k, to := range want {
		img := FromImage(src, FormatJPEG)
		img.orient = k
		out := img.AutoOrient()
		if out.Metadata().Orientation != 0 {
			t.Fatalf("orientation %d not cleared", k)
		}
		assertMapped(t, fmt.Sprintf("orientation %d", k), src, out, to)
	}
	img := FromImage(src, FormatPNG)
	assertMapped(t, "Rotate(100)", src, img.Rotate(100), want[6])
	assertMapped(t, "Rotate(-90)", src, img.Rotate(-90), want[8])
}

func TestSweepImageChainKeepsOrientationAndConfig(t *testing.T) {
	img, err := DecodeBytesWithConfig(insertExifAPP1(encodeJPEG(t, solidRGBA(4, 4, color.RGBA{10, 20, 30, 255}), 85), 6), Config{MaxPixels: 100})
	if err != nil {
		t.Fatal(err)
	}
	flipped := img.Flip()
	if flipped.Metadata().Orientation != 6 || !errors.Is(flipped.checkResize(20, 20), ErrTargetTooLarge) {
		t.Fatal("Flip lost orientation or config")
	}
}

func TestGuideThumbnailIsUprightAndKeepsItsProportions(t *testing.T) {
	guide, err := os.ReadFile("../docs/content/image.md")
	if err != nil {
		t.Fatal(err)
	}
	if want := "img.AutoOrient().Resize(400, 400, image.WithFit(image.FitInside)).JPEG(image.JPEGOptions{Quality: 85}).Bytes()"; !strings.Contains(string(guide), want) {
		t.Fatalf("guide example changed")
	}
	img, err := DecodeBytes(insertExifAPP1(encodeJPEG(t, stdimage.NewRGBA(stdimage.Rect(0, 0, 80, 40)), 85), 6))
	if err != nil {
		t.Fatal(err)
	}
	thumb, err := img.AutoOrient().Resize(400, 400, WithFit(FitInside)).JPEG(JPEGOptions{Quality: 85}).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecodeBytes(thumb); err != nil || got.Bounds().Dx() != 200 || got.Bounds().Dy() != 400 {
		t.Errorf("thumb=%v err=%v, want 200x400", got.Bounds(), err)
	}
}

var _ = binary.BigEndian
