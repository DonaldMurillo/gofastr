package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestOutDirSymlinkStatRefused(t *testing.T) {
	outDir := t.TempDir()
	outside := t.TempDir()

	if err := os.WriteFile(filepath.Join(outside, "fakebin"), []byte("not-a-binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "fakebin"), filepath.Join(outDir, "app")); err != nil {
		t.Fatal(err)
	}
	// Symlinked directory component out of outDir.
	if err := os.Symlink(outside, filepath.Join(outDir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	// Control: a real binary under outDir.
	if err := os.WriteFile(filepath.Join(outDir, "real"), []byte("xx"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, ok := statUnder(outDir, "app"); ok {
		t.Error("SECURITY: [bench-rootread] statUnder followed a symlinked name out of outDir")
	}
	if _, ok := statUnder(outDir, "linkdir/fakebin"); ok {
		t.Error("SECURITY: [bench-rootread] statUnder followed a symlinked directory out of outDir")
	}
	if n, ok := statUnder(outDir, "real"); !ok || n != 2 {
		t.Errorf("control: statUnder(real) = %d, %v; want 2, true", n, ok)
	}
}

// A running Go test binary holds well over a megabyte; ps reports kilobytes.
func TestReadRSSIsBytes(t *testing.T) {
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps")
	}
	if got := readRSS(os.Getpid()); got < 1<<20 {
		t.Fatalf("readRSS(self) = %d bytes, want at least 1 MiB", got)
	}
}
