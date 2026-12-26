package file_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/file"
	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/internal/jpegtest"
	"github.com/DonaldMurillo/gofastr/framework/internal/pngtest"
)

const (
	bombW = 8192
	bombH = 8193
)

func diff32(a, b uint32) int {
	if a > b {
		return int(a - b)
	}
	return int(b - a)
}

func tiffWithGPSAndOrientation(orientation int) []byte {
	return []byte{
		'I', 'I', 0x2A, 0x00, 0x08, 0x00, 0x00, 0x00, 0x02, 0x00,
		0x12, 0x01, 0x03, 0x00, 0x01, 0x00, 0x00, 0x00, byte(orientation), 0x00, 0x00, 0x00,
		0x25, 0x88, 0x04, 0x00, 0x01, 0x00, 0x00, 0x00, 'G', 'P', 'S', 0x00,
		0x00, 0x00, 0x00, 0x00,
	}
}

func jpegSegment(marker byte, payload []byte) []byte {
	n := len(payload) + 2
	return append([]byte{0xFF, marker, byte(n >> 8), byte(n)}, payload...)
}

func app1ExifSegment(tiff []byte) []byte {
	return jpegSegment(0xE1, append([]byte("Exif\x00\x00"), tiff...))
}
func comSegment(s string) []byte { return jpegSegment(0xFE, []byte(s)) }
func adobeSegment(transform byte, extra []byte) []byte {
	return jpegSegment(0xEE, append([]byte{'A', 'd', 'o', 'b', 'e', 0x00, 0x64, 0x00, 0x00, 0x00, 0x00, transform}, extra...))
}

func jpegWithSegments(t *testing.T, encoded []byte, segs ...[]byte) []byte {
	t.Helper()
	if len(encoded) < 2 || encoded[0] != 0xFF || encoded[1] != 0xD8 {
		t.Fatal("encoded fixture is not a JPEG")
	}
	out := []byte{0xFF, 0xD8}
	for _, seg := range segs {
		out = append(out, seg...)
	}
	return append(out, encoded[2:]...)
}

func encodeJPEGBytes(t *testing.T, img image.Image, opt *jpeg.Options) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, opt); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func solidJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 10, G: 200, B: 30, A: 255})
		}
	}
	return encodeJPEGBytes(t, img, nil)
}

func halfRedGreenJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 2))
	for y := range 2 {
		for x := range 4 {
			c := color.RGBA{R: 20, G: 220, B: 20, A: 255}
			if x < 2 {
				c = color.RGBA{R: 220, G: 20, B: 20, A: 255}
			}
			img.Set(x, y, c)
		}
	}
	return encodeJPEGBytes(t, img, nil)
}

func jpegWithEXIF(t *testing.T, orientation int) []byte {
	t.Helper()
	return jpegWithSegments(t, solidJPEG(t, 2, 2), app1ExifSegment(tiffWithGPSAndOrientation(orientation)))
}

func cmykJPEG(segs ...[]byte) []byte {
	b := []byte{0xFF, 0xD8}
	for _, s := range segs {
		b = append(b, s...)
	}
	b = append(b, 0xFF, 0xDB, 0x00, 0x43, 0x00)
	b = append(b, bytes.Repeat([]byte{0x01}, 64)...)
	b = append(b, 0xFF, 0xC0, 0x00, 0x14, 0x08, 0x00, 0x08, 0x00, 0x08, 0x04)
	for id := byte(1); id <= 4; id++ {
		b = append(b, id, 0x11, 0x00)
	}
	b = append(b, 0xFF, 0xC4, 0x00, 0x26)
	for _, class := range []byte{0x00, 0x10} {
		b = append(b, class, 0x01)
		b = append(b, make([]byte, 15)...)
		b = append(b, 0x00)
	}
	b = append(b, 0xFF, 0xDA, 0x00, 0x0E, 0x04)
	for id := byte(1); id <= 4; id++ {
		b = append(b, id, 0x00)
	}
	return append(b, 0x00, 0x3F, 0x00, 0x00, 0xFF, 0xD9)
}

func solidPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	return pngtest.Solid(t, w, h, color.RGBA{R: 10, G: 200, B: 30, A: 255})
}

func pngChunk(typ string, payload []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(payload)))
	out = append(out, typ...)
	out = append(out, payload...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(append([]byte(typ), payload...)))
}

func pngWithMetadata(t *testing.T, orientation int) []byte {
	t.Helper()
	base := solidPNG(t, 2, 2)
	if orientation >= 2 && orientation <= 8 {
		img := image.NewRGBA(image.Rect(0, 0, 2, 1))
		img.Set(0, 0, color.RGBA{R: 220, G: 20, B: 20, A: 255})
		img.Set(1, 0, color.RGBA{R: 20, G: 220, B: 20, A: 255})
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		base = buf.Bytes()
	}
	out := append([]byte{}, base[:len(base)-12]...)
	out = append(out, pngChunk("tEXt", []byte("Comment\x00secret camera serial"))...)
	out = append(out, pngChunk("zTXt", []byte("Comment\x00\x00\x00compressed-secret"))...)
	out = append(out, pngChunk("iTXt", []byte("Keyword\x00\x00\x00\x00int'l secret"))...)
	out = append(out, pngChunk("eXIf", tiffWithGPSAndOrientation(orientation))...)
	return append(out, base[len(base)-12:]...)
}

type webpChunk struct {
	typ     string
	payload []byte
}

func buildWebP(t *testing.T, chunks ...webpChunk) []byte {
	t.Helper()
	body := []byte("WEBP")
	for _, c := range chunks {
		body = append(body, c.typ...)
		body = binary.LittleEndian.AppendUint32(body, uint32(len(c.payload)))
		body = append(body, c.payload...)
		if len(c.payload)%2 == 1 {
			body = append(body, 0)
		}
	}
	return append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body))), body...)
}

func webpWithMetadata(t *testing.T, orientation int, withXMP bool) []byte {
	t.Helper()
	chunks := []webpChunk{
		{typ: "VP8X", payload: []byte{0x0C, 0, 0, 0, 4, 0, 0, 2, 0, 0}},
		{typ: "VP8L", payload: []byte("fake-vp8l-data")},
		{typ: "EXIF", payload: tiffWithGPSAndOrientation(orientation)},
	}
	if withXMP {
		chunks = append(chunks, webpChunk{typ: "XMP ", payload: []byte("<x:xmpmeta>secret xmp</x:xmpmeta>")})
	}
	return buildWebP(t, chunks...)
}

func webpTopChunks(data []byte) map[string][]byte {
	m := map[string][]byte{}
	if len(data) < 12 || string(data[:4]) != "RIFF" {
		return m
	}
	riffEnd := 8 + int(binary.LittleEndian.Uint32(data[4:8]))
	for pos := 12; pos+8 <= riffEnd && pos <= len(data); {
		ct, cl := string(data[pos:pos+4]), int(binary.LittleEndian.Uint32(data[pos+4:pos+8]))
		if pos+8+cl > len(data) {
			break
		}
		m[ct] = data[pos+8 : pos+8+cl]
		pos += 8 + cl + cl%2
	}
	return m
}

