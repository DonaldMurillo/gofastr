package upload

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
	_ = os.WriteFile(filepath.Join(base, "probe-A"), nil, 0o600)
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
	_ = os.WriteFile(filepath.Join(base, "here.txt"), []byte("here"), 0o600)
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
		_ = os.Symlink(outside, base)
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
	_ = os.WriteFile(base+"/file.txt", []byte("x"), 0o600)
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
