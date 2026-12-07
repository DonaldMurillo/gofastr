package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/generatecmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/initcmd"
)

func TestGenerateScreenInInitBuilds(t *testing.T) {
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/", "cmd/gofastr/internal/appgen/")
	for _, name := range []string{"with-entity", "without-entity"} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			clitest.CovT_chdir(t, parent)
			args := []string{"starter"}
			if name == "without-entity" {
				args = append(args, "--no-entity")
			}
			clitest.CovT_capStdout(t, func() { initcmd.RunInit(args) })
			dir := filepath.Join(parent, "starter")
			clitest.CovT_chdir(t, dir)
			clitest.WriteAddGoMod(t, dir, "local/starter")
			out := clitest.CovT_capStdout(t, func() { generatecmd.RunGenerate([]string{"screen", "about"}) })
			if !strings.Contains(out, "Registered") {
				t.Fatalf("registration not reported: %s", out)
			}
			if !strings.Contains(clitest.ReadFile(t, dir, "main.go"), `site.Register("/about", &AboutScreen{}, nil)`) {
				t.Fatal("screen is not mounted in the init app")
			}
			clitest.BuildGenerated(t, dir)
		})
	}
}
