package file

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/DonaldMurillo/gofastr/core/upload"
)

type memStore struct {
	saved   map[string][]byte
	deletes []string
	failDel map[string]bool
}

func newMemStore() *memStore {
	return &memStore{saved: map[string][]byte{}, failDel: map[string]bool{}}
}

func (s *memStore) Save(_ context.Context, key string, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.saved[key] = b
	return nil
}

func (s *memStore) Delete(_ context.Context, key string) error {
	s.deletes = append(s.deletes, key)
	if s.failDel[key] {
		return errors.New("backend down")
	}
	if _, ok := s.saved[key]; !ok {
		return os.ErrNotExist
	}
	delete(s.saved, key)
	return nil
}

func (s *memStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	b, ok := s.saved[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (s *memStore) Exists(_ context.Context, key string) (bool, error) {
	_, ok := s.saved[key]
	return ok, nil
}

type invalidDeriver struct{}

func (invalidDeriver) DeriveImage(ctx context.Context, store upload.Storage, _ []byte, primary string) (*ImageDerivatives, error) {
	if err := store.Save(ctx, primary+".sm", strings.NewReader("r")); err != nil {
		return nil, err
	}
	return &ImageDerivatives{Variants: []DerivedVariant{{StorageRef: primary + "/../x"}}}, nil
}

func encodeTestPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func encodeTestJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func riffChunk(typ string, payload []byte) []byte {
	b := append([]byte(typ), byte(len(payload)), byte(len(payload)>>8), 0, 0)
	b = append(b, payload...)
	if len(payload)%2 == 1 {
		b = append(b, 0)
	}
	return b
}

func riff(chunks ...[]byte) []byte {
	body := []byte("WEBP")
	for _, c := range chunks {
		body = append(body, c...)
	}
	n := len(body)
	return append([]byte{'R', 'I', 'F', 'F', byte(n), byte(n >> 8), 0, 0}, body...)
}

func utf16LE(s string) []byte {
	out := []byte{0xFF, 0xFE}
	for _, u := range utf16.Encode([]rune(s)) {
		out = append(out, byte(u), byte(u>>8))
	}
	return out
}

func TestRejectUnsafeContentTable(t *testing.T) {
	pngHdr, pad := "\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR", strings.Repeat("a", 600)
	reject := map[string]string{
		"elf": "\x7fELF\x02\x01\x01", "macho-feedfacf": "\xfe\xed\xfa\xcf....",
		"macho-cffaedfe": "\xcf\xfa\xed\xfe....", "macho-cafebabe": "\xca\xfe\xba\xbe....",
		"macho-bebafeca": "\xbe\xba\xfe\xca....", "macho-cefaedfe": "\xce\xfa\xed\xfe....",
		"div-sniffed": "<div>hi</div>", "soft-late-in-window": strings.Repeat("a", 200) + "<link rel=x>",
		"soft-js-upper": "go to JAVASCRIPT:alert(1)", "soft-js": "go to javascript:alert(1)",
		"soft-case": "x <ImG src=x>", "hard-upper": "x <SCRIPT>", "hard-mixed": "x <sCrIpT>",
	}
	for _, tok := range []string{"<math", "<base", "<svg", "<script", "<iframe", "<html", "<!doctype", "<object", "<embed"} {
		reject["hard-past-window-"+tok] = pngHdr + pad + tok
	}
	for name, body := range reject {
		if err := rejectUnsafeContent([]byte(body)); !errors.Is(err, ErrFileFieldUnsafeContent) {
			t.Errorf("%s: err = %v, want ErrFileFieldUnsafeContent", name, err)
		}
	}
	for name, body := range map[string]string{
		"soft-past-window": pad + "<img src=x>", "zip-soft-in-head": "PK\x03\x04<img src=x>", "png-soft-in-head": pngHdr + "<img src=x>",
	} {
		if err := rejectUnsafeContent([]byte(body)); err != nil {
			t.Errorf("%s: err = %v, want accepted", name, err)
		}
	}
}

func TestProcessFileFieldTypeFromNameOnlyForUnknownBytes(t *testing.T) {
	ff, err := ProcessFileField(context.Background(), newMemStore(), bytes.NewReader([]byte{0, 1, 2, 3, 4, 5}), "report.pdf", "e", "f")
	if err != nil || ff.MimeType != "application/pdf" {
		t.Fatalf("MimeType=%q err=%v, want application/pdf", ff.MimeType, err)
	}
}

func TestProcessAndDeleteNeedStorage(t *testing.T) {
	if _, err := ProcessFileField(context.Background(), nil, strings.NewReader("x"), "a.txt", "e", "f"); err == nil {
		t.Error("ProcessFileField accepted a nil store")
	}
	if err := DeleteFileField(context.Background(), nil, &FileField{StorageRef: "k"}); err == nil {
		t.Error("DeleteFileField accepted a nil store")
	}
	if err := DeleteFileField(context.Background(), newMemStore(), nil); err != nil {
		t.Errorf("DeleteFileField(nil field) = %v", err)
	}
}

func TestInvalidDerivativesRollBack(t *testing.T) {
	store := newMemStore()
	_, err := ProcessFileField(context.Background(), store, bytes.NewReader([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")), "a.png", "e", "f", WithImageDeriver(invalidDeriver{}))
	if !errors.Is(err, ErrFileFieldTraversal) || len(store.saved) != 0 {
		t.Fatalf("err=%v saved=%v, want ErrFileFieldTraversal and empty store", err, store.saved)
	}
}

func TestDeleteFileFieldContract(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	store.saved["p"] = []byte("x")
	ff := &FileField{StorageRef: "p", Image: &ImageDerivatives{Variants: []DerivedVariant{{StorageRef: "p"}, {StorageRef: "gone"}, {}}}}
	if err := DeleteFileField(ctx, store, ff); err != nil {
		t.Fatalf("missing rendition error: %v", err)
	}
	if got := strings.Join(store.deletes, ","); got != "gone,p" {
		t.Fatalf("deletes = %q, want gone,p", got)
	}
	store = newMemStore()
	store.saved["p"], store.saved["v"] = []byte("x"), []byte("y")
	store.failDel["v"] = true
	ff = &FileField{StorageRef: "p", Image: &ImageDerivatives{Variants: []DerivedVariant{{StorageRef: "v"}}}}
	if err := DeleteFileField(ctx, store, ff); err == nil || !strings.Contains(err.Error(), "v (") {
		t.Fatalf("failed delete err = %v", err)
	}
	if _, ok := store.saved["p"]; ok {
		t.Fatal("primary was not attempted after rendition failed")
	}
}

func TestImageDerivativesValidateTable(t *testing.T) {
	long := strings.Repeat("a", MaxFileFieldStringBytes+1)
	for name, c := range map[string]struct {
		d    ImageDerivatives
		want error
	}{
		"ref-oversize":        {ImageDerivatives{Variants: []DerivedVariant{{StorageRef: long}}}, ErrFileFieldOversize},
		"ref-scheme":          {ImageDerivatives{Variants: []DerivedVariant{{StorageRef: "javascript:x"}}}, ErrFileFieldURLScheme},
		"ref-traversal":       {ImageDerivatives{Variants: []DerivedVariant{{StorageRef: "a/../b"}}}, ErrFileFieldTraversal},
		"ref-bidi":            {ImageDerivatives{Variants: []DerivedVariant{{StorageRef: "a\u202eb"}}}, ErrFileFieldControlBytes},
		"mime-oversize":       {ImageDerivatives{Variants: []DerivedVariant{{MIME: "image/" + long}}}, ErrFileFieldOversize},
		"mime-bidi":           {ImageDerivatives{Variants: []DerivedVariant{{MIME: "image/\u200bwebp"}}}, ErrFileFieldControlBytes},
		"mime-control":        {ImageDerivatives{Variants: []DerivedVariant{{MIME: "image/webp\r\n"}}}, ErrFileFieldControlBytes},
		"mime-unsafe":         {ImageDerivatives{Variants: []DerivedVariant{{MIME: "image/<x>"}}}, ErrFileFieldMimeUnsafe},
		"height-negative":     {ImageDerivatives{Variants: []DerivedVariant{{Height: -1}}}, ErrFileFieldSize},
		"placeholder-long":    {ImageDerivatives{Placeholder: "data:image/png," + long}, ErrFileFieldOversize},
		"blurhash-long":       {ImageDerivatives{BlurHash: long}, ErrFileFieldOversize},
		"placeholder-remote":  {ImageDerivatives{Placeholder: "https://t.example/p.gif"}, ErrFileFieldURLScheme},
		"placeholder-no-type": {ImageDerivatives{Placeholder: "data:image/,x"}, ErrFileFieldURLScheme},
	} {
		if err := c.d.Validate(); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
	if err := (&ImageDerivatives{Placeholder: "DATA:IMAGE/PNG;base64,AAAA"}).Validate(); err != nil {
		t.Errorf("upper-case raster data: URL refused: %v", err)
	}
}

func TestVariantStorageRefsAndExternalURL(t *testing.T) {
	if refs, ok := VariantStorageRefs([]byte(`[{"storage_ref":"a"},{"storage_ref":""},{"mime":"x"}]`)); !ok || len(refs) != 1 || refs[0] != "a" {
		t.Errorf("refs = %v %v, want [a] true", refs, ok)
	}
	if _, ok := VariantStorageRefs([]byte(`{"storage_ref":"a"}`)); ok {
		t.Error("JSON object read as variants array")
	}
	if refs, ok := VariantStorageRefs([]byte(`null`)); ok || len(refs) != 0 {
		t.Errorf("null: refs=%v ok=%v", refs, ok)
	}
	if refs, ok := VariantStorageRefs([]byte(`[]`)); !ok || len(refs) != 0 {
		t.Errorf("[]: refs=%v ok=%v", refs, ok)
	}
	for s, want := range map[string]bool{"http://h/x": true, "HTTPS://h/x": true, "/uploads/x": false, "ftp://h/x": false, "http:///x": false} {
		if got := IsExternalURL(s); got != want {
			t.Errorf("IsExternalURL(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestStripJPEGWalk(t *testing.T) {
	out, err := stripJPEG(append(encodeTestJPEG(t, image.NewGray(image.Rect(0, 0, 4, 4))), "TRAILER"...))
	if err != nil || bytes.Contains(out, []byte("TRAILER")) {
		t.Errorf("JPEG trailer after EOI kept (err %v)", err)
	}
	out, err = stripJPEG([]byte("\xff\xd8\xff\xff\xfe\x00\x03x\xff\xda\x00\x02ab\xff\xd0cd\xff\x00\xff\xd9"))
	if err != nil || string(out) != "\xff\xd8\xff\xda\x00\x02ab\xff\xd0cd\xff\x00\xff\xd9" {
		t.Fatalf("stripJPEG = %q, err = %v", out, err)
	}
	if _, err := stripJPEG([]byte("\xff\xd8\xff\xe1\x00\x01xx\xff\xd9")); err == nil {
		t.Error("segment length under 2 accepted")
	}
}

func TestSpliceAPNGDropsTextAndTrailer(t *testing.T) {
	data := appendPNGChunk([]byte("\x89PNG\r\n\x1a\n"), "acTL", []byte{0, 0, 0, 1, 0, 0, 0, 0})
	data = appendPNGChunk(data, "iTXt", []byte("secret-itxt"))
	data = appendPNGChunk(data, "IDAT", []byte("frame"))
	data = append(appendPNGChunk(data, "IEND", nil), "TRAILER-TRAILER-TRAILER!"...)
	out := spliceAPNG(data, 0)
	for _, bad := range []string{"secret-itxt", "TRAILER-"} {
		if bytes.Contains(out, []byte(bad)) {
			t.Errorf("spliced APNG keeps %q", bad)
		}
	}
	if !bytes.Contains(out, []byte("frame")) {
		t.Error("spliced APNG lost its frame")
	}
}

func TestStripPNGReadsPrefixedEXIFOrientation(t *testing.T) {
	raw := encodeTestPNG(t, image.NewGray(image.Rect(0, 0, 3, 1)))
	const ihdrEnd = 8 + 12 + 13
	data := append(appendPNGChunk(bytes.Clone(raw[:ihdrEnd]), "eXIf", append([]byte("Exif\x00\x00"), minimalOrientationTIFF(6)...)), raw[ihdrEnd:]...)
	out, err := stripPNG(data)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(out)); err != nil || cfg.Width != 1 || cfg.Height != 3 {
		t.Fatalf("stripped PNG is %dx%d (err %v), want 1x3", cfg.Width, cfg.Height, err)
	}
}

func TestStripPNGPreservesOrientedNRGBA64(t *testing.T) {
	src := image.NewNRGBA64(image.Rect(0, 0, 3, 2))
	src.SetNRGBA64(0, 0, color.NRGBA64{R: 0x1234, G: 0x5678, B: 0x9abc, A: 0xdef0})
	src.SetNRGBA64(2, 0, color.NRGBA64{R: 0xa1b2, G: 0xc3d4, B: 0xe5f6, A: 0xffff})
	src.SetNRGBA64(1, 1, color.NRGBA64{R: 0x1357, G: 0x2468, B: 0x9ace, A: 0})
	raw := encodeTestPNG(t, src)
	const ihdrEnd = 8 + 12 + 13
	out, err := stripPNG(append(appendPNGChunk(bytes.Clone(raw[:ihdrEnd]), "eXIf", minimalOrientationTIFF(6)), raw[ihdrEnd:]...))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := decoded.(*image.NRGBA64)
	if !ok || got.Bounds() != image.Rect(0, 0, 2, 3) {
		t.Fatalf("decoded %T bounds=%v, want *image.NRGBA64 2x3", decoded, decoded.Bounds())
	}
	for y := range 2 {
		for x := range 3 {
			if p, want := got.NRGBA64At(1-y, x), src.NRGBA64At(x, y); p != want {
				t.Errorf("pixel (%d,%d) = %#v, want %#v", x, y, p, want)
			}
		}
	}
}

func TestStripMetadataRefusesMissingEndMarkers(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 4, 4))
	for _, tc := range []struct {
		name string
		body []byte
		want string
	}{
		{"truncated.jpg", bytes.TrimSuffix(encodeTestJPEG(t, img), []byte{0xff, 0xd9}), "missing EOI"},
		{"truncated.png", bytes.TrimSuffix(encodeTestPNG(t, img), appendPNGChunk(nil, "IEND", nil)), "missing IEND"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemStore()
			_, err := ProcessFileField(context.Background(), store, bytes.NewReader(tc.body), tc.name, "posts", "photo", StripMetadata())
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(store.saved) != 0 {
				t.Errorf("err=%v saved=%d, want %q and 0 saved", err, len(store.saved), tc.want)
			}
		})
	}
}

func TestStripPixelCapRefusesEmptyDimensions(t *testing.T) {
	for _, d := range [][2]int{{0, 5}, {5, 0}} {
		if checkStripPixelCap(d[0], d[1]) == nil {
			t.Errorf("checkStripPixelCap(%d, %d) accepted", d[0], d[1])
		}
	}
}

func TestStripWebPContainer(t *testing.T) {
	short := riff(riffChunk("VP8L", []byte("abcd")))
	short[4] = 200
	if _, err := stripWebP(short); err == nil {
		t.Error("RIFF size past file accepted")
	}
	out, err := stripWebP(riff(riffChunk("VP8X", make([]byte, 10)), riffChunk("VP8L", []byte("odd")), riffChunk("EXIF", minimalOrientationTIFF(6))))
	if err != nil {
		t.Fatal(err)
	}
	if out[12+8]&webpVP8XEXIFFlag == 0 || !bytes.Contains(out, []byte("odd\x00EXIF")) {
		t.Errorf("invalid stripped WebP output: %q", out)
	}
}

func TestOrientationSevenIsTransverse(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 2, 2))
	src.Pix = []byte{'A', 'B', 'C', 'D'}
	got := applyOrientation(src, 7)
	for p, v := range map[[2]int]byte{{0, 0}: 'D', {1, 0}: 'B', {0, 1}: 'C', {1, 1}: 'A'} {
		if r, _, _, _ := got.At(p[0], p[1]).RGBA(); byte(r>>8) != v {
			t.Errorf("pixel %v = %q, want %q", p, byte(r>>8), v)
		}
	}
}

func TestWideTextScanRules(t *testing.T) {
	for name, body := range map[string][]byte{
		"hard-upper": utf16LE("x <SCRIPT>"), "soft-in-window": utf16LE(strings.Repeat("a", 40) + " <link rel=x>"), "sniffed-markup": utf16LE("<div>x</div>"),
	} {
		if err := rejectWideText(body); !errors.Is(err, ErrFileFieldUnsafeContent) {
			t.Errorf("%s: err = %v, want ErrFileFieldUnsafeContent", name, err)
		}
	}
	misaligned := append([]byte{0xFF, 0xFE, 0x41}, utf16LE("<script>")[2:]...)
	for name, body := range map[string][]byte{
		"non-ascii-units": utf16LE("ļscript>"), "misaligned": misaligned, "soft-past-window": utf16LE(strings.Repeat("a", 600) + " <img src=x>"),
	} {
		if err := rejectWideText(body); err != nil {
			t.Errorf("%s: err = %v, want accepted", name, err)
		}
	}
}
