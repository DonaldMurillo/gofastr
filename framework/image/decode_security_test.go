package image

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	stdimage "image"
	"image/color"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func tiffHugeDims(w uint32) []byte {
	type entry struct {
		tag, typ uint16
		count, v uint32
	}
	entries := []entry{
		{0x0100, 4, 1, w}, {0x0101, 4, 1, w}, {0x0102, 3, 1, 1}, {0x0103, 3, 1, 1},
		{0x0106, 3, 1, 1}, {0x0111, 4, 1, 8}, {0x0116, 4, 1, w}, {0x0117, 4, 1, 1},
	}
	buf := binary.LittleEndian.AppendUint32([]byte{'I', 'I', 42, 0}, 8)
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(entries)))
	for _, e := range entries {
		buf = binary.LittleEndian.AppendUint16(buf, e.tag)
		buf = binary.LittleEndian.AppendUint16(buf, e.typ)
		buf = binary.LittleEndian.AppendUint32(buf, e.count)
		buf = binary.LittleEndian.AppendUint32(buf, e.v)
	}
	return append(buf, 0, 0, 0, 0)
}

func jpegHugeDims(w, h uint16) []byte {
	return []byte{
		0xFF, 0xD8, 0xFF, 0xC0, 0x00, 0x0B, 0x08, byte(h >> 8), byte(h), byte(w >> 8), byte(w),
		0x01, 0x01, 0x11, 0x00, 0xFF, 0xDA, 0x00, 0x08, 0x01, 0x01, 0x00, 0x00, 0x3F, 0x00, 0xFF, 0xD9,
	}
}

func gifHugeDims(w, h uint16) []byte {
	b := binary.LittleEndian.AppendUint16([]byte("GIF89a"), w)
	return append(binary.LittleEndian.AppendUint16(b, h), 0, 0, 0, 0x3B)
}

func pngHugeDims(w, h uint32) []byte {
	ihdr := []byte{'I', 'H', 'D', 'R', byte(w >> 24), byte(w >> 16), byte(w >> 8), byte(w), byte(h >> 24), byte(h >> 16), byte(h >> 8), byte(h), 8, 6, 0, 0, 0}
	out := append(binary.BigEndian.AppendUint32([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, 13), ihdr...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(ihdr))
}

func bmpHugeDims(w, h int32) []byte {
	b := append(binary.LittleEndian.AppendUint32([]byte("BM"), 54), 0, 0, 0, 0)
	b = binary.LittleEndian.AppendUint32(b, 54)
	b = binary.LittleEndian.AppendUint32(b, 40)
	b = binary.LittleEndian.AppendUint32(b, uint32(w))
	b = binary.LittleEndian.AppendUint32(b, uint32(h))
	b = binary.LittleEndian.AppendUint16(b, 1)
	b = binary.LittleEndian.AppendUint16(b, 24)
	return append(binary.LittleEndian.AppendUint32(b, 0), make([]byte, 20)...)
}

func webpContainer(fourcc string, body []byte) []byte {
	out := append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(4+8+len(body))), "WEBP"...)
	out = append(out, fourcc...)
	return append(binary.LittleEndian.AppendUint32(out, uint32(len(body))), body...)
}

func webpVP8LHugeDims(w, h int) []byte {
	wm1, hm1 := uint32(w-1), uint32(h-1)
	return webpContainer("VP8L", []byte{0x2F, byte(wm1), byte(wm1>>8) | byte(hm1<<6), byte(hm1 >> 2), byte(hm1 >> 10)})
}

func webpVP8XHugeCanvas(w, h int) []byte {
	wm1, hm1 := uint32(w-1), uint32(h-1)
	return webpContainer("VP8X", []byte{0, 0, 0, 0, byte(wm1), byte(wm1 >> 8), byte(wm1 >> 16), byte(hm1), byte(hm1 >> 8), byte(hm1 >> 16)})
}

