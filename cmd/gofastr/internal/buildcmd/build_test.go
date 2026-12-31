//gofastr:test-reads cmd/check-embed/testdata/

package buildcmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/wasmcmd"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestBuildA11yGateBlocksOnViolations(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{
		"app/screen.go": clitest.BadScreen,
	})
	if buildA11yGate(root) {
		t.Errorf("gate must block a tree with violations")
	}
}

func TestBuildA11yGatePassesCleanTree(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{
		"app/screen.go": `package app

import "github.com/DonaldMurillo/gofastr/core-ui/html"

func view() any {
	return html.Image(html.ImageConfig{Src: "/x.png", Alt: "Launch team photo"})
}
`,
	})
	if !buildA11yGate(root) {
		t.Errorf("gate must pass a clean tree")
	}
}

// build takes no --config, so its refusal of a discovered command
// extension names remedies build and generate actually accept.
func TestBuildExtRefusalOffersRealRemedy(t *testing.T) {
	// The opt-in bypasses the refusal this test exercises: a runner that
	// exports it must not turn the test vacuous.
	t.Setenv("GOFASTR_CODEGEN_ALLOW_COMMANDS", "")
	covT_tinyModule(t)
	if err := os.Mkdir("app's source", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir("app's source")
	clitest.WriteSettings(t, ".", `version: 1
codegen:
  output: gen
  extensions:
    - name: report
      command: ["./tools/report-generator"]
endpoints:
  - name: feature_post
    entity: posts
    method: POST
    path: "{id}/feature"
    handler: entities/featured.go#FeaturePost
`)
	configPath, err := filepath.Abs("gofastr.settings.yml")
	if err != nil {
		t.Fatal(err)
	}
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunBuild([]string{"--no-a11y"}) })
	})
	if code != 1 {
		t.Fatalf("exit = %d, want 1:\n%s", code, out)
	}
	if strings.Contains(out, "Run it with --config") {
		t.Errorf("the refusal tells build to take --config, which it refuses:\n%s", out)
	}
	if strings.Contains(out, "Generating code") || strings.Contains(out, "Running go vet") {
		t.Errorf("the build continued after refusal:\n%s", out)
	}
	if _, err := os.Stat(appgen.AppEndpointsPath); !os.IsNotExist(err) {
		t.Errorf("endpoints were generated before refusal: stat error = %v", err)
	}
	for _, want := range []string{"GOFASTR_CODEGEN_ALLOW_COMMANDS=1", "gofastr generate --config " + cli.ShellWord(configPath) + " and then gofastr build --no-generate", "report: ./tools/report-generator"} {
		if !strings.Contains(out, want) {
			t.Errorf("the refusal lacks %q:\n%s", want, out)
		}
	}
}

// The remedy is a command to paste: a config path with a space or a
// shell metacharacter is quoted so the shell passes it as one word.
func TestBuildExtRefusalQuotesPath(t *testing.T) {
	// The test reads the remedy back through a POSIX shell. On Windows that is
	// Git Bash, which reads each of these paths as PowerShell does.
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX sh on PATH")
	}
	for _, path := range []string{"/tmp/my app/gofastr.settings.yml", "/tmp/it's/gofastr.settings.yml", "/tmp/$HOME;x/gofastr.settings.yml", "/tmp/plain/gofastr.settings.yml"} {
		var d codegen.Discovery
		d.Path = path
		d.Config.Codegen.Extensions = []codegen.ExtensionConfig{{Name: "report", Command: []string{"./tools/report"}}}
		msg := buildCommandExtRefusal(d)
		_, rest, ok := strings.Cut(msg, "gofastr generate --config ")
		if !ok {
			t.Fatalf("no generate remedy in:\n%s", msg)
		}
		word, _, _ := strings.Cut(rest, " and then gofastr build")
		out, err := exec.Command("sh", "-c", "printf %s "+word).Output()
		if err != nil || string(out) != path {
			t.Errorf("remedy path %s reads back as %q (%v), want %q", word, out, err, path)
		}
	}
}

