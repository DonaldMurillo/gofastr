package plugincmd

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBuildProjectPluginUsesLocalModule(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake Go tool is a POSIX script")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("GOWORK", filepath.Join(dir, "outside.go.work"))
	t.Setenv("GOTOOLCHAIN", "auto")
	const tool = `#!/bin/sh
set -eu
[ "$CGO_ENABLED" = 0 ]
[ "$GOWORK" = off ]
[ "$GOTOOLCHAIN" = local ]
[ "$#" -eq 7 ]
[ "$1" = build ]
[ "$2" = -mod=readonly ]
[ "$3" = -buildvcs=false ]
[ "$4" = -trimpath ]
[ "$5" = -o ]
[ "$7" = example.com/helper ]
printf 'plugin' > "$6"
`
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(tool), 0o700); err != nil {
		t.Fatal(err)
	}
	path, cleanup, err := buildProjectPlugin(t.Context(), dir, "example.com/helper")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if data, err := os.ReadFile(path); err != nil || string(data) != "plugin" {
		t.Fatalf("build artifact = %q, %v", data, err)
	}
}

func TestInstallProjectPluginConfinesCache(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	snapshot := filepath.Join(outside, "snapshot.exe")
	if err := os.WriteFile(snapshot, []byte("verified plugin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".gofastr")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	dest := filepath.Join(".gofastr", "plugins", "sample.exe")
	if err := installProjectPlugin(root, dest, snapshot); err == nil {
		t.Fatal("installed plugin through a directory symlink outside the project")
	}
	if _, err := os.Stat(filepath.Join(outside, "plugins")); !os.IsNotExist(err) {
		t.Fatalf("outside cache was modified: %v", err)
	}
}
