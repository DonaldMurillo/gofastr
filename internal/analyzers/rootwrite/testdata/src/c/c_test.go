package c

import (
	"os"
	"path/filepath"
)

// A test writes into its own fixture tree.
func writeFixture(baseDir, name string, data []byte) error {
	return os.WriteFile(filepath.Join(baseDir, name), data, 0o600)
}
