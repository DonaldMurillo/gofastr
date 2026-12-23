//go:build linux

package desktopcmd

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/linuxbundle"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle/linuxbundletest"
)

// installWithResources builds the archive entries of an app with a helper
// program and a data file, extracts them and installs them.
func installWithResources(t *testing.T) (paths linuxInstallPaths, id string) {
	t.Helper()
	paths = linuxInstallTestHome(t)
	exe := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(exe, linuxbundletest.ELF(runtime.GOARCH, "app"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := desktopBuildFlags{id: "dev.example.tools", version: "1.2.3", format: "tar.gz", out: filepath.Join(t.TempDir(), "dist")}
	f.resources = resourceFolder(t, map[string]string{"bin/deep/helper": "#!/bin/sh\n", "data/read me.txt": "x"})
	var err error
	if f.resourceFiles, err = listDesktopResources(f, "linux"); err != nil {
		t.Fatal(err)
	}
	entries, err := linuxBundleEntries(f, "Tools", runtime.GOARCH, exe, testLinuxPNG(t))
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range entries {
		if e.Source == "" {
			continue
		}
		if entries[i].Data, err = os.ReadFile(e.Source); err != nil {
			t.Fatal(err)
		}
	}
	if err := installLinuxBundle(linuxbundletest.WriteSource(t, t.TempDir(), entries)); err != nil {
		t.Fatal(err)
	}
	return paths, f.id
}

func TestLinuxInstallKeepsAndRemovesResources(t *testing.T) {
	paths, id := installWithResources(t)
	installed := filepath.Join(paths.apps, id, "resources")
	for name, mode := range map[string]fs.FileMode{"bin/deep/helper": 0o700, "data/read me.txt": 0o600, "bin/deep": 0o700 | fs.ModeDir} {
		st, err := os.Stat(filepath.Join(installed, filepath.FromSlash(name)))
		if err != nil || st.Mode() != mode {
			t.Errorf("%s: %v, %v; want %v", name, st, err, mode)
		}
	}
	if err := uninstallLinuxBundle(id); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(paths.apps); err != nil || len(left) != 0 {
		t.Fatalf("uninstall left %v, %v", left, err)
	}
}

func TestLinuxUninstallRefusesChangedResources(t *testing.T) {
	for name, change := range map[string]func(resources string) error{
		"a file the user added":  func(dir string) error { return os.WriteFile(filepath.Join(dir, "data", "mine"), nil, 0o600) },
		"a helper made readable": func(dir string) error { return os.Chmod(filepath.Join(dir, "bin", "deep", "helper"), 0o755) },
		"a changed data file": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "data", "read me.txt"), []byte("y"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			paths, id := installWithResources(t)
			if err := change(filepath.Join(paths.apps, id, "resources")); err != nil {
				t.Fatal(err)
			}
			if err := uninstallLinuxBundle(id); err == nil || !strings.Contains(err.Error(), "refusing uninstall") {
				t.Fatalf("uninstall = %v, want a refusal", err)
			}
			for _, kept := range []string{filepath.Join(paths.bin, id), filepath.Join(paths.apps, id, "resources", "data", "read me.txt")} {
				if _, err := os.Stat(kept); err != nil {
					t.Error(errors.Join(errors.New("a refused uninstall removed a file"), err))
				}
			}
		})
	}
}

// The resources folder is packaged only as listed: not a name a bundle refuses.
func TestLinuxBuildListsWhatInstallAccepts(t *testing.T) {
	f := desktopBuildFlags{resources: t.TempDir()}
	if err := os.WriteFile(filepath.Join(f.resources, `a\b`), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.format, f.out = "tar.gz", filepath.Join(t.TempDir(), "dist")
	if files, err := listDesktopResources(f, "linux"); err == nil {
		t.Fatalf("listed %v, which %s cannot carry", files, linuxbundle.ManifestName)
	}
}
