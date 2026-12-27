package file_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/file"
	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/internal/jpegtest"
	"github.com/DonaldMurillo/gofastr/framework/internal/pngtest"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

type failAfterReader struct {
	data []byte
	off  int
}

func (r *failAfterReader) Read(p []byte) (int, error) {
	if r.off < len(r.data) {
		n := copy(p, r.data[r.off:])
		r.off += n
		return n, nil
	}
	return 0, errors.New("connection reset by peer")
}

func utf16Body(s string, order binary.ByteOrder, bom bool) []byte {
	units := utf16.Encode([]rune(s))
	if bom {
		units = append([]uint16{0xFEFF}, units...)
	}
	out := make([]byte, 2*len(units))
	for i, u := range units {
		order.PutUint16(out[2*i:], u)
	}
	return out
}

func utf32Units(runes []rune, order binary.ByteOrder) []byte {
	out := make([]byte, 4*len(runes))
	for i, r := range runes {
		order.PutUint32(out[4*i:], uint32(r))
	}
	return out
}

func TestProcessFileField_RejectsSVGByDefault(t *testing.T) {
	processFail(t, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), "payload.svg")
}

func TestProcessFileField_RejectsExecutableContentByDefault(t *testing.T) {
	processFail(t, append([]byte("MZ"), bytes.Repeat([]byte{0x00}, 512)...), "payload.exe")
}

func TestProcessFileField_RejectsHTMLByDefault(t *testing.T) {
	processFail(t, []byte("<html><body><script>alert(1)</script></body></html>"), "payload.html")
}

func TestProcessFileField_RejectsOversizeInputByDefault(t *testing.T) {
	processFail(t, bytes.Repeat([]byte("A"), 33<<20), "large.bin")
}

func TestProcessFileField_RejectsHiddenActiveContent(t *testing.T) {
	for name, body := range map[string][]byte{
		"doctype-svg":   []byte(`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"><svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`),
		"bom-script":    append([]byte{0xEF, 0xBB, 0xBF}, []byte("<script>alert(1)</script>")...),
		"img-onerror":   []byte("<img src=x onerror=alert(1)>"),
		"midstream-svg": []byte("x\n<svg onload=alert(1)>"),
		"utf16-svg":     append([]byte{0xFF, 0xFE}, []byte("<svg onload=alert(1)>")...),
	} {
		t.Run(name, func(t *testing.T) { processFail(t, body, "x.svg") })
	}
}

func TestProcessFileField_HardTokenRejected(t *testing.T) {
	t.Parallel()
	for name, body := range map[string][]byte{
		"past-sniff-window":   append(bytes.Repeat([]byte("A"), 600), []byte("<script>alert(1)</script>")...),
		"behind-raster-magic": []byte("GIF89a<svg onload=alert(1)>"),
	} {
		t.Run(name, func(t *testing.T) { t.Parallel(); processFail(t, body, "payload.bin") })
	}
}

func TestProcessFileField_AcceptsBinaryWithToken(t *testing.T) {
	t.Parallel()
	token := []byte(`<?xml version="1.0"?> <style>.x{}</style> <link rel="x"> <img src="x"> javascript:foo()`)
	for name, body := range map[string][]byte{
		"png":       append(bytes.Clone(pngStub), token...),
		"jpeg":      append([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}, token...),
		"pdf":       append([]byte("%PDF-1.7\n%\xE2\xE3\xCF\xD3\n"), token...),
		"gif":       append([]byte("GIF89a"), token...),
		"plain-png": append(bytes.Clone(pngStub), bytes.Repeat([]byte{0x00}, 64)...),
	} {
		t.Run(name, func(t *testing.T) { t.Parallel(); processOK(t, body, "asset."+name) })
	}
}