// writeContractFixture lays down a tree with one error-severity finding
// (GOFASTR1002, a `:id` route pattern).
func writeContractFixture(t *testing.T) string {
	t.Helper()
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.26\n",
		"main.go": `package main

import "github.com/DonaldMurillo/gofastr/core/router"

func main() {
	r := router.New()
	r.Handle("GET", "/users/:id", nil)
}
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestBuildContractsGateBlocksAnErrorFinding(t *testing.T) {
	dir := writeContractFixture(t)
	if buildContractsGate(dir) {
		t.Error("the build gate let an error-severity finding through")
	}
}

func TestBuildContractsGateBlocksZeroSourceFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "gofastr.settings.yml"), []byte("contracts:\n  strict: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if buildContractsGate(root) {
		t.Fatal("the build gate reported a config-only tree as clean")
	}
}

// `gofastr verify --baseline-write` is the documented way to adopt
// contracts on an existing app: accept what is there, fail on what is
// added. The build gate has to honour the same file, or adopting the
// baseline fixes `verify` and leaves `build` permanently red, and the
// only way out a user finds is --no-contracts, which turns everything off.
func TestBuildContractsGateHonoursTheBaseline(t *testing.T) {
	dir := writeContractFixture(t)
	t.Chdir(dir)
	target := filepath.Join(dir, "cmd", "server")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	addFile(t, target, "main.go", "package main\nfunc main(){}")
	if buildContractChecks(".", target, false) {
		t.Error("nested package bypassed a project finding")
	}

	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	pass, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b := contracts.NewBaseline(report, time.Now(), "test")
	if b.Total() == 0 {
		t.Fatal("fixture produced no gating findings to baseline")
	}
	if err := contracts.WriteBaseline(filepath.Join(dir, contracts.BaselineFileName), b); err != nil {
		t.Fatal(err)
	}

	if !buildContractChecks(".", target, false) {
		t.Error("nested package ignored the project baseline")
	}
	if !buildContractsGate(dir) {
		t.Error("the build gate ignored a recorded baseline; adopting one fixes verify and leaves build red")
	}
}

// A baseline accepts what was there, not what comes after.
func TestBuildContractsGateStillBlocksNewFindings(t *testing.T) {
	dir := writeContractFixture(t)

	cfg, _ := contracts.LoadConfig(dir, "")
	pass, _ := contracts.NewPass(dir, cfg)
	report, _ := contracts.Run(pass, contracts.RunOptions{})
	b := contracts.NewBaseline(report, time.Now(), "test")
	if err := contracts.WriteBaseline(filepath.Join(dir, contracts.BaselineFileName), b); err != nil {
		t.Fatal(err)
	}

	// A second violating file the baseline never saw.
	extra := `package main

import "github.com/DonaldMurillo/gofastr/core/router"

func More(r *router.Router) { r.Handle("GET", "/orders/:oid", nil) }
`
	if err := os.WriteFile(filepath.Join(dir, "more.go"), []byte(extra), 0o644); err != nil {
		t.Fatal(err)
	}
	if buildContractsGate(dir) {
		t.Error("a finding the baseline never recorded was let through")
	}
}

func embedGateModule(t *testing.T) (dir, output string) {
	t.Helper()
	dir = t.TempDir()
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// Track the repo's own `go` directive rather than hardcoding one. This
	// module replaces gofastr with the checkout, and Go refuses to build a
	// module whose directive is below a dependency's.
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatalf("repoGoVersion: %v", err)
	}
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), fmt.Sprintf(`module embedgatetest

go %s

require github.com/DonaldMurillo/gofastr v0.0.0

replace github.com/DonaldMurillo/gofastr => %s
`, goVersion, repoRoot))
	clitest.WriteFileAll(t, filepath.Join(dir, "main.go"), `package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
)

type badComp struct{}

func (badComp) Render() render.HTML { return render.HTML("<p>save</p>") }

func (*badComp) Actions() {
	component.On("save", func(_ *component.ComponentContext) {},
		component.WithClientJS("G.serverAction(\"save\")"))
}

var surfaces = []fembed.Surface{{
	Name:   "reports",
	Screen: app.NewScreen("/reports", &badComp{}),
}}

