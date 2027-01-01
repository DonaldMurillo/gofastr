package image

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	xdraw "golang.org/x/image/draw"
	stdimage "image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const refHash = "LEHV6nWB2yk8pyo0adR*.7kCMdnj"

func assertNear(t *testing.T, got, want, tol int, label string) {
	t.Helper()
	if d := got - want; d > tol || d < -tol {
		t.Errorf("%s = %d, want %d±%d", label, got, want, tol)
	}
}

func TestBlurHashSolidRed1x1(t *testing.T) {
	if hash, err := FromImage(solidRGBA(4, 4, color.RGBA{255, 0, 0, 255}), FormatPNG).BlurHash(1, 1); err != nil || hash != "00TI:j" {
		t.Fatalf("BlurHash=%q err=%v, want 00TI:j", hash, err)
	}
}

func TestBlurHashSolidRed4x3(t *testing.T) {
	hash, err := FromImage(solidRGBA(8, 6, color.RGBA{255, 0, 0, 255}), FormatPNG).BlurHash(4, 3)
	if err != nil || len(hash) != 28 || hash[0] != 'L' {
		t.Fatalf("hash=%q err=%v", hash, err)
	}
	for _, c := range []byte(hash) {
		if !strings.ContainsRune(base83Alphabet, rune(c)) {
			t.Fatalf("non-base83 char %q in %q", c, hash)
		}
	}
}

func TestBlurHashLengthIsCorrect(t *testing.T) {
	src := FromImage(gradient(32, 24), FormatPNG)
	for _, c := range []struct{ x, y, want int }{{1, 1, 6}, {4, 3, 28}, {9, 9, 6 + (9*9-1)*2}} {
		if hash, err := src.BlurHash(c.x, c.y); err != nil || len(hash) != c.want {
			t.Fatalf("BlurHash(%d,%d) len=%d err=%v want %d", c.x, c.y, len(hash), err, c.want)
		}
	}
}

func TestBlurHashAutoResizeBoundsAllocation(t *testing.T) {
	for _, tc := range []struct {
		name string
		w, h int
	}{{"large-input", 512, 512}, {"portrait-caps-longest-side", 100, 1000}} {
		t.Run(tc.name, func(t *testing.T) {
			src := FromImage(gradient(tc.w, tc.h), FormatPNG)
			runtime.GC()
			var b, a runtime.MemStats
			runtime.ReadMemStats(&b)
			hash, err := src.BlurHash(4, 3)
			runtime.ReadMemStats(&a)
			if err != nil || len(hash) != 28 || a.TotalAlloc-b.TotalAlloc > 1_500_000 {
				t.Fatalf("hash len=%d err=%v alloc=%d", len(hash), err, a.TotalAlloc-b.TotalAlloc)
			}
		})
	}
}

func TestBlurHashAutoResizeDoesNotUpscaleSkinnyInput(t *testing.T) {
	src := FromImage(gradient(10, 200), FormatPNG)
	runtime.GC()
	var b, a runtime.MemStats
	runtime.ReadMemStats(&b)
	_, err := src.BlurHash(4, 3)
	runtime.ReadMemStats(&a)
	if err != nil || a.TotalAlloc-b.TotalAlloc > 1_500_000 {
		t.Fatalf("skinny BlurHash err=%v alloc=%d", err, a.TotalAlloc-b.TotalAlloc)
	}
}

func TestBlurHashRejectsTooFewSamples(t *testing.T) {
	src := FromImage(solidRGBA(2, 2, color.RGBA{100, 50, 200, 255}), FormatPNG)
	if _, err := src.BlurHash(4, 3); err == nil {
		t.Error("expected error: 2x2 < 4x3")
	}
	if _, err := src.BlurHash(2, 2); err != nil {
		t.Errorf("2x2 failed: %v", err)
	}
}

func TestBlurHashRejectsBadComponents(t *testing.T) {
	src := FromImage(solidRGBA(4, 4, color.RGBA{0, 0, 0, 255}), FormatPNG)
	if _, err := src.BlurHash(0, 4); err == nil {
		t.Fatal("accepted xComp=0")
	}
	if _, err := src.BlurHash(4, 10); err == nil {
		t.Fatal("accepted yComp=10")
	}
}

func TestBlurHashRanges(t *testing.T) {
	img := FromImage(gradient(32, 32), FormatPNG)
	for _, c := range []struct {
		x, y int
		ok   bool
	}{{1, 1, true}, {9, 9, true}, {10, 9, false}, {0, 0, false}, {-1, 5, false}} {
		if _, err := img.BlurHash(c.x, c.y); (err == nil) != c.ok {
			t.Errorf("BlurHash(%d,%d) err=%v want ok=%v", c.x, c.y, err, c.ok)
		}
	}
	one := FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 1, 1)), FormatPNG)
	if _, err := one.BlurHash(4, 3); err == nil {
		t.Error("1x1 accepted (4,3)")
	}
	if _, err := one.BlurHash(1, 1); err != nil {
		t.Errorf("1x1 rejected (1,1): %v", err)
	}
}

func TestDecodeBlurHashRefVector(t *testing.T) {
	img, err := DecodeBlurHash(refHash, BlurHashRenderConfig{Width: 32, Height: 32})
	if err != nil {
		t.Fatal(err)
	}
	b := img.img.Bounds()
	if b.Dx() != 32 || b.Dy() != 32 {
		t.Fatalf("dims=%v, want 32x32", b)
	}
	for y := range b.Dy() {
		for x := range b.Dx() {
			if _, _, _, a := img.img.At(x, y).RGBA(); a != 0xffff {
				t.Fatalf("pixel (%d,%d) alpha=%d", x, y, a)
			}
		}
	}
}

func TestDecodeBlurHashDCIsAverage(t *testing.T) {
	hash, err := FromImage(solidRGBA(64, 64, color.RGBA{12, 200, 90, 255}), FormatPNG).BlurHash(4, 3)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeBlurHash(hash, BlurHashRenderConfig{Width: 8, Height: 8})
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := got.img.At(4, 4).RGBA()
	assertNear(t, int(r>>8), 12, 4, "R")
	assertNear(t, int(g>>8), 200, 4, "G")
	assertNear(t, int(b>>8), 90, 4, "B")
}