func assertDeriveFailureNoOrphans(t *testing.T, payload []byte, mk func(context.CancelFunc) file.ImageDeriver) {
	t.Helper()
	store := &captureStorage{checkDeleteCtx: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := file.ProcessFileField(ctx, store, bytes.NewReader(payload), "photo.png", "users", "avatar", file.WithImageDeriver(mk(cancel))); err == nil {
		t.Fatal("upload succeeded despite derive failure")
	}
	for _, k := range store.savedOrder {
		if !slices.Contains(store.deleted, k) {
			t.Fatalf("orphan key %q remains (saved=%v deleted=%v)", k, store.savedOrder, store.deleted)
		}
	}
}

func TestProcessFileFieldDeriveFailureOrphans(t *testing.T) {
	payload := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0x00}, 512)...)
	deriveErr := errors.New("stub deriver: decoding upload failed")
	for _, tc := range []struct {
		name    string
		deriver func(context.CancelFunc) file.ImageDeriver
	}{
		{"derive failure must not orphan the saved primary", func(context.CancelFunc) file.ImageDeriver {
			return funcDeriver(func(context.Context, upload.Storage, []byte, string) (*file.ImageDerivatives, error) {
				return nil, deriveErr
			})
		}},
		{"mid-variant derive failure must not orphan primary and saved renditions", func(context.CancelFunc) file.ImageDeriver {
			return funcDeriver(func(ctx context.Context, store upload.Storage, _ []byte, ref string) (*file.ImageDerivatives, error) {
				if err := store.Save(ctx, ref+"_sm.webp", bytes.NewReader([]byte("rendition"))); err != nil {
					return nil, err
				}
				return nil, deriveErr
			})
		}},
		{"canceled derive failure must not orphan the primary", func(cancel context.CancelFunc) file.ImageDeriver {
			return funcDeriver(func(context.Context, upload.Storage, []byte, string) (*file.ImageDerivatives, error) {
				cancel()
				return nil, deriveErr
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { assertDeriveFailureNoOrphans(t, payload, tc.deriver) })
	}
	t.Run("control success keeps stored bytes", func(t *testing.T) {
		ok := funcDeriver(func(context.Context, upload.Storage, []byte, string) (*file.ImageDerivatives, error) {
			return &file.ImageDerivatives{}, nil
		})
		ff, store := processOK(t, payload, "photo.png", file.WithImageDeriver(ok))
		if len(store.savedOrder) != 1 || store.savedOrder[0] != ff.StorageRef || len(store.deleted) != 0 {
			t.Fatalf("saved=%v deleted=%v ref=%q", store.savedOrder, store.deleted, ff.StorageRef)
		}
	})
}

func TestDeriverFailedUndoStillRolledBack(t *testing.T) {
	store := &captureStorage{failFirstDel: true}
	undoFail := funcDeriver(func(ctx context.Context, s upload.Storage, _ []byte, ref string) (*file.ImageDerivatives, error) {
		key := ref + ".sm"
		if err := s.Save(ctx, key, bytes.NewReader([]byte("rendition"))); err != nil {
			return nil, err
		}
		if err := s.Delete(ctx, key); err != nil {
			return nil, err
		}
		return &file.ImageDerivatives{}, nil
	})
	if _, err := file.ProcessFileField(context.Background(), store, bytes.NewReader(pngStub), "photo.png", "posts", "cover", file.WithImageDeriver(undoFail)); err == nil {
		t.Fatal("ProcessFileField unexpectedly succeeded")
	}
	for key, data := range store.saved {
		t.Errorf("rejected upload left %q (%d bytes) in storage", key, len(data))
	}
}

func TestProcessFileFieldReadErrorStoresNothing(t *testing.T) {
	store := &captureStorage{}
	r := &failAfterReader{data: append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0x00}, 512)...)}
	if _, err := file.ProcessFileField(context.Background(), store, r, "half.png", "posts", "attachment"); err == nil {
		t.Fatal("mid-body read error must fail")
	}
	if store.key != "" {
		t.Fatalf("partial upload saved under %q", store.key)
	}
}

func TestProcessFileFieldCapBoundary(t *testing.T) {
	body := bytes.Repeat([]byte{0x61}, int(file.MaxProcessFileSize))
	ff, _ := processOK(t, body, "big.txt")
	if ff.Size != file.MaxProcessFileSize {
		t.Fatalf("at-cap Size = %d, want %d", ff.Size, file.MaxProcessFileSize)
	}
	if _, store := processFail(t, append(body, 0x61), "big2.txt"); store.key != "" {
		t.Fatalf("over-cap upload stored under %q", store.key)
	}
}

