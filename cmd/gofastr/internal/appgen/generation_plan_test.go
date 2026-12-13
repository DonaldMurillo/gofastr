package appgen

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestForcedGenerationUsesOnlyTheNewSpec(t *testing.T) {
	replacement := strings.NewReplacer("api_prefix: v1", "api_prefix: v2", "/account", "/identity", "/signin", "/login", "/home", "/welcome", "posts", "articles").Replace(addShellProjectSpec)
	want := generationPlanSnapshot(t, "", replacement)
	got := generationPlanSnapshot(t, addShellProjectSpec, replacement)
	for name, expected := range want {
		if got[name] != expected {
			t.Errorf("forced generation leaked the previous project's declarations into %s", name)
		}
	}
}

func TestGenerationExplicitDotOutputUsesModuleRoot(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addShellProjectSpec)
	clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: spec, outputDir: ".", outputSet: true, json: true})
	})
	if !strings.Contains(clitest.ReadFile(t, dir, "main.go"), "package main") {
		t.Fatal("explicit current-directory output did not write the app")
	}
}

func TestGenerationReportsModuleSetup(t *testing.T) {
	old := cli.Version
	cli.Version = "dev"
	t.Cleanup(func() { cli.Version = old })
	stubBuildInfo(t, nil)
	for _, module := range []bool{false, true} {
		t.Run(map[bool]string{false: "new-module", true: "existing-module"}[module], func(t *testing.T) {
			dir := t.TempDir()
			clitest.CovT_chdir(t, dir)
			spec := filepath.Join(dir, "gofastr.yml")
			clitest.WriteTestFile(t, spec, addShellProjectSpec)
			if module {
				clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/addtest\n\ngo 1.27\n")
			}
			out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) })
			if strings.Contains(out, "go mod init") == module {
				t.Fatalf("wrong module setup advice: %s", out)
			}
			get, tidy := strings.Index(out, "go get "), strings.Index(out, "go mod tidy")
			if get < 0 || tidy <= get {
				t.Fatalf("framework pin must precede tidy: %s", out)
			}
			if !strings.Contains(out, "the module root") {
				t.Fatalf("missing output destination: %s", out)
			}
		})
	}
}

func TestGenerationReportsUnavailableFonts(t *testing.T) {
	stubFontFetcher(t, func(string) ([]byte, error) { return nil, errors.New("offline") })
	source := strings.Replace(addShellProjectSpec, "  name: AddTest", "  name: AddTest\n  theme:\n    font_heading: Proof Offline Heading", 1)
	_, spec := clitest.AddSetup(t, source)
	out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, dryRun: true}) })
	if !strings.Contains(out, "could not fetch 1 webfont") || !strings.Contains(out, "proof-offline-heading.woff2") {
		t.Fatalf("missing font recovery advice: %s", out)
	}
}

func TestGenerationWarningsMatchAppConfiguration(t *testing.T) {
	_, spec := clitest.AddSetup(t, addShellProjectSpec)
	out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, dryRun: true}) })
	if !strings.Contains(out, "app.auth runs in dev mode") {
		t.Fatalf("missing dev-auth warning: %s", out)
	}
	if strings.Contains(out, "could not fetch 0 webfont") {
		t.Fatalf("spurious empty font warning: %s", out)
	}
}

func TestGenerationReportsPinnedFramework(t *testing.T) {
	old := cli.Version
	cli.Version = "0.39.1"
	t.Cleanup(func() { cli.Version = old })
	dir, spec := clitest.AddSetup(t, addShellProjectSpec)
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/addtest\n\ngo 1.27\n")
	out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) })
	if !strings.Contains(clitest.ReadFile(t, dir, "go.mod"), "github.com/DonaldMurillo/gofastr v0.39.1") || !strings.Contains(out, "Pinned github.com/DonaldMurillo/gofastr v0.39.1") {
		t.Fatalf("pinned release not reflected in module and report: %s", out)
	}
	if strings.Contains(out, "go get ") {
		t.Fatalf("already pinned release still asks for go get: %s", out)
	}
}

func generationPlanSnapshot(t *testing.T, initial, replacement string) map[string]string {
	t.Helper()
	dir, spec := clitest.AddSetup(t, replacement)
	if initial != "" {
		clitest.WriteTestFile(t, spec, initial)
		clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, json: true}) })
		clitest.WriteTestFile(t, spec, replacement)
	}
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, json: true, force: initial != ""}) })
	files := map[string]string{}
	for _, name := range []string{"main.go", "app.go", "entities/register.go", "screen_signin.go", "screen_home.go", "screen_dash.go"} {
		files[name] = clitest.ReadFile(t, dir, name)
	}
	return files
}