func TestDecodeBlurHashRoundTripsGradient(t *testing.T) {
	src, err := NewGradient(64, 64, "#000000", "#FFFFFF")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := src.BlurHash(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeBlurHash(hash, BlurHashRenderConfig{Width: 16, Height: 16})
	if err != nil {
		t.Fatal(err)
	}
	tl, _, _, _ := got.img.At(1, 1).RGBA()
	br, _, _, _ := got.img.At(14, 14).RGBA()
	if tl >= br {
		t.Fatalf("gradient direction lost: tl=%d br=%d", tl>>8, br>>8)
	}
}

func TestDecodeBlurHashPunchIncreasesContrast(t *testing.T) {
	src, err := NewGradient(64, 64, "#202020", "#E0E0E0")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := src.BlurHash(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	spread := func(punch float64) int {
		img, err := DecodeBlurHash(hash, BlurHashRenderConfig{Width: 16, Height: 16, Punch: punch})
		if err != nil {
			t.Fatal(err)
		}
		lo, _, _, _ := img.img.At(1, 1).RGBA()
		hi, _, _, _ := img.img.At(14, 14).RGBA()
		return int(hi>>8) - int(lo>>8)
	}
	if spread(3) <= spread(1) {
		t.Fatal("punch=3 did not exceed punch=1")
	}
}

func TestDecodeBlurHashRejectsMalformed(t *testing.T) {
	for _, tc := range []struct{ name, hash string }{
		{"empty", ""}, {"too short", "LEH"}, {"truncated", refHash[:27]}, {"overlong", refHash + "X"},
		{"invalid base83 char", strings.Replace(refHash, "L", "\\", 1)}, {"non-ascii", "LEHV6nWB2yk8pyo0adR*.7kCMdn€"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeBlurHash(tc.hash, BlurHashRenderConfig{}); err == nil {
				t.Fatalf("accepted %q", tc.hash)
			}
		})
	}
}

func TestDecodeBlurHashRejectsOutOfRangeFields(t *testing.T) {
	wrap := func(value, digits int) string { return string(appendBase83(nil, value, digits)) }
	for _, hash := range []string{wrap(81, 1) + strings.Repeat("0", 23), "00" + wrap(1<<24, 4), "100000" + wrap(19*19*19, 2)} {
		if _, err := DecodeBlurHash(hash, BlurHashRenderConfig{}); err == nil {
			t.Errorf("accepted malformed blurhash %q", hash)
		}
	}
}

func TestSweepImageBlurHashInvalidLastByte(t *testing.T) {
	if _, err := DecodeBlurHash(refHash[:len(refHash)-1]+"\\", BlurHashRenderConfig{}); err == nil {
		t.Fatal("invalid last byte decoded")
	}
}

func TestDecodeBlurHashEnforcesDimCaps(t *testing.T) {
	for _, cfg := range []BlurHashRenderConfig{{Width: MaxBlurHashRenderSize + 1}, {Height: MaxBlurHashRenderSize + 1}, {Width: -1}} {
		if _, err := DecodeBlurHash(refHash, cfg); err == nil {
			t.Fatalf("accepted bad dims %+v", cfg)
		}
	}
}

func TestDecodeBlurHashDefaultsDims(t *testing.T) {
	img, err := DecodeBlurHash(refHash, BlurHashRenderConfig{})
	if err != nil || img.img.Bounds().Dx() != DefaultBlurHashRenderSize || img.img.Bounds().Dy() != DefaultBlurHashRenderSize {
		t.Fatalf("default dims err=%v bounds=%v", err, img.img.Bounds())
	}
}

func TestDecodeBlurHashComposesWithEncoders(t *testing.T) {
	img, err := DecodeBlurHash(refHash, BlurHashRenderConfig{Width: 16, Height: 16})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := img.JPEG(JPEGOptions{Quality: 50}).Bytes(); err != nil {
		t.Fatal(err)
	}
	if _, err := img.PNG().Bytes(); err != nil {
		t.Fatal(err)
	}
}

func TestSweepImageBlurHashKeepsContrast(t *testing.T) {
	src := stdimage.NewRGBA(stdimage.Rect(0, 0, 32, 32))
	for y := range 32 {
		for x := range 32 {
			c := color.Black
			if x >= 16 {
				c = color.White
			}
			src.Set(x, y, c)
		}
	}
	hash, err := FromImage(src, FormatPNG).BlurHash(4, 1)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeBlurHash(hash, BlurHashRenderConfig{Width: 32, Height: 1})
	if err != nil {
		t.Fatal(err)
	}
	l, _, _, _ := got.GoImage().At(2, 0).RGBA()
	r, _, _, _ := got.GoImage().At(29, 0).RGBA()
	if l>>8 > 125 || r>>8 < 222 {
		t.Fatalf("left=%d right=%d", l>>8, r>>8)
	}
}

func TestSweepImageBlurHashReencodesReference(t *testing.T) {
	img, err := DecodeBlurHash(refHash, BlurHashRenderConfig{Width: 64, Height: 64})
	if err != nil {
		t.Fatal(err)
	}
	got, err := img.BlurHash(4, 3)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := decodeBlurHashComponents(got, 1)
	b, _ := decodeBlurHashComponents(refHash, 1)
	worst := 0.0
	for k := range b.factors {
		for c := range 3 {
			worst = max(worst, math.Abs(a.factors[k][c]-b.factors[k][c]))
		}
	}
	if worst > 0.027 {
		t.Fatalf("drift %f on %s", worst, got)
	}
}

func checkBlurHashRejectAlloc(t *testing.T, size int) {
	t.Helper()
	hash := strings.Repeat("0", size)
	measured := testing.Benchmark(func(bench *testing.B) {
		for bench.Loop() {
			if _, err := DecodeBlurHash(hash, BlurHashRenderConfig{Width: 1, Height: 1}); err == nil {
				bench.Fatal("oversized hash accepted")
			}
		}
	})
	if measured.AllocedBytesPerOp() > 1024 {
		t.Fatalf("size %d allocated %d B/op", size, measured.AllocedBytesPerOp())
	}
}

func TestBlurHashLengthBoundsAllocations(t *testing.T) {
	for _, size := range []int{167, 1024, 65536} {
		t.Run(fmt.Sprint(size), func(t *testing.T) { checkBlurHashRejectAlloc(t, size) })
	}
	hash, err := FromImage(solidRGBA(9, 9, color.RGBA{32, 64, 128, 255}), FormatPNG).BlurHash(9, 9)
	if err != nil || len(hash) != 166 {
		t.Fatalf("9x9 hash len=%d err=%v", len(hash), err)
	}
	if _, err := DecodeBlurHash(hash, BlurHashRenderConfig{Width: 1, Height: 1}); err != nil {
		t.Fatalf("max legal hash rejected: %v", err)
	}
}

func TestBlurHashDataURL(t *testing.T) {
	FlushBlurHashCache()
	if durl, err := BlurHashDataURL(refHash, BlurHashRenderConfig{}); err != nil || !strings.HasPrefix(durl, "data:image/jpeg;base64,") || len(durl) > 2048 {
		t.Fatalf("BlurHashDataURL err=%v len=%d", err, len(durl))
	}
}

func TestBlurHashDataURLPNGFormat(t *testing.T) {
	FlushBlurHashCache()
	if durl, err := BlurHashDataURL(refHash, BlurHashRenderConfig{Format: FormatPNG}); err != nil || !strings.HasPrefix(durl, "data:image/png;base64,") {
		t.Fatalf("PNG DataURL err=%v", err)
	}
}

func TestBlurHashDataURLPropagatesDecodeError(t *testing.T) {
	FlushBlurHashCache()
	if _, err := BlurHashDataURL("not-a-hash", BlurHashRenderConfig{}); err == nil || BlurHashCacheLen() != 0 {
		t.Fatalf("expected error and empty cache, err=%v len=%d", err, BlurHashCacheLen())
	}
}

func TestBlurHashDataURLCachesByKey(t *testing.T) {
	FlushBlurHashCache()
	first, err := BlurHashDataURL(refHash, BlurHashRenderConfig{Width: 16, Height: 16})
	if err != nil || BlurHashCacheLen() != 1 {
		t.Fatalf("first err=%v len=%d", err, BlurHashCacheLen())
	}
	if second, err := BlurHashDataURL(refHash, BlurHashRenderConfig{Width: 16, Height: 16}); err != nil || first != second || BlurHashCacheLen() != 1 {
		t.Fatalf("repeat err=%v len=%d", err, BlurHashCacheLen())
	}
	for _, cfg := range []BlurHashRenderConfig{
		{Width: 24, Height: 16}, {Width: 16, Height: 24}, {Width: 16, Height: 16, Punch: 2},
		{Width: 16, Height: 16, Format: FormatPNG}, {Width: 16, Height: 16, Quality: 90},
	} {
		if _, err := BlurHashDataURL(refHash, cfg); err != nil {
			t.Fatal(err)
		}
	}
	if BlurHashCacheLen() != 6 {
		t.Errorf("cache len=%d, want 6", BlurHashCacheLen())
	}
}

func TestBlurHashCacheEvictsAtCapacity(t *testing.T) {
	t.Cleanup(func() { SetBlurHashCacheSize(defaultBlurHashCacheSize) })
	SetBlurHashCacheSize(4)
	for w := 10; w < 20; w++ {
		if _, err := BlurHashDataURL(refHash, BlurHashRenderConfig{Width: w, Height: 16}); err != nil {
			t.Fatal(err)
		}
	}
	if BlurHashCacheLen() > 4 {
		t.Errorf("cache len=%d > 4", BlurHashCacheLen())
	}
}

func TestSetBlurHashCacheSizeZeroDisables(t *testing.T) {
	t.Cleanup(func() { SetBlurHashCacheSize(defaultBlurHashCacheSize) })
	SetBlurHashCacheSize(0)
	if durl, err := BlurHashDataURL(refHash, BlurHashRenderConfig{}); err != nil || durl == "" || BlurHashCacheLen() != 0 {
		t.Fatalf("disabled cache err=%v empty=%v len=%d", err, durl == "", BlurHashCacheLen())
	}
}

func TestBlurHashDataURLConcurrent(t *testing.T) {
	FlushBlurHashCache()
	t.Cleanup(func() { SetBlurHashCacheSize(defaultBlurHashCacheSize) })
	SetBlurHashCacheSize(8)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			if _, err := BlurHashDataURL(refHash, BlurHashRenderConfig{Width: 16 + i%6, Height: 16}); err != nil {
				t.Errorf("BlurHashDataURL: %v", err)
			}
		})
	}
	wg.Wait()
}

