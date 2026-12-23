package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResourceDirWithoutAPackagedFolder(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(ResourcesEnv, dir)
	if got, err := ResourceDir(); err != nil || got != dir {
		t.Fatalf("ResourceDir = %q, %v; want the folder %s names", got, err, ResourcesEnv)
	}
	for value, want := range map[string]string{
		"":                          "--resources",
		"packaging":                 "must be absolute",
		file:                        "not a folder",
		filepath.Join(dir, "gone"):  "open the resources folder",
		filepath.Join(file, "gone"): "open the resources folder",
	} {
		t.Setenv(ResourcesEnv, value)
		if got, err := ResourceDir(); err == nil || got != "" || !strings.Contains(err.Error(), want) {
			t.Errorf("%s=%q: ResourceDir = %q, %v; want an error with %q", ResourcesEnv, value, got, err, want)
		}
	}
}

// An installed app never runs helpers from a folder its environment names.
func TestPackagedAppIgnoresTheDevelopmentFolder(t *testing.T) {
	t.Cleanup(func(old string) func() { return func() { builtResources = old } }(builtResources))
	builtResources = "1"
	t.Setenv(ResourcesEnv, t.TempDir())
	if got, err := ResourceDir(); err == nil {
		t.Fatalf("ResourceDir = %q; want an error, since this test binary has no packaged folder", got)
	}
}

func TestPackagedResourcesFollowsTheLayout(t *testing.T) {
	for _, c := range []struct{ goos, exe, want string }{
		{"darwin", "Notes.app/Contents/MacOS/Notes", "Notes.app/Contents/Resources/resources"},
		{"windows", "Notes/Notes.exe", "Notes/Notes.resources"},
		{"linux", "dev.notes/bin/dev.notes", "dev.notes/resources"},
	} {
		if got := packagedResources(c.goos, filepath.FromSlash(c.exe)); filepath.ToSlash(got) != c.want {
			t.Errorf("%s: %q, want %q", c.goos, got, c.want)
		}
	}
}
