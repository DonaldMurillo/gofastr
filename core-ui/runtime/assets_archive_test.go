package runtime

//gofastr:test-reads core-ui/runtime/colorscheme.js core-ui/runtime/embed-loader.js core-ui/runtime/frag/*.js core-ui/runtime/src/*.js

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// Test aliases preserving existing test references without keeping runtimeAssetsFS
// alive in core-ui/runtime.init in non-UI binaries.
var (
	fragFS    fs.FS = runtimeAssetsFS
	modulesFS fs.FS = runtimeAssetsFS
)

// TestAssetsArchiveMatchesDisk verifies assets.tar.gz matches colorscheme.js,
// embed-loader.js, frag/*.js, and src/*.js on disk byte-for-byte.
func TestAssetsArchiveMatchesDisk(t *testing.T) {
	checkRuntimeAssetFile(t, "colorscheme.js")
	checkRuntimeAssetFile(t, "embed-loader.js")
	for _, dir := range []string{"frag", "src"} {
		checkRuntimeAssetDir(t, dir)
	}
}

func checkRuntimeAssetFile(t *testing.T, rel string) {
	t.Helper()
	want, err := os.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		t.Fatalf("read disk %s: %v", rel, err)
	}
	got, err := fs.ReadFile(runtimeAssetsFS, rel)
	if err != nil {
		t.Fatalf("archive missing %s: %v (run `go generate ./core-ui/runtime`)", rel, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from assets.tar.gz (got %d B, want %d B); run `go generate ./core-ui/runtime`", rel, len(got), len(want))
	}
}

func checkRuntimeAssetDir(t *testing.T, dir string) {
	t.Helper()
	diskEntries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read disk %s/: %v", dir, err)
	}
	wantFiles := map[string]bool{}
	for _, e := range diskEntries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".js" {
			continue
		}
		wantFiles[e.Name()] = true
		checkRuntimeAssetFile(t, dir+"/"+e.Name())
	}
	arcEntries, err := fs.ReadDir(runtimeAssetsFS, dir)
	if err != nil {
		t.Fatalf("read archive %s/: %v", dir, err)
	}
	for _, e := range arcEntries {
		if !wantFiles[e.Name()] {
			t.Errorf("assets.tar.gz has extra entry %s/%s not on disk; run `go generate ./core-ui/runtime`", dir, e.Name())
		}
	}
}
