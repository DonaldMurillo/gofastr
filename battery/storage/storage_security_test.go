package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/internal/localstoragetest"
)

var (
	unformedPathKeys = []string{"/etc/passwd", "/a/b.png", "a\x00b.png", "a//b.png", "./a.png", "a/./b.png", "a/b/", "."}
	unformedKeys     = append(slices.Clone(unformedPathKeys), "a\nb.png", "a\x7fb.png")
	formedKeys       = []string{"a.png", "uploads/posts/photo/x_1_abc.png", "a b/c-d_e.txt"}
)

func keyOps(ctx context.Context, s localstoragetest.Store) map[string]func(string) error {
	return map[string]func(string) error{
		"Save":     func(k string) error { return s.Save(ctx, k, bytes.NewReader([]byte("x"))) },
		"Get":      func(k string) error { _, err := s.Get(ctx, k); return err },
		"GetRange": func(k string) error { _, err := s.GetRange(ctx, k); return err },
		"Delete":   func(k string) error { return s.Delete(ctx, k) },
		"Exists":   func(k string) error { _, err := s.Exists(ctx, k); return err },
	}
}

func assertOpsInvalidKey(t *testing.T, ops map[string]func(string) error, keys []string) {
	t.Helper()
	for name, op := range ops {
		for _, k := range keys {
			mustLogIf(t, !errors.Is(op(k), upload.ErrInvalidKey), "%s(%q) want upload.ErrInvalidKey", name, k)
		}
	}
}

func TestDefaultKeyValidatorRefusesBackslash(t *testing.T) {
	err := (DefaultKeyValidator{}).ValidateKey(`a\b.png`)
	mustIf(t, !errors.Is(err, upload.ErrInvalidKey), "ValidateKey backslash = %v", err)
}

func TestDefaultKeyValidatorRefusesUnformedKeys(t *testing.T) {
	var v DefaultKeyValidator
	for _, k := range unformedKeys {
		mustLogIf(t, !errors.Is(v.ValidateKey(k), upload.ErrInvalidKey), "ValidateKey(%q) want ErrInvalidKey", k)
	}
	for _, k := range formedKeys {
		mustLogIf(t, v.ValidateKey(k) != nil, "ValidateKey(%q) refused clean key", k)
	}
}

func TestS3RefusesUnformedKeys(t *testing.T) {
	ctx := context.Background()
	s := NewS3Storage("bucket", "us-east-1", WithS3Client(newMockS3Client()), WithPresigner(&mockPresigner{}))
	ops := map[string]func(string) error{
		"Save":            func(k string) error { return s.Save(ctx, k, bytes.NewReader([]byte("x"))) },
		"Get":             func(k string) error { _, err := s.Get(ctx, k); return err },
		"Delete":          func(k string) error { return s.Delete(ctx, k) },
		"Exists":          func(k string) error { _, err := s.Exists(ctx, k); return err },
		"PresignedGetURL": func(k string) error { _, err := s.PresignedGetURL(ctx, k, time.Hour); return err },
	}
	assertOpsInvalidKey(t, ops, unformedKeys)
	for _, k := range formedKeys {
		mustLogIf(t, ops["Save"](k) != nil, "Save(%q) refused clean key", k)
	}
}

func TestLocalRefusesUnformedKeys(t *testing.T) {
	ctx, ls := context.Background(), newTestLocalStorage(t, t.TempDir())
	for name, op := range keyOps(ctx, ls) {
		keys := unformedPathKeys
		if name == "Save" {
			keys = unformedKeys
		}
		for _, k := range append([]string{""}, keys...) {
			mustLogIf(t, !errors.Is(op(k), upload.ErrInvalidKey), "%s(%q) want ErrInvalidKey", name, k)
		}
	}
	for _, k := range localstoragetest.LegacyKeys() {
		mustLogIf(t, !errors.Is(ls.Save(ctx, k, bytes.NewReader([]byte("x"))), upload.ErrInvalidKey), "Save(%q) want ErrInvalidKey", k)
	}
	for _, k := range formedKeys {
		mustLogIf(t, ls.Save(ctx, k, bytes.NewReader([]byte("x"))) != nil, "Save(%q) refused clean key", k)
	}
}