func TestGenerateFilePathNeverEscapesUploads(t *testing.T) {
	for _, name := range []string{
		"../../../etc/passwd", `..\..\..\windows\system32\evil.dll`, "con\r\ntrol\x00name.png",
		"..", ".", "", "/absolute/path.png", `C:\absolute\win.png`, "inner..dots.png",
	} {
		key := file.GenerateFilePath("posts", "attachment", name)
		if key == "" || strings.Contains(key, "..") || strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") || strings.Contains(key, "\\") {
			t.Errorf("unsafe key for %q: %q", name, key)
		}
		for i := range len(key) {
			if key[i] < 0x20 || key[i] == 0x7F {
				t.Errorf("key for %q contains control byte 0x%02X: %q", name, key[i], key)
				break
			}
		}
	}
}

func TestProcessNeverLabelsMarkupFromName(t *testing.T) {
	t.Parallel()
	bin := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05}
	for _, tc := range []struct{ name, filename, forbid string }{
		{"happy pdf fallback", "doc.pdf", ""},
		{"svg ext on unknown bytes", "payload.svg", "image/svg+xml"},
		{"xml ext on unknown bytes", "payload.xml", "application/xml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ff, _ := processOK(t, bin, tc.filename)
			if tc.forbid == "" && ff.MimeType != "application/pdf" {
				t.Errorf("MimeType = %q, want application/pdf", ff.MimeType)
			}
			if tc.forbid != "" && ff.MimeType == tc.forbid {
				t.Errorf("labeled unknown bytes %q from %q", ff.MimeType, tc.filename)
			}
		})
	}
}

func TestAllowTypesRunsBeforeMetadataStrip(t *testing.T) {
	t.Parallel()
	err, _ := processFail(t, []byte{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x01}, "fake.png", file.AllowTypes("image/png"), file.StripMetadata())
	if !errors.Is(err, file.ErrFileFieldType) {
		t.Fatalf("err = %v, want ErrFileFieldType", err)
	}
}

func TestProcessLongDotNamePassesValidate(t *testing.T) {
	t.Parallel()
	ff, _ := processOK(t, pngStub, strings.Repeat("a", 250)+".x.y.png")
	if err := ff.Validate(); err != nil {
		t.Errorf("Validate failed: %v (Filename=%q)", err, ff.Filename)
	}
}

func TestProcessFileField_AllowTypes(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	pdf := []byte("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n1 0 obj\n<<>>\nendobj\n")
	allow := file.AllowTypes(file.ImageTypes...)
	processOK(t, png, "logo.png", allow)
	if err, store := processFail(t, pdf, "logo.png", allow); !errors.Is(err, file.ErrFileFieldType) || store.key != "" {
		t.Fatalf("PDF named .png: err=%v key=%q", err, store.key)
	}
	if err, _ := processFail(t, []byte{0, 1, 2, 3, 4, 5, 6, 7}, "logo.png", allow); !errors.Is(err, file.ErrFileFieldType) {
		t.Fatalf("unknown blob named .png: err=%v", err)
	}
}

func TestMIMEAllowListParity(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	for _, c := range []struct {
		allow []string
		ok    bool
	}{
		{[]string{"image/png"}, true}, {[]string{"Image/PNG"}, true}, {[]string{" image/png ; q=1"}, true},
		{[]string{"image/jpeg", "image/png"}, true}, {[]string{"image/jpeg"}, false},
		{[]string{"image"}, false}, {[]string{"image/png+x"}, false},
	} {
		coreErr := upload.ValidateMIME(bytes.NewReader(png), c.allow)
		_, fileErr := file.ProcessFileField(context.Background(), &captureStorage{}, bytes.NewReader(png), "a.png", "e", "f", file.AllowTypes(c.allow...))
		if (coreErr == nil) != c.ok {
			t.Errorf("core/upload %q: err=%v want ok=%v", c.allow, coreErr, c.ok)
		}
		if fileErr != nil && !errors.Is(fileErr, file.ErrFileFieldType) {
			t.Fatalf("framework/file %q: %v", c.allow, fileErr)
		}
		if (fileErr == nil) != c.ok {
			t.Errorf("framework/file %q: err=%v want ok=%v", c.allow, fileErr, c.ok)
		}
	}
}

