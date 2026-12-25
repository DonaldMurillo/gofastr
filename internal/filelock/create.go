package filelock

import (
	"errors"
	"io/fs"
	"os"
)

const createTries = 5

// Create opens the lock file name in root, making it when it is missing. Several callers may do so at once: macOS then
// answers some of them ErrNotExist for a file made through an os.Root, so Create tries again.
func Create(root *os.Root, name string) (f *os.File, err error) {
	for range createTries {
		f, err = root.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o600)
		if !errors.Is(err, fs.ErrNotExist) {
			return f, err
		}
	}
	return f, err
}
