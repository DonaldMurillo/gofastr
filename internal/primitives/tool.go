package primitives

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// CopyModuleFiles gives the Go tools a private -modfile while preserving local replacements.
func CopyModuleFiles(root, tmp string) error {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := dir.ReadFile(name)
		if name == "go.sum" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := fileperm.WriteOwnerOnly(filepath.Join(tmp, name), data); err != nil {
			return err
		}
	}
	return nil
}

func MissingDependencies(message string) bool {
	return strings.Contains(message, "missing go.sum entry") || strings.Contains(message, "updates to go.mod needed") ||
		strings.Contains(message, "is replaced but not required")
}