func TestSweepImageBlurHashDataURLDefaultsAndShrink(t *testing.T) {
	t.Cleanup(func() { SetBlurHashCacheSize(defaultBlurHashCacheSize); FlushBlurHashCache() })
	FlushBlurHashCache()
	def, err1 := BlurHashDataURL(refHash, BlurHashRenderConfig{})
	q50, err2 := BlurHashDataURL(refHash, BlurHashRenderConfig{Quality: 50})
	if err1 != nil || err2 != nil || def != q50 {
		t.Fatalf("default != q50: %v %v", err1, err2)
	}
	for w := 1; w <= 5; w++ {
		if _, err := BlurHashDataURL(refHash, BlurHashRenderConfig{Width: w}); err != nil {
			t.Fatal(err)
		}
	}
	SetBlurHashCacheSize(2)
	if n := BlurHashCacheLen(); n != 2 {
		t.Fatalf("shrunk cache len=%d want 2", n)
	}
}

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

func discardSink(VariantHeader, io.Reader) error { return nil }

func (i *Image) withMaxPixels(n int64) *Image {
	c := *i
	c.cfg.MaxPixels = n
	return &c
}

type boundsOnly struct{ r stdimage.Rectangle }

func (b boundsOnly) ColorModel() color.Model    { return color.RGBAModel }
func (b boundsOnly) Bounds() stdimage.Rectangle { return b.r }
func (b boundsOnly) At(int, int) color.Color    { return color.RGBA{} }

