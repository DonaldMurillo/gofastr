package imagefield_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"io"
	"path"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/file"
	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/imagefield"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

// memStore is a minimal upload.Storage recording what got written.
type memStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	failOn  string
}

func newMemStore() *memStore { return &memStore{objects: map[string][]byte{}} }

func (m *memStore) Save(_ context.Context, key string, r io.Reader) error {
	if m.failOn != "" && strings.Contains(key, m.failOn) {
		return io.ErrUnexpectedEOF
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = data
	return nil
}

func (m *memStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}

func (m *memStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[key]
	if !ok {
		return nil, io.EOF
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (m *memStore) Exists(_ context.Context, key string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.objects[key]
	return ok, nil
}

func (m *memStore) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.objects))
	for k := range m.objects {
		out = append(out, k)
	}
	return out
}

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img, err := fwimage.NewGradient(w, h, "#4338CA", "#0E7C86")
	if err != nil {
		t.Fatalf("NewGradient: %v", err)
	}
	data, err := img.PNG().Bytes()
	if err != nil {
		t.Fatalf("PNG: %v", err)
	}
	return data
}

func landscapeConfig() imagefield.Config {
	return imagefield.Config{
		Variants: []fwimage.Variant{
			{Width: 320, Format: fwimage.FormatJPEG, Quality: 80, Suffix: "sm"},
			{Width: 640, Format: fwimage.FormatJPEG, Quality: 82, Suffix: "md"},
		},
		BlurHashX: 4, BlurHashY: 3,
	}
}

func TestDeriveImageProducesVariantsAndHash(t *testing.T) {
	d, err := imagefield.New(landscapeConfig())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store := newMemStore()
	got, err := d.DeriveImage(context.Background(), store, testPNG(t, 800, 600), "products/cover/a1b2-photo.png")
	if err != nil {
		t.Fatalf("DeriveImage: %v", err)
	}
	if len(got.Variants) != 2 {
		t.Fatalf("variants = %d, want 2: %+v", len(got.Variants), got.Variants)
	}
	// Ascending width so the slice drops straight into a srcset.
	if got.Variants[0].Width >= got.Variants[1].Width {
		t.Errorf("variants not ascending by width: %+v", got.Variants)
	}
	if got.BlurHash == "" {
		t.Error("no BlurHash produced")
	}
	// A 4x3 hash is 28 chars; assert the decoder accepts it rather than
	// hardcoding the length.
	if _, err := fwimage.BlurHashDataURL(got.BlurHash, fwimage.BlurHashRenderConfig{}); err != nil {
		t.Errorf("produced BlurHash does not decode: %v", err)
	}
	if got.Placeholder != "" {
		t.Errorf("Placeholder should be empty when not requested, got %.30q", got.Placeholder)
	}

	// Renditions must land beside the original, sharing its directory and
	// its random suffix, so two uploads of "photo.png" never collide.
	for _, v := range got.Variants {
		if !strings.HasPrefix(v.StorageRef, "products/cover/") {
			t.Errorf("rendition %q is not beside the original", v.StorageRef)
		}
		if !strings.Contains(v.StorageRef, "a1b2-photo") {
			t.Errorf("rendition %q dropped the original's unique base name", v.StorageRef)
		}
		if _, ok := store.objects[v.StorageRef]; !ok {
			t.Errorf("rendition %q was never written to storage (wrote %v)", v.StorageRef, store.keys())
		}
	}
}

func TestDeriveImagePlaceholderOptIn(t *testing.T) {
	cfg := landscapeConfig()
	cfg.Placeholder = &fwimage.PlaceholderOptions{Width: 20}
	d, err := imagefield.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := d.DeriveImage(context.Background(), newMemStore(), testPNG(t, 400, 300), "a/b-x.png")
	if err != nil {
		t.Fatalf("DeriveImage: %v", err)
	}
	if !strings.HasPrefix(got.Placeholder, "data:image/") {
		t.Errorf("Placeholder = %.40q, want an inline raster data URL", got.Placeholder)
	}
}

