package upgrade

//gofastr:test-reads internal/upgrade/registry.yml internal/upgrade/releases/*.yml

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryArchiveMatchesDisk(t *testing.T) {
	checkFile := func(rel string) {
		t.Helper()
		want, err := os.ReadFile(filepath.FromSlash(rel))
		if err != nil {
			t.Fatalf("read disk %s: %v", rel, err)
		}
		got, err := fs.ReadFile(registryFS, rel)
		if err != nil {
			t.Fatalf("archive missing %s: %v (run `go generate ./internal/upgrade`)", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from registry.tar.gz (got %d B, want %d B); run `go generate ./internal/upgrade`", rel, len(got), len(want))
		}
	}
	checkFile("registry.yml")

	diskEntries, err := os.ReadDir("releases")
	if err != nil {
		t.Fatalf("read disk releases/: %v", err)
	}
	wantFiles := map[string]bool{}
	for _, e := range diskEntries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".yml" {
			continue
		}
		wantFiles[e.Name()] = true
		checkFile("releases/" + e.Name())
	}
	arcEntries, err := fs.ReadDir(registryFS, "releases")
	if err != nil {
		t.Fatalf("read archive releases/: %v", err)
	}
	for _, e := range arcEntries {
		if !wantFiles[e.Name()] {
			t.Errorf("registry.tar.gz has extra entry releases/%s not on disk; run `go generate ./internal/upgrade`", e.Name())
		}
	}
}
