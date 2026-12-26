package file_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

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
