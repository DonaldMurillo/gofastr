// Package heldfiletest holds a file open for a test and reports what that
// handle keeps reading.
package heldfiletest

import (
	"io"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

// Held opens path and returns a reader of what that handle sees. The handle
// is opened through atomicfile.Open, so a later rename-over write replaces
// the directory entry on Windows too, and the handle keeps the old content.
func Held(t *testing.T, path string) func() string {
	t.Helper()
	f, err := atomicfile.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return func() string {
		b, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
}