// The derived metadata is persisted and later read back into a render path,
// so it has to satisfy the same invariants as the primary file.
func TestDerivedMetadataPassesFileFieldValidation(t *testing.T) {
	cfg := landscapeConfig()
	cfg.Placeholder = &fwimage.PlaceholderOptions{Width: 20}
	d, _ := imagefield.New(cfg)
	got, err := d.DeriveImage(context.Background(), newMemStore(), testPNG(t, 400, 300), "a/b-x.png")
	if err != nil {
		t.Fatalf("DeriveImage: %v", err)
	}
	if err := got.Validate(); err != nil {
		t.Errorf("derived metadata fails validation: %v", err)
	}
	ff := &file.FileField{URL: "/a/b-x.png", MimeType: "image/png", StorageRef: "a/b-x.png", Image: got}
	if err := ff.Validate(); err != nil {
		t.Errorf("FileField carrying derived metadata fails validation: %v", err)
	}
}

// A non-image on an image field must fail the upload, not store a file with
// no renditions that surfaces as a broken page much later.
func TestDeriveImageRejectsNonImage(t *testing.T) {
	d, _ := imagefield.New(landscapeConfig())
	_, err := d.DeriveImage(context.Background(), newMemStore(), []byte("this is not an image"), "a/b-x.bin")
	if err == nil {
		t.Fatal("expected an error for a non-image upload")
	}
}

func TestDeriveImagePropagatesStorageFailure(t *testing.T) {
	d, _ := imagefield.New(landscapeConfig())
	store := newMemStore()
	store.failOn = "-sm"
	_, err := d.DeriveImage(context.Background(), store, testPNG(t, 800, 600), "a/b-x.png")
	if err == nil {
		t.Fatal("expected a storage failure to surface")
	}
}

