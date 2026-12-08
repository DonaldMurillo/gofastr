package chromedptest

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A profile file still open when Chrome closes, as a Chrome helper holds
// one on Windows, delays the profile's removal instead of leaking it.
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

	if err := removeProfile(profile, 5*time.Second); err != nil {
		t.Fatalf("removeProfile: %v", err)
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("profile still there after removeProfile: %v", err)
	}
}
