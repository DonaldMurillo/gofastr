package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
)

func TestPackVersionCheckUsesAppDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(project.EnvNoVersionCheck, "")
	version := cli.Version
	cli.Version = "v0.89.0"
	t.Cleanup(func() { cli.Version = version })

	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/packprobe\n\nrequire "+project.GofastrModule+" v0.90.0\n")
	warning := clitest.CovT_capStderr(t, func() {
		warnVersionMismatch("pack", []string{"--out", "snapshot.yml", dir})
	})
	if !strings.Contains(warning, "requires "+project.GofastrModule+" v0.90.0") {
		t.Fatalf("pack did not warn about the target project's version: %q", warning)
	}
}