func apngWithMetadata(t *testing.T, orientation int) []byte {
	t.Helper()
	base := solidPNG(t, 2, 2)
	var idat []byte
	for pos := 8; pos+8 <= len(base); {
		n := int(binary.BigEndian.Uint32(base[pos : pos+4]))
		if string(base[pos+4:pos+8]) == "IDAT" {
			idat = append(idat, base[pos+8:pos+8+n]...)
		}
		pos += 12 + n
	}
	u32 := func(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
	fctl := func(seq uint32) []byte {
		var b []byte
		for _, v := range []uint32{seq, 2, 2, 0, 0} {
			b = append(b, u32(v)...)
		}
		return append(b, 0, 1, 0, 10, 0, 0)
	}
	out := append(bytes.Clone(base[:8+25]), pngChunk("acTL", append(u32(2), u32(0)...))...)
	out = append(out, pngChunk("tEXt", []byte("Comment\x00secret camera serial"))...)
	out = append(out, pngChunk("eXIf", tiffWithGPSAndOrientation(orientation))...)
	out = append(out, pngChunk("fcTL", fctl(0))...)
	out = append(out, pngChunk("IDAT", idat)...)
	out = append(out, pngChunk("fcTL", fctl(1))...)
	out = append(out, pngChunk("fdAT", append(u32(2), idat...))...)
	return append(out, pngChunk("IEND", nil)...)
}

func pngChunkTypes(data []byte) map[string]int {
	count := map[string]int{}
	for pos := 8; pos+8 <= len(data); {
		n := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		count[string(data[pos+4:pos+8])]++
		pos += 12 + n
	}
	return count
}

func pngBomb(t *testing.T, w, h int) []byte {
	t.Helper()
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:8], uint32(h))
	ihdr[8], ihdr[9] = 8, 6
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	row := make([]byte, 1+w*4)
	for range h {
		if _, err := zw.Write(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	out := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}, pngChunk("IHDR", ihdr)...)
	out = append(out, pngChunk("tEXt", []byte("Comment\x00bomb"))...)
	out = append(out, pngChunk("IDAT", zbuf.Bytes())...)
	return append(out, pngChunk("IEND", nil)...)
}

func idatInflatesTo(t *testing.T, data []byte, want int) error {
	t.Helper()
	var idat []byte
	for pos := 8; pos+8 <= len(data); {
		n := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		typ := string(data[pos+4 : pos+8])
		if typ == "IEND" {
			break
		}
		if typ == "IDAT" {
			idat = append(idat, data[pos+8:pos+8+n]...)
		}
		pos += 12 + n
	}
	zr, err := zlib.NewReader(bytes.NewReader(idat))
	if err != nil {
		return err
	}
	defer zr.Close()
	n, err := io.Copy(io.Discard, zr)
	if err != nil || int(n) != want {
		return fmt.Errorf("inflated %d (err %v), want %d", n, err, want)
	}
	return nil
}

func TestProcessFileField_KeepsEXIFByDefault(t *testing.T) {
	withExif := jpegWithEXIF(t, 1)
	if !bytes.Contains(withExif, []byte("Exif\x00\x00")) || !bytes.Contains(withExif, []byte("GPS\x00")) {
		t.Fatal("fixture missing EXIF/GPS")
	}
	ff, store := processOK(t, withExif, "photo.jpg")
	if !bytes.Equal(store.data, withExif) || !bytes.Contains(store.data, []byte("GPS\x00")) || ff.Size != int64(len(withExif)) {
		t.Errorf("default altered metadata: stored=%d orig=%d size=%d", len(store.data), len(withExif), ff.Size)
	}
}

func checkStripJPEGSubtests(t *testing.T) {
	t.Helper()
	t.Run("JPEG APP1 EXIF with GPS", func(t *testing.T) {
		ff, store := processOK(t, jpegWithEXIF(t, 1), "photo.jpg", file.StripMetadata())
		if bytes.Contains(store.data, []byte("Exif\x00\x00")) || bytes.Contains(store.data, []byte("GPS\x00")) || ff.Size != int64(len(store.data)) {
			t.Errorf("JPEG kept EXIF or wrong size=%d", ff.Size)
		}
		if _, err := jpeg.Decode(bytes.NewReader(store.data)); err != nil {
			t.Errorf("stripped JPEG decode: %v", err)
		}
	})
	t.Run("JPEG COM comment", func(t *testing.T) {
		_, store := processOK(t, jpegWithSegments(t, solidJPEG(t, 2, 2), comSegment("camera serial 4211")), "photo.jpg", file.StripMetadata())
		if bytes.Contains(store.data, []byte("camera serial")) {
			t.Error("JPEG kept comment segment")
		}
	})
	t.Run("JPEG orientation baked upright", func(t *testing.T) {
		_, store := processOK(t, jpegWithSegments(t, halfRedGreenJPEG(t), app1ExifSegment(tiffWithGPSAndOrientation(6))), "photo.jpg", file.StripMetadata())
		if bytes.Contains(store.data, []byte("Exif\x00\x00")) {
			t.Fatal("EXIF survived strip")
		}
		img, err := jpeg.Decode(bytes.NewReader(store.data))
		if err != nil || img.Bounds().Dx() != 2 || img.Bounds().Dy() != 4 {
			t.Fatalf("bounds=%v err=%v, want 2x4", img.Bounds(), err)
		}
		tr, tg, _, _ := img.At(1, 1).RGBA()
		br, bg, _, _ := img.At(1, 2).RGBA()
		if tr>>8 < 150 || tg>>8 > 80 || bg>>8 < 150 || br>>8 > 80 {
			t.Errorf("pixels top=(%d,%d) bot=(%d,%d)", tr>>8, tg>>8, br>>8, bg>>8)
		}
	})
}