func TestWideTextMarkupRejected(t *testing.T) {
	t.Parallel()
	const svg = `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`
	svgRunes := []rune(svg)
	bomSVG := append([]rune{0xFEFF}, svgRunes...)
	for name, body := range map[string][]byte{
		"utf16le-bom":    utf16Body(svg, binary.LittleEndian, true),
		"utf16be-bom":    utf16Body(svg, binary.BigEndian, true),
		"utf16le-nobom":  utf16Body(`<?xml version="1.0"?>`+svg, binary.LittleEndian, false),
		"utf16be-nobom":  utf16Body(`<?xml version="1.0"?>`+svg, binary.BigEndian, false),
		"utf32le-bom":    utf32Units(bomSVG, binary.LittleEndian),
		"utf32be-bom":    utf32Units(bomSVG, binary.BigEndian),
		"utf32le-nobom":  utf32Units(svgRunes, binary.LittleEndian),
		"utf32be-nobom":  utf32Units(svgRunes, binary.BigEndian),
		"utf16le-script": utf16Body("hello\n<script>alert(1)</script>", binary.LittleEndian, true),
		"utf16le-js-uri": utf16Body(`<a href="javascript:alert(1)">x</a>`, binary.LittleEndian, true),
	} {
		t.Run(name, func(t *testing.T) { t.Parallel(); processFail(t, body, "x.svg") })
	}
}

func TestWideTextPlainAccepted(t *testing.T) {
	t.Parallel()
	processOK(t, utf16Body("Grocery list: eggs, milk, café, 東京\n", binary.LittleEndian, true), "notes.txt")
}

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

var pngStub = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 0x0D, 'I', 'H', 'D', 'R'}

type captureStorage struct {
	key            string
	data           []byte
	saved          map[string][]byte
	savedOrder     []string
	deleted        []string
	checkDeleteCtx bool
	failFirstDel   bool
	deleteHit      bool
}

func (s *captureStorage) Save(_ context.Context, key string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.key, s.data = key, data
	if s.saved == nil {
		s.saved = map[string][]byte{}
	}
	s.saved[key] = data
	s.savedOrder = append(s.savedOrder, key)
	return nil
}

