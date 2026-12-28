package vp8l

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"testing"

	"golang.org/x/image/webp"
)

// TestR4_DistanceSymbol_AllValues sweeps every legal distance value
// (1..2^20) and asserts the prefix-code symbol stays within the
// 40-symbol alphabet. Property test rather than spot-check. Covers
// every distinct symbol partition the lz77Symbol algorithm produces.
func TestDistanceSymbol_AllValues(t *testing.T) {
	for v := uint32(1); v <= (1 << 20); v++ {
		sym, extra := lz77Symbol(v)
		if sym >= nDistanceCodes {
			t.Fatalf("value=%d → symbol=%d, want <%d", v, sym, nDistanceCodes)
		}
		// Spec extra-bits cap: distance symbol's extra-bits is at most
		// 18 (for symbols 38/39 covering the upper half of 2^20).
		if extra.bits > 18 {
			t.Fatalf("value=%d → extra.bits=%d, want ≤18", v, extra.bits)
		}
	}
	// Pin specific spec values from the VP8L bitstream spec.
	for _, c := range []struct {
		v   uint32
		sym uint32
	}{
		{1, 0}, {2, 1}, {3, 2}, {4, 3},
		{5, 4}, {7, 5}, {9, 6}, {13, 7},
		{1 << 20, 39},
	} {
		sym, _ := lz77Symbol(c.v)
		if sym != c.sym {
			t.Errorf("lz77Symbol(%d) symbol = %d, want %d", c.v, sym, c.sym)
		}
	}
}

// TestR4_LengthSymbol_AllValues sweeps every legal length value
// (2..4096) and asserts the symbol fits inside the 24-symbol length
// alphabet. matchMaxLen guarantees the upper end.
func TestLengthSymbol_AllValues(t *testing.T) {
	for v := uint32(2); v <= matchMaxLen; v++ {
		sym, _ := lz77Symbol(v)
		if sym >= nLengthCodes {
			t.Fatalf("length=%d → symbol=%d, want <%d", v, sym, nLengthCodes)
		}
	}
}

// TestR4_DistanceSymbol_InverseProperty asserts lz77Symbol's output
// can be inverted by the spec's lz77Param formula, i.e. encode then
// decode reproduces the input. Catches off-by-one shifts in the
// symbol-to-value math.
func TestDistanceSymbol_InverseProperty(t *testing.T) {
	// Spot-check across the partitioning boundaries.
	for _, v := range []uint32{1, 4, 5, 6, 7, 8, 9, 12, 13, 16, 17, 32, 33, 100, 256, 1 << 10, 1 << 15, 1 << 20} {
		sym, extra := lz77Symbol(v)
		got := lz77Param(sym, extra.value)
		if got != v {
			t.Errorf("inverse(lz77Symbol(%d)) = %d, want %d (sym=%d extra.value=%d extra.bits=%d)",
				v, got, v, sym, extra.value, extra.bits)
		}
	}
}

// lz77Param mirrors the decoder's formula at golang.org/x/image/vp8l.
// Local copy keeps this test self-contained. It's the inverse of
// our lz77Symbol and the property test above asserts they match for
// every value across the partitioning boundaries.
func lz77Param(symbol, extra uint32) uint32 {
	if symbol < 4 {
		return symbol + 1
	}
	extraBits := (symbol - 2) >> 1
	offset := (2 + (symbol & 1)) << extraBits
	return offset + extra + 1
}

// roundTripTo encodes src and decodes via x/image/webp.
func roundTripTo(t *testing.T, src image.Image) image.Image {
	t.Helper()
	var buf bytes.Buffer
	if err := Encode(&buf, src); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	out, err := webp.Decode(&buf)
	if err != nil {
		t.Fatalf("webp.Decode: %v", err)
	}
	return out
}

func TestRoundTripTypeRGBA(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 8, 6))
	for y := range 6 {
		for x := range 8 {
			src.SetRGBA(x, y, color.RGBA{R: uint8(x * 16), G: uint8(y * 32), B: 64, A: 128})
		}
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

func TestRoundTripTypeNRGBA(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 8, 6))
	for y := range 6 {
		for x := range 8 {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 32), G: uint8(y * 40), B: 200, A: uint8(x*y) % 255})
		}
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