func checkStripPNGMeta(t *testing.T) {
	_, store := processOK(t, pngWithMetadata(t, 1), "photo.png", file.StripMetadata())
	for _, m := range []string{"tEXt", "zTXt", "iTXt", "eXIf", "secret camera serial"} {
		if bytes.Contains(store.data, []byte(m)) {
			t.Errorf("PNG kept %q", m)
		}
	}
	if img, err := png.Decode(bytes.NewReader(store.data)); err != nil || img.Bounds().Dx() != 2 || img.Bounds().Dy() != 2 {
		t.Fatalf("stripped PNG decode err=%v", err)
	}
}

func checkStripPNGOrient(t *testing.T) {
	_, store := processOK(t, pngWithMetadata(t, 6), "photo.png", file.StripMetadata())
	img, err := png.Decode(bytes.NewReader(store.data))
	if err != nil || img.Bounds().Dx() != 1 || img.Bounds().Dy() != 2 {
		t.Fatalf("PNG orient decode err=%v", err)
	}
	_, g, _, _ := img.At(0, 0).RGBA()
	r, _, _, _ := img.At(0, 1).RGBA()
	if g>>8 > 100 || r>>8 > 100 {
		t.Errorf("wrong rotated pixels topG=%d botR=%d", g>>8, r>>8)
	}
}

func checkStripWebPMeta(t *testing.T) {
	_, store := processOK(t, webpWithMetadata(t, 1, true), "photo.webp", file.StripMetadata())
	chunks := webpTopChunks(store.data)
	if _, ok := chunks["EXIF"]; ok {
		t.Error("WebP kept EXIF")
	}
	if _, ok := chunks["XMP "]; ok {
		t.Error("WebP kept XMP")
	}
	if !bytes.Contains(chunks["VP8L"], []byte("fake-vp8l")) || bytes.Contains(store.data, []byte("GPS\x00")) {
		t.Error("WebP payload corrupt or kept GPS")
	}
	if vp8x := chunks["VP8X"]; vp8x != nil && vp8x[0]&0x0C != 0 {
		t.Errorf("VP8X flags %#x", vp8x[0])
	}
}

func checkStripWebPOrient(t *testing.T) {
	_, store := processOK(t, webpWithMetadata(t, 6, true), "photo.webp", file.StripMetadata())
	chunks := webpTopChunks(store.data)
	exif := chunks["EXIF"]
	if len(exif) != 26 || exif[18] != 6 || bytes.Contains(exif, []byte("GPS\x00")) {
		t.Fatalf("bad minimal orientation EXIF: len=%d", len(exif))
	}
	if vp8x := chunks["VP8X"]; vp8x == nil || vp8x[0]&0x08 == 0 {
		t.Error("VP8X missing EXIF flag")
	}
}

func checkStripPNGSubtests(t *testing.T) {
	t.Helper()
	t.Run("PNG tEXt zTXt iTXt eXIf", checkStripPNGMeta)
	t.Run("PNG orientation baked upright", checkStripPNGOrient)
	t.Run("clean PNG unchanged", func(t *testing.T) {
		clean := solidPNG(t, 2, 2)
		if _, store := processOK(t, clean, "photo.png", file.StripMetadata()); !bytes.Equal(store.data, clean) {
			t.Error("clean PNG changed")
		}
	})
}

