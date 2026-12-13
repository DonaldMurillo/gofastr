package storage

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/internal/localstoragetest"
)

// DefaultKeyValidator's doc said it prevents traversal, yet it passed an
// absolute key (/etc/passwd) and a NUL byte, and S3Storage refused only
// "..": a//b, ./a and a leading / reached the bucket as keys distinct
// from the object they spell, so a row naming one erased or served an
// object the row's key never named. Property: both refuse an absolute key,
// a control byte, and a key that is not its own clean form, with
// upload.ErrInvalidKey; clean relative keys pass.
var unformedPathKeys = []string{
	"/etc/passwd",
	"/a/b.png",
	"a\x00b.png",
	"a//b.png",
	"./a.png",
	"a/./b.png",
	"a/b/",
	".",
}

var unformedKeys = append(slices.Clone(unformedPathKeys), "a\nb.png", "a\x7fb.png")

// keyOps answers every operation of s as a function of its key.
func keyOps(ctx context.Context, s localstoragetest.Store) map[string]func(string) error {
	return map[string]func(string) error{
		"Save":     func(k string) error { return s.Save(ctx, k, bytes.NewReader([]byte("x"))) },
		"Get":      func(k string) error { _, err := s.Get(ctx, k); return err },
		"GetRange": func(k string) error { _, err := s.GetRange(ctx, k); return err },
		"Delete":   func(k string) error { return s.Delete(ctx, k) },
		"Exists":   func(k string) error { _, err := s.Exists(ctx, k); return err },
	}
}

var formedKeys = []string{"a.png", "uploads/posts/photo/x_1_abc.png", "a b/c-d_e.txt"}

func TestDefaultKeyValidatorRefusesUnformedKeys(t *testing.T) {
	var v DefaultKeyValidator
	for _, k := range unformedKeys {
		if err := v.ValidateKey(k); !errors.Is(err, upload.ErrInvalidKey) {
			t.Errorf("ValidateKey(%q) = %v, want upload.ErrInvalidKey", k, err)
		}
	}
	for _, k := range formedKeys {
		if err := v.ValidateKey(k); err != nil {
			t.Errorf("ValidateKey(%q) refused a clean key: %v", k, err)
		}
	}
}

func TestS3RefusesUnformedKeys(t *testing.T) {
	ctx := context.Background()
	s := NewS3Storage("bucket", "us-east-1", WithS3Client(newMockS3Client()), WithPresigner(&mockPresigner{}))
	ops := map[string]func(string) error{
		"Save":   func(k string) error { return s.Save(ctx, k, bytes.NewReader([]byte("x"))) },
		"Get":    func(k string) error { _, err := s.Get(ctx, k); return err },
		"Delete": func(k string) error { return s.Delete(ctx, k) },
		"Exists": func(k string) error { _, err := s.Exists(ctx, k); return err },
		"PresignedGetURL": func(k string) error {
			_, err := s.PresignedGetURL(ctx, k, time.Hour)
			return err
		},
	}
	for name, op := range ops {
		for _, k := range unformedKeys {
			if err := op(k); !errors.Is(err, upload.ErrInvalidKey) {
				t.Errorf("%s(%q) = %v, want upload.ErrInvalidKey", name, k, err)
			}
		}
	}
	for _, k := range formedKeys {
		if err := ops["Save"](k); err != nil {
			t.Errorf("Save(%q) refused a clean key: %v", k, err)
		}
	}
}

// TestLocalRefusesUnformedKeys covers invalid paths on every operation
// and Windows-portability refusals on writes.
func TestLocalRefusesUnformedKeys(t *testing.T) {
	ctx := context.Background()
	ls := newTestLocalStorage(t, t.TempDir())
	ops := keyOps(ctx, ls)
	for name, op := range ops {
		keys := unformedPathKeys
		if name == "Save" {
			keys = unformedKeys
		}
		for _, k := range append([]string{""}, keys...) {
			if err := op(k); !errors.Is(err, upload.ErrInvalidKey) {
				t.Errorf("%s(%q) = %v, want upload.ErrInvalidKey", name, k, err)
			}
		}
	}
	for _, k := range localstoragetest.LegacyKeys() {
		if err := ls.Save(ctx, k, bytes.NewReader([]byte("x"))); !errors.Is(err, upload.ErrInvalidKey) {
			t.Errorf("Save(%q) = %v, want upload.ErrInvalidKey", k, err)
		}
	}
	for _, k := range formedKeys {
		if err := ls.Save(ctx, k, bytes.NewReader([]byte("x"))); err != nil {
			t.Errorf("Save(%q) refused a clean key: %v", k, err)
		}
	}
}

// TestMemorySaveEmptyKeyIsInvalidKey: MemoryStorage's empty-key refusal must
// wrap upload.ErrInvalidKey, not a plain error ServeHandler would call a 500.
func TestMemorySaveEmptyKeyIsInvalidKey(t *testing.T) {
	if err := NewMemoryStorage().Save(context.Background(), "", bytes.NewReader([]byte("x"))); !errors.Is(err, upload.ErrInvalidKey) {
		t.Errorf("Save(\"\") = %v, want upload.ErrInvalidKey", err)
	}
}

// Property: MemoryStorage enforces canonical object-key validation (refusing
// empty keys, ".." traversal, leading "/", control/NUL/DEL bytes, non-clean
// aliases, and backslashes) with upload.ErrInvalidKey on every operation and
// through upload.ServeHandler.
func TestMemoryRefusesUnformedKeys(t *testing.T) {
	ctx := context.Background()
	ms := NewMemoryStorage()
	ops := keyOps(ctx, ms)
	bad := []string{"", "../escape.txt", "/etc/passwd", "a//b.png", "a\x00b.png", `a\b.png`}
	for name, op := range ops {
		for _, k := range bad {
			if err := op(k); !errors.Is(err, upload.ErrInvalidKey) {
				t.Errorf("MemoryStorage.%s(%q) = %v, want upload.ErrInvalidKey", name, k, err)
			}
		}
	}
	if err := ms.Save(ctx, "uploads/photo.png", bytes.NewReader([]byte("ok"))); err != nil {
		t.Fatalf("Save clean key: %v", err)
	}
	h := upload.ServeHandler(ms)
	for _, path := range []string{"/reports/../../etc/passwd", "/a\x00b.png", "/"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = path
		h(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("ServeHandler(MemoryStorage) GET %q = %d, want 400", path, rec.Code)
		}
	}
}

// A zero or negative expiry is no expiry a presigner can honor: an SDK
// that clamps it to its own default signs a URL for far longer than the
// caller asked, and one that passes it through signs a URL that is dead
// on arrival. Property: both presign calls refuse expires <= 0.
func TestS3PresignRefusesNonPositiveExpiry(t *testing.T) {
	ctx := context.Background()
	s := NewS3Storage("bucket", "us-east-1", WithPresigner(&mockPresigner{}))
	for _, d := range []time.Duration{0, -time.Second} {
		if _, err := s.PresignedGetURL(ctx, "a.txt", d); err == nil {
			t.Errorf("PresignedGetURL(expires=%v) succeeded; want a refusal", d)
		}
		if _, err := s.PresignedPutURL(ctx, "a.txt", d); err == nil {
			t.Errorf("PresignedPutURL(expires=%v) succeeded; want a refusal", d)
		}
	}
	if _, err := s.PresignedGetURL(ctx, "a.txt", time.Minute); err != nil {
		t.Fatalf("a positive expiry was refused: %v", err)
	}
}