func TestDeriveImageClampsToSourceWidth(t *testing.T) {
	d, err := imagefield.New(imagefield.Config{
		Variants: []fwimage.Variant{{Width: 2048, Format: fwimage.FormatJPEG, Quality: 80, Suffix: "lg"}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// A 64px source must not fan out into a 2048px pixel-multiplied file.
	got, err := d.DeriveImage(context.Background(), newMemStore(), testPNG(t, 64, 48), "a/b-x.png")
	if err != nil {
		t.Fatalf("DeriveImage: %v", err)
	}
	if len(got.Variants) != 1 {
		t.Fatalf("variants = %d, want 1", len(got.Variants))
	}
	if got.Variants[0].Width > 64 {
		t.Errorf("rendition upscaled to %dpx from a 64px source", got.Variants[0].Width)
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  imagefield.Config
	}{
		{"derives nothing", imagefield.Config{}},
		{"half a blurhash", imagefield.Config{BlurHashX: 4}},
		{"blurhash out of range", imagefield.Config{BlurHashX: 10, BlurHashY: 10}},
		{"variant without width", imagefield.Config{Variants: []fwimage.Variant{{Format: fwimage.FormatJPEG}}}},
		{"variant without format", imagefield.Config{Variants: []fwimage.Variant{{Width: 100}}}},
		{"variant with unsupported format", imagefield.Config{Variants: []fwimage.Variant{{Width: 100, Format: fwimage.Format(100)}}}},
		{"variants with one name", imagefield.Config{Variants: []fwimage.Variant{
			{Width: 100, Suffix: "sm", Format: fwimage.FormatJPEG},
			{Width: 200, Suffix: "sm", Format: fwimage.FormatJPEG},
		}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := imagefield.New(tc.cfg); err == nil {
				t.Errorf("expected an error for %+v", tc.cfg)
			}
		})
	}
}

func TestDeriveImageRequiresStore(t *testing.T) {
	d, _ := imagefield.New(landscapeConfig())
	if _, err := d.DeriveImage(context.Background(), nil, testPNG(t, 64, 48), "a/b.png"); err == nil {
		t.Fatal("expected an error without a storage backend")
	}
}

// The variants slice is persisted as JSON into a sibling column, so its
// shape is part of the contract a caller reads back.
func TestDerivedVariantsJSONShape(t *testing.T) {
	d, _ := imagefield.New(landscapeConfig())
	got, err := d.DeriveImage(context.Background(), newMemStore(), testPNG(t, 800, 600), "a/b-x.png")
	if err != nil {
		t.Fatalf("DeriveImage: %v", err)
	}
	raw, err := json.Marshal(got.Variants)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back []file.DerivedVariant
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(back) != len(got.Variants) || back[0].StorageRef != got.Variants[0].StorageRef {
		t.Errorf("round trip lost data: %s", raw)
	}
	for _, key := range []string{"storage_ref", "mime", "width", "height"} {
		if !bytes.Contains(raw, []byte(`"`+key+`"`)) {
			t.Errorf("JSON missing %q key: %s", key, raw)
		}
	}
}

func TestNewSnapshotsDeriverOptions(t *testing.T) {
	cfg := imagefield.Config{
		Variants:    []fwimage.Variant{{Width: 4, Format: fwimage.FormatPNG}},
		Placeholder: &fwimage.PlaceholderOptions{Width: 4},
	}
	d, err := imagefield.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Variants[0].Width = -1
	cfg.Placeholder.Width = 1 << 20
	out, err := d.DeriveImage(t.Context(), newMemStore(), testPNG(t, 8, 8), "primary.png")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Variants) != 1 || out.Variants[0].Width != 4 || out.Placeholder == "" {
		t.Fatalf("got %+v, want original configuration", out)
	}
}

// sidewaysJPEG is a 64x32 (landscape) JPEG whose EXIF orientation 6
// says "rotate 90 CW to display": a phone photo taken in portrait.
func sidewaysJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	for y := range 32 {
		for x := range 64 {
			img.Set(x, y, color.RGBA{uint8(x * 4), 80, 160, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	enc := buf.Bytes()
	tiff := []byte{
		'I', 'I', 0x2A, 0x00, 0x08, 0x00, 0x00, 0x00, // little-endian TIFF, IFD0 at 8
		0x01, 0x00, // one entry
		0x12, 0x01, 0x03, 0x00, 0x01, 0x00, 0x00, 0x00, 0x06, 0x00, 0x00, 0x00, // Orientation = 6
		0x00, 0x00, 0x00, 0x00, // no next IFD
	}
	exif := append([]byte("Exif\x00\x00"), tiff...)
	segLen := len(exif) + 2
	out := append([]byte{0xFF, 0xD8, 0xFF, 0xE1, byte(segLen >> 8), byte(segLen)}, exif...)
	return append(out, enc[2:]...)
}

// TestRenditionsFollowOrientation: an EXIF-aware viewer shows the
// original upright, so its renditions and placeholder must be upright
// too. They came out sideways because the decoded source was never
// auto-oriented.
func TestRenditionsFollowOrientation(t *testing.T) {
	t.Parallel()
	d, err := imagefield.New(imagefield.Config{
		Variants:    []fwimage.Variant{{Width: 16, Format: fwimage.FormatJPEG, Suffix: "sm"}},
		Placeholder: &fwimage.PlaceholderOptions{Width: 8},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store := newMemStore()
	got, err := d.DeriveImage(context.Background(), store, sidewaysJPEG(t), "uploads/posts/photo/p_1_ab.jpg")
	if err != nil {
		t.Fatalf("DeriveImage: %v", err)
	}
	v := got.Variants[0]
	if v.Height <= v.Width {
		t.Errorf("rendition is %dx%d, want portrait (source 64x32 with orientation 6)", v.Width, v.Height)
	}
	stored, err := jpeg.DecodeConfig(bytes.NewReader(store.objects[v.StorageRef]))
	if err != nil {
		t.Fatalf("stored rendition does not decode: %v", err)
	}
	if stored.Height <= stored.Width {
		t.Errorf("stored rendition is %dx%d, want portrait", stored.Width, stored.Height)
	}
	_, b64, ok := strings.Cut(got.Placeholder, ";base64,")
	if !ok {
		t.Fatalf("placeholder %.40q is not a base64 data URL", got.Placeholder)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("placeholder base64: %v", err)
	}
	ph, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("placeholder does not decode: %v", err)
	}
	if ph.Height <= ph.Width {
		t.Errorf("placeholder is %dx%d, want portrait", ph.Width, ph.Height)
	}
}

// TestRenditionNamesFitFilenameLimit: the original's key is sized to
// upload.MaxFilenameBytes, so appending "-<suffix>.<ext>" pushed every
// rendition name past it and local storage failed the upload.
func TestRenditionNamesFitFilenameLimit(t *testing.T) {
	t.Parallel()
	if fwimage.MaxVariantNameBytes != upload.MaxFilenameBytes {
		t.Fatalf("image.MaxVariantNameBytes = %d, upload.MaxFilenameBytes = %d: keep them equal",
			fwimage.MaxVariantNameBytes, upload.MaxFilenameBytes)
	}
	key := "uploads/posts/photo/" + upload.UniqueFilename(strings.Repeat("a", 400)+".png")
	if n := len(path.Base(key)); n < upload.MaxFilenameBytes-4 {
		t.Fatalf("setup broken: original name is %d bytes, want near %d", n, upload.MaxFilenameBytes)
	}
	d, err := imagefield.New(landscapeConfig())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := d.DeriveImage(context.Background(), newMemStore(), testPNG(t, 800, 600), key)
	if err != nil {
		t.Fatalf("DeriveImage: %v", err)
	}
	token := strings.TrimSuffix(path.Base(key), ".png")
	token = token[strings.LastIndexByte(token, '_'):]
	for _, v := range got.Variants {
		name := path.Base(v.StorageRef)
		if len(name) > upload.MaxFilenameBytes {
			t.Errorf("rendition name is %d bytes, over upload.MaxFilenameBytes=%d", len(name), upload.MaxFilenameBytes)
		}
		if !strings.Contains(name, token+"-") {
			t.Errorf("rendition %q lost the original's random token %q", name, token)
		}
	}
}

func TestRenditionsSurviveDeletionOfSameNamedUpload(t *testing.T) {
	store := newMemStore()
	d := imagefield.MustNew(imagefield.Config{
		Variants: []fwimage.Variant{{Width: 8, Format: fwimage.FormatPNG}},
	})
	save := func(width int) *file.FileField {
		t.Helper()
		src := bytes.NewReader(testPNG(t, width, 16))
		ff, err := file.ProcessFileField(t.Context(), store, src, "cover.v2.", "posts", "photo", file.WithImageDeriver(d))
		if err != nil {
			t.Fatal(err)
		}
		return ff
	}
	first, second := save(16), save(32)
	if keys := store.keys(); len(keys) != 4 {
		t.Errorf("want two originals and two renditions, got %q", keys)
	}
	if err := file.DeleteFileField(t.Context(), store, first); err != nil {
		t.Fatal(err)
	}
	ref := second.Image.Variants[0].StorageRef
	if ok, err := store.Exists(t.Context(), ref); err != nil || !ok {
		t.Fatalf("deleting %q removed %q's rendition %q (err %v)", first.StorageRef, second.StorageRef, ref, err)
	}
}

// Property: derived rendition keys produced from any client filename are
// writable by LocalStorage (never exposing a reserved Windows device name or
// hidden leading dot when VariantSet trims a long BaseName).
func TestLongNameRenditionKeysWritable(t *testing.T) {
	t.Parallel()

	png := testPNG(t, 64, 48)
	d, err := imagefield.New(imagefield.Config{
		Variants: []fwimage.Variant{
			{Width: 32, Format: fwimage.FormatWebP},
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cases := []struct {
		name     string
		filename string
	}{
		{"happy short", "photo.png"},
		{"front-cut exposes reserved device name", "xxxxcon." + strings.Repeat("a", 210) + ".png"},
		{"front-cut exposes leading dot", "xxxx." + strings.Repeat("a", 210) + ".png"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertRenditionKeysWritable(t, d, png, tc.filename)
		})
	}
}

func assertRenditionKeysWritable(t *testing.T, d *imagefield.Deriver, png []byte, filename string) {
	t.Helper()
	store := teststorage.New(t, t.TempDir())
	ff, err := file.ProcessFileField(
		context.Background(),
		store,
		bytes.NewReader(png),
		filename,
		"posts",
		"cover",
		file.WithImageDeriver(d),
	)
	if err != nil {
		t.Fatalf("ProcessFileField failed: %v", err)
	}
	for _, v := range ff.Image.Variants {
		base := path.Base(v.StorageRef)
		if strings.HasPrefix(base, ".") {
			t.Errorf("rendition %q is a hidden dotfile", base)
		}
		if err := upload.CheckKeySegment(base); err != nil {
			t.Errorf("rendition %q fails CheckKeySegment: %v", base, err)
		}
	}
}

func TestSweepImagefieldNewRefusesTooManyVariants(t *testing.T) {
	vs := make([]fwimage.Variant, fwimage.MaxVariantsPerSet+1)
	for i := range vs {
		vs[i] = fwimage.Variant{Width: i + 1, Format: fwimage.FormatPNG}
	}
	if _, err := imagefield.New(imagefield.Config{Variants: vs}); err == nil {
		t.Fatal("New accepted more than MaxVariantsPerSet variants")
	}
}

func TestSweepImagefieldPassesSetOptionsThrough(t *testing.T) {
	ctx := context.Background()
	webp := []fwimage.Variant{{Width: 64, Format: fwimage.FormatWebP, Suffix: "a"}, {Width: 16, Format: fwimage.FormatWebP, Suffix: "b"}}

	up := imagefield.MustNew(imagefield.Config{Variants: webp, AllowUpscale: true})
	out, err := up.DeriveImage(ctx, newMemStore(), testPNG(t, 32, 32), "x/p.png")
	if err != nil || len(out.Variants) != 2 || out.Variants[0].Width != 16 || out.Variants[1].Width != 64 {
		t.Fatalf("AllowUpscale: %+v, %v; want widths 16 then 64", out, err)
	}
	if !strings.HasSuffix(out.Variants[0].StorageRef, "x/p-b.webp") {
		t.Fatalf("rendition key %q, want x/p-b.webp", out.Variants[0].StorageRef)
	}

	capped := imagefield.MustNew(imagefield.Config{Variants: webp, MaxPixels: 100})
	if _, err := capped.DeriveImage(ctx, newMemStore(), testPNG(t, 32, 32), "x/p.png"); !errors.Is(err, fwimage.ErrDecompressionBomb) {
		t.Fatalf("MaxPixels 100 on a 32x32 upload: %v, want ErrDecompressionBomb", err)
	}

	var anim bytes.Buffer
	pal := color.Palette{color.Black, color.White}
	frames := &gif.GIF{Image: []*image.Paletted{image.NewPaletted(image.Rect(0, 0, 4, 4), pal), image.NewPaletted(image.Rect(0, 0, 4, 4), pal)}, Delay: []int{1, 1}}
	if err := gif.EncodeAll(&anim, frames); err != nil {
		t.Fatal(err)
	}
	strict := imagefield.MustNew(imagefield.Config{Variants: webp, RejectAnimated: true})
	if _, err := strict.DeriveImage(ctx, newMemStore(), anim.Bytes(), "x/a.gif"); !errors.Is(err, fwimage.ErrAnimatedSource) {
		t.Fatalf("RejectAnimated on a two-frame GIF: %v, want ErrAnimatedSource", err)
	}
}
