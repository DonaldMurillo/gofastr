package storage

import (
	"os"

	"github.com/DonaldMurillo/gofastr/core/upload"
)

// LocalStorage implements Storage on the local filesystem; it is
// [upload.LocalStorage].
type LocalStorage = upload.LocalStorage

// LocalOption configures a LocalStorage.
type LocalOption = upload.LocalOption

// WithPermissions sets the mode of saved files; the default is 0o600.
func WithPermissions(mode os.FileMode) LocalOption { return upload.WithPermissions(mode) }

// WithTempDir stages saves in dir instead of beside the target.
func WithTempDir(dir string) LocalOption { return upload.WithTempDir(dir) }

// NewLocalStorage creates a LocalStorage rooted at baseDir.
func NewLocalStorage(baseDir string, opts ...LocalOption) *LocalStorage {
	return upload.NewLocalStorage(baseDir, opts...)
}