func TestMemorySaveEmptyKeyIsInvalidKey(t *testing.T) {
	err := NewMemoryStorage().Save(context.Background(), "", bytes.NewReader([]byte("x")))
	mustLogIf(t, !errors.Is(err, upload.ErrInvalidKey), "Save(\"\") = %v, want ErrInvalidKey", err)
}

func TestMemoryRefusesUnformedKeys(t *testing.T) {
	ctx, ms := context.Background(), NewMemoryStorage()
	assertOpsInvalidKey(t, keyOps(ctx, ms), []string{"", "../escape.txt", "/etc/passwd", "a//b.png", "a\x00b.png", `a\b.png`})
	mustNoErr(t, ms.Save(ctx, "uploads/photo.png", bytes.NewReader([]byte("ok"))))
	h := upload.ServeHandler(ms)
	for _, p := range []string{"/reports/../../etc/passwd", "/a\x00b.png", "/"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = p
		h(rec, req)
		mustLogIf(t, rec.Code != http.StatusBadRequest, "GET %q = %d, want 400", p, rec.Code)
	}
}

func TestS3PresignRefusesNonPositiveExpiry(t *testing.T) {
	ctx, s := context.Background(), NewS3Storage("bucket", "us-east-1", WithPresigner(&mockPresigner{}))
	for _, d := range []time.Duration{0, -time.Second} {
		_, err := s.PresignedGetURL(ctx, "a.txt", d)
		mustLogIf(t, err == nil, "PresignedGetURL(%v) should fail", d)
		_, err = s.PresignedPutURL(ctx, "a.txt", d)
		mustLogIf(t, err == nil, "PresignedPutURL(%v) should fail", d)
	}
	_, err := s.PresignedGetURL(ctx, "a.txt", time.Minute)
	mustNoErr(t, err)
}

func TestLocalDirectoryKeyIsNotAnObject(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	s := newTestLocalStorage(t, dir)
	mustNoErr(t, s.Save(ctx, "uploads/posts/a.png", strings.NewReader("x")))
	for _, key := range []string{"uploads", "uploads/posts"} {
		_, err := s.Get(ctx, key)
		mustLogIf(t, !errors.Is(err, upload.ErrNotFound), "Get(%q) = %v", key, err)
		_, err = s.GetRange(ctx, key)
		mustLogIf(t, !errors.Is(err, upload.ErrNotFound), "GetRange(%q) = %v", key, err)
		ok, err := s.Exists(ctx, key)
		mustLogIf(t, ok || err != nil, "Exists(%q) = %v, %v", key, ok, err)
	}
	mustNoErr(t, s.Save(ctx, "uploads/empty/b.png", strings.NewReader("x")))
	mustNoErr(t, s.Delete(ctx, "uploads/empty/b.png"))
	_, err := os.Stat(filepath.Join(dir, "uploads", "empty"))
	mustNoErr(t, err)
	for _, key := range []string{"uploads/empty", "uploads/posts"} {
		mustLogIf(t, s.Delete(ctx, key) != nil, "Delete(%q) failed", key)
		fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(key)))
		mustLogIf(t, err != nil || !fi.IsDir(), "Delete(%q) removed prefix", key)
	}
}

func TestTraversalRejectedOnEveryOperation(t *testing.T) {
	ls, ctx := newTestLocalStorage(t, t.TempDir()), context.Background()
	keys := []string{"../escape", "a/../../escape", "/etc/passwd"}
	if runtime.GOOS == "windows" {
		keys = append(keys, `\windows\system32`)
	}
	for name, op := range keyOps(ctx, ls) {
		for _, k := range keys {
			mustLogIf(t, op(k) == nil, "%s(%q) allowed traversal", name, k)
		}
	}
	mustLogIf(t, ls.Save(ctx, `\windows\system32`, bytes.NewReader([]byte("x"))) == nil, "Save allowed leading backslash")
}

