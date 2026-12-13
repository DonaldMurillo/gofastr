//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly || windows)

package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUnsupportedLockFailsClosed(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if held, err := TryLock(f); held || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("TryLock = %v, %v; want false, unsupported", held, err)
	}
	if err := Lock(f); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Lock = %v; want unsupported", err)
	}
}