func main() { _ = surfaces }
`)
	output = filepath.Join(dir, "server")
	return dir, output
}

func TestBuildEmbedGateFailsOnFinding(t *testing.T) {
	dir, _ := embedGateModule(t)
	clitest.CovT_chdir(t, dir)
	if buildEmbedGate(false, nil) {
		t.Fatal("buildEmbedGate returned success for an embeddable server action")
	}
}

// --allow-unverified-embeds downgrades the unresolved notes, never a provable
// violation: the escape hatch exists for surfaces static analysis cannot read,
// not for ones it read and found guilty.
func TestAllowUnverifiedStillFailsOnFinding(t *testing.T) {
	dir, _ := embedGateModule(t)
	clitest.CovT_chdir(t, dir)
	if buildEmbedGate(true, nil) {
		t.Fatal("--allow-unverified-embeds let a proven server action through")
	}
}

func TestRunBuildCallsEmbedGate(t *testing.T) {
	dir, output := embedGateModule(t)
	clitest.CovT_chdir(t, dir)
	if out, err := exec.CommandContext(t.Context(), "go", "mod", "tidy").CombinedOutput(); err != nil {
		t.Fatalf("prepare embed test module: %v\n%s", err, out)
	}

	var code int
	var stdout string
	stderr := clitest.CovT_capStderr(t, func() {
		stdout = clitest.CovT_capStdout(t, func() {
			code = clitest.CovT_capExit(t, func() {
				RunBuild([]string{"--no-generate", "--no-a11y", "--output=" + output})
			})
		})
	})
	if code != 1 || !strings.Contains(stderr, "check-embed: 1 embed surface(s) register a server action") {
		t.Fatalf("runBuild exit = %d, want 1 with an embed finding:\n%s\n%s", code, stdout, stderr)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("runBuild produced a binary after embed gate failure: %v", err)
	}
}

func TestNoA11yStillRunsTheSandboxGate(t *testing.T) {
	dir := covT_tinyModule(t)
	if err := os.WriteFile(filepath.Join(dir, "view.ui.go"), []byte("package main\n\nfunc view() { go func() {}() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "server")
	var code int
	stdout := clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() { RunBuild([]string{"--no-generate", "--no-a11y", "-o=" + out}) })
	})
	if code != 1 || !strings.Contains(stdout, ".ui.go sandbox lint") {
		t.Fatalf("--no-a11y skipped the sandbox gate: exit %d\n%s", code, stdout)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("a build that failed its sandbox gate wrote a binary: %v", err)
	}
}

func TestBuildEmbedGateFailsOnlyOnBlockingNotes(t *testing.T) {
	clitest.CovT_chdir(t, filepath.Join("..", "..", "..", "check-embed", "testdata"))
	for _, c := range []struct {
		pattern         string
		allowUnverified bool
		pass            bool
	}{
		{"./src/unresolved", false, true},
		{"./src/renderbuiltxpkg", false, false},
		{"./src/renderbuiltxpkg", true, true},
	} {
		var pass bool
		stderr := clitest.CovT_capStderr(t, func() { pass = buildEmbedGate(c.allowUnverified, nil, c.pattern) })
		if pass != c.pass {
			t.Errorf("%s allowUnverified=%v: pass=%v, want %v\n%s", c.pattern, c.allowUnverified, pass, c.pass, stderr)
		}
		if !strings.Contains(stderr, "check-embed: ") {
			t.Errorf("%s: the gate did not print its notes\n%s", c.pattern, stderr)
		}
	}
}

func TestBuildContractsGatePassesWarnings(t *testing.T) {
	dir := writeContractFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "gofastr.settings.yml"), []byte("contracts:\n  rules:\n    GOFASTR1002: warn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var pass bool
	stdout := clitest.CovT_capStdout(t, func() { pass = buildContractsGate(dir) })
	if !pass {
		t.Fatalf("a warning stopped the build\n%s", stdout)
	}
	if !strings.Contains(stdout, "GOFASTR1002") {
		t.Fatalf("the gate passed a warning without printing it\n%s", stdout)
	}
}

func TestBuildNamesTheAnalyzerCommandVariable(t *testing.T) {
	t.Setenv(contracts.AllowCommandsEnv, "")
	dir := clitest.WriteModule(t, map[string]string{
		"main.go":              "package main\n\nfunc main() {}\n",
		"gofastr.settings.yml": "contracts:\n  complexity:\n    command: [\"gocognit\"]\n",
	})
	var pass bool
	stdout := clitest.CovT_capStdout(t, func() { pass = buildContractsGate(dir) })
	if pass || !strings.Contains(stdout, "Set "+contracts.AllowCommandsEnv+"=1") {
		t.Errorf("pass = %t, want a refusal that names the variable\n%s", pass, stdout)
	}
	for _, flag := range []string{"--allow-commands", "--config"} {
		if strings.Contains(stdout, flag) {
			t.Errorf("the refusal names %s, which gofastr build does not take\n%s", flag, stdout)
		}
	}
}

// TestEachGateStopsTheBuild gives each gate a file only that one refuses.
func TestEachGateStopsTheBuild(t *testing.T) {
	for _, c := range []struct{ name, file, body, says string }{
		{"vet", "main.go", "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Printf(\"%d\", \"x\") }\n", "go vet found issues"},
		{"accessibility", "app/screen.go", "//go:build ignore\n\n" + clitest.BadScreen, "Accessibility lint failed"},
		{"contracts", "app/routes.go", `//go:build ignore

package app

import "github.com/DonaldMurillo/gofastr/core/router"

