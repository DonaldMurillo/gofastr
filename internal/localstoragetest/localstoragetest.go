// Package localstoragetest holds the suite battery/storage and core/upload
// both run against the one LocalStorage.
package localstoragetest

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
	"github.com/DonaldMurillo/gofastr/internal/localseam"
)

// Store is the surface the suite drives.
type Store interface {
	Save(ctx context.Context, key string, r io.Reader) error
	Delete(ctx context.Context, key string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	GetRange(ctx context.Context, key string) (io.ReadSeekCloser, error)
	Exists(ctx context.Context, key string) (bool, error)
}

// Suite parametrizes the shared scenarios for one implementation.
type Suite struct {
	// NewStore returns a store rooted at base.
	NewStore func(t testing.TB, base string) Store

	// Tag prefixes the SECURITY failure tags.
	Tag string

	// RootNoun names the containment boundary in failure messages.
	RootNoun string
}

// RefusesMidResolvePlant plants a symlink after each key resolves and
// fails when Get, GetRange, Exists, Delete or Save reaches outside the root.
func (s Suite) RefusesMidResolvePlant(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink planting and POSIX containment semantics are not portable on Windows")
	}

	base := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := fileperm.WriteOwnerOnly(secret, []byte("OUTSIDE-SECRET")); err != nil {
		t.Fatal(err)
	}
	outsideSub := filepath.Join(outside, "sub")
	if err := os.MkdirAll(outsideSub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fileperm.WriteOwnerOnly(filepath.Join(outsideSub, "victim.txt"), []byte("OUTSIDE-VICTIM")); err != nil {
		t.Fatal(err)
	}

	install := func(plant func()) {
		localseam.AfterResolve = func(string) { plant() }
	}
	t.Cleanup(func() { localseam.AfterResolve = nil })

	ctx := context.Background()

	plantLeafSymlink := func(t *testing.T) {
		install(func() {
			_ = os.Symlink(secret, filepath.Join(base, "victim.txt"))
		})
		t.Cleanup(func() { _ = os.Remove(filepath.Join(base, "victim.txt")) })
	}

	t.Run("Get", func(t *testing.T) {
		store := s.NewStore(t, base)
		plantLeafSymlink(t)

		if servedSecret(store.Get(ctx, "victim.txt")) {
			t.Fatalf("SECURITY: [%s-plant-read] Get served OUTSIDE-SECRET from a symlink planted after resolution: the containment proof ran on a clean tree and the open followed a tree that was swapped underneath it.", s.Tag)
		}
	})

	t.Run("GetRange", func(t *testing.T) {
		store := s.NewStore(t, base)
		plantLeafSymlink(t)

		if servedSecret(store.GetRange(ctx, "victim.txt")) {
			t.Fatalf("SECURITY: [%s-plant-read] GetRange served OUTSIDE-SECRET from a post-resolution symlink plant.", s.Tag)
		}
	})

	t.Run("Exists", func(t *testing.T) {
		store := s.NewStore(t, base)
		plantLeafSymlink(t)

		if ok, err := store.Exists(ctx, "victim.txt"); err == nil && ok {
			t.Fatalf("SECURITY: [%s-plant-exists] Exists answered true for a file OUTSIDE %s reached through a post-resolution symlink plant: an existence oracle for arbitrary paths.", s.Tag, s.RootNoun)
		}
	})

	// Delete is swapped at two points: right after the key resolves, and
	// inside the commit after the fold check, where only the root-pinned
	// Lstat and Remove stand between the swapped parent and the outside.
	for _, swapAt := range []struct {
		name    string
		install func(plant func())
	}{
		{"Delete", install},
		{"DeleteAfterFoldCheck", func(plant func()) {
			localseam.AfterResolve = nil
			localseam.AfterFoldCheck = func(string) { plant() }
			t.Cleanup(func() { localseam.AfterFoldCheck = nil })
		}},
	} {
		t.Run(swapAt.name, func(t *testing.T) {
			inRootSub := filepath.Join(base, "sub")
			if err := os.MkdirAll(inRootSub, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := fileperm.WriteOwnerOnly(filepath.Join(inRootSub, "victim.txt"), []byte("IN-ROOT")); err != nil {
				t.Fatal(err)
			}
			store := s.NewStore(t, base)
			swapped := false
			swapAt.install(func() {
				swapped = true
				if err := os.Remove(filepath.Join(inRootSub, "victim.txt")); err != nil {
					t.Errorf("swap: remove in-root victim: %v", err)
					return
				}
				if err := os.Remove(inRootSub); err != nil {
					t.Errorf("swap: remove real sub: %v", err)
					return
				}
				if err := os.Symlink(outsideSub, inRootSub); err != nil {
					t.Errorf("swap: plant symlinked sub: %v", err)
				}
			})
			defer func() {
				localseam.AfterResolve, localseam.AfterFoldCheck = nil, nil
				_ = os.Remove(inRootSub)
				_ = os.MkdirAll(inRootSub, 0o700)
			}()

			_ = store.Delete(ctx, "sub/victim.txt")
			if !swapped {
				t.Fatalf("[%s-plant-delete] the swap never ran: Delete did not reach the seam", s.Tag)
			}
			if _, err := os.Stat(filepath.Join(outsideSub, "victim.txt")); err != nil {
				t.Fatalf("SECURITY: [%s-plant-delete] Delete unlinked a file OUTSIDE %s: the parent directory was swapped for a symlink (%s) and the remove followed it.", s.Tag, s.RootNoun, swapAt.name)
			}
		})
	}

	t.Run("Save", func(t *testing.T) {
		inRootSub := filepath.Join(base, "sub2")
		if err := os.MkdirAll(inRootSub, 0o700); err != nil {
			t.Fatal(err)
		}
		outsideSub2 := filepath.Join(outside, "sub2")
		if err := os.MkdirAll(outsideSub2, 0o700); err != nil {
			t.Fatal(err)
		}
		store := s.NewStore(t, base)
		install(func() {
			if err := os.Remove(inRootSub); err != nil {
				t.Errorf("swap: remove real sub2: %v", err)
				return
			}
			if err := os.Symlink(outsideSub2, inRootSub); err != nil {
				t.Errorf("swap: plant symlinked sub2: %v", err)
			}
		})
		defer func() {
			_ = os.Remove(inRootSub)
		}()

		_ = store.Save(ctx, "sub2/new.txt", strings.NewReader("ESCAPED"))
		if _, err := os.Stat(filepath.Join(outsideSub2, "new.txt")); err == nil {
			t.Fatalf("SECURITY: [%s-plant-write] Save wrote a file OUTSIDE %s: the parent directory was swapped for a symlink after resolution and the staging write + rename followed it.", s.Tag, s.RootNoun)
		}
	})
}

// RunsTheSharedStore fails when an operation of the store under test does
// not resolve its key through upload.LocalStorage, whose seam it counts.
func (s Suite) RunsTheSharedStore(t *testing.T) {
	ctx := context.Background()
	store := s.NewStore(t, t.TempDir())
	var resolved []string
	localseam.AfterResolve = func(string) { resolved = append(resolved, "x") }
	t.Cleanup(func() { localseam.AfterResolve = nil })
	ops := []struct {
		name string
		run  func() error
	}{
		{"Save", func() error { return store.Save(ctx, "a/b.txt", strings.NewReader("x")) }},
		{"Get", func() error { rc, err := store.Get(ctx, "a/b.txt"); closeIf(rc, err); return err }},
		{"GetRange", func() error { rc, err := store.GetRange(ctx, "a/b.txt"); closeIf(rc, err); return err }},
		{"Exists", func() error { _, err := store.Exists(ctx, "a/b.txt"); return err }},
		{"Delete", func() error { return store.Delete(ctx, "a/b.txt") }},
	}
	for _, op := range ops {
		before := len(resolved)
		if err := op.run(); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		if len(resolved) == before {
			t.Errorf("[%s-one-store] %s never resolved its key through upload.LocalStorage: the store under test is a copy, not the one implementation.", s.Tag, op.name)
		}
	}
}

func closeIf(c io.Closer, err error) {
	if err == nil {
		c.Close()
	}
}

// LegacyKeys are keys earlier releases could write and Save now refuses:
// a colon, a reserved Windows device name, a trailing dot, a control
// byte, and on Unix a leading backslash, a plain file name there.
func LegacyKeys() []string {
	keys := []string{
		"exports/2026-08-02T12:00:00Z.json",
		"user:123/avatar.png",
		"reports/NUL",
		"archive/backup.",
		"archive/trailing ",
		"archive/part\t1.txt",
	}
	if runtime.GOOS != "windows" {
		keys = append(keys, `\legacy.png`)
	}
	return keys
}

// LegacyKeysStayReachable plants an object under each legacy key and fails
// unless Exists, Get, GetRange and Delete reach it while Save refuses it.
func (s Suite) LegacyKeysStayReachable(t *testing.T) {
	kit := newLegacyKeys(t)
	store := s.NewStore(t, kit.dir)
	planted := 0
	for _, key := range LegacyKeys() {
		if full, ok := kit.plant(key); ok {
			planted++
			s.assertLegacyKeyReachable(t, store, key, full)
		}
	}
	if planted == 0 {
		t.Skip("host filesystem cannot hold any non-portable legacy key under its exact name")
	}
}

// legacyKeys plants objects an earlier release wrote under a directory of
// its own, reached only through an os.Root.
type legacyKeys struct {
	t    *testing.T
	dir  string
	root *os.Root
}

func newLegacyKeys(t *testing.T) legacyKeys {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return legacyKeys{t: t, dir: dir, root: root}
}

// plant writes one object under its legacy key and reports whether the host
// filesystem holds that key under its exact name.
func (k legacyKeys) plant(key string) (string, bool) {
	k.t.Helper()
	rel := filepath.FromSlash(key)
	if parent := filepath.Dir(rel); parent != "." {
		if err := k.root.MkdirAll(parent, 0o700); err != nil {
			if runtime.GOOS != "windows" {
				k.t.Fatalf("%q: mkdir: %v", key, err)
			}
			k.t.Logf("%q: the host filesystem cannot hold this key's directory: %v", key, err)
			return "", false
		}
	}
	if err := k.root.WriteFile(rel, []byte("payload"), 0o600); err != nil {
		k.t.Logf("%q: the host filesystem cannot hold this key: %v", key, err)
		return "", false
	}
	if !k.dirHasExactEntry(rel) {
		k.t.Logf("%q: the host filesystem rewrote or diverted this key name", key)
		return "", false
	}
	return filepath.Join(k.dir, rel), true
}

func (k legacyKeys) dirHasExactEntry(rel string) bool {
	dir, err := k.root.Open(filepath.Dir(rel))
	if err != nil {
		return false
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return false
	}
	name := filepath.Base(rel)
	for _, e := range entries {
		if e.Name() == name {
			return true
		}
	}
	return false
}

func (s Suite) assertLegacyKeyReachable(t *testing.T, store Store, key, full string) {
	t.Helper()
	ctx := context.Background()
	if ok, err := store.Exists(ctx, key); err != nil || !ok {
		t.Errorf("[%s-legacy-key] Exists(%q) = %v, %v; an object an earlier release wrote must stay reachable", s.Tag, key, ok, err)
	}
	s.assertLegacyKeyReads(t, ctx, store, key)
	if err := store.Save(ctx, key, strings.NewReader("new")); err == nil {
		t.Errorf("[%s-legacy-key] Save(%q) succeeded; a new write must stay portable", s.Tag, key)
	}
	if err := store.Delete(ctx, key); err != nil {
		t.Errorf("[%s-legacy-key] Delete(%q) = %v; an object an earlier release wrote must stay removable", s.Tag, key, err)
	}
	if _, err := os.Lstat(full); !os.IsNotExist(err) {
		t.Errorf("[%s-legacy-key] after Delete(%q) the file is still there: %v", s.Tag, key, err)
	}
}

func (s Suite) assertLegacyKeyReads(t *testing.T, ctx context.Context, store Store, key string) {
	t.Helper()
	readers := map[string]func() (io.ReadCloser, error){
		"Get":      func() (io.ReadCloser, error) { return store.Get(ctx, key) },
		"GetRange": func() (io.ReadCloser, error) { return store.GetRange(ctx, key) },
	}
	for name, get := range readers {
		rc, err := get()
		if err != nil {
			t.Errorf("[%s-legacy-key] %s(%q) = %v; an object an earlier release wrote must stay readable", s.Tag, name, key, err)
			continue
		}
		body, _ := io.ReadAll(rc)
		rc.Close()
		if string(body) != "payload" {
			t.Errorf("[%s-legacy-key] %s(%q) = %q, want payload", s.Tag, name, key, body)
		}
	}
}

// DeleteIsIdempotent fails unless Delete of a missing key, and of a key
// naming a directory, returns nil and leaves the directory in place.
func (s Suite) DeleteIsIdempotent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := s.NewStore(t, dir)
	if err := store.Save(ctx, "uploads/posts/a.png", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(ctx, "uploads/empty/b.png", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"uploads/empty/b.png", "uploads/empty/b.png", "never/saved.png"} {
		if err := store.Delete(ctx, key); err != nil {
			t.Errorf("[%s-delete] Delete(%q) = %v; a missing key is already deleted", s.Tag, key, err)
		}
	}
	for _, key := range []string{"uploads/empty", "uploads/posts", "uploads"} {
		if err := store.Delete(ctx, key); err != nil {
			t.Errorf("[%s-delete] Delete(%q) = %v; a directory is no object, so there is none to delete", s.Tag, key, err)
		}
		if fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(key))); err != nil || !fi.IsDir() {
			t.Errorf("[%s-delete] Delete(%q) removed the directory: %v", s.Tag, key, err)
		}
	}
	if ok, err := store.Exists(ctx, "uploads/posts/a.png"); err != nil || !ok {
		t.Errorf("[%s-delete] the object under the directory = %v, %v; want it kept", s.Tag, ok, err)
	}
}

// servedSecret reports whether an open succeeded and its body is the
// outside secret the suite plants.
func servedSecret(rc io.ReadCloser, err error) bool {
	if err != nil {
		return false
	}
	defer rc.Close()
	body, _ := io.ReadAll(rc)
	return string(body) == "OUTSIDE-SECRET"
}
