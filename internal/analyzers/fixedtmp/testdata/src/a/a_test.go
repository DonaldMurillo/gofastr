package a

import "os"

// A test may use a fixed temp name: quiet.
func fixedInTest() error {
	return os.MkdirAll("/tmp/gofastr-test-fixed", 0o700)
}