func longBase() string {
	token := "_1730419200000000000_0123456789abcdef"
	return strings.Repeat("é", (MaxVariantNameBytes-len(token))/2) + "x" + token
}

func nameFitSet() VariantSet {
	return VariantSet{
		BaseName: longBase(),
		Variants: []Variant{
			{Width: 8, Format: FormatJPEG, Suffix: "sm"},
			{Width: 16, Format: FormatPNG, Suffix: "thumbnail"},
			{Width: 12, Format: FormatJPEG},
		},
	}
}

func TestVariantSetEmptyOK(t *testing.T) {
	res, err := VariantSet{}.Process(FromImage(gradient(40, 30), FormatPNG))
	if err != nil || len(res.Variants) != 0 || res.Placeholder != "" || res.BlurHash != "" || res.SourceWidth != 40 || res.SourceHeight != 30 {
		t.Fatalf("unexpected empty VariantSet result: %+v err=%v", res, err)
	}
}

func TestVariantSetProducesEachVariant(t *testing.T) {
	res, err := VariantSet{
		BaseName: "photo",
		Variants: []Variant{{Width: 100, Format: FormatJPEG, Quality: 80, Suffix: "sm"}, {Width: 200, Format: FormatPNG}, {Width: 50, Format: FormatGIF}},
	}.Process(FromImage(gradient(400, 300), FormatPNG))
	if err != nil || len(res.Variants) != 3 {
		t.Fatalf("Process: len=%d err=%v", len(res.Variants), err)
	}
	want := []struct {
		name, mime string
		width      int
		format     Format
	}{
		{"photo-sm.jpg", "image/jpeg", 100, FormatJPEG},
		{"photo-200.png", "image/png", 200, FormatPNG},
		{"photo-50.gif", "image/gif", 50, FormatGIF},
	}
	for i, v := range res.Variants {
		w := want[i]
		if v.Name != w.name || v.MIME != w.mime || v.Width != w.width || v.Format != w.format || len(v.Bytes) == 0 {
			t.Errorf("variants[%d] = %+v, want %+v", i, v, w)
		}
		if dec, err := DecodeBytes(v.Bytes); err != nil || dec.Format() != v.Format || dec.Bounds().Dx() != v.Width {
			t.Errorf("variants[%d] re-decode err=%v", i, err)
		}
	}
}

func TestVariantSetPlaceholderAndBlurHash(t *testing.T) {
	res, err := VariantSet{Placeholder: &PlaceholderOptions{Width: 16}, BlurHashX: 4, BlurHashY: 3}.Process(FromImage(gradient(200, 150), FormatPNG))
	if err != nil || !strings.HasPrefix(res.Placeholder, "data:image/jpeg;base64,") || len(res.BlurHash) != 28 || res.BlurHash[0] != 'L' {
		t.Fatalf("Process: err=%v hash=%q", err, res.BlurHash)
	}
}

func TestVariantSetRejectsHalfBlurHash(t *testing.T) {
	if _, err := (VariantSet{BlurHashX: 4}).Process(FromImage(solidRGBA(8, 8, color.RGBA{1, 2, 3, 4}), FormatPNG)); err == nil {
		t.Fatal("accepted half BlurHash")
	}
}

func TestVariantSetRejectsZeroWidth(t *testing.T) {
	if _, err := (VariantSet{Variants: []Variant{{Width: 0, Format: FormatJPEG}}}).Process(FromImage(solidRGBA(8, 8, color.RGBA{1, 2, 3, 4}), FormatPNG)); err == nil {
		t.Fatal("accepted Width=0")
	}
}

func TestVariantSetRejectsUnknownFormat(t *testing.T) {
	if _, err := (VariantSet{Variants: []Variant{{Width: 64, Format: FormatUnknown}}}).Process(FromImage(solidRGBA(8, 8, color.RGBA{1, 2, 3, 4}), FormatPNG)); err == nil {
		t.Fatal("accepted FormatUnknown")
	}
}

func TestVariantSetEmitsWebPLossless(t *testing.T) {
	res, err := VariantSet{Variants: []Variant{{Width: 32, Format: FormatWebP}}}.Process(FromImage(gradient(64, 48), FormatPNG))
	if err != nil || len(res.Variants) != 1 || res.Variants[0].MIME != "image/webp" {
		t.Fatalf("Process: %+v err=%v", res.Variants, err)
	}
	if dec, err := DecodeBytes(res.Variants[0].Bytes); err != nil || dec.Format() != FormatWebP || dec.Bounds().Dx() != 32 {
		t.Fatalf("re-decode WebP: err=%v", err)
	}
}

func TestVariantSetProcessToStreams(t *testing.T) {
	set := VariantSet{
		BaseName:    "photo",
		Variants:    []Variant{{Width: 100, Format: FormatJPEG, Quality: 80, Suffix: "sm"}, {Width: 200, Format: FormatPNG, Suffix: "md"}},
		Placeholder: &PlaceholderOptions{Width: 16}, BlurHashX: 4, BlurHashY: 3,
	}
	var names []string
	var sizes []int
	sr, err := set.ProcessTo(FromImage(gradient(200, 150), FormatPNG), func(h VariantHeader, r io.Reader) error {
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		names, sizes = append(names, h.Name), append(sizes, len(data))
		return nil
	})
	if err != nil || len(names) != 2 || names[0] != "photo-sm.jpg" || names[1] != "photo-md.png" || sizes[0] == 0 || sizes[1] == 0 ||
		!strings.HasPrefix(sr.Placeholder, "data:image/jpeg;base64,") || len(sr.BlurHash) != 28 {
		t.Fatalf("ProcessTo: err=%v names=%v sizes=%v hash=%q", err, names, sizes, sr.BlurHash)
	}
}

