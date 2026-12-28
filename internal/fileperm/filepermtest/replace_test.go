package filepermtest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type recorder struct {
	testing.TB
	failures []string
	skipped  bool
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}

func (r *recorder) Skipf(string, ...any) {
	r.skipped = true
	runtime.Goexit()
}

func runAssert(t *testing.T, path string, save func() error) *recorder {
	r := &recorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		AssertReplacesWhole(r, path, save)
	}()
	<-done
	if r.skipped {
		t.Skip("links unavailable")
	}
	return r
}

func TestAssertReplacesWholeFailsANoOpSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := runAssert(t, path, func() error { return nil }); len(r.failures) == 0 {
		t.Error("a save that wrote nothing passed AssertReplacesWhole")
	}
}

func TestAssertReplacesWholePassesARename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	save := func() error {
		tmp := path + ".new"
		if err := os.WriteFile(tmp, []byte("two"), 0o600); err != nil {
			return err
		}
		return os.Rename(tmp, path)
	}
	if r := runAssert(t, path, save); len(r.failures) != 0 {
		t.Errorf("a whole-file replace failed AssertReplacesWhole: %v", r.failures)
	}
}
