package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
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

func mustNoErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

func mustLogIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}

func newTestLocalStorage(t testing.TB, base string, options ...LocalOption) *LocalStorage {
	t.Helper()
	store := NewLocalStorage(base, options...)
	t.Cleanup(func() { mustLogIf(t, store.Close() != nil, "close local storage failed") })
	return store
}

func readAllKey(t *testing.T, s Storage, key string) []byte {
	t.Helper()
	rc, err := s.Get(context.Background(), key)
	mustNoErr(t, err)
	defer rc.Close()
	got, err := io.ReadAll(rc)
	mustNoErr(t, err)
	return got
}

func assertRoundTrip(t *testing.T, s Storage, key string, content []byte) {
	t.Helper()
	ctx := context.Background()
	mustNoErr(t, s.Save(ctx, key, bytes.NewReader(content)))
	ok, err := s.Exists(ctx, key)
	mustNoErr(t, err)
	mustIf(t, !ok, "Exists returned false after Save")
	mustIf(t, !bytes.Equal(readAllKey(t, s, key), content), "content mismatch")
	mustNoErr(t, s.Delete(ctx, key))
	ok, err = s.Exists(ctx, key)
	mustNoErr(t, err)
	mustIf(t, ok, "Exists returned true after Delete")
}

// --- Local Storage ---

func TestLocalStorageSaveGetDeleteRoundTrip(t *testing.T) {
	assertRoundTrip(t, newTestLocalStorage(t, t.TempDir()), "test/file.txt", []byte("hello, world"))
}

func TestLocalStorageNestedDirectories(t *testing.T) {
	dir := t.TempDir()
	ls := newTestLocalStorage(t, dir)
	key, content := "deep/nested/path/file.dat", []byte("nested content")
	mustNoErr(t, ls.Save(context.Background(), key, bytes.NewReader(content)))
	mustIf(t, !bytes.Equal(readAllKey(t, ls, key), content), "content mismatch")
	_, err := os.Stat(filepath.Join(dir, "deep", "nested", "path", "file.dat"))
	mustNoErr(t, err)
}

func TestLocalStoragePathTraversalBlocked(t *testing.T) {
	dir := t.TempDir()
	ls, ctx := newTestLocalStorage(t, dir), context.Background()
	sentinel := filepath.Join(filepath.Dir(dir), "gofastr-storage-traversal-test")
	mustNoErr(t, os.WriteFile(sentinel, []byte("secret"), 0o644))
	defer os.Remove(sentinel)

	for _, key := range []string{
		"../gofastr-storage-traversal-test",
		"foo/../../" + filepath.Base(dir) + "/../gofastr-storage-traversal-test",
		"/etc/passwd", "CON.txt", "nested/NUL", "file.txt:secret",
	} {
		mustLogIf(t, ls.Save(ctx, key, bytes.NewReader([]byte("bad"))) == nil, "Save(%q) should fail", key)
	}
}

func TestLocalStorageAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	ls, ctx := newTestLocalStorage(t, dir), context.Background()
	mustNoErr(t, ls.Save(ctx, "atomic-test.txt", bytes.NewReader([]byte("initial content"))))
	mustNoErr(t, ls.Save(ctx, "atomic-test.txt", bytes.NewReader([]byte("updated content"))))
	mustIf(t, string(readAllKey(t, ls, "atomic-test.txt")) != "updated content", "overwrite mismatch")
	entries, err := os.ReadDir(dir)
	mustNoErr(t, err)
	for _, e := range entries {
		mustLogIf(t, strings.Contains(e.Name(), ".gofastr-tmp"), "leftover temp file: %s", e.Name())
	}
}

func TestLocalStorageGetNotFound(t *testing.T) {
	_, err := newTestLocalStorage(t, t.TempDir()).Get(context.Background(), "nonexistent.txt")
	mustIf(t, err == nil, "Get should error for missing key")
}

func TestLocalStorageDeleteNotFound(t *testing.T) {
	mustNoErr(t, newTestLocalStorage(t, t.TempDir()).Delete(context.Background(), "nonexistent.txt"))
}

func TestLocalStorageCustomPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not portable on Windows")
	}
	dir := t.TempDir()
	ls := newTestLocalStorage(t, dir, WithPermissions(0o640))
	mustNoErr(t, ls.Save(context.Background(), "secret.txt", bytes.NewReader([]byte("top secret"))))
	info, err := os.Stat(filepath.Join(dir, "secret.txt"))
	mustNoErr(t, err)
	mustIf(t, info.Mode().Perm() != 0o640, "perms = %o, want 0640", info.Mode().Perm())
}

func TestLocalStorageCustomTempDir(t *testing.T) {
	ls := newTestLocalStorage(t, t.TempDir(), WithTempDir(t.TempDir()))
	mustNoErr(t, ls.Save(context.Background(), "with-temp-dir.txt", bytes.NewReader([]byte("content"))))
	rc, err := ls.Get(context.Background(), "with-temp-dir.txt")
	mustNoErr(t, err)
	rc.Close()
}

func TestLocalStorageCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := newTestLocalStorage(t, t.TempDir()).Save(ctx, "cancelled.txt", bytes.NewReader([]byte("data")))
	mustIf(t, err == nil, "Save should fail with cancelled context")
}

// --- Memory Storage ---

func TestMemoryStorageSaveGetDeleteRoundTrip(t *testing.T) {
	ms := NewMemoryStorage()
	assertRoundTrip(t, ms, "test/memory-file.txt", []byte("in-memory content"))
	_, err := ms.Get(context.Background(), "test/memory-file.txt")
	mustIf(t, err == nil, "Get should fail after Delete")
}

func TestMemoryStorageOverwrite(t *testing.T) {
	ms, ctx := NewMemoryStorage(), context.Background()
	mustNoErr(t, ms.Save(ctx, "overwrite.txt", bytes.NewReader([]byte("v1"))))
	mustNoErr(t, ms.Save(ctx, "overwrite.txt", bytes.NewReader([]byte("v2"))))
	mustIf(t, string(readAllKey(t, ms, "overwrite.txt")) != "v2", "expected overwritten content")
}

func TestMemoryStorageEmptyKey(t *testing.T) {
	mustIf(t, NewMemoryStorage().Save(context.Background(), "", bytes.NewReader([]byte("data"))) == nil, "empty key should fail")
}

