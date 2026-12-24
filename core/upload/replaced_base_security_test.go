package upload

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/localseam"
)

// swapBase returns a store that has saved "old.txt" under base, and base
// after swap has run on it.
func swapBase(t *testing.T, swap func(t *testing.T, base string)) (*LocalStorage, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses to move or delete a folder a process holds open")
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

func mustSave(t *testing.T, s *LocalStorage, key, body string) {
	t.Helper()
	if err := s.Save(context.Background(), key, strings.NewReader(body)); err != nil {
		t.Fatalf("Save(%q): %v", key, err)
	}
}

func wantStored(t *testing.T, restarted *LocalStorage, key, body string) {
	t.Helper()
	rc, err := restarted.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("a restarted app does not find the object Save reported stored: %v", err)
	}
	defer rc.Close()
	if got, err := io.ReadAll(rc); err != nil || string(got) != body {
		t.Fatalf("object = %q, %v", got, err)
	}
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

// A Save after the base folder was moved away or deleted lands in the
// folder now at that path, created if there is none, so an app started
// later finds the object.
func TestSaveFollowsAReplacedBase(t *testing.T) {
	for name, swap := range map[string]func(*testing.T, string){
		"moved away and replaced": replaceBase,
		"moved away":              moveAway,
		"deleted": func(t *testing.T, base string) {
			if err := os.RemoveAll(base); err != nil {
				t.Fatal(err)
			}
		},
		"deleted and recreated": func(t *testing.T, base string) {
			if err := errors.Join(os.RemoveAll(base), os.Mkdir(base, 0o700)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			store, base := swapBase(t, swap)
			mustSave(t, store, "a/new.txt", "new")
			wantStored(t, newTestLocalStorage(t, base), "a/new.txt", "new")
		})
	}
}

// Reads and deletes act on the folder now at the base path too, and one
// moved away keeps its objects.
func TestReadsAndDeletesFollowAReplacedBase(t *testing.T) {
	ctx := context.Background()
	store, base := swapBase(t, replaceBase)
	if err := os.WriteFile(filepath.Join(base, "here.txt"), []byte("here"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.Exists(ctx, "here.txt"); err != nil || !ok {
		t.Errorf("Exists of an object in the new folder = %v, %v", ok, err)
	}
	if ok, err := store.Exists(ctx, "old.txt"); err != nil || ok {
		t.Errorf("Exists of an object only the moved folder holds = %v, %v", ok, err)
	}
	if rc, err := store.Get(ctx, "here.txt"); err != nil {
		t.Errorf("Get of an object in the new folder: %v", err)
	} else {
		rc.Close()
	}
	if err := errors.Join(store.Delete(ctx, "here.txt"), store.Delete(ctx, "old.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "here.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the deleted object is still in the new folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base+".moved", "old.txt")); err != nil {
		t.Errorf("Delete reached into the folder moved away: %v", err)
	}
}

// A base swapped for a symlink after the key resolved is never followed.
func TestReplacedBaseNeverFollowsAPlantedLink(t *testing.T) {
	store, base := swapBase(t, func(*testing.T, string) {})
	outside := t.TempDir()
	planted := false
	localseam.AfterResolve = func(string) {
		if planted {
			return
		}
		planted = true
		moveAway(t, base)
		if err := os.Symlink(outside, base); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { localseam.AfterResolve = nil })
	_ = store.Save(context.Background(), "new.txt", strings.NewReader("ESCAPED"))
	if !planted {
		t.Fatal("the swap never ran")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("SECURITY: Save followed a link planted at the base after resolution: %v, %v", entries, err)
	}
}

// onFirstRead runs swap when the body is first read, so the base changes
// while Save stages the upload.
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

// A base replaced while an upload is being read holds the object once Save
// reports it stored.
func TestSaveInProgressFollowsAReplacedBase(t *testing.T) {
	for name, swap := range map[string]func(*testing.T, string){
		"moved away and replaced": replaceBase,
		"moved away":              moveAway,
	} {
		t.Run(name, func(t *testing.T) {
			store, base := swapBase(t, func(*testing.T, string) {})
			body := &onFirstRead{Reader: strings.NewReader("new"), swap: func() { swap(t, base) }}
			if err := store.Save(context.Background(), "a/new.txt", body); err != nil {
				t.Fatalf("Save: %v", err)
			}
			wantStored(t, newTestLocalStorage(t, base), "a/new.txt", "new")
		})
	}
}

// The folder put at the base path can itself be swapped for a symlink
// before the store opens it.
func TestReopenedBaseNeverFollowsAPlantedLink(t *testing.T) {
	store, base := swapBase(t, replaceBase)
	outside := t.TempDir()
	planted := false
	localseam.BeforeReopen = func() {
		if planted {
			return
		}
		planted = true
		if err := errors.Join(os.Remove(base), os.Symlink(outside, base)); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { localseam.BeforeReopen = nil })
	_ = store.Save(context.Background(), "new.txt", strings.NewReader("ESCAPED"))
	if !planted {
		t.Fatal("the swap never ran")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("SECURITY: Save followed a link planted at the base before it was opened: %v, %v", entries, err)
	}
}
