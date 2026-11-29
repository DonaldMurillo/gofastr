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
	t.Setenv("GOFASTR_BROWSER_PATH", "")
	t.Setenv("PATH", dir)
	if got, ok := Find(); !ok || got != fake {
		t.Fatalf("Find = %q, %v; want %q", got, ok, fake)
	}
}