func TestRoundTripTypeGray(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 8, 6))
	for y := range 6 {
		for x := range 8 {
			src.SetGray(x, y, color.Gray{Y: uint8(x*y) % 255})
		}
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

func TestRoundTripTypePaletted(t *testing.T) {
	pal := color.Palette{
		color.RGBA{0, 0, 0, 255},
		color.RGBA{255, 0, 0, 255},
		color.RGBA{0, 255, 0, 255},
		color.RGBA{0, 0, 255, 255},
	}
	src := image.NewPaletted(image.Rect(0, 0, 8, 6), pal)
	for y := range 6 {
		for x := range 8 {
			src.SetColorIndex(x, y, uint8((x+y)%4))
		}
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

func TestRoundTripTypeYCbCr(t *testing.T) {
	src := image.NewYCbCr(image.Rect(0, 0, 8, 6), image.YCbCrSubsampleRatio420)
	for i := range src.Y {
		src.Y[i] = uint8(i * 13)
	}
	for i := range src.Cb {
		src.Cb[i] = 128
		src.Cr[i] = 128
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

func TestRoundTripTypeCMYK(t *testing.T) {
	src := image.NewCMYK(image.Rect(0, 0, 8, 6))
	for y := range 6 {
		for x := range 8 {
			src.SetCMYK(x, y, color.CMYK{C: uint8(x * 16), M: uint8(y * 32), Y: 100, K: 10})
		}
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

// customRGBA64Image is a user-defined image returning RGBA64-model colors,
// exercising the non-NRGBA fast-path inside sampleRGBA8.
type customRGBA64Image struct{ w, h int }

func (m *customRGBA64Image) ColorModel() color.Model { return color.RGBA64Model }
func (m *customRGBA64Image) Bounds() image.Rectangle { return image.Rect(0, 0, m.w, m.h) }
func (m *customRGBA64Image) At(x, y int) color.Color {
	return color.RGBA64{
		R: uint16(x*8000) % 65535,
		G: uint16(y*8000) % 65535,
		B: 32000,
		A: 65535,
	}
}

func TestRoundTripTypeCustomImage(t *testing.T) {
	src := &customRGBA64Image{w: 8, h: 6}
	_, err := func() (image.Image, error) {
		var buf bytes.Buffer
		if err := Encode(&buf, src); err != nil {
			return nil, err
		}
		return webp.Decode(&buf)
	}()
	if err != nil {
		t.Fatalf("custom image encode/decode: %v", err)
	}
}

// ---- extreme aspect ratios ----

func TestRoundTripAR16384x1(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 16384, 1))
	for x := range 16384 {
		src.SetNRGBA(x, 0, color.NRGBA{R: uint8(x), G: uint8(x >> 4), B: uint8(x >> 8), A: 255})
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

func TestRoundTripAR1x16384(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1, 16384))
	for y := range 16384 {
		src.SetNRGBA(0, y, color.NRGBA{R: uint8(y), G: uint8(y >> 4), B: uint8(y >> 8), A: 255})
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

func TestRoundTripAR16385x1Rejected(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 16385, 1))
	var buf bytes.Buffer
	err := Encode(&buf, src)
	if err == nil {
		t.Fatal("expected error for 16385x1")
	}
	if !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected 'too large' error, got: %v", err)
	}
}

func TestRejectsHeightOver16384(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1, 16385))
	var buf bytes.Buffer
	if err := Encode(&buf, src); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("Encode(1x16385) = %v, want an image too large error", err)
	}
}

// ---- alpha variations ----

func TestRoundTripAlphaAllZero(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i+0] = uint8(i % 255)
		src.Pix[i+1] = uint8(i % 200)
		src.Pix[i+2] = uint8(i % 150)
		src.Pix[i+3] = 0
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

func TestRoundTripAlphaVaryGrayMid(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := range 32 {
		for x := range 32 {
			src.SetNRGBA(x, y, color.NRGBA{R: 128, G: 128, B: 128, A: uint8((x*8 + y*8) % 255)})
		}
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

// ---- wraparound boundary ----

func TestRoundTripWrapAroundBoundary(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			var r uint8
			switch x % 3 {
			case 0:
				r = 255
			case 1:
				r = 0
			case 2:
				r = 255
			}
			src.SetNRGBA(x, y, color.NRGBA{
				R: r,
				G: uint8((y % 2) * 255),
				B: uint8(((x + y) % 2) * 255),
				A: 255,
			})
		}
	}
	out := roundTripTo(t, src)
	assertPixelEqual(t, src, out)
}

// TestStressPremultipliedZeroAlphaOddRGB tests the foot-gun of image.RGBA
// where alpha=0 but RGB!=0 is technically invalid (premultiplied invariant
// requires RGB <= A). sampleRGBA8 routes RGBA through color.NRGBAModel.Convert.
func TestRoundTripPremultipliedZeroAlphaOddRGB(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 1))
	// Manually poke pixel bytes. A=0 but R=128, an invalid premul state.
	src.Pix[0] = 128
	src.Pix[1] = 0
	src.Pix[2] = 0
	src.Pix[3] = 0
	src.Pix[4] = 0
	src.Pix[5] = 128
	src.Pix[6] = 0
	src.Pix[7] = 0
	src.Pix[8] = 0
	src.Pix[9] = 0
	src.Pix[10] = 128
	src.Pix[11] = 0
	src.Pix[12] = 64
	src.Pix[13] = 64
	src.Pix[14] = 64
	src.Pix[15] = 128
	out := roundTripTo(t, src)
	// What we want is the *invariant* that NRGBAModel.Convert of input
	// equals NRGBAModel.Convert of output.
	assertPixelEqual(t, src, out)
	_ = fmt.Sprintf
}

