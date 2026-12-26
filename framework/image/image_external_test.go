package image_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	stdimage "image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"strings"
	"testing"

	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/internal/jpegtest"
	"github.com/DonaldMurillo/gofastr/framework/internal/pngtest"
)

func blankSource(w, h int) *fwimage.Image {
	return fwimage.FromImage(stdimage.NewRGBA(stdimage.Rect(0, 0, w, h)), fwimage.FormatPNG)
}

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
		t.Fatal(err)
	}
	tiff := []byte{'I', 'I', 0x2A, 0x00, 0x08, 0x00, 0x00, 0x00, 0x01, 0x00, 0x12, 0x01, 0x03, 0x00, 0x01, 0x00, 0x00, 0x00, 0x06, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
	exif := append([]byte("Exif\x00\x00"), tiff...)
	segLen := len(exif) + 2
	return append(append([]byte{0xFF, 0xD8, 0xFF, 0xE1, byte(segLen >> 8), byte(segLen)}, exif...), buf.Bytes()[2:]...)
}

func TestAppIconsFollowsOrientation(t *testing.T) {
	raw := fwimage.AppIcons(orientedIconJPEG(t))[32]
	if len(raw) == 0 {
		t.Fatal("missing 32px icon")
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	red := func(x, y int) bool { r, _, b, _ := img.At(x, y).RGBA(); return r > b }
	if !red(24, 8) || red(8, 8) {
		t.Errorf("icon not upright: top-right=%v top-left=%v", red(24, 8), red(8, 8))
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
	icon, err := png.Decode(bytes.NewReader(fwimage.AppIcons(buf.Bytes())[32]))
	if err != nil {
		t.Fatal(err)
	}
	if r, _, b, _ := icon.At(1, 16).RGBA(); r < b {
		t.Fatal("icon stretched instead of centre-cropped")
	}
}

func TestAppIconsSquaresNonSquareSource(t *testing.T) {
	icons := fwimage.AppIcons(pngtest.Solid(t, 640, 320, color.NRGBA{R: 30, G: 90, B: 200, A: 255}))
	for _, size := range []int{32, 180, 192, 512} {
		img, err := png.Decode(bytes.NewReader(icons[size]))
		if err != nil || img.Bounds().Dx() != size || img.Bounds().Dy() != size {
			t.Fatalf("%dpx icon err=%v", size, err)
		}
	}
}

func TestAppIconsInvalidSourceReturnsNil(t *testing.T) {
	if got := fwimage.AppIcons([]byte("not an image")); got != nil {
		t.Fatalf("got %v, want nil", got)
	}
	small := pngtest.Solid(t, 32, 32, color.NRGBA{A: 255})
	if _, err := fwimage.DeriveAppIcons(small, 0); err == nil {
		t.Fatal("size=0 accepted")
	}
	if _, err := fwimage.DeriveAppIcons(small, 10000); !errors.Is(err, fwimage.ErrTargetTooLarge) {
		t.Fatalf("size=10000 err=%v", err)
	}
}

func TestDerivedSideKeepsGivenWidth(t *testing.T) {
	fits := []fwimage.Fit{fwimage.FitFill, fwimage.FitInside, fwimage.FitOutside}
	for _, tc := range []struct{ sw, sh, w, h, ww, wh int }{
		{1920, 36, 16, 0, 16, 1}, {2000, 3, 16, 0, 16, 1}, {1000, 333, 16, 0, 16, 5}, {2000, 125, 16, 0, 16, 1},
		{640, 160, 16, 0, 16, 4}, {36, 1920, 0, 16, 1, 16}, {1920, 36, 0, 4, 213, 4}, {100, 50, 400, 0, 400, 200},
	} {
		src := blankSource(tc.sw, tc.sh)
		for _, fit := range fits {
			if b := src.Resize(tc.w, tc.h, fwimage.WithFit(fit)).Bounds(); b.Dx() != tc.ww || b.Dy() != tc.wh {
				t.Errorf("%dx%d Resize(%d,%d) fit %d = %v, want %dx%d", tc.sw, tc.sh, tc.w, tc.h, fit, b, tc.ww, tc.wh)
			}
		}
	}
}

func TestGivenBoxStillFits(t *testing.T) {
	src := blankSource(640, 160)
	for _, tc := range []struct {
		fit    fwimage.Fit
		ww, wh int
	}{{fwimage.FitInside, 100, 25}, {fwimage.FitOutside, 400, 100}, {fwimage.FitFill, 100, 100}} {
		if b := src.Resize(100, 100, fwimage.WithFit(tc.fit)).Bounds(); b.Dx() != tc.ww || b.Dy() != tc.wh {
			t.Errorf("fit %d = %v, want %dx%d", tc.fit, b, tc.ww, tc.wh)
		}
	}
	if b := blankSource(100, 50).Resize(400, 0, fwimage.WithoutEnlargement()).Bounds(); b.Dx() != 100 || b.Dy() != 50 {
		t.Errorf("WithoutEnlargement = %v", b)
	}
}

func TestPlaceholderKeepsWidthOnBanner(t *testing.T) {
	for _, tc := range []struct{ sw, sh, ww, wh int }{{1920, 36, 16, 1}, {2000, 3, 16, 1}, {640, 160, 16, 4}} {
		ph, err := blankSource(tc.sw, tc.sh).Placeholder()
		if err != nil {
			t.Fatal(err)
		}
		_, payload, ok := strings.Cut(ph, ",")
		if !ok {
			t.Fatalf("bad data URL %q", ph)
		}
		data, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			t.Fatal(err)
		}
		if cfg, err := jpeg.DecodeConfig(bytes.NewReader(data)); err != nil || cfg.Width != tc.ww || cfg.Height != tc.wh {
			t.Errorf("%dx%d placeholder = %dx%d err=%v", tc.sw, tc.sh, cfg.Width, cfg.Height, err)
		}
	}
}

func TestFitKeepsBindingSideExact(t *testing.T) {
	for _, tc := range []struct {
		sw, sh, w, h int
		fit          fwimage.Fit
		ww, wh       int
	}{
		{22, 22, 15, 100, fwimage.FitInside, 15, 15}, {22, 22, 100, 15, fwimage.FitInside, 15, 15},
		{44, 22, 30, 100, fwimage.FitInside, 30, 15}, {22, 22, 15, 1, fwimage.FitOutside, 15, 15},
		{22, 22, 1, 15, fwimage.FitOutside, 15, 15}, {39, 39, 31, 31, fwimage.FitInside, 31, 31}, {39, 39, 31, 31, fwimage.FitOutside, 31, 31},
	} {
		if b := blankSource(tc.sw, tc.sh).Resize(tc.w, tc.h, fwimage.WithFit(tc.fit)).Bounds(); b.Dx() != tc.ww || b.Dy() != tc.wh {
			t.Errorf("%dx%d Resize(%d,%d) fit %d = %v, want %dx%d", tc.sw, tc.sh, tc.w, tc.h, tc.fit, b, tc.ww, tc.wh)
		}
	}
}

func TestDecodeRefusesProgressiveJPEGOverMemoryBudget(t *testing.T) {
	if _, err := jpeg.Decode(bytes.NewReader(jpegtest.Progressive(64, 64, 3, 3))); err != nil {
		t.Fatalf("setup decode: %v", err)
	}
	bomb := jpegtest.Progressive(8192, 8192, 3, 3)
	if len(bomb) > 4096 {
		t.Fatalf("bomb too large: %d", len(bomb))
	}
	if _, err := fwimage.DecodeBytes(bomb); !errors.Is(err, fwimage.ErrDecompressionBomb) {
		t.Fatalf("8192^2 progressive err=%v", err)
	}
	small := jpegtest.Progressive(64, 64, 3, 3)
	if _, err := fwimage.DecodeBytesWithConfig(small, fwimage.Config{MaxProgressiveJPEGBytes: 192 * 256}); err != nil {
		t.Fatalf("at budget refused: %v", err)
	}
	if _, err := fwimage.DecodeBytesWithConfig(small, fwimage.Config{MaxProgressiveJPEGBytes: 192*256 - 1}); !errors.Is(err, fwimage.ErrDecompressionBomb) {
		t.Fatalf("over budget err=%v", err)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, stdimage.NewRGBA(stdimage.Rect(0, 0, 64, 64)), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := fwimage.DecodeBytesWithConfig(buf.Bytes(), fwimage.Config{MaxProgressiveJPEGBytes: 1}); err != nil {
		t.Fatalf("baseline JPEG refused: %v", err)
	}
}

func TestJPEGJunkCannotBypassBudget(t *testing.T) {
	clean := jpegtest.Progressive(64, 64, 3, 3)
	frame := bytes.Index(clean, []byte{0xFF, 0xC2})
	if frame <= 2 {
		t.Fatal("missing frame marker")
	}
	for _, junk := range [][]byte{{0x42}, {0xFF, 0}, {0x42, 0xFF, 0, 0x55}, {0xFF, 0xFF}} {
		data := append(append(bytes.Clone(clean[:frame]), junk...), clean[frame:]...)
		if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
			t.Fatalf("junk %x decode: %v", junk, err)
		}
		if _, err := fwimage.DecodeBytesWithConfig(data, fwimage.Config{MaxProgressiveJPEGBytes: 49152}); err != nil {
			t.Errorf("junk %x at budget: %v", junk, err)
		}
		if _, err := fwimage.DecodeBytesWithConfig(data, fwimage.Config{MaxProgressiveJPEGBytes: 49151}); !errors.Is(err, fwimage.ErrDecompressionBomb) {
			t.Errorf("junk %x bypassed budget: %v", junk, err)
		}
	}
}

func TestDecodeRefusesJPEGScanBomb(t *testing.T) {
	bomb := jpegtest.ScanBomb(64, 64, fwimage.DefaultMaxJPEGScans+1)
	if _, err := fwimage.DecodeBytesWithConfig(bomb, fwimage.Config{MaxJPEGScans: fwimage.DefaultMaxJPEGScans + 1}); err != nil {
		t.Fatalf("setup decode: %v", err)
	}
	if _, err := fwimage.DecodeBytes(bomb); !errors.Is(err, fwimage.ErrDecompressionBomb) {
		t.Fatalf("DecodeBytes err=%v", err)
	}
	if _, err := fwimage.Decode(bytes.NewReader(bomb)); !errors.Is(err, fwimage.ErrDecompressionBomb) {
		t.Fatalf("Decode err=%v", err)
	}
}

func TestDecodeAcceptsJPEGAtScanCap(t *testing.T) {
	if _, err := fwimage.DecodeBytes(jpegtest.ScanBomb(64, 64, fwimage.DefaultMaxJPEGScans)); err != nil {
		t.Fatalf("at scan cap refused: %v", err)
	}
}

func TestDecodeBudgetsJPEGScansByPixels(t *testing.T) {
	const side = 8192
	big := jpegtest.ScanBomb(side, side, fwimage.DefaultMaxJPEGScans)
	if _, err := fwimage.DecodeBytes(big); !errors.Is(err, fwimage.ErrDecompressionBomb) {
		t.Fatalf("64MP scan bomb: %v", err)
	}
	if _, err := fwimage.DecodeBytesWithConfig(big, fwimage.Config{MaxJPEGScans: 1000}); !errors.Is(err, fwimage.ErrDecompressionBomb) {
		t.Fatalf("raised MaxJPEGScans: %v", err)
	}
	over := int(fwimage.DefaultMaxJPEGScanPixels/fwimage.DefaultMaxPixels) + 1
	if _, err := fwimage.DecodeBytes(jpegtest.ScanBomb(side, side, over)); !errors.Is(err, fwimage.ErrDecompressionBomb) {
		t.Fatalf("over pixel-scan cap: %v", err)
	}
	cfg := fwimage.Config{MaxJPEGScanPixels: 10 * 64 * 64}
	if _, err := fwimage.DecodeBytesWithConfig(jpegtest.ScanBomb(64, 64, 10), cfg); err != nil {
		t.Fatalf("10 scans refused: %v", err)
	}
	if _, err := fwimage.DecodeBytesWithConfig(jpegtest.ScanBomb(64, 64, 11), cfg); !errors.Is(err, fwimage.ErrDecompressionBomb) {
		t.Fatalf("11 scans accepted: %v", err)
	}
	if _, err := fwimage.DecodeBytesWithConfig(jpegtest.ScanBomb(64, 64, 11), fwimage.Config{MaxPixels: 64 * 64}); !errors.Is(err, fwimage.ErrDecompressionBomb) {
		t.Fatalf("scaled default cap accepted 11 scans: %v", err)
	}
}

func TestDecodeCountsOnlyScansTheDecoderRuns(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, stdimage.NewRGBA(stdimage.Rect(0, 0, 64, 48)), nil); err != nil {
		t.Fatal(err)
	}
	base, r, noise := buf.Bytes(), rand.New(rand.NewPCG(1, 2)), make([]byte, 6<<20)
	for i := range noise {
		noise[i] = byte(r.UintN(256))
	}
	if bytes.Count(noise, []byte{0xFF, 0xDA}) <= fwimage.DefaultMaxJPEGScans {
		t.Fatal("noise too few FF DA pairs")
	}
	app := append([]byte{0xFF, 0xE2, 0xFF, 0xFF}, bytes.Repeat([]byte{0xFF, 0xDA}, (0xFFFF-2)/2)...)
	for name, photo := range map[string][]byte{
		"video after EOI":       append(bytes.Clone(base), noise...),
		"APP2 payload":          append(append(bytes.Clone(base[:2]), app...), base[2:]...),
		"marker-shaped trailer": append(bytes.Clone(base), bytes.Repeat([]byte{0xFF, 0xDA, 0x00, 0x02}, 100)...),
	} {
		if _, err := jpeg.Decode(bytes.NewReader(photo)); err != nil {
			t.Fatalf("%s setup decode: %v", name, err)
		}
		if _, err := fwimage.DecodeBytes(photo); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
}
