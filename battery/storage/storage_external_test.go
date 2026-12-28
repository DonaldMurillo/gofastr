package storage_test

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
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/storage"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

func newTestLocalStorage(t testing.TB, base string, options ...storage.LocalOption) *storage.LocalStorage {
	t.Helper()
	store := storage.NewLocalStorage(base, options...)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close local storage: %v", err)
		}
	})
	return store
}

type localBackend interface {
	Save(context.Context, string, io.Reader) error
	Close() error
}

func openBackend(t *testing.T, kind, dir string) localBackend {
	t.Helper()
	var s localBackend = upload.NewLocalStorage(dir)
	if kind == "storage" {
		s = storage.NewLocalStorage(dir)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestLocalStorageCloseReleasesDirectory(t *testing.T) {
	for _, name := range []string{"storage", "upload"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			store := openBackend(t, name, dir)
			if err := store.Save(context.Background(), "object", strings.NewReader("content")); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatalf("second Close: %v", err)
			}
			if err := os.RemoveAll(dir); err != nil {
				t.Fatalf("closed storage still holds directory: %v", err)
			}
		})
	}
}

type gateReader struct {
	started, release chan struct{}
	r                io.Reader
	once             bool
}

func (g *gateReader) Read(p []byte) (int, error) {
	if !g.once {
		g.once = true
		close(g.started)
		<-g.release
	}
	return g.r.Read(p)
}

func runFoldedKeyRace(t *testing.T, name string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "probe-A"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "probe-a")); err != nil {
		t.Skip("filesystem is case-sensitive")
	}
	store, ctx := openBackend(t, name, dir), context.Background()
	slow := &gateReader{started: make(chan struct{}), release: make(chan struct{}), r: strings.NewReader("first")}
	done := make(chan error, 1)
	go func() { done <- store.Save(ctx, "t/Report.txt", slow) }()
	<-slow.started
	if err := store.Save(ctx, "t/report.txt", bytes.NewReader([]byte("second"))); err != nil {
		t.Fatalf("save report.txt: %v", err)
	}
	close(slow.release)
	if err := <-done; !errors.Is(err, upload.ErrInvalidKey) {
		t.Fatalf("overlapping save = %v, want ErrInvalidKey", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "t", "report.txt")); err != nil || string(got) != "second" {
		t.Fatalf("report.txt = %q err=%v", got, err)
	}
}

func TestFoldedKeyRaceRefusedOnBoth(t *testing.T) {
	for _, name := range []string{"storage", "upload"} {
		t.Run(name, func(t *testing.T) { runFoldedKeyRace(t, name) })
	}
}

func TestStorageErrorsHideAbsRoot(t *testing.T) {
	longComp := strings.Repeat("a", 300)
	base := t.TempDir()
	ls, ctx := newTestLocalStorage(t, base), context.Background()
	ops := map[string]func() error{
		"Save":   func() error { return ls.Save(ctx, longComp+"/f.txt", strings.NewReader("x")) },
		"Get":    func() error { _, err := ls.Get(ctx, longComp); return err },
		"Delete": func() error { return ls.Delete(ctx, longComp) },
		"Exists": func() error { _, err := ls.Exists(ctx, longComp); return err },
	}
	if rg, ok := storage.Storage(ls).(storage.RangeGetter); ok {
		ops["GetRange"] = func() error { _, err := rg.GetRange(ctx, longComp); return err }
	}
	for name, op := range ops {
		err := op()
		if err == nil {
			t.Fatalf("%s unexpectedly accepted >NAME_MAX component", name)
		}
		if strings.Contains(err.Error(), base) {
			t.Errorf("SECURITY: [storage-path-leak] %s discloses root: %q", name, err.Error())
		}
	}
}

func TestSaveTempDirErrorsHidePaths(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "taken", "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, tempDir, key string }{
		{"missing temp dir", filepath.Join(base, "missing"), "f.txt"},
		{"rename onto dir", outside, "taken"},
	} {
		err := newTestLocalStorage(t, base, storage.WithTempDir(tc.tempDir)).Save(context.Background(), tc.key, strings.NewReader("x"))
		if err == nil {
			t.Fatalf("%s: Save succeeded", tc.name)
		}
		if strings.Contains(err.Error(), base) || strings.Contains(err.Error(), outside) {
			t.Errorf("SECURITY: [storage-path-leak] %s quotes path: %q", tc.name, err)
		}
	}
}

func checkSymlinkEscapeKey(t *testing.T, ls *storage.LocalStorage, key, note string) {
	t.Helper()
	ctx := context.Background()
	checkRead := func(op string, rc io.ReadCloser, err error) {
		if err == nil {
			body, _ := io.ReadAll(rc)
			rc.Close()
			if strings.Contains(string(body), "outside") {
				t.Errorf("SECURITY: [storage-symlink-read] %s(%q) leaked %d bytes via %s", op, key, len(body), note)
			}
			return
		}
		if !errors.Is(err, upload.ErrInvalidKey) {
			t.Errorf("%s(%q) via %s = %v, want ErrInvalidKey", op, key, note, err)
		}
	}
	rc, err := ls.Get(ctx, key)
	checkRead("Get", rc, err)
	if rg, ok := storage.Storage(ls).(storage.RangeGetter); ok {
		rs, err := rg.GetRange(ctx, key)
		checkRead("GetRange", rs, err)
	}
	if ok, err := ls.Exists(ctx, key); (err == nil && ok) || (err != nil && !errors.Is(err, upload.ErrInvalidKey)) {
		t.Errorf("Exists(%q) via %s = %v, %v", key, note, ok, err)
	}
	if err := ls.Delete(ctx, key); err == nil {
		t.Errorf("SECURITY: [storage-symlink-delete] Delete(%q) succeeded via %s", key, note)
	}
}

func TestLocalStorageSymlinkEscapeRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink containment semantics not portable on Windows")
	}
	base, outside := t.TempDir(), t.TempDir()
	secret, leafSecret := filepath.Join(outside, "secret.txt"), filepath.Join(outside, "leaf-secret.txt")
	if err := os.WriteFile(secret, []byte("outside-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leafSecret, []byte("leaf-outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(leafSecret, filepath.Join(base, "leaf-link")); err != nil {
		t.Fatal(err)
	}
	ls := newTestLocalStorage(t, base)
	checkSymlinkEscapeKey(t, ls, "link/secret.txt", "symlinked directory")
	checkSymlinkEscapeKey(t, ls, "leaf-link", "symlinked leaf")
	for _, target := range []string{secret, leafSecret} {
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("outside target %s vanished", target)
		}
	}
	for _, key := range []string{"link/evil.txt", "leaf-link"} {
		if err := ls.Save(context.Background(), key, strings.NewReader("escaped")); err == nil {
			t.Errorf("SECURITY: [storage-symlink-write] Save(%q) accepted escape", key)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.txt")); err == nil {
		t.Error("SECURITY: [storage-symlink-write] wrote outside BaseDir")
	}
}

func readObjectString(t *testing.T, ls *storage.LocalStorage, key string) string {
	t.Helper()
	rc, err := ls.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("Get(%q): %v", key, err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return string(b)
}

func checkCaseFoldCollision(t *testing.T, ls *storage.LocalStorage) {
	t.Helper()
	ctx := context.Background()
	if err := ls.Save(ctx, "TenantA/report.txt", strings.NewReader("content-A")); err != nil {
		t.Fatalf("Save A: %v", err)
	}
	err := ls.Save(ctx, "tenanta/report.txt", strings.NewReader("content-B"))
	if err == nil || !errors.Is(err, upload.ErrInvalidKey) {
		t.Fatalf("SECURITY: [storage-case-collide] Save folded = %v, want ErrInvalidKey", err)
	}
	if got := readObjectString(t, ls, "TenantA/report.txt"); got != "content-A" {
		t.Errorf("refused save mutated object: %q", got)
	}
	if err := ls.Save(ctx, "tenanta/other.txt", strings.NewReader("content-C")); err == nil {
		t.Error("SECURITY: [storage-case-collide] allowed object inside folded dir")
	}
	if err := ls.Save(ctx, "TenantA/report.txt", strings.NewReader("content-A2")); err != nil {
		t.Fatalf("exact-key re-save refused: %v", err)
	}
	if got := readObjectString(t, ls, "TenantA/report.txt"); got != "content-A2" {
		t.Errorf("exact-key re-save = %q", got)
	}
}

func TestCaseFoldKeysStayDistinct(t *testing.T) {
	base := t.TempDir()
	ls := newTestLocalStorage(t, base)
	if err := os.WriteFile(filepath.Join(base, "red-probe-A"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(base, "red-probe-a"))
	caseFolds := err == nil

	const nfc, nfd = "caf\u00e9-red.txt", "cafe\u0301-red.txt"
	normFolds := os.WriteFile(filepath.Join(base, nfc), []byte("x"), 0o600) == nil &&
		func() bool { _, e := os.Stat(filepath.Join(base, nfd)); return e == nil }()
	if !caseFolds && !normFolds {
		t.Skip("filesystem is case- and normalization-sensitive")
	}
	if caseFolds {
		checkCaseFoldCollision(t, ls)
	}
	if normFolds {
		ctx := context.Background()
		if err := ls.Save(ctx, "dir/"+nfc, strings.NewReader("nfc-content")); err != nil {
			t.Fatalf("Save NFC: %v", err)
		}
		if err := ls.Save(ctx, "dir/"+nfd, strings.NewReader("nfd-content")); err == nil {
			t.Fatal("SECURITY: [storage-norm-collide] NFD spelling accepted")
		}
		if got := readObjectString(t, ls, "dir/"+nfc); got != "nfc-content" {
			t.Errorf("refused NFD save mutated NFC object: %q", got)
		}
	}
}

func runFreshSymlinkUpload(t *testing.T, kind string) {
	t.Helper()
	dir := t.TempDir()
	realDir, link := filepath.Join(dir, "real"), filepath.Join(dir, "link")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	base := filepath.Join(link, "fresh")
	store := openBackend(t, kind, base)
	r := &gateReader{started: make(chan struct{}), release: make(chan struct{}), r: strings.NewReader("first upload")}
	done := make(chan error, 1)
	go func() { done <- store.Save(t.Context(), "first.txt", r) }()
	select {
	case <-r.started:
	case err := <-done:
		t.Fatalf("first upload never copied: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("first upload stalled")
	}
	secondErr := store.Save(t.Context(), "other.txt", strings.NewReader("other upload"))
	close(r.release)
	if firstErr := <-done; firstErr != nil || secondErr != nil {
		t.Fatalf("concurrent saves: first=%v second=%v", firstErr, secondErr)
	}
	if entries, err := os.ReadDir(base); err != nil || len(entries) != 2 {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
	if got, err := os.ReadFile(filepath.Join(base, "first.txt")); err != nil || string(got) != "first upload" {
		t.Fatalf("first.txt=%q err=%v", got, err)
	}
}

func TestFreshSymlinkUploadsKeepRoot(t *testing.T) {
	for _, kind := range []string{"upload", "storage"} {
		t.Run(kind, func(t *testing.T) { runFreshSymlinkUpload(t, kind) })
	}
}

func saveAndStatPerm(t *testing.T, key, rel string) os.FileMode {
	t.Helper()
	dir := t.TempDir()
	if err := newTestLocalStorage(t, dir).Save(context.Background(), key, strings.NewReader("secret")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	return info.Mode().Perm()
}

func TestLocalStorage_DefaultFilesAreNotWorldReadable(t *testing.T) {
	requirePOSIXPermissions(t)
	t.Parallel()
	if perm := saveAndStatPerm(t, "private/report.txt", "private/report.txt"); perm&0o077 != 0 {
		t.Fatalf("SECURITY: [storage-local] default file mode too permissive: %o", perm)
	}
}

func TestLocalStorage_DefaultDirectoriesAreNotWorldTraversable(t *testing.T) {
	requirePOSIXPermissions(t)
	t.Parallel()
	if perm := saveAndStatPerm(t, "tenant-a/private/report.txt", "tenant-a/private"); perm&0o077 != 0 {
		t.Fatalf("SECURITY: [storage-local] default dir mode too permissive: %o", perm)
	}
}

func TestServeHandlerErrorContractBackends(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, s storage.Storage) storage.Storage {
		t.Helper()
		if err := s.Save(context.Background(), "reports/q1.txt", strings.NewReader("data")); err != nil {
			t.Fatalf("seed Save: %v", err)
		}
		return s
	}
	mkLocal := func(t *testing.T) storage.Storage { return seed(t, newTestLocalStorage(t, t.TempDir())) }
	for _, tc := range []struct {
		name    string
		make    func(*testing.T) storage.Storage
		key     string
		want    int
		rawPath bool
	}{
		{"battery LocalStorage missing key is 404", mkLocal, "reports/missing.txt", http.StatusNotFound, false},
		{"battery MemoryStorage missing key is 404", func(t *testing.T) storage.Storage { return seed(t, storage.NewMemoryStorage()) }, "reports/missing.txt", http.StatusNotFound, false},
		{"battery LocalStorage traversal key is 400", mkLocal, "reports/../../etc/passwd", http.StatusBadRequest, false},
		{"core/upload LocalStorage missing key is 404 (control)", func(t *testing.T) storage.Storage { return seed(t, teststorage.New(t, t.TempDir())) }, "reports/missing.txt", http.StatusNotFound, false},
		{"battery LocalStorage empty key is 400", mkLocal, "", http.StatusBadRequest, false},
		{"battery LocalStorage NUL key is 400", mkLocal, "a\x00b.png", http.StatusBadRequest, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := "/" + tc.key
			if tc.rawPath {
				target = "/"
			}
			req := httptest.NewRequest(http.MethodGet, target, nil)
			if tc.rawPath {
				req.URL.Path = "/" + tc.key
			}
			rec := httptest.NewRecorder()
			upload.ServeHandler(tc.make(t))(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("SECURITY: [upload-serve-contract] GET %q = %d, want %d", tc.key, rec.Code, tc.want)
			}
		})
	}
}

type inspectStagingFile func()

func (inspect inspectStagingFile) Read([]byte) (int, error) { inspect(); return 0, io.EOF }

func TestLocalStorageStagingPermissionsBeforeCopy(t *testing.T) {
	for _, name := range []string{"default", "external"} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			stage, opts := base, []storage.LocalOption(nil)
			if name == "external" {
				stage = t.TempDir()
				opts = append(opts, storage.WithTempDir(stage))
			}
			checked := false
			err := newTestLocalStorage(t, base, opts...).Save(context.Background(), "report.txt", inspectStagingFile(func() {
				files, err := filepath.Glob(filepath.Join(stage, ".gofastr-tmp-*"))
				if err != nil || len(files) != 1 {
					t.Fatalf("staging files = %v, err = %v", files, err)
				}
				filepermtest.AssertOwnerOnly(t, files[0], 0o600)
				checked = true
			}))
			if err != nil || !checked {
				t.Fatalf("Save: %v, checked=%v", err, checked)
			}
		})
	}
}