func (s *captureStorage) Delete(ctx context.Context, key string) error {
	if s.checkDeleteCtx {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if s.failFirstDel && !s.deleteHit {
		s.deleteHit = true
		return errors.New("flaky: transient delete failure")
	}
	s.deleted = append(s.deleted, key)
	delete(s.saved, key)
	return nil
}

func (s *captureStorage) Get(_ context.Context, key string) (io.ReadCloser, error) {
	if data, ok := s.saved[key]; ok {
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	return io.NopCloser(bytes.NewReader(nil)), nil
}

func (s *captureStorage) Exists(_ context.Context, key string) (bool, error) {
	_, ok := s.saved[key]
	return ok, nil
}

var _ upload.Storage = (*captureStorage)(nil)

type funcDeriver func(context.Context, upload.Storage, []byte, string) (*file.ImageDerivatives, error)

func (f funcDeriver) DeriveImage(ctx context.Context, store upload.Storage, data []byte, primaryRef string) (*file.ImageDerivatives, error) {
	return f(ctx, store, data, primaryRef)
}

func processOK(t *testing.T, body []byte, filename string, opts ...file.ProcessOption) (*file.FileField, *captureStorage) {
	t.Helper()
	store := &captureStorage{}
	ff, err := file.ProcessFileField(context.Background(), store, bytes.NewReader(body), filename, "posts", "photo", opts...)
	if err != nil {
		t.Fatalf("ProcessFileField(%q): %v", filename, err)
	}
	if ff == nil || ff.URL == "" {
		t.Fatal("no stored file")
	}
	return ff, store
}

func processFail(t *testing.T, body []byte, filename string, opts ...file.ProcessOption) (error, *captureStorage) {
	t.Helper()
	store := &captureStorage{}
	_, err := file.ProcessFileField(context.Background(), store, bytes.NewReader(body), filename, "posts", "attachment", opts...)
	if err == nil {
		t.Fatalf("ProcessFileField(%q) unexpectedly succeeded", filename)
	}
	return err, store
}

func TestFileField_RejectsJavaScriptScheme(t *testing.T) {
	t.Parallel()
	for _, u := range []string{
		"javascript:alert(1)", "JAVASCRIPT:alert(1)", "  javascript:alert(1)", "vbscript:msgbox(1)",
		"data:text/html,<script>alert(1)</script>", "data:application/xhtml+xml,<x/>",
		"java\tscript:alert(1)", "java\nscript:alert(1)", "jav\rascript:alert(1)",
		"\x00javascript:alert(1)", "\x0cjavascript:alert(1)", "\x0bjavascript:alert(1)",
		"\x01javascript:alert(1)", "\x1fdata:text/html,<script>alert(1)</script>",
	} {
		if err := (&file.FileField{URL: u}).Validate(); !errors.Is(err, file.ErrFileFieldURLScheme) {
			t.Errorf("URL %q: err = %v; want ErrFileFieldURLScheme", u, err)
		}
	}
}

func TestFileField_RejectsTraversal(t *testing.T) {
	t.Parallel()
	for _, ff := range []*file.FileField{
		{URL: "../../../etc/passwd"}, {URL: "static/../../private.pem"},
		{StorageRef: "../../../etc/passwd"}, {StorageRef: "uploads/../private/key.pem"},
	} {
		if err := ff.Validate(); !errors.Is(err, file.ErrFileFieldTraversal) {
			t.Errorf("%#v: err = %v; want ErrFileFieldTraversal", ff, err)
		}
	}
}

func TestFileField_RejectsXSSInMime(t *testing.T) {
	t.Parallel()
	for _, mt := range []string{"<script>alert(1)</script>", "text/html<script>", `text/html";onerror=`} {
		if err := (&file.FileField{MimeType: mt}).Validate(); !errors.Is(err, file.ErrFileFieldMimeUnsafe) {
			t.Errorf("MIME %q: err = %v; want ErrFileFieldMimeUnsafe", mt, err)
		}
	}
}

func TestFileField_RejectsNegativeSize(t *testing.T) {
	t.Parallel()
	for _, sz := range []int64{-1, -1024, -1 << 30} {
		if err := (&file.FileField{Size: sz}).Validate(); !errors.Is(err, file.ErrFileFieldSize) {
			t.Errorf("size %d: err = %v; want ErrFileFieldSize", sz, err)
		}
	}
}

func TestFileField_RejectsOversize(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("a", file.MaxFileFieldStringBytes+1)
	for _, ff := range []*file.FileField{{URL: big}, {Filename: big}, {MimeType: big}, {StorageRef: big}} {
		if err := ff.Validate(); !errors.Is(err, file.ErrFileFieldOversize) {
			t.Errorf("oversize: err = %v; want ErrFileFieldOversize", err)
		}
	}
}

func TestGenerateFilePath_NoCollision(t *testing.T) {
	t.Parallel()
	seen := make(map[string]struct{}, 1000)
	for i := range 1000 {
		p := file.GenerateFilePath("users", "avatar", "photo.png")
		if !strings.HasPrefix(p, "uploads/users/avatar/photo_") || !strings.HasSuffix(p, ".png") {
			t.Fatalf("unexpected path shape: %q", p)
		}
		if _, dup := seen[p]; dup {
			t.Fatalf("collision after %d calls: %q", i, p)
		}
		seen[p] = struct{}{}
	}
}

func TestFileField_AcceptsLegitimate(t *testing.T) {
	t.Parallel()
	for _, ff := range []*file.FileField{
		{URL: "uploads/posts/avatar/photo_123.png", MimeType: "image/png", Size: 1024, StorageRef: "uploads/posts/avatar/photo_123.png"},
		{URL: "https://cdn.example.com/a.jpg", MimeType: "image/jpeg", Size: 0},
		{URL: "/static/file.pdf", MimeType: "application/pdf", Size: 500},
		nil,
	} {
		if err := ff.Validate(); err != nil {
			t.Errorf("legitimate field rejected: %v", err)
		}
	}
}

func TestPlaceholderAllowListsAgree(t *testing.T) {
	t.Parallel()
	for _, c := range []string{
		"data:image/jpeg;base64,AAAA", "data:image/png;base64,AAAA", "data:image/gif;base64,AAAA",
		"data:image/webp;base64,AAAA", "data:image/avif;base64,AAAA", "data:image/svg+xml;base64,AAAA",
		"data:text/html,<script>alert(1)</script>", "javascript:alert(1)", "https://evil.example/px.gif",
		"HTTPS://evil.example/px.gif", "//evil.example/px.gif", "/uploads/px.gif", "px.gif",
		"DATA:IMAGE/PNG;base64,AAAA", " data:image/png;base64,AAAA", "data:image/png,%0d%0aX",
		`data:image/png,a\b`, "data:image/png",
	} {
		if accepted, painted := (&file.ImageDerivatives{Placeholder: c}).Validate() == nil, urlsafe.InlineRaster(c); accepted != painted {
			t.Fatalf("placeholder %q: Validate=%v but urlsafe.InlineRaster=%v", c, accepted, painted)
		}
	}
}

func TestFileFieldRejectsControlBytes(t *testing.T) {
	t.Parallel()
	payloads := map[string]string{"cr": "ok\rinjected", "lf": "ok\ninjected", "nul": "ok\x00.jpg", "del": "ok\x7finjected"}
	surfaces := map[string]func(string) *file.FileField{
		"url":        func(v string) *file.FileField { return &file.FileField{URL: v} },
		"filename":   func(v string) *file.FileField { return &file.FileField{Filename: v} },
		"mimeType":   func(v string) *file.FileField { return &file.FileField{MimeType: v} },
		"storageRef": func(v string) *file.FileField { return &file.FileField{StorageRef: v} },
	}
	for sname, mk := range surfaces {
		for pname, payload := range payloads {
			if mk(payload).Validate() == nil {
				t.Errorf("Validate accepted %s control byte in %s", pname, sname)
			}
		}
	}
}

func TestFileFieldRejectsFilenameTraversal(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"../../etc/passwd", "a/../../b.png", ".."} {
		if err := (&file.FileField{Filename: n}).Validate(); !errors.Is(err, file.ErrFileFieldTraversal) {
			t.Errorf("Validate accepted traversal filename %q (err=%v)", n, err)
		}
	}
}

func TestProcessFileFieldStripsCtrlInName(t *testing.T) {
	t.Parallel()
	ff, _ := processOK(t, pngStub, "a\r\nContent-Disposition: x\x00.png")
	if err := ff.Validate(); err != nil {
		t.Fatalf("ProcessFileField produced invalid FileField (%v) for %q", err, ff.Filename)
	}
}

func TestProcessFileFieldMeetsOwnContract(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"v2..final.png", "a...b.txt", "report..2.pdf"} {
		ff, _ := processOK(t, pngStub, name)
		if err := ff.Validate(); err != nil {
			t.Errorf("filename %q -> %q fails Validate: %v", name, ff.Filename, err)
		}
	}
	ff, _ := processOK(t, pngStub, "v2..final.png", file.WithImageDeriver(funcDeriver(func(_ context.Context, _ upload.Storage, _ []byte, ref string) (*file.ImageDerivatives, error) {
		return &file.ImageDerivatives{Variants: []file.DerivedVariant{{StorageRef: ref + "_480.webp", MIME: "image/webp", Width: 480, Height: 320}}}, nil
	})))
	if err := ff.Validate(); err != nil {
		t.Errorf("ProcessFileField+deriver produced invalid FileField (%q): %v", ff.Filename, err)
	}
}

