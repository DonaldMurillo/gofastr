//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly || windows)

package filelock

import "os"

// TryLock reports the lock as held: these systems have no lock to take.
func TryLock(*os.File) (bool, error) { return true, nil }

// Lock has no OS lock to take on these systems and returns at once.
func Lock(*os.File) error { return nil }