func TestVariantSetProcessToStopsOnSinkError(t *testing.T) {
	set := VariantSet{Variants: []Variant{{Width: 32, Format: FormatJPEG, Suffix: "a"}, {Width: 16, Format: FormatJPEG, Suffix: "b"}}}
	calls := 0
	if _, err := set.ProcessTo(FromImage(gradient(64, 48), FormatPNG), func(VariantHeader, io.Reader) error { calls++; return errors.New("sink boom") }); err == nil || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

func TestVariantSetRejectAnimated(t *testing.T) {
	img, err := DecodeBytes(makeAnimGIF(t, 2, 8, 8, 200))
	if err != nil {
		t.Fatal(err)
	}
	v := []Variant{{Width: 8, Format: FormatPNG, Suffix: "a"}}
	if _, err := (VariantSet{Variants: v}).Process(img); err != nil {
		t.Errorf("default Process rejected animated: %v", err)
	}
	if _, err := (VariantSet{RejectAnimated: true, Variants: v}).Process(img); !errors.Is(err, ErrAnimatedSource) {
		t.Errorf("Process err=%v want ErrAnimatedSource", err)
	}
	if _, err := (VariantSet{RejectAnimated: true, Variants: v}).ProcessTo(img, discardSink); !errors.Is(err, ErrAnimatedSource) {
		t.Errorf("ProcessTo err=%v want ErrAnimatedSource", err)
	}
}

func TestVariantSetRejectsExcessiveVariants(t *testing.T) {
	src, excess := FromImage(gradient(64, 48), FormatPNG), make([]Variant, 100)
	for i := range excess {
		excess[i] = Variant{Width: 16, Format: FormatPNG, Suffix: strconv.Itoa(i)}
	}
	if _, err := (VariantSet{Variants: excess}).Process(src); err == nil || !strings.Contains(err.Error(), "too many variants") {
		t.Errorf("Process err=%v", err)
	}
	if _, err := (VariantSet{Variants: excess}).ProcessTo(src, discardSink); err == nil || !strings.Contains(err.Error(), "too many variants") {
		t.Errorf("ProcessTo err=%v", err)
	}
}

func TestBlurHashParityAcrossPaths(t *testing.T) {
	src := FromImage(gradient(256, 256), FormatPNG)
	direct, err := src.BlurHash(4, 3)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := (VariantSet{BlurHashX: 4, BlurHashY: 3}).Process(src); err != nil || res.BlurHash != direct {
		t.Fatalf("hash=%q want %q err=%v", res.BlurHash, direct, err)
	}
}

func TestProcessToReleasesIntermediatesBetweenVariants(t *testing.T) {
	if testing.Short() {
		t.Skip("memory test")
	}
	src := FromImage(gradient(1024, 1024), FormatPNG)
	drain := func(_ VariantHeader, r io.Reader) error { _, _ = io.ReadAll(r); runtime.GC(); return nil }
	if _, err := (VariantSet{Variants: []Variant{{Width: 512, Format: FormatPNG, Suffix: "a"}}}).ProcessTo(src, drain); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := VariantSet{Variants: []Variant{
		{Width: 1024, Format: FormatPNG, Suffix: "a"}, {Width: 800, Format: FormatPNG, Suffix: "b"},
		{Width: 600, Format: FormatPNG, Suffix: "c"}, {Width: 400, Format: FormatPNG, Suffix: "d"}, {Width: 200, Format: FormatPNG, Suffix: "e"},
	}}.ProcessTo(src, drain)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if growth := int64(after.HeapInuse) - int64(before.HeapInuse); growth > 3*1024*1024*4 {
		t.Errorf("ProcessTo retained %d bytes", growth)
	}
}

func TestProcessToDoesNotUpscaleByDefault(t *testing.T) {
	src := FromImage(solidRGBA(16, 16, color.RGBA{10, 20, 30, 255}), FormatPNG)
	var widths []int
	_, err := VariantSet{Variants: []Variant{{Width: 2048, Format: FormatPNG, Suffix: "big"}}}.ProcessTo(src, func(h VariantHeader, r io.Reader) error {
		widths = append(widths, h.Width)
		_, _ = io.ReadAll(r)
		return nil
	})
	if err != nil || len(widths) != 1 || widths[0] != 16 {
		t.Fatalf("widths=%v err=%v", widths, err)
	}
}

func TestProcessToAllowUpscaleOptsBackIn(t *testing.T) {
	src := FromImage(solidRGBA(16, 16, color.RGBA{10, 20, 30, 255}), FormatPNG)
	var widths []int
	_, err := VariantSet{AllowUpscale: true, Variants: []Variant{{Width: 64, Format: FormatPNG, Suffix: "big"}}}.ProcessTo(src, func(h VariantHeader, r io.Reader) error {
		widths = append(widths, h.Width)
		_, _ = io.ReadAll(r)
		return nil
	})
	if err != nil || len(widths) != 1 || widths[0] != 64 {
		t.Fatalf("widths=%v err=%v", widths, err)
	}
}

func TestOneShotReaderImplementsWriterTo(t *testing.T) {
	checked := false
	_, err := (VariantSet{Variants: []Variant{{Width: 32, Format: FormatPNG, Suffix: "a"}}}).ProcessTo(FromImage(gradient(64, 48), FormatPNG), func(_ VariantHeader, r io.Reader) error {
		if _, ok := r.(io.WriterTo); !ok {
			t.Error("sink reader lacks io.WriterTo")
		}
		checked = true
		_, _ = io.Copy(io.Discard, r)
		return nil
	})
	if err != nil || !checked {
		t.Fatalf("err=%v checked=%v", err, checked)
	}
}

func TestProcessToSinkReaderInvalidAfterReturn(t *testing.T) {
	var stashed io.Reader
	set := VariantSet{Variants: []Variant{{Width: 32, Format: FormatPNG, Suffix: "a"}, {Width: 16, Format: FormatPNG, Suffix: "b"}}}
	if _, err := set.ProcessTo(FromImage(gradient(64, 48), FormatPNG), func(_ VariantHeader, r io.Reader) error {
		if stashed == nil {
			stashed = r
		}
		return nil
	}); err != nil || stashed == nil {
		t.Fatalf("err=%v stashed=%v", err, stashed)
	}
	if leaked, _ := io.ReadAll(stashed); len(leaked) > 0 {
		t.Errorf("leaked %d bytes", len(leaked))
	}
}

func TestVariantSetDoesNotUpscaleByDefault(t *testing.T) {
	res, err := VariantSet{Variants: []Variant{{Width: 2048, Format: FormatPNG, Suffix: "huge"}}}.Process(FromImage(solidRGBA(16, 16, color.RGBA{10, 20, 30, 255}), FormatPNG))
	if err != nil || res.Variants[0].Width != 16 {
		t.Fatalf("width=%d err=%v", res.Variants[0].Width, err)
	}
}

func TestVariantSetAllowUpscaleOptsBackIn(t *testing.T) {
	res, err := VariantSet{AllowUpscale: true, Variants: []Variant{{Width: 64, Format: FormatPNG, Suffix: "big"}}}.Process(FromImage(solidRGBA(16, 16, color.RGBA{10, 20, 30, 255}), FormatPNG))
	if err != nil || res.Variants[0].Width != 64 {
		t.Fatalf("width=%d err=%v", res.Variants[0].Width, err)
	}
}

func TestVariantSetPreservesAspect(t *testing.T) {
	res, err := VariantSet{Variants: []Variant{{Width: 80, Format: FormatPNG}}}.Process(FromImage(gradient(400, 300), FormatPNG))
	if err != nil || res.Variants[0].Height != 60 {
		t.Fatalf("height=%d err=%v", res.Variants[0].Height, err)
	}
}

func TestProcessToRejectsInvalidLaterVariant(t *testing.T) {
	src := FromImage(gradient(16, 16), FormatPNG)
	for _, tc := range []struct {
		name string
		last Variant
		want string
	}{
		{"zero width", Variant{Format: FormatPNG}, "Width must be >= 1"},
		{"unsupported format", Variant{Width: 4, Format: Format(100)}, "unsupported format"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			_, err := (VariantSet{Variants: []Variant{{Width: 8, Format: FormatPNG}, tc.last}}).ProcessTo(src, func(VariantHeader, io.Reader) error { calls++; return nil })
			if err == nil || !strings.Contains(err.Error(), tc.want) || calls != 0 {
				t.Errorf("err=%v calls=%d", err, calls)
			}
		})
	}
}

