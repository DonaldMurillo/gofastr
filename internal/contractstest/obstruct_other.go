//go:build !windows

// Package contractstest builds filesystem fixtures for contract tooling tests.
package contractstest

import (
	"os"
	"path/filepath"
	"testing"
)

// ObstructApply leaves path readable but outside the root Report.Apply
// writes through.
func ObstructApply(t testing.TB, path string) {
	t.Helper()
	target := filepath.Join(t.TempDir(), "source.txt")
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}