func TestMemoryStorageConcurrentAccess(t *testing.T) {
	ms, ctx := NewMemoryStorage(), context.Background()
	const n = 50
	var wg sync.WaitGroup
	errCh := make(chan error, n*2)
	for i := range n {
		wg.Go(func() {
			key := fmt.Sprintf("key-%d", i%10)
			if err := ms.Save(ctx, key, bytes.NewReader([]byte(fmt.Sprintf("content-%d-%d", i, time.Now().UnixNano())))); err != nil {
				errCh <- err
			}
		})
		wg.Go(func() {
			rc, err := ms.Get(ctx, fmt.Sprintf("key-%d", i%10))
			if err != nil {
				return
			}
			defer rc.Close()
			if _, err := io.ReadAll(rc); err != nil {
				errCh <- err
			}
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent access error: %v", err)
	}
}

func TestMemoryStorageDeployShape(t *testing.T) {
	deploytest.Run(t, NewMemoryStorage(), deploytest.Grid(
		[]string{deploytest.Refuse}, []string{deploytest.Refuse}, []string{deploytest.Refuse, deploytest.Refuse},
	))
}

func TestMemoryStorageCancellationPreservesObjects(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m := NewMemoryStorage()
	mustNoErr(t, m.Save(context.Background(), "a", strings.NewReader("old")))
	for name, op := range keyOps(ctx, m) {
		mustLogIf(t, !errors.Is(op("a"), context.Canceled), "%s: want context.Canceled", name)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type cancelingReader struct {
	r      io.Reader
	cancel context.CancelFunc
}

func (c cancelingReader) Read(p []byte) (int, error) {
	c.cancel()
	return c.r.Read(p)
}

func TestMemorySaveRefusesOversizeBody(t *testing.T) {
	const limit = 50 << 20
	m, ctx := NewMemoryStorage(), context.Background()
	err := m.Save(ctx, "big", io.LimitReader(zeroReader{}, limit+1))
	mustIf(t, err == nil || !strings.Contains(err.Error(), "too large"), "oversize Save = %v", err)
	mustNoErr(t, m.Save(ctx, "full", io.LimitReader(zeroReader{}, limit)))
	ok, _ := m.Exists(ctx, "big")
	mustIf(t, ok, "oversize body was stored")
}

func TestMemorySaveCanceledMidCopyKeepsObject(t *testing.T) {
	m := NewMemoryStorage()
	_ = m.Save(context.Background(), "a", strings.NewReader("old"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mustIf(t, m.Save(ctx, "a", cancelingReader{strings.NewReader("new"), cancel}) == nil, "canceled Save succeeded")
	mustIf(t, string(readAllKey(t, m, "a")) != "old", "object changed after canceled Save")
}

func TestSaveCanceledMidCopyKeepsObject(t *testing.T) {
	for name, opts := range map[string][]LocalOption{"root": nil, "outside-tmp": {WithTempDir(t.TempDir())}} {
		t.Run(name, func(t *testing.T) {
			s := newTestLocalStorage(t, t.TempDir(), opts...)
			mustNoErr(t, s.Save(context.Background(), "a", strings.NewReader("old")))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mustIf(t, s.Save(ctx, "a", cancelingReader{strings.NewReader("new"), cancel}) == nil, "canceled Save succeeded")
			mustIf(t, string(readAllKey(t, s, "a")) != "old", "object changed after canceled Save")
		})
	}
}

// --- S3 Storage ---

type mockS3Client struct{ objects map[string][]byte }

func newMockS3Client() *mockS3Client { return &mockS3Client{objects: map[string][]byte{}} }

func (m *mockS3Client) PutObject(_ context.Context, _, key string, r io.Reader, _ int64, _ string) error {
	data, _ := io.ReadAll(r)
	m.objects[key] = data
	return nil
}

func (m *mockS3Client) GetObject(_ context.Context, _, key string) (io.ReadCloser, error) {
	data, ok := m.objects[key]
	if !ok {
		return nil, errors.New("not found")
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (m *mockS3Client) DeleteObject(_ context.Context, _, key string) error {
	delete(m.objects, key)
	return nil
}

func (m *mockS3Client) HeadObject(_ context.Context, _, key string) (bool, error) {
	_, ok := m.objects[key]
	return ok, nil
}

type mockPresigner struct{}

func (*mockPresigner) PresignGet(context.Context, string, string, time.Duration) (*url.URL, error) {
	return &url.URL{Scheme: "https", Host: "s3.amazonaws.com", Path: "/bucket/key"}, nil
}
func (*mockPresigner) PresignPut(context.Context, string, string, time.Duration) (*url.URL, error) {
	return &url.URL{Scheme: "https", Host: "s3.amazonaws.com", Path: "/bucket/key"}, nil
}

func TestS3StorageNoClient(t *testing.T) {
	s, ctx := NewS3Storage("bucket", "us-east-1"), context.Background()
	mustIf(t, s.Save(ctx, "key", bytes.NewReader([]byte("data"))) == nil, "Save without client should fail")
	_, err := s.Get(ctx, "key")
	mustIf(t, err == nil, "Get without client should fail")
	mustIf(t, s.Delete(ctx, "key") == nil, "Delete without client should fail")
	_, err = s.Exists(ctx, "key")
	mustIf(t, err == nil, "Exists without client should fail")
}

func TestS3StorageWithClient(t *testing.T) {
	s := NewS3Storage("test-bucket", "us-east-1", WithS3Client(newMockS3Client()))
	assertRoundTrip(t, s, "uploads/photo.jpg", []byte("fake image data"))
}

func TestS3KeyValidationEmptyKey(t *testing.T) {
	s, ctx := NewS3Storage("bucket", "us-east-1", WithS3Client(newMockS3Client())), context.Background()
	mustLogIf(t, s.Save(ctx, "", bytes.NewReader([]byte("data"))) == nil, "Save empty should fail")
	_, err := s.Get(ctx, "")
	mustLogIf(t, err == nil, "Get empty should fail")
	mustLogIf(t, s.Delete(ctx, "") == nil, "Delete empty should fail")
	_, err = s.Exists(ctx, "")
	mustLogIf(t, err == nil, "Exists empty should fail")
}

func TestS3KeyValidationPathTraversal(t *testing.T) {
	s, ctx := NewS3Storage("bucket", "us-east-1", WithS3Client(newMockS3Client())), context.Background()
	for _, key := range []string{"../etc/passwd", "foo/../../secret", ".."} {
		mustLogIf(t, s.Save(ctx, key, bytes.NewReader([]byte("data"))) == nil, "Save(%q) should fail", key)
		_, err := s.Get(ctx, key)
		mustLogIf(t, err == nil, "Get(%q) should fail", key)
		mustLogIf(t, s.Delete(ctx, key) == nil, "Delete(%q) should fail", key)
		_, err = s.Exists(ctx, key)
		mustLogIf(t, err == nil, "Exists(%q) should fail", key)
	}
}

func TestS3PresignedKeyValidation(t *testing.T) {
	s, ctx := NewS3Storage("bucket", "us-east-1", WithPresigner(&mockPresigner{})), context.Background()
	for _, key := range []string{"", "../secret"} {
		_, err := s.PresignedGetURL(ctx, key, time.Hour)
		mustLogIf(t, err == nil, "PresignedGetURL(%q) should fail", key)
		_, err = s.PresignedPutURL(ctx, key, time.Hour)
		mustLogIf(t, err == nil, "PresignedPutURL(%q) should fail", key)
	}
}

func TestS3PresignNoPresignerErrors(t *testing.T) {
	s, ctx := NewS3Storage("bucket", "us-east-1"), context.Background()
	for name, fn := range map[string]func() (*url.URL, error){
		"PresignedGetURL": func() (*url.URL, error) { return s.PresignedGetURL(ctx, "a.txt", time.Hour) },
		"PresignedPutURL": func() (*url.URL, error) { return s.PresignedPutURL(ctx, "a.txt", time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			_, err := fn()
			mustIf(t, err == nil || !strings.Contains(err.Error(), "presigner not configured"), "%s err = %v", name, err)
		})
	}
}

type scriptedS3 struct {
	S3Client
	getErr, headErr error
	exists          bool
	heads           int
}

func (c *scriptedS3) GetObject(context.Context, string, string) (io.ReadCloser, error) {
	return nil, c.getErr
}
func (c *scriptedS3) HeadObject(context.Context, string, string) (bool, error) {
	c.heads++
	return c.exists, c.headErr
}

func TestS3MissingObjectIsNotFound(t *testing.T) {
	sdkErr, outage := errors.New("NoSuchKey: the specified key does not exist"), errors.New("503 slow down")
	for _, tc := range []struct {
		name     string
		client   *scriptedS3
		status   int
		notFound bool
		heads    int
	}{
		{"missing", &scriptedS3{getErr: sdkErr}, http.StatusNotFound, true, 1},
		{"missing and wrapped", &scriptedS3{getErr: errors.Join(upload.ErrNotFound, sdkErr)}, http.StatusNotFound, true, 0},
		{"present but unreadable", &scriptedS3{getErr: sdkErr, exists: true}, http.StatusInternalServerError, false, 1},
		{"check fails", &scriptedS3{getErr: sdkErr, headErr: outage}, http.StatusInternalServerError, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewS3Storage("bucket", "us-east-1", WithS3Client(tc.client))
			_, err := s.Get(context.Background(), "a.png")
			mustLogIf(t, errors.Is(err, upload.ErrNotFound) != tc.notFound || !errors.Is(err, sdkErr), "Get = %v", err)
			mustLogIf(t, tc.client.heads != tc.heads, "heads = %d, want %d", tc.client.heads, tc.heads)
			rec := httptest.NewRecorder()
			upload.ServeHandler(s)(rec, httptest.NewRequest(http.MethodGet, "/a.png", nil))
			mustLogIf(t, rec.Code != tc.status, "GET = %d, want %d", rec.Code, tc.status)
		})
	}
}

// --- Range & Checksum ---

func TestLocalAndMemoryServeRanges(t *testing.T) {
	dir := t.TempDir()
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "f.bin"), []byte("0123456789"), 0o600))
	mem := NewMemoryStorage()
	mustNoErr(t, mem.Save(context.Background(), "f.bin", strings.NewReader("0123456789")))

	for name, s := range map[string]Storage{"local": newTestLocalStorage(t, dir), "memory": mem} {
		t.Run(name, func(t *testing.T) {
			rg, ok := s.(RangeGetter)
			mustIf(t, !ok, "%s does not implement RangeGetter", name)
			rs, err := rg.GetRange(context.Background(), "f.bin")
			mustNoErr(t, err)
			defer rs.Close()
			_, err = rs.Seek(3, io.SeekStart)
			mustNoErr(t, err)
			got, err := io.ReadAll(rs)
			mustNoErr(t, err)
			mustLogIf(t, string(got) != "3456789", "after Seek(3) = %q", got)
		})
	}
}

func TestGetRangeRejectsTraversal(t *testing.T) {
	_, err := newTestLocalStorage(t, t.TempDir()).GetRange(context.Background(), "../../etc/passwd")
	mustIf(t, err == nil, "SECURITY: LocalStorage.GetRange accepted traversal key")
	_, err = NewMemoryStorage().GetRange(context.Background(), "nope")
	mustIf(t, err == nil, "MemoryStorage.GetRange missing key should error")
}

func TestS3DeclinesRangeGetter(t *testing.T) {
	var s Storage = NewS3Storage("bucket", "us-east-1")
	_, ok := s.(RangeGetter)
	mustLogIf(t, ok, "S3Storage should not implement RangeGetter")
}

func TestGetRangeWholeObjectMatchesGet(t *testing.T) {
	mem, want := NewMemoryStorage(), []byte("the quick brown fox")
	mustNoErr(t, mem.Save(context.Background(), "k", bytes.NewReader(want)))
	rs, err := mem.GetRange(context.Background(), "k")
	mustNoErr(t, err)
	defer rs.Close()
	got, _ := io.ReadAll(rs)
	mustLogIf(t, !bytes.Equal(got, want), "GetRange = %q, want %q", got, want)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type errStorage struct{}

func (errStorage) Save(context.Context, string, io.Reader) error { return errors.New("disk full") }
func (errStorage) Delete(context.Context, string) error          { return nil }
func (errStorage) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("not found")
}
func (errStorage) Exists(context.Context, string) (bool, error) { return false, nil }

type patternStream struct {
	remain int64
	b      byte
}

func (s *patternStream) Read(p []byte) (int, error) {
	if s.remain <= 0 {
		return 0, io.EOF
	}
	n := min(s.remain, int64(len(p)))
	for i := range n {
		p[i] = s.b
		s.b++
	}
	s.remain -= n
	return int(n), nil
}

type canceledChecksumStorage struct {
	Storage
	cancel context.CancelFunc
}

func (s canceledChecksumStorage) Get(context.Context, string) (io.ReadCloser, error) {
	s.cancel()
	return io.NopCloser(strings.NewReader("hello")), nil
}

func TestSaveWithChecksumKnownVector(t *testing.T) {
	ms, content := NewMemoryStorage(), []byte("hello world")
	res, err := SaveWithChecksum(context.Background(), ms, "k.txt", bytes.NewReader(content))
	mustNoErr(t, err)
	mustLogIf(t, res.SHA256 != "b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9" || res.Size != int64(len(content)), "res = %+v", res)
	mustLogIf(t, !bytes.Equal(readAllKey(t, ms, "k.txt"), content), "retrieved content mismatch")
}

func TestSaveWithChecksumEmpty(t *testing.T) {
	res, err := SaveWithChecksum(context.Background(), NewMemoryStorage(), "empty", bytes.NewReader(nil))
	mustNoErr(t, err)
	mustLogIf(t, res.Size != 0 || res.SHA256 != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "res = %+v", res)
}

func TestSaveWithChecksumLargeStream(t *testing.T) {
	const size int64 = 5 << 20
	ref := sha256.New()
	n, _ := io.Copy(ref, &patternStream{remain: size})
	want := hex.EncodeToString(ref.Sum(nil))
	res, err := SaveWithChecksum(context.Background(), NewMemoryStorage(), "big.bin", &patternStream{remain: size})
	mustNoErr(t, err)
	mustLogIf(t, res.Size != n || res.SHA256 != want, "res = %+v, want %d %s", res, n, want)
}

func TestVerifyChecksumMatch(t *testing.T) {
	ms, ctx := NewMemoryStorage(), context.Background()
	res, _ := SaveWithChecksum(ctx, ms, "k.txt", bytes.NewReader([]byte("hello world")))
	mustNoErr(t, VerifyChecksum(ctx, ms, "k.txt", res.SHA256))
}

func TestVerifyChecksumMismatch(t *testing.T) {
	ms, ctx := NewMemoryStorage(), context.Background()
	_, _ = SaveWithChecksum(ctx, ms, "k.txt", bytes.NewReader([]byte("hello world")))
	err := VerifyChecksum(ctx, ms, "k.txt", sha256Hex([]byte("totally different content")))
	mustLogIf(t, !errors.Is(err, ErrChecksumMismatch), "expected ErrChecksumMismatch, got %v", err)
}

func TestVerifyChecksumMissingKey(t *testing.T) {
	err := VerifyChecksum(context.Background(), NewMemoryStorage(), "does-not-exist", "b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9")
	mustIf(t, err == nil, "missing key should error")
	mustLogIf(t, errors.Is(err, ErrChecksumMismatch), "missing key must not be ErrChecksumMismatch")
}

func TestVerifyChecksumMalformedHex(t *testing.T) {
	ms, ctx := NewMemoryStorage(), context.Background()
	_, _ = SaveWithChecksum(ctx, ms, "k.txt", bytes.NewReader([]byte("x")))
	for _, c := range []string{"abc", strings.Repeat("0", 63), strings.Repeat("z", 64), "g" + strings.Repeat("0", 63)} {
		err := VerifyChecksum(ctx, ms, "k.txt", c)
		mustLogIf(t, err == nil || errors.Is(err, ErrChecksumMismatch), "VerifyChecksum(%q) = %v, want parse error", c, err)
	}
}

func TestVerifyChecksumRefusesShortDigest(t *testing.T) {
	m := NewMemoryStorage()
	_ = m.Save(context.Background(), "a", strings.NewReader("x"))
	err := VerifyChecksum(context.Background(), m, "a", strings.Repeat("a", 62))
	mustIf(t, err == nil || errors.Is(err, ErrChecksumMismatch), "short digest = %v", err)
}

func TestVerifyChecksumUppercaseHex(t *testing.T) {
	ms, ctx := NewMemoryStorage(), context.Background()
	_, _ = SaveWithChecksum(ctx, ms, "k.txt", bytes.NewReader([]byte("hello world")))
	mustNoErr(t, VerifyChecksum(ctx, ms, "k.txt", strings.ToUpper("b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9")))
}

func TestSaveWithChecksumSaveError(t *testing.T) {
	res, err := SaveWithChecksum(context.Background(), errStorage{}, "k", strings.NewReader("data"))
	mustIf(t, err == nil, "expected Save error")
	mustLogIf(t, res != (SaveResult{}), "expected zero SaveResult, got %+v", res)
}

func TestSaveWithChecksumStopsReadingAfterCancellation(t *testing.T) {
	for name, s := range map[string]Storage{"local": newTestLocalStorage(t, t.TempDir()), "memory": NewMemoryStorage()} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tail := strings.NewReader("remaining bytes")
			res, err := SaveWithChecksum(ctx, s, "upload", io.MultiReader(cancelingReader{strings.NewReader("first"), cancel}, tail))
			mustIf(t, !errors.Is(err, context.Canceled) || res != (SaveResult{}), "got (%+v, %v)", res, err)
			mustIf(t, tail.Len() != int(tail.Size()), "read next chunk after cancellation")
		})
	}
}

func TestVerifyChecksumStopsOnCanceledRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	want := sha256.Sum256([]byte("hello"))
	err := VerifyChecksum(ctx, canceledChecksumStorage{cancel: cancel}, "object", hex.EncodeToString(want[:]))
	mustIf(t, !errors.Is(err, context.Canceled), "VerifyChecksum = %v, want context.Canceled", err)
}