func checkStripWebPSubtests(t *testing.T) {
	t.Helper()
	t.Run("WebP EXIF and XMP chunks", checkStripWebPMeta)
	t.Run("WebP orientation kept minimal", checkStripWebPOrient)
}

func checkStripPassthroughSubtests(t *testing.T) {
	t.Helper()
	t.Run("non-image passthrough", func(t *testing.T) {
		body := []byte("plain text attachment, nothing to strip")
		if _, store := processOK(t, body, "notes.txt", file.StripMetadata()); !bytes.Equal(store.data, body) {
			t.Error("non-image changed")
		}
	})
	t.Run("deriver sees stripped bytes", func(t *testing.T) {
		var seen []byte
		d := funcDeriver(func(_ context.Context, _ upload.Storage, data []byte, _ string) (*file.ImageDerivatives, error) {
			seen = bytes.Clone(data)
			return &file.ImageDerivatives{BlurHash: "LEHV6nWB2yk8pyo0adR*.7kCMdnj"}, nil
		})
		ff, _ := processOK(t, jpegWithEXIF(t, 1), "photo.jpg", file.StripMetadata(), file.WithImageDeriver(d))
		if bytes.Contains(seen, []byte("Exif\x00\x00")) || ff.Image == nil {
			t.Errorf("deriver saw unstripped bytes or nil Image")
		}
	})
}

func TestStripMetadataOption_RemovesSegments(t *testing.T) {
	checkStripJPEGSubtests(t)
	checkStripPNGSubtests(t)
	checkStripWebPSubtests(t)
	checkStripPassthroughSubtests(t)
}

func assertImagesClose(t *testing.T, got, want image.Image) {
	t.Helper()
	gb, wb := got.Bounds(), want.Bounds()
	if gb.Dx() != wb.Dx() || gb.Dy() != wb.Dy() {
		t.Fatalf("bounds %v != %v", gb, wb)
	}
	for y := range wb.Dy() {
		for x := range wb.Dx() {
			gr, gg, gb2, _ := got.At(gb.Min.X+x, gb.Min.Y+y).RGBA()
			wr, wg, wb2, _ := want.At(wb.Min.X+x, wb.Min.Y+y).RGBA()
			if diff32(gr, wr) > 4096 || diff32(gg, wg) > 4096 || diff32(gb2, wb2) > 4096 {
				t.Fatalf("pixel (%d,%d): got (%d,%d,%d) want (%d,%d,%d)", x, y, gr, gg, gb2, wr, wg, wb2)
			}
		}
	}
}

func TestStripOrientationBakeMatchesPipeline(t *testing.T) {
	for orient := 2; orient <= 8; orient++ {
		t.Run(string(rune('0'+orient)), func(t *testing.T) {
			src := jpegWithSegments(t, halfRedGreenJPEG(t), app1ExifSegment(tiffWithGPSAndOrientation(orient)))
			_, store := processOK(t, src, "photo.jpg", file.StripMetadata())
			stripped, err := jpeg.Decode(bytes.NewReader(store.data))
			if err != nil {
				t.Fatal(err)
			}
			orig, err := fwimage.DecodeBytes(src)
			if err != nil {
				t.Fatal(err)
			}
			assertImagesClose(t, stripped, orig.AutoOrient().GoImage())
		})
	}
}

func TestStripKeepsAdobeColourMarker(t *testing.T) {
	t.Parallel()
	body := cmykJPEG(app1ExifSegment(tiffWithGPSAndOrientation(1)), adobeSegment(0, []byte("hidden-trailer")), comSegment("camera serial 4211"))
	if img, err := jpeg.Decode(bytes.NewReader(body)); err != nil {
		t.Fatalf("setup decode: %v", err)
	} else if _, ok := img.(*image.CMYK); !ok {
		t.Fatalf("setup got %T, want *image.CMYK", img)
	}
	_, store := processOK(t, body, "print.jpg", file.StripMetadata())
	if img, err := jpeg.Decode(bytes.NewReader(store.data)); err != nil {
		t.Fatalf("stripped CMYK decode: %v", err)
	} else if _, ok := img.(*image.CMYK); !ok {
		t.Errorf("got %T, want *image.CMYK", img)
	}
	for _, leak := range []string{"Exif\x00\x00", "GPS\x00", "camera serial", "hidden-trailer"} {
		if bytes.Contains(store.data, []byte(leak)) {
			t.Errorf("stripped JPEG kept %q", leak)
		}
	}
}

