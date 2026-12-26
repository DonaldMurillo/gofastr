package docs

//gofastr:test-reads framework/docs/content/*.md

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// TestContentArchiveMatchesDisk verifies content.tar.gz matches every markdown
// file in framework/docs/content/ byte-for-byte with no missing or extra files.
func TestContentArchiveMatchesDisk(t *testing.T) {
	diskEntries, err := os.ReadDir("content")
	if err != nil {
		t.Fatalf("read disk content/: %v", err)
	}
	wantFiles := map[string]bool{}
	for _, e := range diskEntries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".md" {
			continue
		}
		wantFiles[e.Name()] = true
		want, err := os.ReadFile(filepath.Join("content", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		got, err := fs.ReadFile(contentFS, "content/"+e.Name())
		if err != nil {
			t.Fatalf("contentFS missing %s: %v (run `go generate ./framework/docs`)", e.Name(), err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("content/%s differs from content.tar.gz (got %d B, want %d B); run `go generate ./framework/docs`", e.Name(), len(got), len(want))
		}
	}
	arcEntries, err := fs.ReadDir(contentFS, "content")
	if err != nil {
		t.Fatalf("read archive content/: %v", err)
	}
	for _, e := range arcEntries {
		if !wantFiles[e.Name()] {
			t.Errorf("content.tar.gz contains extra file content/%s not on disk; run `go generate ./framework/docs`", e.Name())
		}
	}
}