func TestSweepVP8LOneLengthTreeWritesNoPerSymbolBits(t *testing.T) {
	lengths := make([]int, 256)
	for i := range lengths {
		lengths[i] = 8
	}
	var bw bitWriter
	writeHuffmanTree(&bw, lengths)
	if n := len(bw.Bytes()); n > 12 {
		t.Fatalf("a tree whose 256 symbols share one length took %d bytes, want the header alone", n)
	}
}

func TestUnusedSymbolForcesLengthBits(t *testing.T) {
	lengths := []int{2, 2, 2, 2, 0}
	var bw bitWriter
	writeHuffmanTree(&bw, lengths)
	const headerBits = 1 + 4 + 5*3 + 1
	wantBits := headerBits + len(lengths)
	if got := len(bw.buf)*8 + int(bw.n); got != wantBits {
		t.Fatalf("tree wrote %d bits, want %d (header and one bit per length)", got, wantBits)
	}
}

func TestSweepVP8LKeepsTheSmallestCandidate(t *testing.T) {
	src := gradient(48, 32)
	var all bytes.Buffer
	if err := Encode(&all, src); err != nil {
		t.Fatal(err)
	}
	for _, mode := range candidatePredictorModes {
		one, err := encodeWithMode(src, 48, 32, src.Bounds(), mode)
		if err != nil {
			t.Fatal(err)
		}
		if all.Len() > len(one) {
			t.Fatalf("Encode wrote %d bytes, mode %d alone %d", all.Len(), mode, len(one))
		}
	}
}

func TestSweepVP8LLengthLimitHoldsOnFibonacci(t *testing.T) {
	freq := make([]int, 30)
	a, b := 1, 1
	for i := range freq {
		freq[i] = a
		a, b = b, a+b
	}
	for _, limit := range []int{7, maxCodeLength} {
		kraft := 0.0
		for _, l := range codeLengthsLimit(freq, limit) {
			if l > limit {
				t.Fatalf("limit %d: a code of length %d", limit, l)
			}
			if l > 0 {
				kraft += 1 / float64(uint64(1)<<l)
			}
		}
		if kraft > 1+1e-9 {
			t.Fatalf("limit %d: Kraft sum %f", limit, kraft)
		}
	}
}

