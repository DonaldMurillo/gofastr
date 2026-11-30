package browserpath

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A browser on $PATH wins over the standard install locations.
func TestPathBeforeInstallLocations(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a PATH entry needs an .exe there")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "chromium")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(t.TempDir(), "google-chrome")
	if err := os.WriteFile(installed, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	saved := candidates
	t.Cleanup(func() { candidates = saved })
	candidates = func() []string { return []string{installed} }
	t.Setenv("GOFASTR_BROWSER_PATH", "")
	t.Setenv("PATH", dir)
	if got, ok := Find(); !ok || got != fake {
		t.Fatalf("Find = %q, %v; want %q", got, ok, fake)
	}
	t.Setenv("PATH", t.TempDir())
	if got, ok := Find(); !ok || got != installed {
		t.Fatalf("with nothing on PATH, Find = %q, %v; want the install location %q", got, ok, installed)
	}
}
