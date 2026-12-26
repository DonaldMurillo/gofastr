package ui

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

//gofastr:test-reads framework/ui/styles/*.css

func TestUIStylesArchiveMatchesDisk(t *testing.T) {
	diskPaths, err := filepath.Glob("styles/*.css")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(diskPaths)
	if len(diskPaths) == 0 {
		t.Fatal("expected framework/ui/styles/*.css files on disk")
	}

	entries, err := fs.ReadDir(uiStylesFS, "styles")
	if err != nil {
		t.Fatal(err)
	}
	archivePaths := make([]string, 0, len(entries))
	for _, de := range entries {
		archivePaths = append(archivePaths, "styles/"+de.Name())
	}
	slices.Sort(archivePaths)
	if !slices.Equal(diskPaths, archivePaths) {
		t.Fatalf("styles.tar.gz entries mismatch disk styles/*.css (run `go generate ./framework/ui`):\ndisk:    %d\narchive: %d", len(diskPaths), len(archivePaths))
	}

	for _, rel := range diskPaths {
		want, err := os.ReadFile(filepath.FromSlash(rel))
		if err != nil {
			t.Fatal(err)
		}
		got, err := uiStylesFS.ReadFile(rel)
		if err != nil {
			t.Fatalf("styles.tar.gz missing %s: %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("styles.tar.gz entry %s differs from disk; run `go generate ./framework/ui`", rel)
		}
	}
}