func TestProcessToUsesValidatedVariants(t *testing.T) {
	set := VariantSet{Variants: []Variant{{Width: 8, Format: FormatPNG}, {Width: 4, Format: FormatPNG}}}
	var widths []int
	_, err := set.ProcessTo(FromImage(gradient(16, 16), FormatPNG), func(h VariantHeader, _ io.Reader) error {
		widths = append(widths, h.Width)
		set.Variants[1].Width = 0
		return nil
	})
	if err != nil || len(widths) != 2 || widths[0] != 8 || widths[1] != 4 {
		t.Fatalf("widths=%v err=%v", widths, err)
	}
}

func TestProcessToChecksAllVariantOptionsBeforeSink(t *testing.T) {
	src := FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 2, 2)), FormatPNG)
	for _, set := range []VariantSet{
		{Variants: []Variant{{Width: 1, Format: FormatPNG}, {Width: 0, Format: FormatPNG}}},
		{Variants: []Variant{{Width: 1, Format: FormatPNG}, {Width: 2, Format: Format(99)}}},
		{Variants: []Variant{{Width: 1, Format: FormatPNG}}, BlurHashX: -1, BlurHashY: -1},
	} {
		deliveries := 0
		if _, err := set.ProcessTo(src, func(VariantHeader, io.Reader) error { deliveries++; return nil }); err == nil || deliveries != 0 {
			t.Errorf("err=%v deliveries=%d", err, deliveries)
		}
	}
}

func TestSweepImageHalfBlurHashRefusedBeforeAnyVariant(t *testing.T) {
	src := FromImage(solidRGBA(8, 8, color.RGBA{1, 2, 3, 4}), FormatPNG)
	for _, s := range []VariantSet{{BlurHashY: 3, Variants: []Variant{{Width: 4, Format: FormatPNG}}}, {BlurHashX: 4, Variants: []Variant{{Width: 4, Format: FormatPNG}}}} {
		calls := 0
		if _, err := s.ProcessTo(src, func(VariantHeader, io.Reader) error { calls++; return nil }); err == nil || calls != 0 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}
	}
}

func TestSweepImageEmptyBaseNameIsImage(t *testing.T) {
	res, err := VariantSet{Variants: []Variant{{Width: 4, Format: FormatJPEG}}}.Process(FromImage(solidRGBA(8, 8, color.RGBA{1, 2, 3, 255}), FormatPNG))
	if err != nil || len(res.Variants) != 1 || res.Variants[0].Name != "image-4.jpg" {
		t.Fatalf("got %+v err=%v", res.Variants, err)
	}
}

func TestSweepImageVariantQualityReachesJPEG(t *testing.T) {
	res, err := VariantSet{Variants: []Variant{
		{Width: 64, Format: FormatJPEG, Quality: 5, Suffix: "lo"},
		{Width: 64, Format: FormatJPEG, Quality: 100, Suffix: "hi"},
	}}.Process(FromImage(gradient(64, 64), FormatPNG))
	if err != nil || len(res.Variants[0].Bytes) >= len(res.Variants[1].Bytes) {
		t.Fatalf("quality 5 vs 100 failed: err=%v", err)
	}
}