// roundTrip encodes the image, decodes it via x/image/webp, and
// returns the decoded image. Failures along the way abort the test.
func roundTrip(t *testing.T, src image.Image) image.Image {
	t.Helper()
	var buf bytes.Buffer
	if err := Encode(&buf, src); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	out, err := webp.Decode(&buf)
	if err != nil {
		t.Fatalf("webp.Decode: %v", err)
	}
	return out
}

func assertPixelEqual(t *testing.T, want, got image.Image) {
	t.Helper()
	wb, gb := want.Bounds(), got.Bounds()
	if wb.Dx() != gb.Dx() || wb.Dy() != gb.Dy() {
		t.Fatalf("bounds mismatch: want %v, got %v", wb, gb)
	}
	for y := 0; y < wb.Dy(); y++ {
		for x := 0; x < wb.Dx(); x++ {
			// Compare via the NRGBA model so RGBA (premultiplied) and
			// NRGBA (straight) sources are unambiguous on both sides.
			w := color.NRGBAModel.Convert(want.At(wb.Min.X+x, wb.Min.Y+y)).(color.NRGBA)
			g := color.NRGBAModel.Convert(got.At(gb.Min.X+x, gb.Min.Y+y)).(color.NRGBA)
			if w != g {
				t.Fatalf("pixel (%d,%d) differs: want %v, got %v", x, y, w, g)
			}
		}
	}
}

func solid(w, h int, c color.RGBA) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.SetRGBA(x, y, c)
		}
	}
	return m
}

func gradient(w, h int) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.SetRGBA(x, y, color.RGBA{
				R: uint8(x * 255 / max(1, w-1)),
				G: uint8(y * 255 / max(1, h-1)),
				B: uint8((x + y) * 255 / max(1, w+h-2)),
				A: 255,
			})
		}
	}
	return m
}

func TestEncodeSolidRed(t *testing.T) {
	src := solid(8, 8, color.RGBA{255, 0, 0, 255})
	out := roundTrip(t, src)
	assertPixelEqual(t, src, out)
}

func TestEncodeSolidWhite(t *testing.T) {
	src := solid(4, 4, color.RGBA{255, 255, 255, 255})
	out := roundTrip(t, src)
	assertPixelEqual(t, src, out)
}

func TestEncodeSolidTransparent(t *testing.T) {
	src := solid(2, 2, color.RGBA{0, 0, 0, 0})
	out := roundTrip(t, src)
	assertPixelEqual(t, src, out)
}

func TestEncodeGradientSmall(t *testing.T) {
	src := gradient(16, 12)
	out := roundTrip(t, src)
	assertPixelEqual(t, src, out)
}

func TestEncodeGradientLarger(t *testing.T) {
	src := gradient(128, 96)
	out := roundTrip(t, src)
	assertPixelEqual(t, src, out)
}

func TestEncodeWithAlpha(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			src.SetRGBA(x, y, color.RGBA{
				R: uint8(x * 32),
				G: uint8(y * 32),
				B: 128,
				A: uint8(((x + y) * 32) % 256),
			})
		}
	}
	out := roundTrip(t, src)
	assertPixelEqual(t, src, out)
}

func TestEncodeTwoColors(t *testing.T) {
	// Two-pixel image: forces every channel to have exactly two used
	// symbols, exercising the simple-code path with nSymbols=2.
	src := image.NewRGBA(image.Rect(0, 0, 2, 1))
	src.SetRGBA(0, 0, color.RGBA{0, 0, 0, 255})
	src.SetRGBA(1, 0, color.RGBA{255, 255, 255, 255})
	out := roundTrip(t, src)
	assertPixelEqual(t, src, out)
}

