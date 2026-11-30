package a

import "os"

// A read-only open writes nothing through the name: quiet.
func readOnly() (*os.File, error) {
	return os.OpenFile("/tmp/gofastr-fixed", os.O_RDONLY, 0)
}
