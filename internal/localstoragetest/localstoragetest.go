// Package localstoragetest holds the swap-window security suite both
// LocalStorage implementations run.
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

	// SetSeam installs fn as the implementation's afterResolve seam, or
	// clears it for nil. Tests must not run in parallel while it is set.
	SetSeam func(fn func(string))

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
		s.SetSeam(func(string) { plant() })
	}
	t.Cleanup(func() { s.SetSeam(nil) })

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

		rc, err := store.Get(ctx, "victim.txt")
		if err == nil {
			body, _ := io.ReadAll(rc)
			rc.Close()
			if string(body) == "OUTSIDE-SECRET" {
				t.Fatalf("SECURITY: [%s-plant-read] Get served OUTSIDE-SECRET from a symlink planted after resolution: the containment proof ran on a clean tree and the open followed a tree that was swapped underneath it.", s.Tag)
			}
		}
	})

	t.Run("GetRange", func(t *testing.T) {
		store := s.NewStore(t, base)
		plantLeafSymlink(t)

		rs, err := store.GetRange(ctx, "victim.txt")
		if err == nil {
			body, _ := io.ReadAll(rs)
			rs.Close()
			if string(body) == "OUTSIDE-SECRET" {
				t.Fatalf("SECURITY: [%s-plant-read] GetRange served OUTSIDE-SECRET from a post-resolution symlink plant.", s.Tag)
			}
		}
	})

	t.Run("Exists", func(t *testing.T) {
		store := s.NewStore(t, base)
		plantLeafSymlink(t)

		if ok, err := store.Exists(ctx, "victim.txt"); err == nil && ok {
			t.Fatalf("SECURITY: [%s-plant-exists] Exists answered true for a file OUTSIDE %s reached through a post-resolution symlink plant: an existence oracle for arbitrary paths.", s.Tag, s.RootNoun)
		}
	})

	t.Run("Delete", func(t *testing.T) {
		inRootSub := filepath.Join(base, "sub")
		if err := os.MkdirAll(inRootSub, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := fileperm.WriteOwnerOnly(filepath.Join(inRootSub, "victim.txt"), []byte("IN-ROOT")); err != nil {
			t.Fatal(err)
		}
		store := s.NewStore(t, base)
		install(func() {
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
			_ = os.Remove(inRootSub)
			_ = os.MkdirAll(inRootSub, 0o700)
		}()

		_ = store.Delete(ctx, "sub/victim.txt")
		if _, err := os.Stat(filepath.Join(outsideSub, "victim.txt")); err != nil {
			t.Fatalf("SECURITY: [%s-plant-delete] Delete unlinked a file OUTSIDE %s: the parent directory was swapped for a symlink after resolution and the remove followed it.", s.Tag, s.RootNoun)
		}
	})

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