func TestSweepImageProcessToRefusesWholeSetUpFront(t *testing.T) {
	src := FromImage(solidRGBA(8, 8, color.RGBA{1, 2, 3, 255}), FormatPNG)
	for name, vs := range map[string][]Variant{
		"later target too large": {{Width: 4, Format: FormatPNG, Suffix: "a"}, {Width: math.MaxInt / 2, Format: FormatPNG, Suffix: "b"}},
		"later name collides":    {{Width: 4, Format: FormatPNG, Suffix: "a"}, {Width: 6, Format: FormatPNG, Suffix: "a"}},
	} {
		calls := 0
		if _, err := (VariantSet{Variants: vs, AllowUpscale: true}).ProcessTo(src, func(VariantHeader, io.Reader) error { calls++; return nil }); err == nil || calls != 0 {
			t.Fatalf("%s: err=%v calls=%d", name, err, calls)
		}
	}
}

func TestVariantSetAtCap(t *testing.T) {
	variants := make([]Variant, MaxVariantsPerSet)
	for i := range variants {
		variants[i] = Variant{Width: 16 + (i%50)*2, Suffix: fmt.Sprint("v", i), Format: FormatPNG}
	}
	var res VariantResult
	var err error
	memDelta(t, func() { res, err = (VariantSet{Variants: variants}).Process(FromImage(gradient(128, 128), FormatPNG)) })
	if err != nil || len(res.Variants) != MaxVariantsPerSet {
		t.Fatalf("len=%d err=%v", len(res.Variants), err)
	}
}

func TestVariantQualityExtremes(t *testing.T) {
	naCast := int(math.NaN())
	res, err := VariantSet{Variants: []Variant{
		{Width: 16, Suffix: "q0", Format: FormatJPEG, Quality: -1},
		{Width: 16, Suffix: "q1", Format: FormatJPEG, Quality: 110},
		{Width: 16, Suffix: "q2", Format: FormatJPEG, Quality: naCast},
		{Width: 16, Suffix: "q3", Format: FormatJPEG, Quality: math.MinInt32},
	}}.Process(FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 32, 32)), FormatJPEG))
	if err != nil {
		t.Fatal(err)
	}
	for i, vo := range res.Variants {
		if len(vo.Bytes) == 0 {
			t.Errorf("variant %d empty", i)
		}
	}
}

func TestSinkDoesNotRead(t *testing.T) {
	calls := 0
	_, err := VariantSet{Variants: []Variant{{Width: 16, Format: FormatPNG}, {Width: 24, Format: FormatPNG}}}.ProcessTo(
		FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 32, 32)), FormatPNG), func(VariantHeader, io.Reader) error { calls++; return nil })
	if err != nil || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestSinkReads1Byte(t *testing.T) {
	var first []byte
	_, err := VariantSet{Variants: []Variant{{Width: 16, Format: FormatPNG}, {Width: 24, Format: FormatPNG}}}.ProcessTo(
		FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 32, 32)), FormatPNG), func(_ VariantHeader, r io.Reader) error {
			var b [1]byte
			if _, err := r.Read(b[:]); err != nil && err != io.EOF {
				return err
			}
			first = append(first, b[0])
			return nil
		})
	if err != nil || len(first) != 2 || first[0] != 0x89 || first[1] != 0x89 {
		t.Fatalf("first=%x err=%v", first, err)
	}
}

func TestSinkPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("expected panic to propagate")
		}
	}()
	_, _ = VariantSet{Variants: []Variant{{Width: 16, Format: FormatPNG}}}.ProcessTo(
		FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, 32, 32)), FormatPNG), func(VariantHeader, io.Reader) error { panic("sink go boom") })
}

func TestVariantSetRefusesDuplicateNames(t *testing.T) {
	src := FromImage(gradient(40, 30), FormatPNG)
	for name, vs := range map[string][]Variant{
		"same suffix":          {{Width: 10, Suffix: "x", Format: FormatJPEG}, {Width: 20, Suffix: "x", Format: FormatJPEG}},
		"suffix equals width":  {{Width: 10, Format: FormatPNG}, {Width: 20, Suffix: "10", Format: FormatPNG}},
		"same width no suffix": {{Width: 10, Format: FormatGIF}, {Width: 10, Format: FormatGIF, Quality: 50}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := CheckVariantNames(vs); err == nil || !strings.Contains(err.Error(), "Variants[0]") || !strings.Contains(err.Error(), "Variants[1]") {
				t.Fatalf("CheckVariantNames: %v", err)
			}
			if _, err := (VariantSet{Variants: vs}).Process(src); err == nil {
				t.Fatal("Process accepted duplicate names")
			}
			if _, err := (VariantSet{Variants: vs}).ProcessTo(src, discardSink); err == nil {
				t.Fatal("ProcessTo accepted duplicate names")
			}
		})
	}
	if err := CheckVariantNames([]Variant{{Width: 10, Suffix: "x", Format: FormatJPEG}, {Width: 10, Suffix: "x", Format: FormatPNG}}); err != nil {
		t.Fatal(err)
	}
}

func TestResizeTargetPastMaxPixels(t *testing.T) {
	src := FromImage(solidRGBA(8, 8, color.RGBA{1, 2, 3, 255}), FormatPNG)
	huge := []Variant{{Width: math.MaxInt / 2, Format: FormatPNG}}
	if _, err := (VariantSet{Variants: huge, AllowUpscale: true}).Process(src); !errors.Is(err, ErrTargetTooLarge) {
		t.Fatalf("Process: %v", err)
	}
	if _, err := (VariantSet{Variants: huge, AllowUpscale: true}).ProcessTo(src, discardSink); !errors.Is(err, ErrTargetTooLarge) {
		t.Fatalf("ProcessTo: %v", err)
	}
	if _, err := src.Placeholder(PlaceholderOptions{Width: 1 << 20}); !errors.Is(err, ErrTargetTooLarge) {
		t.Fatalf("Placeholder: %v", err)
	}
	small, wide := src.withMaxPixels(100), FromImage(solidRGBA(16, 1, color.RGBA{1, 2, 3, 255}), FormatPNG)
	if small.Resize(10, 10).Bounds().Dx() != 10 {
		t.Fatal("10x10 under 100px cap failed")
	}
	for name, fn := range map[string]func(){
		"over cap": func() { small.Resize(11, 10) }, "aspect overflow": func() { src.Resize(math.MaxInt, 0) },
		"fit outside huge": func() { src.Resize(math.MaxInt/4, 1, WithFit(FitOutside)) }, "area past 64 bits": func() { src.Resize(math.MaxInt/2, math.MaxInt/2) },
		"fit side past int": func() { wide.Resize(1, math.MaxInt, WithFit(FitOutside)) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if err, _ := recover().(error); !errors.Is(err, ErrTargetTooLarge) {
					t.Fatalf("panic=%v want ErrTargetTooLarge", err)
				}
			}()
			fn()
		})
	}
}