func TestDecodeBombGuardTightenedDefault(t *testing.T) {
	if _, err := DecodeBytes(pngHugeDims(16383, 16383)); err == nil || !strings.Contains(err.Error(), "decompression bomb") {
		t.Fatalf("16383^2 PNG err=%v, want decompression bomb", err)
	}
}

func TestDecodeBombGuardTrips(t *testing.T) {
	data := encodePNG(t, solidRGBA(10, 10, color.RGBA{255, 0, 0, 255}))
	if _, err := DecodeBytesWithConfig(data, Config{MaxPixels: 50}); err == nil || !strings.Contains(err.Error(), "decompression bomb") {
		t.Fatalf("err=%v, want decompression bomb", err)
	}
}

func TestBombDoesNotAllocFullDecode(t *testing.T) {
	pngBytes := encodePNG(t, stdimage.NewNRGBA(stdimage.Rect(0, 0, 256, 256)))
	var err error
	delta := memDelta(t, func() { _, err = DecodeBytesWithConfig(pngBytes, Config{MaxPixels: 100}) })
	if err != ErrDecompressionBomb || delta > 100_000 {
		t.Fatalf("err=%v alloc=%d", err, delta)
	}
}

func TestOpenRejectsTraversal(t *testing.T) {
	for _, p := range []string{"../etc/passwd", "foo/../../../etc/passwd", "../../secrets"} {
		if _, err := Open(p); err == nil || !strings.Contains(err.Error(), "traversal") {
			t.Errorf("Open(%q) err=%v, want traversal", p, err)
		}
	}
	if _, err := Open("a/b/../../c"); err == nil || strings.Contains(err.Error(), "traversal") {
		t.Errorf("Open clean path err=%v", err)
	}
}

func TestDecodeRejectsGarbage(t *testing.T) {
	if _, err := DecodeBytes([]byte("not an image at all")); err == nil {
		t.Fatal("expected error")
	}
}

func TestSweepImageUnknownFormatIsInvalidInput(t *testing.T) {
	if _, err := DecodeBytes([]byte("definitely not an image at all")); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err=%v, want ErrInvalidInput", err)
	}
}

func TestMalformedDecodes(t *testing.T) {
	for name, data := range map[string][]byte{
		"png":  {0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0xFF, 0xFF, 0xFF, 0xFF},
		"jpeg": {0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 0xFF, 0xFF, 0xFF, 0xFF},
		"gif":  []byte("GIF89a\x00\x00\xff\xff"),
		"bmp":  []byte("BM\xff\xff\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"),
		"tiff": {0x49, 0x49, 0x2A, 0x00, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		"webp": []byte("RIFF\xff\xff\x00\x00WEBPVP8L\xff\xff\x00\x00\xff\xff\xff\xff"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeBytes(data); err == nil {
				t.Fatalf("malformed %s decoded", name)
			}
		})
	}
}

func TestBombGuardRejectsOverflowDims(t *testing.T) {
	for _, c := range []struct {
		name string
		w    uint32
	}{{"max_uint32", 0xFFFFFFFF}, {"sqrt_overflow", 1 << 16}, {"just_over_cap", 1 << 13}} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := DecodeBytes(tiffHugeDims(c.w)); err == nil {
				t.Fatalf("oversized TIFF (%dx%d) decoded", c.w, c.w)
			}
		})
	}
}

func TestDecodePanicBecomesError(t *testing.T) {
	if _, err := DecodeBytes(tiffHugeDims(0xFFFFFFFF)); err == nil {
		t.Fatal("expected error for panic-inducing TIFF")
	}
}

