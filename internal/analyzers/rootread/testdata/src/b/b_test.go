package b

import (
	"os"
	"path/filepath"
)

// A test reads its own fixture tree.
func readFixture(baseDir, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(baseDir, name))
}