func TestStripBakesCMYKOrientation(t *testing.T) {
	t.Parallel()
	_, store := processOK(t, cmykJPEG(app1ExifSegment(tiffWithGPSAndOrientation(6)), adobeSegment(0, nil)), "print.jpg", file.StripMetadata())
	if _, err := jpeg.Decode(bytes.NewReader(store.data)); err != nil {
		t.Fatalf("baked CMYK decode: %v", err)
	}
}

func TestStripKeepsAPNGFrames(t *testing.T) {
	for _, orientation := range []int{1, 6} {
		_, store := processOK(t, apngWithMetadata(t, orientation), "anim.png", file.StripMetadata())
		count := pngChunkTypes(store.data)
		if count["acTL"] != 1 || count["fcTL"] != 2 || count["fdAT"] != 1 {
			t.Fatalf("orientation %d: chunks %v", orientation, count)
		}
		if count["tEXt"] != 0 || bytes.Contains(store.data, []byte("secret camera serial")) || bytes.Contains(store.data, []byte("GPS\x00")) {
			t.Errorf("orientation %d: kept metadata", orientation)
		}
		if want := map[int]int{1: 0, 6: 1}[orientation]; count["eXIf"] != want {
			t.Errorf("orientation %d: eXIf=%d want %d", orientation, count["eXIf"], want)
		}
		if _, err := png.Decode(bytes.NewReader(store.data)); err != nil {
			t.Fatalf("orientation %d: decode %v", orientation, err)
		}
	}
}

func TestStripMetadataRedPngBombRefused(t *testing.T) {
	body := pngBomb(t, bombW, bombH)
	cfg, err := png.DecodeConfig(bytes.NewReader(body))
	if err != nil || cfg.Width != bombW || cfg.Height != bombH || int64(cfg.Width)*int64(cfg.Height) <= fwimage.DefaultMaxPixels {
		t.Fatalf("setup broken: %dx%d err=%v", cfg.Width, cfg.Height, err)
	}
	if err := idatInflatesTo(t, body, bombH*(1+bombW*4)); err != nil {
		t.Fatalf("setup broken: %v", err)
	}
	processFail(t, body, "bomb.png", file.StripMetadata())
}

func TestStripMetadataRedJpegOrientBombRefused(t *testing.T) {
	body := jpegWithSegments(t, encodeJPEGBytes(t, image.NewGray(image.Rect(0, 0, bombW, bombH)), &jpeg.Options{Quality: 1}), app1ExifSegment(tiffWithGPSAndOrientation(6)))
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(body))
	if err != nil || cfg.Width != bombW || cfg.Height != bombH || int64(cfg.Width)*int64(cfg.Height) <= fwimage.DefaultMaxPixels {
		t.Fatalf("setup broken: %dx%d err=%v", cfg.Width, cfg.Height, err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(body)); err != nil {
		t.Fatalf("setup broken: %v", err)
	}
	processFail(t, body, "bomb.jpg", file.StripMetadata())
}

func TestStripStuffingCannotBypassBudget(t *testing.T) {
	clean := jpegtest.Progressive(8192, 8192, 3, 0)
	frame := bytes.Index(clean, []byte{0xFF, 0xC2})
	if frame <= 2 {
		t.Fatal("fixture has no frame")
	}
	stuffed := append(append(bytes.Clone(clean[:frame]), 0xFF, 0), clean[frame:]...)
	data := jpegWithSegments(t, stuffed, []byte{0xFF, 0xE0, 0, 7, 'J', 'F', 'I', 'F', 0}, app1ExifSegment(tiffWithGPSAndOrientation(6)))
	if err, _ := processFail(t, data, "stuffed.jpg", file.StripMetadata()); !strings.Contains(err.Error(), "coefficients") {
		t.Fatalf("stuffed header error = %v, want coefficients cap", err)
	}
}

