package image

import (
	"bytes"
	"errors"
	"fmt"
	stdimage "image"
	"image/color"
	"io"
	"math"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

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
		"later target too large": {{Width: 4, Format: FormatPNG, Suffix: "a"}, {Width: 1 << 40, Format: FormatPNG, Suffix: "b"}},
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
		"fit outside huge": func() { src.Resize(math.MaxInt/4, 1, WithFit(FitOutside)) }, "area past 64 bits": func() { src.Resize(1<<33, 1<<33) },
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
	tall, wide := FromImage(boundsOnly{stdimage.Rect(0, 0, 1, 1<<62)}, FormatPNG), FromImage(boundsOnly{stdimage.Rect(0, 0, 1<<62, 1)}, FormatPNG)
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