func TestEncodeThreeColors(t *testing.T) {
	// Three-pixel image: forces every channel to have three used
	// symbols, exercising the normal-code path with the smallest
	// possible code-length code.
	src := image.NewRGBA(image.Rect(0, 0, 3, 1))
	src.SetRGBA(0, 0, color.RGBA{0, 0, 0, 255})
	src.SetRGBA(1, 0, color.RGBA{128, 128, 128, 255})
	src.SetRGBA(2, 0, color.RGBA{255, 255, 255, 255})
	out := roundTrip(t, src)
	assertPixelEqual(t, src, out)
}

// TestEncodeLongDistanceBackrefDoesNotPanic plants a 4-pixel signature
// near the start of a >1MP image and again near the end, so the LZ77
// match-finder sees a pixel-distance > 1,048,456. Before the fix the
// distance prefix-code symbol overflowed the 40-symbol alphabet and
// the encoder panicked at dFreq[distSym]++ in lz77.go. The fix caps
// matchDist in findMatch so distSym stays in [0, 40).
// TestUniformImageUsesOnePass asserts that a solid-color
// image is encoded in a single pass. The multi-pass strategy gains
// nothing on inputs where every predictor mode produces the same
// residual distribution (zero), so we save 4×CPU.
func TestUniformImageUsesOnePass(t *testing.T) {
	bounds := image.Rect(0, 0, 128, 128)
	for _, test := range []struct {
		name string
		src  draw.Image
	}{
		{"NRGBA", image.NewNRGBA(bounds)},
		{"RGBA", image.NewRGBA(bounds)},
	} {
		t.Run(test.name, func(t *testing.T) {
			fill := image.NewUniform(color.NRGBA{R: 200, G: 50, B: 100, A: 255})
			draw.Draw(test.src, bounds, fill, image.Point{}, draw.Src)
			lastEncodePasses.Store(0)
			out := roundTrip(t, test.src)
			if passes := lastEncodePasses.Load(); passes != 1 {
				t.Errorf("uniform image used %d passes, want 1", passes)
			}
			assertPixelEqual(t, test.src, out)
		})
	}
}

// TestDistanceBoundary pins the exact boundary of the distance
// prefix code: matchDist == (1<<20)-120 is the largest value that
// still produces a distSym < 40 (in-range). One more (i.e.
// (1<<20)-119) overflows. The findMatch cap must be set so distSym
// stays in range at any reachable matchDist.
func TestDistanceBoundary(t *testing.T) {
	// (matchDist + 120) → distSym must be < 40.
	for _, d := range []int{1, 100, 1000, (1 << 20) - 121, (1 << 20) - 120} {
		sym, _ := lz77Symbol(uint32(d) + 120)
		if sym >= 40 {
			t.Errorf("matchDist=%d → distSym=%d, want <40", d, sym)
		}
	}
	// One past the boundary must overflow. This confirms our cap is
	// EXACTLY right (not off by one in either direction).
	if sym, _ := lz77Symbol(uint32((1<<20)-119) + 120); sym < 40 {
		t.Errorf("matchDist=(1<<20)-119 should overflow distSym; got %d", sym)
	}
}

func TestEncodeLongDistanceBackrefDoesNotPanic(t *testing.T) {
	const w, h = 1100, 1100 // 1.21M pixels, past the 2^20 boundary
	src := image.NewNRGBA(image.Rect(0, 0, w, h))
	// Fill with a slow gradient so LZ77 doesn't trivially short-match;
	// it has to reach across the image for the planted signature.
	for y := range h {
		for x := range w {
			src.SetNRGBA(x, y, color.NRGBA{
				R: uint8(x), G: uint8(y), B: 64, A: 255,
			})
		}
	}
	// Planted signature at offsets 0..3 and (w*h - 4)..(w*h - 1). The
	// distance between them is w*h - 4 = 1,209,996, past the 1,048,576
	// limit of the 40-symbol distance alphabet.
	sig := []color.NRGBA{
		{R: 0xCA, G: 0xFE, B: 0xBA, A: 0xBE},
		{R: 0xDE, G: 0xAD, B: 0xBE, A: 0xEF},
		{R: 0xFA, G: 0xCE, B: 0xB0, A: 0x0C},
		{R: 0xC0, G: 0x1D, B: 0xBE, A: 0xEF},
	}
	for i, c := range sig {
		src.SetNRGBA(i, 0, c)
		src.SetNRGBA((w*h-4+i)%w, (w*h-4+i)/w, c)
	}

	var buf bytes.Buffer
	if err := Encode(&buf, src); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	out, err := webp.Decode(&buf)
	if err != nil {
		t.Fatalf("webp.Decode: %v", err)
	}
	// Spot-check the signature pixels round-tripped byte-exact.
	for i, want := range sig {
		got := color.NRGBAModel.Convert(out.At(i, 0)).(color.NRGBA)
		if got != want {
			t.Errorf("front sig[%d] = %v, want %v", i, got, want)
		}
		bx, by := (w*h-4+i)%w, (w*h-4+i)/w
		got = color.NRGBAModel.Convert(out.At(bx, by)).(color.NRGBA)
		if got != want {
			t.Errorf("back sig[%d] = %v, want %v", i, got, want)
		}
	}
}

