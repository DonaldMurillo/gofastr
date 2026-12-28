package a

import "os"

// A test tightening its own fixture directory is not checked.
func tightenInTest(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}
