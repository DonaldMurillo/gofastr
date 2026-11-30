//go:build !windows

package fileperm

// RestrictDirectoryTree is a no-op on Unix-like systems.
func RestrictDirectoryTree(_ string, _ string) error { return nil }