func TestProcessFileFieldStripsUnicodeBreaks(t *testing.T) {
	t.Parallel()
	for cname, sep := range map[string]rune{"line-separator": '\u2028', "paragraph-sep": '\u2029', "nel": '\u0085'} {
		ff, _ := processOK(t, pngStub, "pic"+string(sep)+".png")
		if strings.ContainsRune(ff.Filename, sep) {
			t.Errorf("ProcessFileField kept %s (U+%04X) in %q", cname, sep, ff.Filename)
		}
	}
}

func TestVariantRefRejectsControlBytes(t *testing.T) {
	t.Parallel()
	for pname, ref := range map[string]string{
		"cr": "uploads/posts/cover/a\rb.webp", "lf": "uploads/posts/cover/a\nb.webp",
		"nul": "uploads/posts/cover/a\x00b.webp", "del": "uploads/posts/cover/a\x7fb.webp",
	} {
		dv := &file.ImageDerivatives{Variants: []file.DerivedVariant{{StorageRef: ref, MIME: "image/webp", Width: 480, Height: 320}}}
		if err := dv.Validate(); !errors.Is(err, file.ErrFileFieldControlBytes) {
			t.Errorf("ImageDerivatives.Validate accepted %s in %q (err=%v)", pname, ref, err)
		}
		ff := &file.FileField{StorageRef: "uploads/posts/cover/a.webp", MimeType: "image/webp", Size: 1, Image: dv}
		if err := ff.Validate(); !errors.Is(err, file.ErrFileFieldControlBytes) {
			t.Errorf("FileField.Validate accepted %s in variant %q (err=%v)", pname, ref, err)
		}
	}
}

