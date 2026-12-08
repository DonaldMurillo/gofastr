package chromedptest

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A remove that fails while a Chrome helper still holds a profile file is
// retried until it succeeds, on every OS, not only where Windows refuses.
func TestRemoveProfileRetriesAFailedRemove(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	if err := os.MkdirAll(filepath.Join(profile, "Default"), 0o700); err != nil {
		t.Fatal(err)
	}
	calls := 0
	flaky := func(dir string) error {
		calls++
		if calls <= 3 {
			return errors.New("file in use")
		}
		return os.RemoveAll(dir)
	}
	if err := removeProfile(profile, 5*time.Second, flaky); err != nil {
		t.Fatalf("removeProfile: %v", err)
	}
	if calls != 4 {
		t.Fatalf("remove called %d times, want 4", calls)
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("profile still there after removeProfile: %v", err)
	}
}

// removeProfile gives up and reports the error once its wait runs out.
func TestRemoveProfileGivesUpAfterItsWait(t *testing.T) {
	stuck := errors.New("file in use")
	start := time.Now()
	err := removeProfile(t.TempDir(), 200*time.Millisecond, func(string) error { return stuck })
	if !errors.Is(err, stuck) {
		t.Fatalf("removeProfile = %v, want %v", err, stuck)
	}
	if d := time.Since(start); d < 200*time.Millisecond || d > 3*time.Second {
		t.Fatalf("removeProfile gave up after %v, want about 200ms", d)
	}
}

// On Windows, a profile file still open when Chrome closes delays the
// profile's removal instead of leaking it.
func TestRemoveProfileWaitsForAHeldFile(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	if err := os.MkdirAll(filepath.Join(profile, "Default"), 0o700); err != nil {
		t.Fatal(err)
	}
	held, err := os.Create(filepath.Join(profile, "Default", "LOG"))
	if err != nil {
		t.Fatal(err)
	}
	released := time.AfterFunc(300*time.Millisecond, func() { _ = held.Close() })
	defer released.Stop()
	defer held.Close()

	if err := removeProfile(profile, 5*time.Second, os.RemoveAll); err != nil {
		t.Fatalf("removeProfile: %v", err)
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("profile still there after removeProfile: %v", err)
	}
}
