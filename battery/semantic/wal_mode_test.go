//go:build !windows

package semantic

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenWALTightensExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.wal")
	mustNoErr(t, os.WriteFile(path, nil, 0o644))
	mustNoErr(t, os.Chmod(path, 0o644))
	w, err := openWAL(path)
	mustNoErr(t, err)
	defer func() { _ = w.f.Close() }()
	fi, err := os.Stat(path)
	mustNoErr(t, err)
	mustIf(t, fi.Mode().Perm() != 0o600, "WAL mode = %o, want 0600", fi.Mode().Perm())
}

func TestPersistDirsAreOwnerOnly(t *testing.T) {
	root := t.TempDir()
	w, err := openWAL(filepath.Join(root, "wal", "index.wal"))
	mustNoErr(t, err)
	defer func() { _ = w.f.Close() }()
	mustNoErr(t, NewFlatStore(3, "m").Snapshot(filepath.Join(root, "snap", "store.snap")))
	for _, dir := range []string{"wal", "snap"} {
		fi, err := os.Stat(filepath.Join(root, dir))
		mustNoErr(t, err)
		mustLogIf(t, fi.Mode().Perm() != 0o700, "%s dir mode = %o, want 0700", dir, fi.Mode().Perm())
	}
}