func TestEncodeEmptyErrors(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 0, 0))
	var buf bytes.Buffer
	if err := Encode(&buf, src); err == nil {
		t.Fatal("expected error for empty image")
	}
}

func TestBitWriterRoundsBytes(t *testing.T) {
	bw := &bitWriter{}
	bw.writeBits(0b1, 1)
	bw.writeBits(0b10, 2)
	bw.writeBits(0b101, 3)
	bw.writeBits(0b11, 2)
	// LSB-first per byte: bit 0 = '1' (first writeBits)
	//                     bit 1..2 = '10' LSB-first (value 0b10 → low bit 0, then high bit 1)
	//                     bit 3..5 = '101' LSB-first (value 0b101 → low bit 1, then 0, then 1)
	//                     bit 6..7 = '11' LSB-first (value 0b11 → low bit 1, then high bit 1)
	// Byte (MSB→LSB) = 1 1 1 0 1 1 0 1 = 0xED.
	got := bw.Bytes()
	if len(got) != 1 || got[0] != 0xED {
		t.Fatalf("got %x, want [0xED]", got)
	}
}

func TestBitWriterRevHuffmanCode(t *testing.T) {
	// MSB-first 4-bit code 0b1010 should be written as 0b0101.
	bw := &bitWriter{}
	bw.writeBitsRev(0b1010, 4)
	bw.writeBits(0, 4) // pad to byte boundary
	got := bw.Bytes()
	if len(got) != 1 || got[0] != 0b00000101 {
		t.Fatalf("got %x, want 0x05", got)
	}
}

func TestCodeLengthsSatisfyKraft(t *testing.T) {
	// Skewed distribution that historically pushed lengths past 15.
	freq := make([]int, 256)
	for i := range freq {
		freq[i] = 1
	}
	freq[0] = 10000
	freq[1] = 5000
	freq[2] = 2500
	lens := codeLengths(freq)
	max := 0
	var kraft float64
	for _, l := range lens {
		if l > max {
			max = l
		}
		if l > 0 {
			kraft += 1.0 / float64(uint64(1)<<uint(l))
		}
	}
	if max > maxCodeLength {
		t.Errorf("max length %d exceeds %d", max, maxCodeLength)
	}
	if kraft > 1.0+1e-9 {
		t.Errorf("Kraft violation: sum 2^-len = %f > 1", kraft)
	}
}

func TestCanonicalCodesMatchKraft(t *testing.T) {
	// 4-symbol alphabet with lengths (1, 2, 3, 3), classic Kraft-equality.
	codes := canonicalCodes([]int{1, 2, 3, 3})
	// Expected canonical (MSB-first):
	//   symbol 0: 0
	//   symbol 1: 10
	//   symbol 2: 110
	//   symbol 3: 111
	want := []uint32{0b0, 0b10, 0b110, 0b111}
	for i, w := range want {
		if codes[i] != w {
			t.Errorf("symbol %d code = %b, want %b", i, codes[i], w)
		}
	}
}