func TestDeleteFileField_RemovesVariants(t *testing.T) {
	t.Parallel()
	store := teststorage.New(t, t.TempDir())
	ctx := context.Background()
	primary, variant := "uploads/profiles/avatar/avatar_1_ab.png", "uploads/profiles/avatar/avatar_1_ab_sm.webp"
	if err := store.Save(ctx, primary, strings.NewReader("primary-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(ctx, variant, strings.NewReader("variant-bytes")); err != nil {
		t.Fatal(err)
	}
	ff := &file.FileField{
		URL: primary, StorageRef: primary,
		Image: &file.ImageDerivatives{Variants: []file.DerivedVariant{{StorageRef: variant, MIME: "image/webp", Width: 320, Height: 240}}},
	}
	if err := file.DeleteFileField(ctx, store, ff); err != nil {
		t.Fatalf("DeleteFileField: %v", err)
	}
	if _, err := store.Get(ctx, primary); err == nil {
		t.Errorf("primary object %q survived DeleteFileField", primary)
	}
	if _, err := store.Get(ctx, variant); err == nil {
		t.Errorf("rendition %q survived DeleteFileField", variant)
	}
	if ok, err := store.Exists(ctx, variant); err == nil && ok {
		t.Errorf("rendition %q still exists after DeleteFileField", variant)
	}
}

func TestFileFieldURLSchemeAllowList(t *testing.T) {
	t.Parallel()
	badSchemes := []struct{ name, val string }{
		{"file scheme", "file:///etc/passwd"}, {"blob scheme", "blob:https://evil.example/id"},
		{"protocol relative", "//evil.example/x.png"}, {"javascript scheme", "javascript:alert(1)"},
	}
	surfaces := []struct {
		name string
		mk   func(string) *file.FileField
	}{
		{"FileField.URL", func(v string) *file.FileField { return &file.FileField{URL: v} }},
		{"FileField.StorageRef", func(v string) *file.FileField { return &file.FileField{StorageRef: v} }},
		{"Variant.StorageRef", func(v string) *file.FileField {
			return &file.FileField{Image: &file.ImageDerivatives{Variants: []file.DerivedVariant{{StorageRef: v}}}}
		}},
	}
	for _, s := range surfaces {
		for _, bc := range badSchemes {
			t.Run(s.name+"/"+bc.name, func(t *testing.T) {
				if err := s.mk(bc.val).Validate(); !errors.Is(err, file.ErrFileFieldURLScheme) {
					t.Errorf("%s(%q): err = %v, want ErrFileFieldURLScheme", s.name, bc.val, err)
				}
			})
		}
	}
	ok := &file.FileField{
		URL: "https://cdn.example.com/photo.png", StorageRef: "uploads/posts/cover/photo_1_ab.png",
		MimeType: "image/png", Image: &file.ImageDerivatives{BlurHash: "LEHV6nWB2yk8pyo0adR*.7kCMdnj"},
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid FileField rejected: %v", err)
	}
}

func TestBlurHashRejectsControlRunes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, bh string }{
		{"crlf", "LEHV6n\r\nX-Injected: 1"}, {"nul", "LEHV6n\x00bad"},
		{"bidi rlo", "LEHV6n\u202Ebad"}, {"c1 control", "LEHV6n\u009Bbad"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := (&file.ImageDerivatives{BlurHash: tc.bh}).Validate(); !errors.Is(err, file.ErrFileFieldControlBytes) {
				t.Errorf("BlurHash(%q): err = %v, want ErrFileFieldControlBytes", tc.bh, err)
			}
		})
	}
}

