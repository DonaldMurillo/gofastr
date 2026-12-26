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
	want := diskRegistryFiles(t)
	got := archiveRegistryFiles(t)
	if !slices.Equal(got, want) {
		t.Fatalf("registry.tar.gz files = %v, want %v; run `go generate ./internal/upgrade`", got, want)
	}
	for _, rel := range want {
		diskBytes, err := os.ReadFile(filepath.FromSlash(rel))
		if err != nil {
			t.Fatalf("read disk %s: %v", rel, err)
		}
		arcBytes, err := fs.ReadFile(registryFS, rel)
		if err != nil || !bytes.Equal(arcBytes, diskBytes) {
			t.Errorf("%s differs from registry.tar.gz (err=%v, got %d B, want %d B); run `go generate ./internal/upgrade`", rel, err, len(arcBytes), len(diskBytes))
		}
	}
	assertRegistryArchiveRoot(t)
}

func diskRegistryFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("releases")
	if err != nil {
		t.Fatalf("read disk releases/: %v", err)
	}
	files := []string{"registry.yml"}
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".yml" {
			files = append(files, "releases/"+e.Name())
		}
	}
	slices.Sort(files)
	return files
}

func archiveRegistryFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	err := fs.WalkDir(registryFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files = append(files, p)
		return nil
	})
	if err != nil {
		t.Fatalf("walk registry.tar.gz: %v", err)
	}
	slices.Sort(files)
	return files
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