func TestAliasKeysRefused(t *testing.T) {
	ls, ctx := newTestLocalStorage(t, t.TempDir()), context.Background()
	mustNoErr(t, ls.Save(ctx, "a/b.png", strings.NewReader("owner")))
	assertOpsInvalidKey(t, keyOps(ctx, ls), []string{"a//b.png", "a/./b.png", "./a/b.png", "a/b.png/", "."})
	ok, err := ls.Exists(ctx, "a/b.png")
	mustLogIf(t, err != nil || !ok, "a/b.png missing after aliases: %v %v", ok, err)
}

func TestFoldedDeleteRefused(t *testing.T) {
	base := t.TempDir()
	ls, ctx := newTestLocalStorage(t, base), context.Background()
	mustNoErr(t, ls.Save(ctx, "a/b.png", strings.NewReader("owner")))
	if _, err := os.Stat(filepath.Join(base, "A", "b.png")); err != nil {
		t.Skip("case-sensitive filesystem: A/b.png is another file")
	}
	mustLogIf(t, !errors.Is(ls.Delete(ctx, "A/b.png"), upload.ErrInvalidKey), "Delete(A/b.png) want ErrInvalidKey")
	ok, err := ls.Exists(ctx, "a/b.png")
	mustLogIf(t, err != nil || !ok, "a/b.png lost after folded Delete")
	mustLogIf(t, ls.Delete(ctx, "a/b.png") != nil, "Delete of stored spelling failed")
}

func TestFoldedReadRefused(t *testing.T) {
	base := t.TempDir()
	ls, ctx := newTestLocalStorage(t, base), context.Background()
	mustNoErr(t, ls.Save(ctx, "TenantA/report.txt", strings.NewReader("tenant-a secret")))
	if _, err := os.Stat(filepath.Join(base, "tenanta", "report.txt")); err != nil {
		t.Skip("case-sensitive filesystem: tenanta/report.txt is another file")
	}
	for _, key := range []string{"tenanta/report.txt", "TenantA/REPORT.txt"} {
		if rc, err := ls.Get(ctx, key); !errors.Is(err, upload.ErrInvalidKey) {
			if err == nil {
				_, _ = io.ReadAll(rc)
				rc.Close()
			}
			t.Errorf("Get(%q) = %v, want ErrInvalidKey", key, err)
		}
		if f, err := ls.GetRange(ctx, key); !errors.Is(err, upload.ErrInvalidKey) {
			if err == nil {
				f.Close()
			}
			t.Errorf("GetRange(%q) = %v, want ErrInvalidKey", key, err)
		}
		_, err := ls.Exists(ctx, key)
		mustLogIf(t, !errors.Is(err, upload.ErrInvalidKey), "Exists(%q) = %v, want ErrInvalidKey", key, err)
	}
	mustLogIf(t, string(readAllKey(t, ls, "TenantA/report.txt")) != "tenant-a secret", "stored spelling mismatch")
	ok, err := ls.Exists(ctx, "TenantA/report.txt")
	mustLogIf(t, err != nil || !ok, "stored Exists = %v %v", ok, err)
	ok, err = ls.Exists(ctx, "TenantB/report.txt")
	mustLogIf(t, err != nil || ok, "absent Exists = %v %v", ok, err)
}

func localSuite() localstoragetest.Suite {
	return localstoragetest.Suite{
		NewStore: func(t testing.TB, base string) localstoragetest.Store { return newTestLocalStorage(t, base) },
		Tag:      "storage",
		RootNoun: "BaseDir",
	}
}

func TestLocalStorageRefusesMidResolvePlant(t *testing.T) { localSuite().RefusesMidResolvePlant(t) }
func TestLocalStorageRunsTheSharedStore(t *testing.T)     { localSuite().RunsTheSharedStore(t) }
func TestLocalDeleteIsIdempotent(t *testing.T)            { localSuite().DeleteIsIdempotent(t) }
func TestLegacyKeysStayReachable(t *testing.T)            { localSuite().LegacyKeysStayReachable(t) }
