package ui

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

//gofastr:test-reads framework/ui/styles/*.css

func TestUIStylesArchiveMatchesDisk(t *testing.T) {
	diskPaths := diskStyleCSSPaths(t)
	archivePaths := archiveStyleCSSPaths(t)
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

func TestEveryStylesheetIsServed(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var src []byte
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src = append(src, b...)
	}
	for _, rel := range diskStyleCSSPaths(t) {
		if name := filepath.Base(rel); !bytes.Contains(src, []byte(`staticCSS("`+name+`")`)) {
			t.Errorf("%s: nothing reads it, so an edit to it changes no page; serve it with staticCSS(%q) or delete it", rel, name)
		}
	}
}

func diskStyleCSSPaths(t *testing.T) []string {
	t.Helper()
	diskEntries, err := os.ReadDir("styles")
	if err != nil {
		t.Fatal(err)
	}
	diskPaths := make([]string, 0, len(diskEntries))
	for _, de := range diskEntries {
		if de.IsDir() || filepath.Ext(de.Name()) != ".css" {
			continue
		}
		diskPaths = append(diskPaths, "styles/"+de.Name())
	}
	slices.Sort(diskPaths)
	if len(diskPaths) == 0 {
		t.Fatal("expected framework/ui/styles/*.css files on disk")
	}
	return diskPaths
}

func archiveStyleCSSPaths(t *testing.T) []string {
	t.Helper()
	entries, err := fs.ReadDir(uiStylesFS, "styles")
	if err != nil {
		t.Fatal(err)
	}
	archivePaths := make([]string, 0, len(entries))
	for _, de := range entries {
		archivePaths = append(archivePaths, "styles/"+de.Name())
	}
	slices.Sort(archivePaths)
	return archivePaths
}
