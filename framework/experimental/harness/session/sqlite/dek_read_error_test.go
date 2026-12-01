package sqlite

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// A header LoadOrCreateDEK cannot read for any reason but its absence is an
// error, never a cue to write a fresh DEK over the path: a new DEK leaves
// the database it encrypted unreadable.
func TestLoadOrCreateDEKCreatesOnlyWhenMissing(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sessions.db")
	header := dbPath + ".dek"
	if err := os.Symlink(filepath.Base(header), header); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if _, err := os.ReadFile(header); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the self-loop header reads as %v; the test needs a read error other than not-exist", err)
	}
	if _, _, err := LoadOrCreateDEK(dbPath, makeKey()); err == nil {
		t.Fatal("LoadOrCreateDEK made a DEK over a header it could not read")
	}
	if fi, err := os.Lstat(header); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("the unreadable header was replaced: %v, %v", fi, err)
	}

	missing := filepath.Join(dir, "fresh.db")
	if _, _, err := LoadOrCreateDEK(missing, makeKey()); err != nil {
		t.Fatalf("a missing header must be created: %v", err)
	}
}
