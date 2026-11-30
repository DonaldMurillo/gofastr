//go:build !windows

package fileperm

import "os"

// Restrict is a no-op on Unix-like systems.
func Restrict(_ string, _ bool) error { return nil }

// RestrictOpenFile makes an already open file owner-only without reopening its path.
func RestrictOpenFile(f *os.File) error { return f.Chmod(0o600) }

// TightenOpenFile clears the group and other bits of an open file, one
// opened only to read included, and leaves an owner-only mode as it is.
func TightenOpenFile(f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if perm := st.Mode().Perm(); perm&0o077 != 0 {
		return f.Chmod(perm &^ 0o077)
	}
	return nil
}