func TestSweepImageFitOutsideOverflowIsTooLarge(t *testing.T) {
	if err := FromImage(distinctPixels(1, 16), FormatPNG).checkResize(math.MaxInt/4, 1, WithFit(FitOutside)); !errors.Is(err, ErrTargetTooLarge) {
		t.Fatalf("err=%v want ErrTargetTooLarge", err)
	}
}

func TestDerivedSidePastIntRange(t *testing.T) {
	tall, wide := FromImage(boundsOnly{stdimage.Rect(0, 0, 1, math.MaxInt/2+1)}, FormatPNG), FromImage(boundsOnly{stdimage.Rect(0, 0, math.MaxInt/2+1, 1)}, FormatPNG)
	for name, err := range map[string]error{"height past int": tall.checkResize(3, 0), "height past 64 bits": tall.checkResize(4, 0), "width past 64 bits": wide.checkResize(0, 4)} {
		if !errors.Is(err, ErrTargetTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestGradientPastMaxPixels(t *testing.T) {
	if _, err := NewGradient(math.MaxInt, 2, "#000000", "#FFFFFF"); !errors.Is(err, ErrTargetTooLarge) {
		t.Fatalf("MaxInt x 2: %v", err)
	}
	if _, err := NewGradient(8193, 8192, "#000000", "#FFFFFF"); !errors.Is(err, ErrTargetTooLarge) {
		t.Fatalf("8193x8192: %v", err)
	}
}

func checkVariantNameList(t *testing.T, list []string) {
	t.Helper()
	seen, stem := map[string]bool{}, ""
	for i, n := range list {
		if len(n) > MaxVariantNameBytes || !strings.Contains(n, "_0123456789abcdef-") || !bytes.Equal([]byte(n), bytes.ToValidUTF8([]byte(n), nil)) || seen[n] {
			t.Errorf("bad variant name[%d] %q", i, n)
		}
		seen[n] = true
		s := n[:strings.LastIndex(n, "_0123456789abcdef-")]
		if stem != "" && s != stem {
			t.Errorf("inconsistent stem: %q vs %q", s, stem)
		}
		stem = s
	}
}

func TestVariantNamesFitNameLimit(t *testing.T) {
	t.Parallel()
	src, set := FromImage(gradient(20, 10), FormatPNG), nameFitSet()
	res, err := set.Process(src)
	if err != nil {
		t.Fatal(err)
	}
	var streamed, names []string
	if _, err := set.ProcessTo(src, func(h VariantHeader, r io.Reader) error {
		streamed = append(streamed, h.Name)
		_, err := io.Copy(io.Discard, r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, v := range res.Variants {
		names = append(names, v.Name)
	}
	checkVariantNameList(t, names)
	checkVariantNameList(t, streamed)
}

func TestShortBaseNameUnchanged(t *testing.T) {
	t.Parallel()
	set := nameFitSet()
	set.BaseName = "photo"
	if res, err := set.Process(FromImage(gradient(20, 10), FormatPNG)); err != nil || res.Variants[0].Name != "photo-sm.jpg" {
		t.Fatalf("name=%q err=%v", res.Variants[0].Name, err)
	}
}

func TestSuffixOverNameLimitRefused(t *testing.T) {
	t.Parallel()
	if err := CheckVariantNames([]Variant{{Width: 8, Format: FormatJPEG, Suffix: strings.Repeat("s", MaxVariantNameBytes)}}); err == nil {
		t.Fatal("accepted suffix over name limit")
	}
}

func TestSuffixLeavesRoomForToken(t *testing.T) {
	t.Parallel()
	if err := CheckVariantNames([]Variant{{Width: 8, Format: FormatJPEG, Suffix: strings.Repeat("s", MaxVariantNameBytes-6)}}); err == nil {
		t.Fatal("accepted suffix leaving 1 byte for base")
	}
	if err := CheckVariantNames([]Variant{{Width: 8, Format: FormatJPEG, Suffix: strings.Repeat("s", MaxVariantNameBytes-MinVariantBaseBytes-5)}}); err != nil {
		t.Fatalf("refused suffix leaving MinVariantBaseBytes: %v", err)
	}
}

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
		ref    xdraw.Interpolator
	}{
		{Nearest, xdraw.NearestNeighbor},
		{BiLinear, xdraw.BiLinear},
		{ApproxBiLinear, xdraw.ApproxBiLinear},
		{CatmullRom, xdraw.CatmullRom},
	}
	src := premultipliedNoise(23, 17)
	for _, r := range refs {
		for _, size := range [][2]int{{12, 8}, {7, 40}, {60, 41}, {23, 17}} {
			got := stdimage.NewRGBA(stdimage.Rect(0, 0, size[0], size[1]))
			want := stdimage.NewRGBA(got.Bounds())
			r.filter.kind.scaleRGBA(got, src)
			r.ref.Scale(want, want.Bounds(), src, src.Bounds(), xdraw.Src, nil)
			if worst := worstChannelDiff(got.Pix, want.Pix); worst > 2 {
				t.Errorf("%s to %dx%d: a channel differs from x/image by %d", r.filter.Name(), size[0], size[1], worst)
			}
			if i := colourAboveAlpha(got.Pix); i >= 0 {
				t.Errorf("%s to %dx%d: pixel %d is %v, a colour above its alpha", r.filter.Name(), size[0], size[1], i/4, got.Pix[i:i+4])
			}
		}
	}
}
