package file_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/file"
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
