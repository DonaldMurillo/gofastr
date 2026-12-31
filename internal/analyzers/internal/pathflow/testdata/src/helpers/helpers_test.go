package helpers

import (
	"os"
	"path/filepath"
)

func inTestFile(root, name string) error {
	return os.Remove(filepath.Join(root, name))
}
