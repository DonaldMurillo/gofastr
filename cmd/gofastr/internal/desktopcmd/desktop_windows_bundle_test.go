package desktopcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestZipWindowsBundleRefusesAPathName(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../Notes", "a/b", `a\b`, "C:Notes", "Notes/"} {
		if err := zipWindowsBundle(t.TempDir(), name, filepath.Join(t.TempDir(), "x.zip")); err == nil || !strings.Contains(err.Error(), "cannot name an archive directory") {
			t.Errorf("zipWindowsBundle(%q) = %v, want the name refusal", name, err)
		}
	}
}

// A failed archive write leaves an earlier archive at dest untouched
// and no temporary file behind.
func TestZipWindowsBundleKeepsTheOldArchiveOnFailure(t *testing.T) {
	out := t.TempDir()
	dest := filepath.Join(out, "Notes-1.0.0-windows-amd64.zip")
	if err := os.WriteFile(dest, []byte("previous archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	// No Notes.exe in out: the write fails part way.
	if err := zipWindowsBundle(out, "Notes", dest); err == nil {
		t.Fatal("zipped a build with no executable")
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "previous archive" {
		t.Fatalf("dest after a failed write = %q, %v", got, err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("out holds %d entries after a failed write, want only the old archive", len(entries))
	}
}
