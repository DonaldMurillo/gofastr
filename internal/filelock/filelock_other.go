//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly || windows)

package filelock

import (
	"errors"
	"fmt"
	"os"
	"runtime"
)

// TryLock refuses to report a lock on unsupported systems.
func TryLock(*os.File) (bool, error) { return false, unsupported() }

// Lock fails closed on unsupported systems.
func Lock(*os.File) error { return unsupported() }

func unsupported() error {
	return fmt.Errorf("filelock: %s: %w", runtime.GOOS, errors.ErrUnsupported)
}
