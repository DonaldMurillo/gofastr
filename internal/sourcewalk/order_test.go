package sourcewalk

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestWalkReportsTheRealPathBeforeALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "z"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "z", "f.go"), []byte("package z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("z", filepath.Join(root, "a")); err != nil {
		t.Fatal(err)
	}
	var files []string
	err := Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(root, "z", "f.go")}; !slices.Equal(files, want) {
		t.Fatalf("files = %v, want %v", files, want)
	}
}

func TestSkipDirSkipsOnlyThatDirectory(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"a", "b"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "f.go"), []byte("package x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var files []string
	err := Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "a" {
			return fs.SkipDir
		}
		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(root, "b", "f.go")}; !slices.Equal(files, want) {
		t.Fatalf("files = %v, want %v", files, want)
	}
}
