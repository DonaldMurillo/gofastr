package desktopcmd

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func buildFixtureDeb(t *testing.T, out string, extra ...string) (text string, code int) {
	t.Helper()
	t.Setenv("GOARCH", "amd64")
	fixture := t.TempDir()
	desktopFixtureApp(t, fixture)
	t.Chdir(fixture)
	args := append([]string{"--id=dev.example.Tools", "--name=Tools", "--version=1.2.3", "--format=deb", "--maintainer=Ada Lovelace <ada@example.com>", "-o=" + out}, extra...)
	text = clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { runDesktopBuildForOS(args, "linux") })
	})
	return text, code
}

func TestDesktopBuildWritesADeb(t *testing.T) {
	resources := resourceFolder(t, map[string]string{"bin/helper": "#!/bin/sh\n", "data/a.txt": "a"})
	out := filepath.Join(t.TempDir(), "dist")
	text, code := buildFixtureDeb(t, out, "--resources="+resources, "--scheme=tools")
	if code != -1 {
		t.Fatalf("exit %d: %s", code, text)
	}
	entries, err := os.ReadDir(out)
	if err != nil || len(entries) != 1 || entries[0].Name() != "dev.example.tools_1.2.3_amd64.deb" {
		t.Fatalf("the output folder holds %v (%v), want only the package", entries, err)
	}
	dpkg, err := exec.LookPath("dpkg-deb")
	if err != nil {
		t.Skip("no dpkg-deb to read the package back; internal/linuxbundle checks its bytes")
	}
	root := t.TempDir()
	if msg, err := exec.Command(dpkg, "--extract", filepath.Join(out, entries[0].Name()), root).CombinedOutput(); err != nil {
		t.Fatalf("dpkg-deb: %v\n%s", err, msg)
	}
	lib := filepath.Join(root, "usr", "lib", "dev.example.tools")
	for name, exec := range map[string]bool{"bin/dev.example.Tools": true, "resources/bin/helper": true, "resources/data/a.txt": false} {
		st, err := os.Stat(filepath.Join(lib, filepath.FromSlash(name)))
		if err != nil || (st.Mode()&0o111 != 0) != exec {
			t.Errorf("%s: %v, %v; want executable %v", name, st, err, exec)
		}
	}
	exe, err := os.ReadFile(filepath.Join(root, "usr", "bin", "dev.example.Tools"))
	if err != nil || !bytes.HasPrefix(exe, []byte("\x7fELF")) {
		t.Errorf("/usr/bin/dev.example.Tools does not lead to the executable: %v", err)
	}
}

// A failed build leaves the last package, and no leftovers beside it.
func TestDebBuildFailureKeepsTheLastPackage(t *testing.T) {
	out := t.TempDir()
	last := filepath.Join(out, "dev.example.tools_1.2.3_amd64.deb")
	if err := os.WriteFile(last, []byte("last"), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, code := buildFixtureDeb(t, out, "--pkg=./missing"); code != 1 {
		t.Fatalf("exit %d: %s", code, text)
	}
	if got, err := os.ReadFile(last); err != nil || string(got) != "last" {
		t.Fatalf("the last package is %q, %v", got, err)
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) != 1 {
		t.Fatalf("the output folder holds %v, %v", entries, err)
	}
}

func TestMacBuildZipsWithoutNotarizing(t *testing.T) {
	calls := fakeRunTool(t, nil)
	text, code, dist := buildFixtureBundle(t, "Zipped", "--sign", "Dev", "--zip")
	if code != -1 {
		t.Fatalf("exit %d: %s", code, text)
	}
	if len(*calls) != 1 || !strings.Contains(text, "Privacy & Security") {
		t.Errorf("%d tool calls, output %s; want one signature and what an unnotarized app asks of the person", len(*calls), text)
	}
	zr, err := zip.OpenReader(filepath.Join(dist, "Zipped.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	st, err := fs.Stat(zr, "Zipped.app/Contents/MacOS/Zipped")
	if err != nil || st.Mode()&0o111 == 0 {
		t.Errorf("the executable in the archive: %v, %v", st, err)
	}
}
