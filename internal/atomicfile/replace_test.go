package atomicfile

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestOpenKeepsPreviousFileAfterReplacement(t *testing.T) {
	dir := t.TempDir()
	source, target := filepath.Join(dir, "next"), filepath.Join(dir, "current")
	if err := os.WriteFile(source, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := Replace(source, target); err != nil {
		t.Fatal(err)
	}
	before, err := io.ReadAll(f)
	if err != nil || string(before) != "old" {
		t.Fatalf("open reader lost the previous file: %q, %v", before, err)
	}
	after, err := ReadFile(target)
	if err != nil || string(after) != "new" {
		t.Fatalf("new reader did not see replacement: %q, %v", after, err)
	}
}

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

// A truncate-then-write left an empty or partial file when the write
// failed or the process died; a failed WriteFile leaves the old content
// and no temporary file behind.
func TestWriteFileKeepsOldOnFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.env")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	if err := WriteFile(path, []byte("new"), func(*os.File) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("WriteFile = %v, want boom", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "old" {
		t.Fatalf("after a failed write: %q, %v; want the old content", got, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("left %d entries, want the file alone", len(entries))
	}
}

func TestWriteFileReplacesWhole(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "theme.go")
	if err := os.WriteFile(path, []byte("old content"), 0o600); err != nil {
		t.Fatal(err)
	}
	old, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if err := WriteFile(path, []byte("new"), Mode(0o644)); err != nil {
		t.Fatal(err)
	}
	// The open handle still reads the old file: path was renamed over,
	// not truncated in place.
	if prev, err := io.ReadAll(old); err != nil || string(prev) != "old content" {
		t.Fatalf("open handle read %q, %v; want the replaced file intact", prev, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
		t.Fatalf("path reads %q, %v; want new", got, err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
			t.Fatalf("mode = %v, %v; want 0644", fi.Mode().Perm(), err)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("left %d entries, want the file alone", len(entries))
	}
}

// A refresh kept a file's mode under os.WriteFile; Rewrite keeps it too,
// and writes through a symlink rather than replacing it.
func TestRewriteKeepsModeAndLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits and symlinks")
	}
	dir := t.TempDir()
	agents := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(agents, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(dir, "CLAUDE.md")
	if err := os.Symlink("AGENTS.md", claude); err != nil {
		t.Fatal(err)
	}
	if err := Rewrite(claude, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(claude); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("CLAUDE.md is no longer a link: %v, %v", fi.Mode(), err)
	}
	fi, err := os.Stat(agents)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("AGENTS.md mode = %v, %v; want 0600 kept", fi.Mode().Perm(), err)
	}
	if got, _ := os.ReadFile(agents); string(got) != "new" {
		t.Fatalf("AGENTS.md = %q, want new", got)
	}
	// A new file gets what os.WriteFile gives it: perm under the umask.
	fresh, ref := filepath.Join(dir, "fresh.md"), filepath.Join(dir, "ref.md")
	if err := Rewrite(fresh, []byte("x"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ref, []byte("x"), 0o666); err != nil {
		t.Fatal(err)
	}
	a, _ := os.Stat(fresh)
	b, _ := os.Stat(ref)
	if a.Mode().Perm() != b.Mode().Perm() {
		t.Fatalf("new file mode = %v, os.WriteFile gives %v", a.Mode().Perm(), b.Mode().Perm())
	}
}

// Opening a read-only file for writing fails; a rename would replace it
// regardless, so WriteFile refuses it and leaves it as it was.
func TestWriteFileRefusesReadOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits")
	}
	path := filepath.Join(t.TempDir(), "locked.go")
	if err := os.WriteFile(path, []byte("old"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := Rewrite(path, []byte("new"), 0o644); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Rewrite = %v, want a permission error", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "old" {
		t.Fatalf("read-only file now reads %q", got)
	}
}
