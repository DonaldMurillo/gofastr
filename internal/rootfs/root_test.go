package rootfs

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootContainsReadsAndReleasesDirectories(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "public")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	f, err := r.Open("file")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(data) != "original" {
		t.Fatalf("opened file = %q, %v", data, err)
	}
	if _, err := r.Open("../outside"); err == nil {
		t.Fatal("root accepted traversal")
	}
	if err := os.Rename(dir, filepath.Join(parent, "old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.ReadFile(r.FS(), "file"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("replaced directory = %v", err)
	}
	if err := os.RemoveAll(filepath.Join(parent, "old")); err != nil {
		t.Fatal(err)
	}
}

func TestRootRefusesSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadFile("link"); err == nil {
		t.Fatal("root followed a symlink outside the directory")
	}
}

func TestOpenRejectsEmptyPath(t *testing.T) {
	if _, err := Open(""); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("Open(\"\") err = %v, want fs.ErrInvalid", err)
	}
	if _, err := fs.Stat(ConfineDirFS(os.DirFS("")), "."); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("ConfineDirFS(DirFS(\"\")) stat err = %v, want fs.ErrInvalid", err)
	}
}

func TestRootSubConfinesToSubdirectory(t *testing.T) {
	base := t.TempDir()
	models := filepath.Join(base, "models")
	private := filepath.Join(base, "private")
	for _, d := range []string{models, private} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(models, "ok.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(private, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	if same, err := r.Sub("."); err != nil || same != r {
		t.Fatalf("Sub(\".\") = (%v, %v), want (%v, nil)", same, err, r)
	}
	if _, err := r.Sub("../bad"); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("Sub(\"../bad\") err = %v, want fs.ErrInvalid", err)
	}
	sub, err := r.Sub("models")
	if err != nil {
		t.Fatalf("Sub(models): %v", err)
	}
	if data, err := fs.ReadFile(sub.FS(), "ok.txt"); err != nil || string(data) != "ok" {
		t.Fatalf("sub ReadFile(ok.txt) = (%q, %v), want (ok, nil)", data, err)
	}
	assertRootSubSymlinkRefusal(t, r, sub, base, models)
}

func assertRootSubSymlinkRefusal(t *testing.T, r, sub *Root, base, models string) {
	t.Helper()
	if err := os.Symlink(filepath.Join("..", "private", "secret.txt"), filepath.Join(models, "sibling")); err == nil {
		if _, err := sub.ReadFile("sibling"); err == nil {
			t.Fatal("Sub root followed sibling symlink outside models directory")
		}
		if _, err := fs.Stat(sub.FS(), "sibling"); err == nil {
			t.Fatal("Sub root Stat followed sibling symlink outside models directory")
		}
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(base, "escape")); err == nil {
		if _, err := r.Sub("escape"); err == nil {
			t.Fatal("Sub accepted symlink pointing outside base")
		}
	}
}

// Only a kernel-held view counts as confined: both os.Root's and this
// package's. os.DirFS, and a wrapper around one, follow links anywhere.
func TestConfinedNamesKernelHeldViews(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	osRoot, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer osRoot.Close()
	sub, err := fs.Sub(os.DirFS(dir), "sub")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		fsys fs.FS
		want bool
	}{
		"os.Root.FS":      {osRoot.FS(), true},
		"ConfineDirFS":    {ConfineDirFS(os.DirFS(dir)), true},
		"os.DirFS":        {os.DirFS(dir), false},
		"fs.Sub of DirFS": {sub, false},
		"nil":             {nil, false},
	} {
		if got := Confined(tc.fsys); got != tc.want {
			t.Errorf("Confined(%s) = %v, want %v", name, got, tc.want)
		}
	}
}

func TestDiskFSSeesThroughSub(t *testing.T) {
	dir := t.TempDir()
	sub, err := fs.Sub(fs.FS(os.DirFS(dir)), "public")
	if err != nil {
		t.Fatal(err)
	}
	subsub, err := fs.Sub(sub, "css")
	if err != nil {
		t.Fatal(err)
	}
	for name, fsys := range map[string]fs.FS{"DirFS": os.DirFS(dir), "Sub": sub, "Sub of Sub": subsub} {
		if got, ok := DiskFS(fsys); !ok || got != dir {
			t.Errorf("%s: DiskFS = %q, %v; want %q", name, got, ok, dir)
		}
	}
	if _, ok := DiskFS(os.DirFS(dir).(fs.FS)); !ok {
		t.Error("a DirFS behind an interface is not recognized")
	}
}

func TestConfineDirFSFailsClosed(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone")
	_, err := ConfineDirFS(os.DirFS(missing)).Open("index.html")
	if err == nil || !strings.Contains(err.Error(), "unopenable directory") {
		t.Fatalf("open under an unopenable DirFS = %v, want the fail-closed error", err)
	}
}

func TestRootFSRefusesInvalidPaths(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../x", "/abs", "a//b"} {
		if _, err := r.FS().Open(name); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Open(%q) = %v, want fs.ErrInvalid", name, err)
		}
		if _, err := fs.Stat(r.FS(), name); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Stat(%q) = %v, want fs.ErrInvalid", name, err)
		}
	}
}