func routes(r *router.Router) { r.Handle("GET", "/users/:id", nil) }
`, "Contract verification failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := covT_tinyModule(t)
			if err := os.MkdirAll(filepath.Join(dir, "app"), 0o700); err != nil {
				t.Fatal(err)
			}
			addFile(t, dir, c.file, c.body)
			if code, output := runBuild(t, "-o=server"); code != 1 || !strings.Contains(output, c.says) {
				t.Errorf("exit %d, without %q\n%s", code, c.says, output)
			}
			if _, err := os.Stat(filepath.Join(dir, "server")); !os.IsNotExist(err) {
				t.Errorf("it wrote a binary: %v", err)
			}
		})
	}
}

// Every switch flag parseBuildOptions accepts is in --help: --no-generate
// and --no-contracts were parsed but missing from the usage text.
func TestBuildUsageListsEveryFlag(t *testing.T) {
	usage := clitest.CovT_capStdout(t, printBuildUsage)
	for _, flag := range []string{"--no-generate", "--no-a11y", "--no-embed-check", "--no-contracts", "--allow-unverified-embeds"} {
		if _, err := parseBuildOptions([]string{flag}); err != nil {
			t.Fatalf("parseBuildOptions(%q) = %v", flag, err)
		}
		if !strings.Contains(usage, flag) {
			t.Errorf("build usage does not mention %s", flag)
		}
	}
}

func TestBuildTargetFlags(t *testing.T) {
	usage := clitest.CovT_capStdout(t, printBuildUsage)
	for _, c := range []struct {
		args   []string
		output string // empty when the flags are refused
	}{
		{[]string{"--target=browser"}, filepath.Join("dist", "browser")},
		{[]string{"--target", "cloudflare"}, filepath.Join("dist", "cloudflare")},
		{[]string{"--target=browser", "-o=site"}, "site"},
		{[]string{"--target=browser", "--env-file=app.env"}, filepath.Join("dist", "browser")},
		{[]string{"--target=cloudflare", "--check"}, filepath.Join("dist", "cloudflare")},
		{[]string{"--target=wasi"}, ""},
		{[]string{"--target="}, ""},
		{[]string{"--check"}, ""},
		{[]string{"--env-file=app.env"}, ""},
		{[]string{"--target=cloudflare", "--env-file=app.env"}, ""},
		{[]string{"--target=browser", "--check", "-o=site"}, ""},
		{[]string{"--target=browser", "--check", "--env-file=app.env"}, ""},
	} {
		opts, err := parseBuildOptions(c.args)
		if opts.output != c.output || (err == nil) != (c.output != "") {
			t.Errorf("parseBuildOptions(%q) writes to %q, %v, want %q", c.args, opts.output, err, c.output)
		}
		if name, _, _ := strings.Cut(c.args[0], "="); !strings.Contains(usage, name) {
			t.Errorf("build usage does not mention %s", name)
		}
	}
}

func TestBuildRejectsUnknownFlag(t *testing.T) {
	_, err := parseBuildOptions([]string{"--pgk", "./cmd/example"})
	if err == nil {
		t.Fatal("expected mistyped build flag to fail")
	}
	if !strings.Contains(err.Error(), "--pgk") {
		t.Fatalf("error %q does not identify unknown flag", err)
	}
}

func TestBuildRejectsUnexpectedPositionalArgument(t *testing.T) {
	_, err := parseBuildOptions([]string{"./cmd/example"})
	if err == nil {
		t.Fatal("expected positional build argument to fail")
	}
	if !strings.Contains(err.Error(), "./cmd/example") {
		t.Fatalf("error %q does not identify unexpected argument", err)
	}
}

func TestBuildRejectsOptionLikePackageValue(t *testing.T) {
	_, err := parseBuildOptions([]string{"--pkg=-toolexec=helper"})
	if err == nil {
		t.Fatal("expected option-like package value to fail")
	}
	if !strings.Contains(err.Error(), "--pkg") {
		t.Fatalf("error %q does not identify --pkg", err)
	}
}

func TestBuildRejectsEmptyFlagValues(t *testing.T) {
	for _, flag := range []string{"--pkg", "--output", "-o"} {
		for _, args := range [][]string{{flag + "="}, {flag, ""}, {flag + "=", flag + "=value"}} {
			if _, err := parseBuildOptions(args); err == nil || !strings.Contains(err.Error(), flag) {
				t.Errorf("parseBuildOptions(%q) = %v, want an error naming %s", args, err, flag)
			}
		}
	}
}

func TestBuildAcceptsSpacedOutputValues(t *testing.T) {
	for _, flag := range []string{"--output", "-o"} {
		opts, err := parseBuildOptions([]string{flag, "bin/app"})
		if err != nil || opts.output != "bin/app" {
			t.Errorf("parseBuildOptions(%s bin/app) output = %q, %v; want bin/app", flag, opts.output, err)
		}
	}
}

func TestBuildAcceptsNoEmbedCheckFlag(t *testing.T) {
	opts, err := parseBuildOptions([]string{"--no-embed-check"})
	if err != nil {
		t.Fatalf("expected --no-embed-check to parse, got: %v", err)
	}
	if !opts.noEmbedCheck {
		t.Fatal("expected noEmbedCheck=true after --no-embed-check")
	}
	// The other skip flags stay independent.
	if opts.noGenerate || opts.noA11y {
		t.Fatal("expected --no-embed-check to set only noEmbedCheck")
	}
}

func TestBuildPkgNonMainFailureNamesTarget(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module buildpkgtest\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "lib", "lib.go"), "package lib\n")

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })

	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() {
			RunBuild([]string{"--no-generate", "--no-a11y", "--pkg=./lib"})
		})
	})
	if code != 1 {
		t.Fatalf("non-main target exit = %d, want 1", code)
	}
	if !strings.Contains(out, `Build target "./lib" is invalid`) {
		t.Fatalf("diagnostic does not name target:\n%s", out)
	}
}

func TestBuildPkgBuildsCommandPackageFromProjectRoot(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module buildpkgtest\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "internal", "message", "message.go"),
		"package message\n\nfunc Text() string { return \"ok\" }\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "cmd", "example", "main.go"),
		"package main\n\nimport (\n\t\"fmt\"\n\t\"buildpkgtest/internal/message\"\n)\n\nfunc main() { fmt.Print(message.Text()) }\n")

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })

	output := filepath.Join(dir, "example")
	code := clitest.CovT_capExit(t, func() {
		RunBuild([]string{"--no-generate", "--no-a11y", "--pkg", "./cmd/example", "--output=" + output})
	})
	if code != -1 {
		t.Fatalf("build --pkg exited %d", code)
	}
	if _, err := os.Stat(output); err != nil {
		t.Fatalf("expected command binary at %s: %v", output, err)
	}
}

func TestBuildPkgAcceptsEqualsForm(t *testing.T) {
	opts, err := parseBuildOptions([]string{"--pkg=./cmd/example"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.pkg != "./cmd/example" {
		t.Fatalf("pkg = %q, want ./cmd/example", opts.pkg)
	}
}

func TestBuildPkgBuildsCommandCreatedByCodegen(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.com/buildpkgtest\n\ngo 1.21\n")
	clitest.WriteSettings(t, dir, `codegen:
  generators:
    - name: cli
      output: cmd/shop
      config:
        binary: shop
        from_openapi: openapi.json
