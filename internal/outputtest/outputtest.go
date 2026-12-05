// Package outputtest captures what a test's code writes to stdout or stderr.
// It swaps the process-wide os.Stdout or os.Stderr while fn runs, so it sees
// only writes that read the variable then (not a log.Logger made earlier),
// and a test that uses it must not run in parallel with one that writes there.
package outputtest

import (
	"io"
	"os"
	"testing"
)

// Stdout returns what fn wrote to os.Stdout.
func Stdout(t testing.TB, fn func()) string {
	t.Helper()
	return capture(t, &os.Stdout, fn)
}

// Stderr returns what fn wrote to os.Stderr.
func Stderr(t testing.TB, fn func()) string {
	t.Helper()
	return capture(t, &os.Stderr, fn)
}

// capture points *stream at a temp file while fn runs, so a write never
// blocks on a full pipe, and puts it back even when fn panics.
func capture(t testing.TB, stream **os.File, fn func()) string {
	t.Helper()
	old := *stream
	f, err := os.CreateTemp(t.TempDir(), "output-*")
	if err != nil {
		t.Fatal(err)
	}
	*stream = f
	defer func() {
		*stream = old
		_ = f.Close()
	}()
	fn()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
