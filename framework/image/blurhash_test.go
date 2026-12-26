package image

import (
	"fmt"
	stdimage "image"
	"image/color"
	"math"
	"runtime"
	"strings"
	"sync"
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