`)
	clitest.WriteFileAll(t, filepath.Join(dir, "openapi.json"), `{
  "openapi": "3.0.3",
  "info": {"title": "Shop", "version": "1.0.0"},
  "paths": {"/items": {"get": {"operationId": "listItems", "responses": {"200": {"description": "OK"}}}}}
}`)
	clitest.CovT_chdir(t, dir)

	output := clitest.TestExecutablePath(filepath.Join(dir, "shop"))
	var code int
	out := clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() {
			RunBuild([]string{"--pkg", "./cmd/shop", "--output=" + output, "--no-a11y", "--no-embed-check", "--no-contracts"})
		})
	})
	if code != -1 {
		t.Fatalf("first build exited %d:\n%s", code, out)
	}
	if _, err := os.Stat(output); err != nil {
		t.Fatalf("expected generated command binary at %s: %v", output, err)
	}
}

func TestBuildPkgMissingValueIsTargetSpecific(t *testing.T) {
	_, err := parseBuildOptions([]string{"--pkg"})
	if err == nil {
		t.Fatal("expected missing --pkg value to fail")
	}
	if !strings.Contains(err.Error(), "--pkg") {
		t.Fatalf("error %q does not identify --pkg", err)
	}
}

// TestBuildSandboxGateBlocksUiGoViolations pins that the build/dev gate
// enforces the .ui.go hydration sandbox (check.LintFile: no goroutines,
// channels, or forbidden imports). LintFile/LintPackage implemented the
// sandbox but had ZERO non-test callers: `gofastr build` and `gofastr dev`
// ran only LintA11yFile, which explicitly skips the sandbox rules, so a
// .ui.go file with `go func(){}()` + `import "os"` shipped unchecked.
func TestBuildSandboxGateBlocksUiGoViolations(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{
		"app/screen.ui.go": `package app

import "os"

func view() {
	go func() { _ = os.Args }()
}
`,
	})
	if buildSandboxGate(root) {
		t.Fatal("sandbox gate passed a .ui.go file with a goroutine + forbidden import")
	}
}

// TestBuildSandboxGatePassesCleanUiGo ensures the sandbox gate does not
// false-positive on a clean .ui.go file that only uses allowed imports.
func TestBuildSandboxGatePassesCleanUiGo(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{
		"app/screen.ui.go": `package app

import (
	"fmt"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
)

func view() any {
	return html.Div(html.DivConfig{Text: fmt.Sprintf("hi")})
}
`,
	})
	if !buildSandboxGate(root) {
		t.Fatal("sandbox gate blocked a clean .ui.go file")
	}
}

// ── build.go ──────────────────────────────────────────────────────────

func covT_tinyModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module buildtest\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_chdir(t, dir)
	return dir
}

func TestRunBuildNoGenerate(t *testing.T) {
	dir := covT_tinyModule(t)
	clitest.CovT_capStdout(t, func() { RunBuild([]string{"--no-generate", "-o=" + filepath.Join(dir, "out", "server")}) })
	if _, err := os.Stat(filepath.Join(dir, "out", "server")); err != nil {
		t.Fatalf("binary not built: %v", err)
	}
}

func TestRunBuildOutputFlag(t *testing.T) {
	dir := covT_tinyModule(t)
	clitest.CovT_capStdout(t, func() { RunBuild([]string{"--no-generate", "--output=" + filepath.Join(dir, "bin2")}) })
	if _, err := os.Stat(filepath.Join(dir, "bin2")); err != nil {
		t.Fatalf("binary not built: %v", err)
	}
}

// ── runBuild with a discovered codegen config ─────────────────────────

func TestRunBuildWithCodegenConfig(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module bcfg\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entDir := filepath.Join(dir, "entities")
	if err := os.MkdirAll(entDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entDir, "posts.json"), []byte(`{"name":"posts","fields":[{"name":"t","type":"string"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// A discovered config triggers the discovery.Found branch in runBuild.
	cfg := "version: 1\ncodegen:\n  output: .gen\n  generators:\n    - name: go/entities\n      source:\n        type: json_dir\n        path: entities\n"
	if err := os.WriteFile(filepath.Join(dir, "gofastr.settings.yml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	out := clitest.CovT_capStdout(t, func() {
		_ = clitest.CovT_capExit(t, func() { RunBuild(nil) })
	})
	if !strings.Contains(out, "Generating") {
		t.Fatalf("expected codegen-config step: %s", out)
	}
}

// gofastr build regenerates for a settings file that has endpoints and
// nothing else: no codegen section, no entities/client.
func TestBuildGeneratesForEndpointsOnly(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	clitest.WriteSettings(t, dir, `endpoints:
  - name: feature_post
    entity: posts
    method: POST
    path: "{id}/feature"
    handler: entities/featured.go#FeaturePost
`)
	plan, err := appgen.PlanGenerate(appgen.GenerateOptions{})
	if err != nil || plan.Discovery.Found {
		t.Fatalf("expected settings with no codegen section, got Found=%t, %v", plan.Discovery.Found, err)
	}
	if !plan.HasWork() {
		t.Fatal("build skipped codegen for a settings file with endpoints")
	}
}

func TestBuildSkipsEmptyGenerationPlan(t *testing.T) {
	covT_tinyModule(t)
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunBuild([]string{"--pkg=./missing"}) })
	})
	if code != 1 || !strings.Contains(out, `Build target "./missing" is invalid`) {
		t.Fatalf("exit = %d, want build target validation failure:\n%s", code, out)
	}
	if strings.Contains(out, "Generating code") || strings.Contains(out, "Nothing to generate") {
		t.Fatalf("empty generation plan produced output:\n%s", out)
	}
}