func TestFileFieldRejectsInvisibleChars(t *testing.T) {
	invisible := []struct {
		name string
		r    rune
	}{
		{"rlo-override", '\u202E'}, {"zero-width-space", '\u200B'}, {"bom", '\uFEFF'}, {"c1-osc-8bit", '\u009B'},
	}
	for _, tc := range invisible {
		shot := "inv" + string(tc.r) + "oice.pdf"
		for fname, set := range map[string]func(*file.FileField){
			"Filename":   func(ff *file.FileField) { ff.Filename = shot },
			"URL":        func(ff *file.FileField) { ff.URL = "uploads/posts/cover/" + shot },
			"StorageRef": func(ff *file.FileField) { ff.StorageRef = "uploads/posts/cover/" + shot },
		} {
			ff := &file.FileField{URL: "uploads/posts/avatar/photo_123.png", MimeType: "image/png", Size: 1024, StorageRef: "uploads/posts/avatar/photo_123.png"}
			set(ff)
			if ff.Validate() == nil {
				t.Errorf("Validate accepted %s U+%04X in %s", tc.name, tc.r, fname)
			}
		}
		if ff, err := file.ProcessFileField(context.Background(), &captureStorage{}, bytes.NewReader(pngStub), shot, "posts", "cover"); err == nil && strings.ContainsRune(ff.Filename, tc.r) {
			t.Errorf("ProcessFileField kept %s U+%04X in %q", tc.name, tc.r, ff.Filename)
		}
	}
}

func checkEscapedFileURL(t *testing.T, store upload.Storage, srvURL, name string) {
	t.Helper()
	body := "contents of " + name
	ff, err := file.ProcessFileField(context.Background(), store, strings.NewReader(body), name, "posts", "attachment")
	if err != nil {
		t.Fatalf("ProcessFileField(%q): %v", name, err)
	}
	wantStem := strings.TrimSuffix(upload.SanitizeFilename(name), ".txt")
	if !strings.Contains(ff.StorageRef, wantStem+"_") {
		t.Errorf("StorageRef %q missing sanitized stem %q", ff.StorageRef, wantStem)
	}
	if ok, err := store.Exists(context.Background(), ff.StorageRef); err != nil || !ok {
		t.Errorf("object not stored under %q: %v %v", ff.StorageRef, ok, err)
	}
	if u, err := url.Parse(ff.URL); err != nil || u.Fragment != "" || u.RawQuery != "" || u.Path != ff.StorageRef {
		t.Errorf("URL %q parsed badly: %v", ff.URL, err)
	}
	if err := ff.Validate(); err != nil {
		t.Errorf("Validate(%q): %v", name, err)
	}
	res, err := http.Get(srvURL + "/uploads/" + ff.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || string(got) != body {
		t.Errorf("GET /uploads/%s = %d %q, want 200 %q", ff.URL, res.StatusCode, got, body)
	}
}

func TestFileFieldURLEscapesName(t *testing.T) {
	store := teststorage.New(t, t.TempDir())
	mux := http.NewServeMux()
	mux.Handle("/uploads/{key...}", upload.ServeHandler(store))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	for _, name := range []string{"report#2026.txt", "what?now.txt", "100%.txt", "a%2Fb.txt"} {
		checkEscapedFileURL(t, store, srv.URL, name)
	}
}

func TestProcessFileFieldStoresAwkwardNamesLocally(t *testing.T) {
	store := upload.NewLocalStorage(t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	for _, name := range []string{"report.", "notes .", "foo. ", "con.tar.gz", "aux.", "nul.txt"} {
		ff, err := file.ProcessFileField(t.Context(), store, bytes.NewReader([]byte("plain text")), name, "posts", "attachment")
		if err != nil {
			t.Errorf("ProcessFileField(%q): %v", name, err)
			continue
		}
		if ok, err := store.Exists(t.Context(), ff.StorageRef); err != nil || !ok {
			t.Errorf("ProcessFileField(%q): key %q not stored (exists=%v err=%v)", name, ff.StorageRef, ok, err)
		}
	}
}