func TestBombGuardCoversEverySniffedFormat(t *testing.T) {
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"jpeg_max_dims", jpegHugeDims(65535, 65535)}, {"png_max_dims", pngHugeDims(65535, 65535)},
		{"gif_max_dims", gifHugeDims(65535, 65535)}, {"bmp_65535_square", bmpHugeDims(65535, 65535)},
		{"tiff_plain_over_cap", tiffHugeDims(10_000)}, {"webp_vp8l_max_dims", webpVP8LHugeDims(16384, 16384)},
		{"webp_vp8x_huge_canvas", webpVP8XHugeCanvas(46340, 46340)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if Sniff(c.data) == FormatUnknown {
				t.Fatal("fixture did not sniff")
			}
			// With a 32-bit int Go's own decoder refuses some of these first.
			if _, err := DecodeBytes(c.data); err == nil || strconv.IntSize == 64 && !errors.Is(err, ErrDecompressionBomb) {
				t.Fatalf("%s: err=%v want ErrDecompressionBomb", c.name, err)
			}
		})
	}
}

func TestBombGuardNonPositiveDims(t *testing.T) {
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"gif_zero_logical_screen", gifHugeDims(0, 0)}, {"png_zero_height", pngHugeDims(64, 0)},
		{"jpeg_zero_height", jpegHugeDims(64, 0)}, {"bmp_zero_height", bmpHugeDims(64, 0)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if Sniff(c.data) == FormatUnknown {
				t.Fatal("fixture did not sniff")
			}
			if _, err := DecodeBytes(c.data); err == nil {
				t.Fatalf("%s decoded zero dimension", c.name)
			}
		})
	}
}

func checkTruncatedFormat(t *testing.T, fi int, full []byte) {
	t.Helper()
	for n := 0; n <= len(full); n++ {
		if img, err := DecodeBytes(full[:n]); err == nil || img != nil {
			t.Fatalf("format %d prefix %d/%d: img=%v err=%v", fi, n, len(full), img, err)
		}
	}
}

func TestDecodeTruncatedHeadersNeverPanic(t *testing.T) {
	for fi, full := range [][]byte{
		jpegHugeDims(2, 2), pngHugeDims(2, 2), gifHugeDims(2, 2), bmpHugeDims(2, 2),
		tiffHugeDims(2), webpVP8LHugeDims(2, 2), webpVP8XHugeCanvas(2, 2),
	} {
		checkTruncatedFormat(t, fi, full)
	}
}

func TestWebPCanvasFrameMismatchRejected(t *testing.T) {
	vp8x := []byte{0, 0, 0, 0, 7, 0, 0, 7, 0, 0}
	vp8l := webpVP8LHugeDims(16384, 16384)
	vp8lBody := vp8l[len(vp8l)-5:]
	out := append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(4+8+len(vp8x)+8+len(vp8lBody))), "WEBPVP8X"...)
	out = append(binary.LittleEndian.AppendUint32(out, uint32(len(vp8x))), vp8x...)
	out = append(binary.LittleEndian.AppendUint32(append(out, "VP8L"...), uint32(len(vp8lBody))), vp8lBody...)
	if img, err := DecodeBytes(out); err == nil {
		t.Fatalf("mismatched webp decoded at %v", img.Bounds())
	}
}

type srcCapRedReader struct {
	stopCh    chan struct{}
	stopOne   sync.Once
	delivered atomic.Int64
	chunk     []byte
}

func newSrcCapRedReader() *srcCapRedReader {
	chunk := make([]byte, 64<<10)
	copy(chunk, []byte{137, 80, 78, 71, 13, 10, 26, 10})
	return &srcCapRedReader{stopCh: make(chan struct{}), chunk: chunk}
}

func (r *srcCapRedReader) Read(p []byte) (int, error) {
	select {
	case <-r.stopCh:
		return 0, errors.New("canceled")
	default:
	}
	n := copy(p, r.chunk)
	r.delivered.Add(int64(n))
	time.Sleep(50 * time.Microsecond)
	runtime.Gosched()
	return n, nil
}

func (r *srcCapRedReader) cancel() { r.stopOne.Do(func() { close(r.stopCh) }) }