func runBuild(t *testing.T, args ...string) (code int, output string) {
	t.Helper()
	output = clitest.CovT_capStdout(t, func() {
		output := clitest.CovT_capStderr(t, func() {
			code = clitest.CovT_capExit(t, func() { RunBuild(append([]string{"--no-generate"}, args...)) })
		})
		_, _ = os.Stdout.WriteString(output)
	})
	return code, output
}

func addFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBuildForAWasmTarget(t *testing.T) {
	dir := covT_tinyModule(t)
	addFile(t, dir, "run.go", "package main\n\nimport \"os/exec\"\n\nfunc init() { _ = exec.Command(\"ls\").Run() }\n")
	for _, target := range []string{"browser", "cloudflare"} {
		out := filepath.Join(dir, "dist", target)
		if code, output := runBuild(t, "--target="+target, "--check"); code != -1 || !strings.Contains(output, "starts other programs") {
			t.Errorf("--check for %s: exit %d\n%s", target, code, output)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("--check wrote %s: %v", out, err)
		}
		if code, output := runBuild(t, "--target="+target); code != -1 || !strings.Contains(output, "starts other programs") {
			t.Errorf("a build for %s: exit %d\n%s", target, code, output)
		}
	}
	for _, name := range []string{"browser/sw.js", "browser/index.html", "cloudflare/worker.mjs", "cloudflare/app.wasm"} {
		if _, err := os.Stat(filepath.Join(dir, "dist", name)); err != nil {
			t.Error(err)
		}
	}
}

func TestAWasmBuildSaysItIsAnExperiment(t *testing.T) {
	covT_tinyModule(t)
	for _, args := range [][]string{{"--target=browser"}, {"--target=cloudflare"}, {"--target=browser", "--check"}, {"--target=cloudflare", "--check"}} {
		if code, output := runBuild(t, args...); code != -1 || !strings.Contains(output, "an experiment and not supported yet") {
			t.Errorf("%q: exit %d\n%s", args, code, output)
		}
	}
}

func TestCheckGeneratesNoCode(t *testing.T) {
	dir := covT_tinyModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      output: cmd/shop\n      config:\n        binary: shop\n        from_openapi: openapi.json\n")
	addFile(t, dir, "openapi.json", `{"openapi": "3.0.3", "info": {"title": "Shop", "version": "1.0.0"},
		"paths": {"/items": {"get": {"operationId": "listItems", "responses": {"200": {"description": "OK"}}}}}}`)
	code := clitest.CovT_capExit(t, func() { RunBuild([]string{"--target=browser", "--check"}) })
	if _, err := os.Stat(filepath.Join(dir, "cmd")); code != -1 || !os.IsNotExist(err) {
		t.Errorf("exit %d, and cmd/shop: %v", code, err)
	}
}

func TestBuildStopsOnAPackageWasmCannotCompile(t *testing.T) {
	dir := covT_tinyModule(t)
	addFile(t, dir, "lock.go", "package main\n\nvar _ = take()\n")
	addFile(t, dir, "lock_unix.go", "//go:build unix\n\npackage main\n\nfunc take() int { return 1 }\n")
	for _, args := range [][]string{{"--target=browser", "--check"}, {"--target=browser"}} {
		if code, output := runBuild(t, args...); code != 1 || !strings.Contains(output, "undefined: take") {
			t.Errorf("%q: exit %d\n%s", args, code, output)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "dist")); !os.IsNotExist(err) {
		t.Errorf("a refused build wrote dist: %v", err)
	}
}

func TestAFailedGateWritesNoWasmBuild(t *testing.T) {
	dir := covT_tinyModule(t)
	addFile(t, dir, "view.ui.go", "package main\n\nfunc view() { go func() {}() }\n")
	if code, output := runBuild(t, "--target=browser"); code != 1 || !strings.Contains(output, ".ui.go sandbox lint") {
		t.Errorf("exit %d\n%s", code, output)
	}
	if _, err := os.Stat(filepath.Join(dir, "dist")); !os.IsNotExist(err) {
		t.Errorf("it wrote dist: %v", err)
	}
}

func TestAWasmBuildKeepsTheProjectsFiles(t *testing.T) {
	dir := covT_tinyModule(t)
	if err := os.Mkdir(filepath.Join(dir, "public"), 0o700); err != nil {
		t.Fatal(err)
	}
	addFile(t, dir, "public/index.html", "mine")
	code, output := runBuild(t, "--target=browser", "-o", "public")
	if got, err := os.ReadFile(filepath.Join(dir, "public/index.html")); err != nil || string(got) != "mine" {
		t.Errorf("index.html is %q, %v", got, err)
	}
	if code != 1 || !strings.Contains(output, "index.html") || strings.Contains(output, "Running go vet") {
		t.Errorf("exit %d\n%s", code, output)
	}
}

