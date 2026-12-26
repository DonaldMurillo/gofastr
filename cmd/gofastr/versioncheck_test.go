package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
)

func TestVersionCheckUsesCheckerWorkingDirectory(t *testing.T) {
	t.Setenv(project.EnvNoVersionCheck, "")
	previous := cli.Version
	cli.Version = "v0.89.0"
	t.Cleanup(func() { cli.Version = previous })
	root := t.TempDir()
	write := func(file, text string) {
		clitest.WriteFileAll(t, filepath.Join(root, file), text)
	}
	write("go.mod", "module example.org/root\n\nrequire "+project.GofastrModule+" v0.90.0\n")
	const rule = "primitive: app\nsummary: App.\ncode: [go.mod]\n"
	write("primitives/app/primitive.yml", rule)
	write("mobile/go.mod", "module example.org/mobile\n\nrequire "+project.GofastrModule+" v0.80.0\n")
	t.Chdir(filepath.Join(root, "mobile"))
	warning := func() string {
		return clitest.CovT_capStderr(t, func() { warnVersionMismatch("primitives", []string{"lint"}) })
	}
	if got := warning(); !strings.Contains(got, "v0.90.0") || strings.Contains(got, "v0.80.0") {
		t.Fatalf("expected the version of the shared checker: %q", got)
	}
	write("mobile/primitives/app/primitive.yml", rule)
	if got := warning(); !strings.Contains(got, "v0.80.0") || strings.Contains(got, "v0.90.0") {
		t.Fatalf("expected the nested project's own version: %q", got)
	}
}

func TestStagedCheckerVersionWarning(t *testing.T) {
	t.Setenv(project.EnvNoVersionCheck, "")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	original := cli.Version
	cli.Version = "v0.89.0"
	t.Cleanup(func() { cli.Version = original })
	root := t.TempDir()
	t.Chdir(root)
	write := func(version string) {
		clitest.WriteTestFile(t, filepath.Join(root, "go.mod"), "module example.org/app\n\ngo 1.27.5\n\nrequire "+project.GofastrModule+" "+version+"\n\ntool "+project.GofastrModule+"/cmd/primitives\n")
	}
	write("v0.90.0")
	clitest.WriteFileAll(t, filepath.Join(root, "primitives/app/primitive.yml"), "primitive: app\nsummary: App.\ncode: [go.mod]\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write("v0.80.0")
	got := clitest.CovT_capStderr(t, func() {
		clitest.CovT_capExit(t, func() { dispatch([]string{"--builtin", "primitives", "check", "--staged"}) })
	})
	if !strings.Contains(got, "requires "+project.GofastrModule+" v0.90.0") || strings.Contains(got, "v0.80.0") {
		t.Fatalf("expected the staged version in the warning: %s", got)
	}
}

func TestVersionCheckApplies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cmd  string
		args []string
		want bool
	}{
		{"dev", nil, true},
		{"build", []string{"--pkg", "./cmd/app"}, true},
		{"dev", []string{"--help"}, false},
		{"migrate", []string{"up", "-h"}, false},
		{"dve", nil, false},
		{"init", []string{"app"}, false},
		{"upgrade", nil, false},
		{"version", nil, false},
	} {
		if got := versionCheckApplies(tc.cmd, tc.args); got != tc.want {
			t.Errorf("versionCheckApplies(%q, %q) = %v; want %v", tc.cmd, tc.args, got, tc.want)
		}
	}
}

func TestProjectDirFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cmd  string
		args []string
		want string
	}{
		{"dev", []string{"--dir=../app"}, "../app"},
		{"dev", []string{"--addr", ":9000", "--dir", "/srv/app"}, "/srv/app"},
		{"dev", nil, ""},
		{"build", []string{"--dir=../app"}, ""},
		{"dev", []string{"--dir=./default", "--dir=/srv/app"}, "/srv/app"},
		{"dev", []string{"--dir", "./default", "--dir=/srv/app"}, "/srv/app"},
	} {
		if got := projectDirFlag(tc.cmd, tc.args); got != tc.want {
			t.Errorf("projectDirFlag(%q, %q) = %q; want %q", tc.cmd, tc.args, got, tc.want)
		}
	}
}

func TestVersionCheckCoversEveryCommand(t *testing.T) {
	t.Parallel()
	skipped := map[string]bool{"init": true, "version": true, "docs": true, "doc": true, "upgrade": true, "help": true,
		// telemetry reads an app's files wherever they are.
		"telemetry": true,
		// plugin manages global and project CLI plugins and runs outside a project.
		"plugin": true}
	seen := 0
	for _, command := range commands {
		for _, name := range command.names {
			seen++
			if command.versionChecked == skipped[name] {
				t.Errorf("command %q is both checked and skipped, or neither", name)
			}
		}
	}
	if seen < 20 {
		t.Fatalf("found only %d command names", seen)
	}
}
