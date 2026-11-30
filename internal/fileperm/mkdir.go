package fileperm

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

var (
	mkdir = os.Mkdir
	chmod = os.Chmod
)

// MkdirPrivate creates dir and any missing parents owner-only (0700, and
// an owner-only DACL on Windows), tightening only the directories this
// call created.
func MkdirPrivate(dir string) error {
	dir = filepath.Clean(dir)
	var missing []string
	for d, prev := dir, ""; d != prev; d, prev = filepath.Dir(d), d {
		if _, err := os.Lstat(d); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		missing = append(missing, d)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		d := missing[i]
		if err := mkdir(d, 0o700); err != nil {
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return err
		}
		if err := errors.Join(chmod(d, 0o700), Restrict(d, true)); err != nil {
			return err
		}
	}
	fi, err := os.Stat(dir)
	if err == nil && !fi.IsDir() {
		err = fmt.Errorf("fileperm: %s is not a directory", dir)
	}
	return err
}
