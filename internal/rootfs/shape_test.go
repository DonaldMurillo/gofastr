package rootfs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