func TestTheEnvironmentFileIsReadFirst(t *testing.T) {
	dir := covT_tinyModule(t)
	if code, output := runBuild(t, "--target=browser", "--env-file=app.env"); code != 1 || strings.Contains(output, "Running go vet") {
		t.Errorf("without the file: exit %d\n%s", code, output)
	}
	addFile(t, dir, "app.env", "GREETING=hello\nSTRIPE_KEY=sk_live\n")
	code, output := runBuild(t, "--target=browser", "--env-file=app.env")
	if code != -1 || !strings.Contains(output, "GREETING, STRIPE_KEY") || strings.Contains(output, "sk_live") {
		t.Errorf("exit %d\n%s", code, output)
	}
}

func TestCheckSaysAWorkerIsTooLarge(t *testing.T) {
	dir := covT_tinyModule(t)
	addFile(t, dir, "large.bin", strings.Repeat("x", wasmcmd.WorkerLimit))
	addFile(t, dir, "large.go", "package main\n\nimport _ \"embed\"\n\n//go:embed large.bin\nvar large string\n\nfunc init() { println(large) }\n")
	if code, output := runBuild(t, "--target=cloudflare", "--check"); code != 1 || !strings.Contains(output, "at most 64.0 MiB") {
		t.Errorf("--check for cloudflare: exit %d\n%s", code, output)
	}
	if code, output := runBuild(t, "--target=browser", "--check"); code != -1 {
		t.Errorf("--check for browser: exit %d\n%s", code, output)
	}
}

// TestAWasmBuildChecksWhatItCompiles has files only the build compiles, beside
// a test and a command it does not.
func TestAWasmBuildChecksWhatItCompiles(t *testing.T) {
	dir := covT_tinyModule(t)
	if err := errors.Join(os.Remove(filepath.Join(dir, "main.go")), os.Mkdir(filepath.Join(dir, "worker"), 0o700), os.Mkdir(filepath.Join(dir, "lib"), 0o700)); err != nil {
		t.Fatal(err)
	}
	addFile(t, dir, "main_js.go", "package main\n\nimport \"buildtest/lib\"\n\nfunc main() { lib.Run() }\n")
	addFile(t, dir, "lib/lib.go", "package lib\n\nfunc Run() { run() }\n")
	addFile(t, dir, "lib/run_js.go", "package lib\n\nfunc run() {}\n")
	addFile(t, dir, "lib/lib_test.go", "package lib\n\nimport \"syscall\"\n\nvar _ = syscall.SIGUSR1\n")
	addFile(t, dir, "worker/main.go", "package main\n\nimport \"syscall\"\n\nfunc main() { _ = syscall.SIGUSR1 }\n")
	if code, output := runBuild(t, "--target=browser"); code != -1 {
		t.Errorf("exit %d\n%s", code, output)
	}
	addFile(t, dir, "say_js.go", "package main\n\nimport \"fmt\"\n\nfunc init() { fmt.Printf(\"%d\", \"x\") }\n")
	if code, output := runBuild(t, "--target=browser"); code != 1 || !strings.Contains(output, "say_js.go") || !strings.Contains(output, "go vet found issues") {
		t.Errorf("a mistake only this build has: exit %d\n%s", code, output)
	}
}

