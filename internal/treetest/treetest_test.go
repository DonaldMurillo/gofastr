package treetest

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteMakesEveryFileUnderRoot(t *testing.T) {
	root := t.TempDir()
	Write(t, root, map[string]string{"a.txt": "old", "d/e/f.go": "package f\n"})
	Write(t, root, map[string]string{"a.txt": "new"})
	for name, want := range map[string]string{"a.txt": "new", "d/e/f.go": "package f\n"} {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	info, err := os.Stat(filepath.Join(root, "d", "e"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("d/e mode = %o, want owner-only", perm)
	}
}
