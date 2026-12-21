package primitives

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestHostEnvironmentDuringCrossCompilation(t *testing.T) {
	t.Setenv("GOOS", runtime.GOOS)
	t.Setenv("GOARCH", runtime.GOARCH)
	t.Setenv("CC", "custom-cc")
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("GOAMD64", "v4")
	env := HostEnv(exec.Command("go"))
	if !slices.Contains(env, "CC=custom-cc") || !slices.Contains(env, "GOAMD64=v4") {
		t.Error("native settings must be kept")
	}
	t.Setenv("GOOS", "js")
	t.Setenv("GOARCH", "wasm")
	for _, env := range [][]string{HostEnv(exec.Command("go")), ToolEnv(exec.Command("go"))} {
		for _, target := range []string{"CC=custom-cc", "CGO_ENABLED=1", "GOAMD64=v4"} {
			if slices.Contains(env, target) {
				t.Errorf("cross-build setting %q reached a host command", target)
			}
		}
	}
}

func TestWorkspaceLookupSkipsDirectories(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "app")
	if err := os.MkdirAll(filepath.Join(dir, "go.work"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "auto")
	write(t, parent, "go.work", "go 1.27\nuse ./app\n")
	if got := workspaceFile(dir); got != filepath.Join(parent, "go.work") {
		t.Errorf("found %q instead of the parent workspace", got)
	}
}