func TestBuildRequiresCurrentPublicPageAudit(t *testing.T) {
	t.Setenv("GOFASTR_SEO_URL", "")
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": `package main
import "github.com/DonaldMurillo/gofastr/core-ui/app"
func wire() { app.NewScreen("/pricing",nil) }`,
	})
	if buildContractsGate(dir) {
		t.Fatal("screen app passed without an audit")
	}
	write := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pass, err := contracts.NewPass(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".gofastr"), 0700); err != nil {
		t.Fatal(err)
	}
	checks := map[string]bool{contracts.RuleSEOTitle: true, contracts.RuleSEODescription: true,
		contracts.RuleSEOCanonical: true, contracts.RuleSEOSitemap: true, contracts.RuleSEORobots: false, contracts.RuleSEOIndexing: true}
	lcp, cls, inp := 2500.0, 0.1, 200.0
	vitals := &contracts.CoreWebVitals{LCPMillis: &lcp, CLS: &cls, INPMillis: &inp}
	audit := contracts.SEOAudit{Version: contracts.SEOAuditVersion, Source: pass.SEOSource(), Pages: []contracts.SEOPage{{Path: "/pricing", Checks: checks, Vitals: vitals}}}
	save := func() {
		b, err := json.Marshal(audit)
		if err != nil {
			t.Fatal(err)
		}
		write(contracts.SEOFile, string(b))
	}
	save()
	if buildContractsGate(dir) {
		t.Fatal("invalid robots.txt should block an ordinary build")
	}
	write("gofastr.settings.yml", `contracts:
  defer:
    - rule: seo/missing-robots
      route: /pricing
      reason: Crawler policy pending
`)
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	checkBlockedSEO(t, dir, cfg)
	checks[contracts.RuleSEORobots] = true
	save()
	if !buildContractsGate(dir) {
		t.Fatal("resolved page still blocked")
	}
	checkAuditPackage(t, dir, &audit, save)
	audit.Pages[0].LocalCanonical = true
	save()
	if buildContractsGate(dir) {
		t.Fatal("loopback canonical should block production")
	}
	audit.Pages[0].LocalCanonical = false
	inp = 208
	save()
	if buildContractsGate(dir) {
		t.Fatal("over-budget public page passed production")
	}
	inp = 200
	save()
	write("other.go", "package main\n")
	if buildContractsGate(dir) {
		t.Fatal("app changed after audit")
	}
	delete(checks, contracts.RuleSEORobots)
	audit.Source = "invalid"
	save()
	if checkBuildContracts(dir, dir, cfg, true) {
		t.Fatal("unverified entry bypassed the gate")
	}
}

func checkAuditPackage(t *testing.T, dir string, audit *contracts.SEOAudit, save func()) {
	t.Helper()
	// The build passes a resolved target; a macOS temp directory is a symlink.
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if buildContractChecks(dir, filepath.Join(dir, "cmd", "server"), false) {
		t.Fatal("an audit without package identity cannot cover a nested app")
	}
	audit.Package = "cmd/server"
	save()
	if buildContractsGate(dir) || !buildContractChecks(dir, filepath.Join(dir, "cmd", "server"), false) {
		t.Fatal("production evidence must match the selected app")
	}
	audit.Package = ""
}

func TestBuildInheritsProjectEvidence(t *testing.T) {
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_SEO_URL", "")
	const covered = `{"version":1,"routes":{"/orders":["GET"]}}`
	dir := clitest.WriteModule(t, map[string]string{
		"cmd/server/main.go": `package main
import "github.com/DonaldMurillo/gofastr/core/router"
func wire(r *router.Router){r.Get("/orders",nil)}
func main(){}`,
		settings.FileName: `contracts:
  defer:
    - rule: GOFASTR1101
      route: GET /orders
      reason: Pending test
`,
		".gofastr/semantic-coverage.json":            `{"version":1,"routes":{}}`,
		"cmd/server/.gofastr/semantic-coverage.json": covered,
	})
	child := filepath.Join(dir, "cmd", "server")
	t.Chdir(child)
	for _, skip := range []bool{false, true} {
		if buildContractChecks(".", child, skip) {
			t.Errorf("child evidence cleared parent obligation, skip=%t", skip)
		}
	}
	addFile(t, dir, ".gofastr/semantic-coverage.json", covered)
	if !buildContractChecks(".", child, true) {
		t.Fatal("parent coverage ignored")
	}
}

func TestBuildPackageChecksTargetSettings(t *testing.T) {
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	root := covT_tinyModule(t)
	dir := filepath.Join(root, "cmd", "server")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	addFile(t, dir, "main.go", "package main\nfunc main(){}")
	addFile(t, dir, settings.FileName, `contracts:
  defer:
    - rule: GOFASTR1101
      route: GET /orders
      reason: Pending orders test
`)
	for _, args := range [][]string{{"--pkg", "./cmd/server"}, {"--pkg", "buildtest/cmd/server", "--no-contracts"}} {
		if code, out := runBuild(t, args...); code != 1 || !strings.Contains(out, "Pending orders test") {
			t.Fatalf("build %v: %d %s", args, code, out)
		}
	}
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	addFile(t, root, "routes.go", `package main
import "github.com/DonaldMurillo/gofastr/core/router"
func wire(r *router.Router) { r.Get("/orders", nil) }
`)
	if err := os.MkdirAll(filepath.Join(root, ".gofastr"), 0700); err != nil {
		t.Fatal(err)
	}
	addFile(t, root, ".gofastr/semantic-coverage.json", `{"version":1,"routes":{"/orders":["GET"]}}`)
	for _, skip := range []bool{false, true} {
		if !buildContractChecks(root, dir, skip) {
			t.Errorf("target deferral ignored project evidence, skip=%t", skip)
		}
	}
}

func TestBuildCommandBlocksDeferredWork(t *testing.T) {
	dir := covT_tinyModule(t)
	t.Setenv("GOFASTR_SEO_URL", "")
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", dir)
	addFile(t, dir, settings.FileName, `contracts:
  defer:
    - rule: seo/missing-canonical
      route: "/pricing"
      reason: Domain pending
`)
	code, out := runBuild(t, "--no-contracts", "-o=server")
	if code != 1 || !strings.Contains(out, "Domain pending") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "server")); !os.IsNotExist(err) {
		t.Fatalf("unexpected binary: %v", err)
	}
}

func TestBuildDeferredRequiresEvidence(t *testing.T) {
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": `package main
import "github.com/DonaldMurillo/gofastr/core/router"
func wire(r *router.Router){ r.Handle("GET","/orders",nil) }
`,
		settings.FileName: `contracts:
  rules:
    GOFASTR1101: info
  defer:
    - rule: testing/route-not-exercised
      route: "GET /orders"
      reason: Need integration coverage
`,
		contracts.BaselineFileName: `{"schema":1,"counts":{"GOFASTR1101":{"main.go":1}}}`,
	})
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		for _, skip := range []bool{true, false} {
			if got := checkBuildContracts(dir, dir, cfg, skip); got != want {
				t.Fatalf("skip=%v got %v want %v", skip, got, want)
			}
		}
	}
	check(false)
	if err := os.MkdirAll(filepath.Join(dir, ".gofastr"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"POST", "GET"} {
		body := `{"version":1,"routes":{"/orders":["` + method + `"]}}`
		if err := os.WriteFile(filepath.Join(dir, ".gofastr", "semantic-coverage.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		check(method == "GET")
	}
}

func checkBlockedSEO(t *testing.T, dir string, cfg *contracts.Config) {
	t.Helper()
	for _, skip := range []bool{true, false} {
		if checkBuildContracts(dir, dir, cfg, skip) {
			t.Fatal("deferring a production error unblocked the build")
		}
	}
}
