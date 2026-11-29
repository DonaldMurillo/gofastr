package atomicfile

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Rewrite keeps a 0640 file 0640, not the 0600 its temporary file starts at.
func TestRewriteKeepsALooseMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits")
	}
	path := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := Rewrite(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, %v; want 0640 kept", fi.Mode().Perm(), err)
	}
}

// WriteFileNoFollow replaces a link at path and leaves its target alone.
func TestWriteFileNoFollowReplacesTheLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "state.json")
	if err := os.WriteFile(target, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if stage, err := WriteFileNoFollow(link, []byte("ours"), nil); err != nil {
		t.Fatalf("WriteFileNoFollow = %v at stage %d", err, stage)
	}
	if fi, err := os.Lstat(link); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("path after write: %v, %v; want a regular file", fi.Mode(), err)
	}
	if got, _ := os.ReadFile(link); string(got) != "ours" {
		t.Fatalf("path reads %q, want ours", got)
	}
	if got, _ := os.ReadFile(target); string(got) != "theirs" {
		t.Fatalf("link target now reads %q", got)
	}
}

// WriteFileAt creates a file with createMode, as os.OpenFile would.
func TestWriteFileAtCreatesWithCreateMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits")
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := WriteFileAt(root, "new.txt", []byte("x"), 0o640, nil); err != nil {
		t.Fatal(err)
	}
	ref := filepath.Join(dir, "ref.txt")
	f, err := os.OpenFile(ref, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	a, _ := os.Stat(filepath.Join(dir, "new.txt"))
	b, _ := os.Stat(ref)
	if a.Mode().Perm() != b.Mode().Perm() {
		t.Fatalf("WriteFileAt mode = %v, os.OpenFile gives %v", a.Mode().Perm(), b.Mode().Perm())
	}
	if got, _ := root.ReadFile("new.txt"); string(got) != "x" {
		t.Fatalf("new.txt reads %q", got)
	}
}