func TestDecodeRedCapsSourceBytes(t *testing.T) {
	const capBytes, threshold = 64 << 20, 72 << 20
	r, done := newSrcCapRedReader(), make(chan error, 1)
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	go func() { _, err := Decode(r); done <- err }()
	var decodeErr error
	returned := false
	for deadline := time.Now().Add(10 * time.Second); r.delivered.Load() < threshold && !returned; {
		select {
		case decodeErr = <-done:
			returned = true
		default:
			if time.Now().After(deadline) {
				r.cancel()
				t.Fatal("reader timeout")
			}
			time.Sleep(time.Millisecond)
		}
	}
	runtime.ReadMemStats(&m1)
	if delta := m1.TotalAlloc - m0.TotalAlloc; delta > capBytes && !(returned && decodeErr != nil) {
		t.Errorf("Decode buffered %d bytes without cap (returned=%v err=%v)", delta, returned, decodeErr)
	}
	if !returned {
		r.cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("Decode did not return after cancel")
		}
	}
}

type hugeStreamFS struct{ size, read int64 }

func (f *hugeStreamFS) Open(string) (fs.File, error) { return &hugeStreamFile{fs: f, rem: f.size}, nil }

type hugeStreamFile struct {
	fs  *hugeStreamFS
	rem int64
}

func (f *hugeStreamFile) Stat() (fs.FileInfo, error) { return hugeStreamInfo(f.fs.size), nil }
func (f *hugeStreamFile) Close() error               { return nil }
func (f *hugeStreamFile) Read(p []byte) (int, error) {
	if f.rem <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > f.rem {
		p = p[:f.rem]
	}
	clear(p)
	if f.fs.read == 0 && len(p) >= 8 {
		copy(p, []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
	}
	f.rem -= int64(len(p))
	f.fs.read += int64(len(p))
	return len(p), nil
}

type hugeStreamInfo int64

func (s hugeStreamInfo) Name() string       { return "bomb.png" }
func (s hugeStreamInfo) Size() int64        { return int64(s) }
func (s hugeStreamInfo) Mode() fs.FileMode  { return 0o444 }
func (s hugeStreamInfo) ModTime() time.Time { return time.Time{} }
func (s hugeStreamInfo) IsDir() bool        { return false }
func (s hugeStreamInfo) Sys() any           { return nil }

func TestSourceCapAcrossDecodeSurfaces(t *testing.T) {
	t.Parallel()
	fsys := &hugeStreamFS{size: DefaultMaxSourceBytes + 16<<20}
	if _, err := OpenFS(fsys, "bomb.png"); !errors.Is(err, ErrSourceTooLarge) || fsys.read > DefaultMaxSourceBytes+64<<10 {
		t.Errorf("OpenFS: err=%v read=%d", err, fsys.read)
	}
	bigPath := filepath.Join(t.TempDir(), "big.png")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(DefaultMaxSourceBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if _, err := Open(bigPath); !errors.Is(err, ErrSourceTooLarge) {
		t.Errorf("Open(>64 MiB): %v", err)
	}
	img, err := NewGradient(8, 8, "#112233", "#445566")
	if err != nil {
		t.Fatal(err)
	}
	pngBytes, err := img.PNG().Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeBytesWithConfig(pngBytes, Config{MaxSourceBytes: 16}); !errors.Is(err, ErrSourceTooLarge) {
		t.Errorf("MaxSourceBytes=16: %v", err)
	}
	if _, err := DecodeBytesWithConfig(pngBytes, Config{MaxSourceBytes: int64(len(pngBytes))}); err != nil {
		t.Errorf("exact cap failed: %v", err)
	}
}

func TestDecodeMaxIntSourceCapStillReads(t *testing.T) {
	src := solidRGBA(2, 2, color.RGBA{255, 0, 0, 255})
	img, err := DecodeWithConfig(bytes.NewReader(encodePNG(t, src)), Config{MaxSourceBytes: math.MaxInt64})
	if err != nil || img.img.Bounds().Dx() != 2 || img.img.Bounds().Dy() != 2 {
		t.Fatalf("MaxInt64 cap decode: err=%v", err)
	}
}
