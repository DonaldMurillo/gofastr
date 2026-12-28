package filepermtest

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// AssertReplacesWhole runs save over the existing file at path and fails unless save
// replaced it with a new file rather than writing in place or through a symlink at path+".tmp".
func AssertReplacesWhole(t testing.TB, path string, save func() error) {
	t.Helper()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("AssertReplacesWhole needs an existing %s: %v", path, err)
	}
	dir := t.TempDir()
	alias := filepath.Join(dir, "alias")
	if err := os.Link(path, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("victim"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, path+".tmp"); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	if got, _ := os.ReadFile(alias); !bytes.Equal(got, before) {
		t.Errorf("%s was rewritten in place: a crash mid-write could leave it truncated", path)
	}
	if got, _ := os.ReadFile(victim); string(got) != "victim" {
		t.Errorf("save wrote through a symlink planted at %s.tmp", path)
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		t.Errorf("%s is not a regular file after save: %v, %v", path, fi, err)
		return
	}
	if old, err := os.Lstat(alias); err == nil && os.SameFile(fi, old) {
		t.Errorf("%s is the file it was before save: save did not replace it", path)
	}
}
