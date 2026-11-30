package a

import (
	"os"
	"path/filepath"
	"testing"
)

// A component minted by os.MkdirTemp is unique: quiet.
func mkdirTempComponent() error {
	d, err := os.MkdirTemp("", "app-")
	if err != nil {
		return err
	}
	return os.MkdirAll(filepath.Join(os.TempDir(), filepath.Base(d), "bin"), 0o700)
}

// A component from a test helper's TempDir is unique: quiet.
func tempDirComponent(t testing.TB) error {
	return os.MkdirAll(filepath.Join(os.TempDir(), filepath.Base(t.TempDir())), 0o700)
}
