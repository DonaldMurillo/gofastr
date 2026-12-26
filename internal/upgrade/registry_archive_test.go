package upgrade

//gofastr:test-reads internal/upgrade/registry.yml internal/upgrade/releases/*.yml

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRegistryArchiveMatchesDisk(t *testing.T) {
	assertRegistryArchiveFile(t, "registry.yml")
	assertRegistryArchiveReleases(t)
	assertRegistryArchiveRoot(t)
}

func assertRegistryArchiveFile(t *testing.T, rel string) {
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

func assertRegistryArchiveReleases(t *testing.T) {
	t.Helper()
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
		assertRegistryArchiveFile(t, "releases/"+e.Name())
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

func assertRegistryArchiveRoot(t *testing.T) {
	t.Helper()
	rootEntries, err := fs.ReadDir(registryFS, ".")
	if err != nil {
		t.Fatalf("read archive root: %v", err)
	}
	rootNames := make([]string, len(rootEntries))
	for i, e := range rootEntries {
		rootNames[i] = e.Name()
	}
	if !slices.Equal(rootNames, []string{"registry.yml", "releases"}) {
		t.Errorf("registry.tar.gz root entries = %v, want [registry.yml releases]; run `go generate ./internal/upgrade`", rootNames)
	}
}
