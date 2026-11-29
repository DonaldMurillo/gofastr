package a

import (
	"errors"
	"os"
)

var errBusy = errors.New("busy")

// An errors.Is test against another sentinel tolerates nothing.
func mkdirOtherSentinel(dir string) error {
	err := os.Mkdir(dir, 0o700)
	if err != nil && !errors.Is(err, errBusy) {
		return err
	}
	return os.Chmod(dir, 0o700)
}