func TestWebPRefusesShortRIFF(t *testing.T) {
	valid := buildWebP(t, webpChunk{typ: "VP8L", payload: []byte("fake-vp8l-data")})
	for size := uint32(0); size < 12; size++ {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			body := bytes.Clone(valid)
			binary.LittleEndian.PutUint32(body[4:8], size)
			if _, store := processFail(t, body, "photo.webp", file.StripMetadata()); len(store.data) != 0 {
				t.Fatalf("RIFF size %d stored %d bytes", size, len(store.data))
			}
		})
	}
	if _, store := processOK(t, valid, "photo.webp", file.StripMetadata()); !bytes.Equal(store.data, valid) {
		t.Fatal("valid container changed")
	}
}

func TestStripMetadataRefusesJPEGScanBomb(t *testing.T) {
	orient := app1ExifSegment(tiffWithGPSAndOrientation(6))
	bomb := jpegWithSegments(t, jpegtest.ScanBomb(64, 64, fwimage.DefaultMaxJPEGScans+1), orient)
	if _, err := jpeg.Decode(bytes.NewReader(bomb)); err != nil {
		t.Fatalf("setup broken: %v", err)
	}
	processFail(t, bomb, "bomb.jpg", file.StripMetadata())
	processOK(t, jpegWithSegments(t, jpegtest.ScanBomb(64, 64, fwimage.DefaultMaxJPEGScans), orient), "ok.jpg", file.StripMetadata())
}

func TestStripMetadataRefusesProgressiveJPEGOverMemoryBudget(t *testing.T) {
	orient := app1ExifSegment(tiffWithGPSAndOrientation(6))
	rows := int(fwimage.DefaultMaxProgressiveJPEGBytes/(3*512*256)) + 1
	for _, tc := range []struct{ w, h int }{{8192, 8192}, {4096, 8 * rows}} {
		processFail(t, jpegWithSegments(t, jpegtest.Progressive(tc.w, tc.h, 3, 3), orient), "bomb.jpg", file.StripMetadata())
	}
}

func TestStripMetadataBudgetsJPEGScansByPixels(t *testing.T) {
	orient := app1ExifSegment(tiffWithGPSAndOrientation(6))
	for _, tc := range []struct{ side, scans int }{
		{8192, fwimage.DefaultMaxJPEGScans},
		{4096, int(fwimage.DefaultMaxJPEGScanPixels/(4096*4096)) + 1},
	} {
		processFail(t, jpegWithSegments(t, jpegtest.ScanBomb(tc.side, tc.side, tc.scans), orient), "bomb.jpg", file.StripMetadata())
	}
}

func TestStripMetadataDropsTrailers(t *testing.T) {
	const secret = "lat=51.5007 lon=-0.1246 serial=4211"
	t.Run("PNG after IEND", func(t *testing.T) {
		var enc bytes.Buffer
		if err := png.Encode(&enc, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
			t.Fatal(err)
		}
		_, store := processOK(t, append(enc.Bytes(), secret...), "photo.png", file.StripMetadata())
		if bytes.Contains(store.data, []byte(secret)) {
			t.Error("stored PNG kept trailer")
		}
		if _, err := png.Decode(bytes.NewReader(store.data)); err != nil {
			t.Errorf("stripped PNG decode: %v", err)
		}
	})
	t.Run("WebP past the RIFF size", func(t *testing.T) {
		body := buildWebP(t, webpChunk{typ: "VP8L", payload: []byte("fake-vp8l-data")})
		_, store := processOK(t, append(bytes.Clone(body), secret...), "photo.webp", file.StripMetadata())
		if bytes.Contains(store.data, []byte(secret)) || !bytes.Equal(store.data, body) {
			t.Errorf("stored WebP kept trailer or changed")
		}
	})
}
