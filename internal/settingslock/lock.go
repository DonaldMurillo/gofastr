// Package settingslock serializes writers of the same project settings file.
package settingslock

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/DonaldMurillo/gofastr/internal/filelock"
)

// Acquire holds the settings lock until the caller closes the returned file.
func Acquire(file string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.MkdirAll(".gofastr", 0o700); err != nil {
		return nil, err
	}
	name := filepath.Join(".gofastr", filepath.Base(file)+".lock")
	lock, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := filelock.Lock(lock); err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return lock, nil
}
