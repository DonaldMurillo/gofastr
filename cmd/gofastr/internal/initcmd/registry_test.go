package initcmd

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func TestMain(m *testing.M) {
	clitest.Main(m)
}

func TestInitProjectRegistry(t *testing.T) {
	for _, tmpl := range []initTemplate{templateFullstack, templateUI, templateMinimal, templateBarebones} {
		t.Run(string(tmpl), func(t *testing.T) {
			root := scaffoldApp(t, "app", "--template="+string(tmpl))
			checkProjectOwnership(t, root)
			checkProjectGuidance(t, root)
			checkStarterTests(t, root, tmpl)
			checkAgentHooks(t, root, ".codex/hooks.json")
			if tmpl.hasFrameworkOnboarding() {
				checkAgentHooks(t, root, ".claude/settings.json")
				checkAgentMCP(t, root)
			}
		})
	}
}

func checkAgentMCP(t *testing.T, root string) {
	t.Helper()
	var config struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		}
	}
	if err := json.Unmarshal([]byte(clitest.ReadFile(t, root, ".mcp.json")), &config); err != nil {
		t.Fatal(err)
	}
	if s := config.MCPServers["gofastr-dev"]; s.Command != "gofastr" || !slices.Equal(s.Args, []string{"dev", "mcp"}) {
		t.Errorf(".mcp.json gofastr-dev = %+v, want gofastr dev mcp", s)
	}
}

func checkStarterTests(t *testing.T, root string, tmpl initTemplate) {
	t.Helper()
	tests := []string{"TestPortOverride"}
	switch tmpl {
	case templateFullstack:
		tests = append(tests, "TestDatabaseURL", "TestLoginReturnPath")
	case templateBarebones:
		tests = append(tests, "TestServerURL")
	}
	code := clitest.ReadFile(t, root, "main_test.go")
	rules := clitest.ReadFile(t, root, "primitives/app/primitive.yml")
	for _, name := range tests {
		if !strings.Contains(code, "func "+name+"(") || !strings.Contains(rules, "test: .."+name) {
			t.Errorf("starter must provide and register %s", name)
		}
	}
}

func loadStarterRegistry(t *testing.T, root string) *primitives.Registry {
	t.Helper()
	reg, findings, err := primitives.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reg.Close)
	if !reg.Strict() {
		t.Error("starter must run strict checks by default")
	}
	if problems := append(findings, reg.Lint()...); len(problems) != 0 {
		t.Fatalf("starter registry: %v", problems)
	}
	return reg
}

func checkProjectOwnership(t *testing.T, root string) {
	t.Helper()
	reg := loadStarterRegistry(t, root)
	paths := []string{
		"main.go", "main_test.go", "screens.go", "layout.go", "screens_auth.go", "entities/entities.go", "AGENTS.md",
		"gofastr.settings.yml", "static/.gitkeep", "migrations/.gitkeep", "primitives/app/primitive.yml",
	}
	for _, name := range paths {
		if clitest.FileExists(root, name) && len(reg.NorthStarsForFile(name)) == 0 {
			t.Errorf("no north star covers %s", name)
		}
	}
}

func checkProjectGuidance(t *testing.T, root string) {
	t.Helper()
	if clitest.FileExists(root, "primitives/config.yml") {
		t.Error("project settings must have a single home")
	}
	if clitest.FileExists(root, settings.FileName) && !strings.Contains(clitest.ReadFile(t, root, settings.FileName), "primitives:\n  strict: true\n") {
		t.Error("starter settings must show the strict default")
	}
	if !strings.Contains(clitest.ReadFile(t, root, "primitives/northstars/architecture.yml"), "max_agents_lines:") {
		t.Error("AGENTS.md has no line limit")
	}
	if !strings.Contains(clitest.ReadFile(t, root, "go.mod"), "tool "+project.GofastrModule+"/cmd/primitives") {
		t.Error("go.mod does not pin the primitives tool to the app's GoFastr dependency")
	}
	guide := clitest.ReadFile(t, root, "AGENTS.md")
	if len(guide) > 6*1024 || !strings.Contains(guide, "app/rules-have-one-home") {
		t.Errorf("expected a compact guide with a starter rule, got %d bytes", len(guide))
	}
	for _, want := range []string{
		"gofastr primitives about", "gofastr primitives for", "gofastr primitives check", "primitives/", "Markdown", "comments",
		"strict by default", "under `primitives` in `gofastr.settings.yml`",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("AGENTS.md lacks %q", want)
		}
	}
	if strings.Contains(guide, "go run ./cmd/primitives") || strings.Contains(guide, "go tool primitives") {
		t.Error("the project should use only the gofastr CLI for rules")
	}
}

func checkAgentHooks(t *testing.T, root, name string) {
	t.Helper()
	data := clitest.ReadFile(t, root, name)
	var config struct {
		Hooks map[string][]struct {
			Hooks []struct{ Type, Command string }
		}
	}
	if err := json.Unmarshal([]byte(data), &config); err != nil {
		t.Fatalf("%s: invalid hook config: %v", name, err)
	}
	want := map[string][]string{
		"PostToolUse": {"gofastr primitives hook", "gofastr audit code hook"},
		"Stop":        {"gofastr primitives stop"},
	}
	for event, commands := range want {
		groups := config.Hooks[event]
		if len(groups) != 1 || len(groups[0].Hooks) != len(commands) {
			t.Fatalf("%s: expected %d %s hook(s), got %+v", name, len(commands), event, groups)
		}
		for i, command := range commands {
			if got := groups[0].Hooks[i]; got.Type != "command" || got.Command != command {
				t.Errorf("%s: %s[%d] invokes %+v, want %q", name, event, i, got, command)
			}
		}
	}
}

func runProjectCommand(t *testing.T, root string, success bool, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if (err == nil) != success {
		t.Fatalf("%q: %v\n%s", args, err, out)
	}
	return string(out)
}

func newToolProject(t *testing.T) string {
	t.Helper()
	bin := clitest.BuildGofastrBinary(t)
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if resolved, err := exec.LookPath("gofastr"); err != nil || resolved != bin {
		t.Fatalf("hooks would run %q instead of %q: %v", resolved, bin, err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := scaffoldApp(t, "app", "--template=barebones")
	clitest.UseLocalGoFastr(t, root)
	runProjectCommand(t, root, true, "go", "mod", "tidy")
	return root
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCheckerFromJunction(t *testing.T) {
	root := newToolProject(t)
	runProjectCommand(t, root, true, "git", "add", "-A")
	link := filepath.Join(t.TempDir(), "rules")
	clitest.LinkProjectDir(t, link, filepath.Join(root, "primitives", "app"))
	for _, path := range []string{"primitive.yml", filepath.Join(link, "primitive.yml")} {
		out := runProjectCommand(t, link, true, "gofastr", "primitives", "for", path)
		if !strings.Contains(out, "app:") || !strings.Contains(out, "primitives/app/primitive.yml") {
			t.Errorf("caller path %q did not resolve through the link: %s", path, out)
		}
	}
	runProjectCommand(t, link, true, "gofastr", "primitives", "check", "--staged", "--json")
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectLookupBeforeTidy(t *testing.T) {
	root := scaffoldApp(t, "myapp", "--template=minimal")
	clitest.UseLocalGoFastr(t, root)
	before := clitest.ReadFile(t, root, "go.mod")
	for _, workspace := range []bool{false, true} {
		if workspace {
			t.Setenv("GOWORK", "auto")
			runProjectCommand(t, root, true, "go", "work", "init", ".")
		}
		out := runProjectCommand(t, root, true, clitest.BuildGofastrBinary(t), "primitives", "for", "main.go")
		if !strings.Contains(out, "architecture") || !strings.Contains(out, "gofastr primitives show") {
			t.Errorf("initial lookup gave no project guidance: %s", out)
		}
	}
	runProjectCommand(t, root, true, "git", "add", "-A")
	runProjectCommand(t, root, true, clitest.BuildGofastrBinary(t), "primitives", "check", "--staged")
	if clitest.ReadFile(t, root, "go.mod") != before || clitest.FileExists(root, "go.sum") || clitest.FileExists(root, "go.work.sum") {
		t.Error("looking up rules changed the app's dependencies")
	}
	clitest.WriteTestFile(t, filepath.Join(root, "go.sum"), "pending\n")
	runProjectCommand(t, root, true, "git", "add", "-N", "go.sum")
	runProjectCommand(t, root, true, clitest.BuildGofastrBinary(t), "primitives", "check", "--staged")
	if got := clitest.ReadFile(t, root, "go.sum"); got != "pending\n" {
		t.Errorf("staged check changed the working go.sum: %q", got)
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectLookupWithExistingSums(t *testing.T) {
	root := scaffoldApp(t, "app", "--template=barebones")
	clitest.UseLocalGoFastr(t, root)
	mod := clitest.ReadFile(t, root, "go.mod")
	const sums = "github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\n"
	clitest.WriteTestFile(t, filepath.Join(root, "go.sum"), sums)
	runProjectCommand(t, root, true, "git", "add", "-A")
	bin := clitest.BuildGofastrBinary(t)
	runProjectCommand(t, root, true, bin, "primitives", "for", "main.go")
	runProjectCommand(t, root, true, bin, "primitives", "check", "--staged")
	if clitest.ReadFile(t, root, "go.mod") != mod || clitest.ReadFile(t, root, "go.sum") != sums {
		t.Error("checker dependency resolution edited project files")
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ cmd/mutate/ internal/primitives/ /go.mod /go.sum
func TestProjectLookupWithLocalReplaceOnly(t *testing.T) {
	root := scaffoldApp(t, "app", "--template=barebones")
	clitest.UseLocalGoFastr(t, root)
	_, helpers, found := strings.Cut(clitest.ReadFile(t, root, "main.go"), "func listenAddr(")
	if !found {
		t.Fatal("missing barebones helpers")
	}
	const imports = "package main\nimport (\n\"os\"\n\"strconv\"\n\"strings\"\n)\n"
	clitest.WriteTestFile(t, filepath.Join(root, "main.go"), imports+"func listenAddr("+helpers)
	runProjectCommand(t, root, true, "go", "mod", "edit", "-droprequire="+project.GofastrModule)
	before := clitest.ReadFile(t, root, "go.mod")
	runProjectCommand(t, root, true, "git", "add", "-A")
	bin := clitest.BuildGofastrBinary(t)
	runProjectCommand(t, root, true, bin, "primitives", "for", "main.go")
	runProjectCommand(t, root, true, bin, "primitives", "check", "--staged")
	if out := runProjectCommand(t, root, true, bin, "primitives", "prove"); !strings.Contains(out, "1 proven") {
		t.Fatalf("prove did not test the guard: %s", out)
	}
	if before != clitest.ReadFile(t, root, "go.mod") || clitest.FileExists(root, "go.sum") {
		t.Error("looking up a locally replaced checker modified the project")
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ cmd/mutate/ internal/primitives/ /go.mod /go.sum
func TestProjectProveAndStopInWorkspace(t *testing.T) {
	root := newToolProject(t)
	parent := filepath.Dir(root)
	clitest.WriteFileAll(t, filepath.Join(parent, "sibling/go.mod"), "module example.test/sibling\n\ngo 1.27.5\n")
	clitest.WriteFileAll(t, filepath.Join(parent, "sibling/lib.go"), "package sibling\n")
	work := filepath.Join(parent, "go.work")
	t.Setenv("GOWORK", "auto")
	t.Run("unrelated", func(t *testing.T) {
		clitest.WriteTestFile(t, work, "go 1.27.5\nuse ./sibling\n")
		checkProjectTools(t, root)
	})
	t.Run("workspace alias", func(t *testing.T) {
		if err := os.Symlink(root, filepath.Join(parent, "alias")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		clitest.WriteTestFile(t, work, "go 1.27.5\nuse ./alias\n")
		checkProjectTools(t, root)
	})
	clitest.WriteTestFile(t, work, "go 1.27.5\nuse (\n ./sibling\n ./app\n)\n")
	clitest.WriteTestFile(t, filepath.Join(root, "workspace_test.go"), "package main\nimport _ \"example.test/sibling\"\n")
	t.Run("included", func(t *testing.T) { checkProjectTools(t, root) })
	t.Run("linked workspace parent", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "workspace")
		clitest.LinkProjectDir(t, link, parent)
		t.Setenv("GOWORK", filepath.Join(link, "go.work"))
		checkProjectTools(t, filepath.Join(link, "app"))
		checkProjectTools(t, root)
	})
	t.Run("workspace discovered through caller", func(t *testing.T) {
		ws := t.TempDir()
		app := filepath.Join(ws, "app")
		clitest.LinkProjectDir(t, app, root)
		clitest.WriteTestFile(t, filepath.Join(ws, "go.work"), "go 1.27.5\nuse (\n ./app\n ./sibling\n)\n")
		clitest.WriteFileAll(t, filepath.Join(ws, "sibling/go.mod"), "module example.test/linked\n\ngo 1.27.5\n")
		clitest.WriteFileAll(t, filepath.Join(ws, "sibling/lib.go"), "package linked\n")
		clitest.WriteTestFile(t, filepath.Join(root, "workspace_test.go"), "package main\nimport _ \"example.test/linked\"\n")
		checkProjectTools(t, app)
	})
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ cmd/mutate/ internal/primitives/ /go.mod /go.sum
func TestProjectToolsRunOnHost(t *testing.T) {
	root := newToolProject(t)
	runProjectCommand(t, root, true, "git", "add", "-A")
	t.Setenv("GOOS", "js")
	t.Setenv("GOARCH", "wasm")
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("CC", "not-a-host-c-compiler")
	t.Setenv("GOAMD64", "invalid-cross-target")
	runProjectCommand(t, root, true, "gofastr", "primitives", "check", "--staged")
	checkProjectTools(t, root)
}

func checkProjectTools(t *testing.T, root string) {
	t.Helper()
	if out := agentCommand(t, root)("{}", 0, "stop"); out != "" {
		t.Errorf("Stop rejected a passing project: %s", out)
	}
	original := clitest.ReadFile(t, root, "main.go")
	out := runProjectCommand(t, root, true, "gofastr", "primitives", "prove")
	if !strings.Contains(out, "1 proven") || clitest.ReadFile(t, root, "main.go") != original || clitest.FileExists(root, ".mutate.lock") {
		t.Fatalf("expected prove to test and restore the starter: %s", out)
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCheckerWithParentWorkspace(t *testing.T) {
	root := newToolProject(t)
	parent := filepath.Dir(root)
	clitest.WriteTestFile(t, filepath.Join(parent, "go.mod"), "module example.test/outer\n\ngo 1.27.5\n")
	runProjectCommand(t, parent, true, "go", "work", "init", ".")
	t.Setenv("GOWORK", "auto")
	runProjectCommand(t, root, true, "gofastr", "primitives", "list")
	for _, name := range []string{"go.mod", "go.sum"} {
		clitest.WriteTestFile(t, filepath.Join(parent, name), clitest.ReadFile(t, root, name))
	}
	runProjectCommand(t, root, true, "go", "mod", "edit", "-droptool="+primitives.ToolPath)
	if out := runProjectCommand(t, root, false, "gofastr", "primitives", "list"); !strings.Contains(out, "go get -tool") {
		t.Errorf("the parent supplied a missing tool: %s", out)
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectLookupFromNestedModule(t *testing.T) {
	root := newToolProject(t)
	dir := filepath.Join(root, "tui")
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.org/tui\n\ngo 1.27\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "cmd/main.go"), "package main\n")
	clitest.WriteFileAll(t, filepath.Join(root, "primitives/client/primitive.yml"), "primitive: client\nsummary: Client.\ncode: [tui/]\n")
	out := runProjectCommand(t, filepath.Join(dir, "cmd"), true, "gofastr", "primitives", "for", "main.go", "../../main.go")
	for _, want := range []string{"tui/cmd/main.go", "gofastr primitives show client", "gofastr primitives show app"} {
		if !strings.Contains(out, want) {
			t.Errorf("nested lookup lacks %q: %s", want, out)
		}
	}
	if clitest.FileExists(dir, "go.sum") {
		t.Error("parent checker modified the nested module")
	}
	clitest.WriteFileAll(t, filepath.Join(dir, "primitives/tui/primitive.yml"), "primitive: tui\nsummary: Nested.\ncode: [cmd/]\n")
	if out := runProjectCommand(t, dir, false, "gofastr", "primitives", "list"); !strings.Contains(out, "go get -tool") {
		t.Errorf("a separate registry should explain how to install the checker: %s", out)
	}
}

func TestInitCitesProjectInvariant(t *testing.T) {
	root := inPlaceDir(t, "own-rules")
	clitest.WriteFileAll(t, filepath.Join(root, "primitives/guide/primitive.yml"), `primitive: guide
summary: Shared guide.
code: [AGENTS.md]
invariants:
  - id: short
    rule: Keep the guide short.
    judge: Is the guide too long?
`)
	if code := runInitCode(t, "."); code != -1 {
		t.Fatalf("init exited %d", code)
	}
	guide := clitest.ReadFile(t, root, "AGENTS.md")
	if !strings.Contains(guide, "guide/short") || strings.Contains(guide, "app/rules-have-one-home") {
		t.Error("init must cite the existing registry")
	}
	if clitest.FileExists(root, "primitives/config.yml") {
		t.Error("init must preserve the existing registry without adding a second settings file")
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ cmd/mutate/ internal/primitives/ /primitives/registry.go /go.mod /go.sum
func TestPrimitivesInPlainModule(t *testing.T) {
	root := t.TempDir()
	bin := clitest.BuildGofastrBinary(t)
	write := func(path, content string) {
		t.Helper()
		clitest.WriteFileAll(t, filepath.Join(root, path), content)
	}
	run := func(args ...string) string { return runProjectCommand(t, root, true, args...) }
	run("git", "init", "-q")
	run("go", "mod", "init", "example.org/plain")
	clitest.UseLocalGoFastr(t, root)
	run("go", "mod", "edit", "-tool="+primitives.ToolPath)
	const source = "package plain\nfunc limit(n int) int {\n if n > 3 { return 3 }\n return n\n}\n"
	write("limit.go", source)
	write("limit_test.go", `package plain
import (
    "testing"
    "github.com/DonaldMurillo/gofastr/primitives"
)
func TestLimit(t *testing.T) {
	t.Parallel()
    if limit(4) != 3 || limit(1) != 1 { t.Fatal("wrong limit") }
}
func TestRegistry(t *testing.T) {
	t.Parallel()
    root, err := primitives.FindRoot()
    if err != nil { t.Fatal(err) }
    r, findings, err := primitives.Load(root)
    if err != nil { t.Fatal(err) }
    defer r.Close()
    if !r.Strict() { t.Fatal("strict checks should be on without a strict setting") }
    if problems := append(findings, r.Lint()...); len(problems) > 0 { t.Fatal(problems) }
    if len(r.NorthStarsForFile("limit.go")) != 1 { t.Fatal("no coverage") }
}
`)
	write("AGENTS.md", "1. Check `limits/upper-bound`.\n")
	write(settings.FileName, "primitives:\n  owned_go: [.]\n")
	write("primitives/limits/primitive.yml", `primitive: limits
summary: Enforce limits.
code: ["*.go"]
invariants:
  - id: upper-bound
    rule: Never return more than three.
    enforced_by:
      - test: ..TestLimit
`)
	write("primitives/northstars/design.yml", `northstar: design
summary: Respect bounds.
when: [editing limits]
covers: [limits]
decisions:
  - id: cap
    date: 2026-12-20
    status: accepted
    decision: Cap the result.
    rejected:
      - option: Return an error.
        why: Callers can accept smaller results.
`)
	run("go", "mod", "tidy")
	run("go", "test", "-count=1", ".")
	run(bin, "primitives", "lint")
	for _, vendored := range []bool{false, true} {
		if vendored {
			run("go", "mod", "vendor")
		}
		out := run(bin, "primitives", "prove")
		if !strings.Contains(out, "1 file(s) with changed guards") || !strings.Contains(out, "1 proven") {
			t.Errorf("vendor=%t: expected only the consuming module's guard: %s", vendored, out)
		}
		if clitest.ReadFile(t, root, "limit.go") != source {
			t.Error("prove did not restore the consuming module's source")
		}
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ cmd/mutate/ internal/primitives/ /go.mod /go.sum
func TestProjectProveWaitsForRestoration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cannot send Unix signals on Windows")
	}
	root := newToolProject(t)
	for _, sig := range []os.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) { checkProveInterruption(t, root, sig) })
	}
}

func checkProveInterruption(t *testing.T, root string, sig os.Signal) {
	t.Helper()
	source := clitest.ReadFile(t, root, "main.go")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gofastr", "primitives", "prove")
	cmd.Dir = root
	var output clitest.SyncBuffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waitForMutation(t, root, source, done, &output)
	if !strings.Contains(output.String(), "main.go:") {
		t.Error("prove buffered its progress until exit")
	}
	if err := cmd.Process.Signal(sig); err != nil {
		t.Error(err)
	}
	err := <-done
	if cmd.ProcessState.ExitCode() != 130 || clitest.ReadFile(t, root, "main.go") != source || clitest.FileExists(root, ".mutate.lock") {
		t.Fatalf("prove must exit 130 after restoring main.go and unlocking: %v\n%s", err, output.String())
	}
}

func waitForMutation(t *testing.T, root, source string, done <-chan error, output *clitest.SyncBuffer) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("prove exited before a mutation: %v\n%s", err, output.String())
		case <-tick.C:
			current, err := os.ReadFile(filepath.Join(root, "main.go"))
			if err == nil && len(current) > 0 && string(current) != source {
				return
			}
		}
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCommitHookChecksIndex(t *testing.T) {
	root := newToolProject(t)
	run := func(args ...string) string { return runProjectCommand(t, root, true, args...) }
	commit := func(success bool) string {
		t.Helper()
		return runProjectCommand(t, root, success, "git", "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-qm", "project checks")
	}
	for _, args := range [][]string{{"about", "application"}, {"for", "main.go"}, {"check"}} {
		out := run(append([]string{"gofastr", "primitives"}, args...)...)
		if !strings.Contains(out, "architecture") {
			t.Errorf("no project guidance for %v: %s", args, out)
		}
	}
	if plan := run("gofastr", "primitives", "prove", "--plan"); !strings.Contains(plan, "TestServerURL") {
		t.Errorf("no test planned for the starter: %s", plan)
	}
	run("git", "add", "-A")
	commit(true)
	main := clitest.ReadFile(t, root, "main.go")
	path := filepath.Join(root, "main.go")
	clitest.WriteTestFile(t, path, main+strings.Repeat("// work log\n", 100))
	run("git", "add", "main.go")
	clitest.WriteTestFile(t, path, main)
	if out := commit(false); !strings.Contains(out, "Go comments") {
		t.Errorf("an unstaged repair hid a comment finding: %s", out)
	}
	run("git", "add", "main.go")
	for i := range 6 {
		name := filepath.Join(root, strings.Repeat("a", i+1)+".md")
		if err := os.WriteFile(name, []byte("notes\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run("git", "add", "a.md")
	commit(true)
	run("git", "add", "-A")
	if out := commit(false); !strings.Contains(out, "Markdown files") {
		t.Errorf("expected a Markdown finding: %s", out)
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectNestedCommitHook(t *testing.T) {
	root := newToolProject(t)
	repo := filepath.Dir(root)
	if err := os.Rename(filepath.Join(root, ".git"), filepath.Join(repo, ".git")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(repo, "my app")
	if err := os.Rename(root, dir); err != nil {
		t.Fatal(err)
	}
	command := primitives.HookCommand(dir)
	if out := runProjectCommand(t, dir, false, "gofastr", "primitives", "install-hooks"); !strings.Contains(out, command) {
		t.Fatalf("nested checkout did not suggest %q: %s", command, out)
	}
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n"+command+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	commit := func(success bool) string {
		t.Helper()
		runProjectCommand(t, repo, true, "git", "add", "-A")
		return runProjectCommand(t, repo, success, "git", "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-qm", "nested project")
	}
	commit(true)
	clitest.WriteTestFile(t, filepath.Join(dir, "AGENTS.md"), "1. See `app/unknown`.\n")
	if out := commit(false); !strings.Contains(out, "app/unknown") {
		t.Errorf("nested hook missed the staged guide: %s", out)
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCheckerUsesStagedRoot(t *testing.T) {
	root := newToolProject(t)
	parent := filepath.Dir(root)
	if err := os.Rename(filepath.Join(root, ".git"), filepath.Join(parent, ".git")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		clitest.WriteTestFile(t, filepath.Join(parent, name), clitest.ReadFile(t, root, name))
	}
	clitest.WriteFileAll(t, filepath.Join(parent, "primitives/outer/primitive.yml"), "primitive: outer\nsummary: Outer.\ncode: [go.mod]\n")
	clitest.WriteTestFile(t, filepath.Join(parent, settings.FileName), "primitives:\n  strict: false\n")
	clitest.WriteTestFile(t, filepath.Join(root, "AGENTS.md"), "1. See `app/unknown`.\n")
	runProjectCommand(t, parent, true, "git", "add", "-A")
	for _, name := range []string{"go.mod", "primitives"} {
		t.Run(name, func(t *testing.T) {
			src := filepath.Join(root, name)
			if err := os.Rename(src, src+".pending"); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.Rename(src+".pending", src); err != nil {
					t.Fatal(err)
				}
			}()
			if out := runProjectCommand(t, root, false, "gofastr", "primitives", "check", "--staged", "--json"); !strings.Contains(out, "app/unknown") {
				t.Errorf("staged check did not use the child registry: %s", out)
			}
		})
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCheckerIgnoresUnstagedVendor(t *testing.T) {
	root := newToolProject(t)
	runProjectCommand(t, root, true, "git", "add", "-A")
	clitest.WriteFileAll(t, filepath.Join(root, "vendor/modules.txt"), "unrelated refresh\n")
	runProjectCommand(t, root, true, "gofastr", "primitives", "check", "--staged")
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCheckerWithVendorAssets(t *testing.T) {
	root := newToolProject(t)
	clitest.WriteFileAll(t, filepath.Join(root, "vendor/assets/logo.svg"), "<svg/>")
	runProjectCommand(t, root, true, "git", "add", "-A")
	runProjectCommand(t, root, true, "git", "add", "-f", "vendor")
	t.Setenv("GOFLAGS", "-mod=readonly")
	runProjectCommand(t, root, true, "gofastr", "primitives", "check")
	runProjectCommand(t, root, true, "gofastr", "primitives", "check", "--staged")
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCheckerUsesStagedVendorOffline(t *testing.T) {
	root := newToolProject(t)
	runProjectCommand(t, root, true, "go", "mod", "vendor")
	runProjectCommand(t, root, true, "git", "add", "-A")
	runProjectCommand(t, root, true, "git", "add", "-f", "vendor")
	const checker = "vendor/" + primitives.ToolPath + "/main.go"
	original := clitest.ReadFile(t, root, checker)
	file := filepath.Join(root, checker)
	clitest.WriteTestFile(t, file, "not a Go package\n")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOFLAGS", "-mod=vendor")
	runProjectCommand(t, root, true, "gofastr", "primitives", "check", "--staged")
	runProjectCommand(t, root, true, "git", "add", "-f", checker)
	clitest.WriteTestFile(t, file, original)
	out := runProjectCommand(t, root, false, "gofastr", "primitives", "check", "--staged")
	if !strings.Contains(out, "main.go") {
		t.Fatalf("working vendor hid a broken staged tool: %s", out)
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCheckerUsesStagedModule(t *testing.T) {
	root := newToolProject(t)
	run := func(args ...string) string { return runProjectCommand(t, root, true, args...) }
	for _, extra := range []string{"--bad", "--staged", "--base"} {
		out := runProjectCommand(t, root, false, "gofastr", "primitives", "check", "--staged", extra)
		if !strings.Contains(out, "Usage: gofastr primitives check") {
			t.Errorf("staged module lookup preceded flag validation: %s", out)
		}
	}
	out := runProjectCommand(t, root, false, "gofastr", "primitives", "check", "--staged")
	if !strings.Contains(out, "staged go.mod") {
		t.Errorf("missing instruction to stage go.mod: %s", out)
	}
	run("git", "add", "-A")
	run("go", "mod", "edit", "-droptool="+primitives.ToolPath)
	run("gofastr", "primitives", "check", "--staged")
	without := clitest.ReadFile(t, root, "go.mod")
	if strings.Contains(without, "tool "+primitives.ToolPath) {
		t.Fatal("the checker rewrote the working module")
	}
	run("git", "add", "go.mod")
	run("go", "mod", "edit", "-tool="+primitives.ToolPath)
	out = runProjectCommand(t, root, false, "gofastr", "primitives", "check", "--staged")
	if !strings.Contains(out, "go get -tool") {
		t.Errorf("expected instructions for the missing staged checker: %s", out)
	}
	run("gofastr", "primitives", "check")
}

func agentCommand(t *testing.T, root string) func(string, int, ...string) string {
	t.Helper()
	return func(event string, code int, args ...string) string {
		t.Helper()
		cmd := exec.Command("gofastr", append([]string{"primitives"}, args...)...)
		cmd.Dir = root
		cmd.Stdin = strings.NewReader(event)
		var diagnostic strings.Builder
		cmd.Stderr = &diagnostic
		out, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%v: %v, want exit %d\n%s\n%s", args, err, code, diagnostic.String(), out)
		}
		if len(out) > 0 && !json.Valid(out) {
			t.Fatalf("%v: invalid agent response %q", args, out)
		}
		return string(out)
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectAgentResponses(t *testing.T) {
	root := newToolProject(t)
	run := agentCommand(t, root)
	if out := run(`{"session_id":"clean"}`, 0, "hook"); out != "" {
		t.Errorf("unexpected PostToolUse response: %s", out)
	}
	main := clitest.ReadFile(t, root, "main.go")
	clitest.WriteTestFile(t, filepath.Join(root, "main.go"), main+strings.Repeat("// work log\n", 100))
	if out := run("", 1, "check", "--json"); !strings.Contains(out, `"problems"`) || !strings.Contains(out, "Go comments") {
		t.Errorf("missing check report: %s", out)
	}
	if out := run("", 2, "check", "--staged", "--json", "--bad"); !strings.Contains(out, "Usage: gofastr primitives check") {
		t.Errorf("missing CLI usage: %s", out)
	}
	if out := run(`{"session_id":"first"}`, 0, "stop"); !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "Go comments") {
		t.Errorf("missing Stop decision: %s", out)
	}
	if out := run(`{"stop_hook_active":true}`, 0, "stop"); out != "" {
		t.Errorf("already blocked session must be able to stop: %s", out)
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectAgentWithBrokenPluginRegistry(t *testing.T) {
	root := newToolProject(t)
	t.Setenv("GOFASTR_PLUGIN_CONFIG", t.TempDir())
	run := agentCommand(t, root)
	if out := run(`{"session_id":"broken"}`, 0, "stop"); !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "plugin") {
		t.Errorf("no agent repair instruction: %s", out)
	}
	if out := run(`{"stop_hook_active":true}`, 0, "stop"); out != "" {
		t.Errorf("blocked a repeat stop: %s", out)
	}
	if out := run(`{"conversationId":"active","continuationActive":true}`, 0, "stop"); strings.TrimSpace(out) != "{}" {
		t.Errorf("invalid active continuation: %s", out)
	}
	if out := run(`{"session_id":"broken"}`, 0, "hook"); out != "" {
		t.Errorf("PostToolUse must be silent: %s", out)
	}
	runProjectCommand(t, root, false, "gofastr", "primitives", "list")
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectAgentWithoutChecker(t *testing.T) {
	root := newToolProject(t)
	run := agentCommand(t, root)
	clitest.WriteTestFile(t, filepath.Join(root, "go.mod"), "invalid module\n")
	if out := run(`{"session_id":"broken"}`, 0, "stop"); !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "go.mod") {
		t.Errorf("missing Stop diagnostic for a broken module: %s", out)
	}
	if out := run(`{"stop_hook_active":true}`, 0, "stop"); out != "" {
		t.Errorf("repeat Stop blocked on a broken module: %s", out)
	}
	if out := run(`{"session_id":"broken"}`, 0, "hook"); out != "" {
		t.Errorf("failed PostToolUse should be quiet: %s", out)
	}
	if err := os.Rename(filepath.Join(root, "primitives"), filepath.Join(root, "pending")); err != nil {
		t.Fatal(err)
	}
	if out := run(`{"conversationId":"missing"}`, 0, "stop"); !strings.Contains(out, `"decision":"continue"`) || !strings.Contains(out, "primitives/") {
		t.Errorf("missing Antigravity decision for an unavailable registry: %s", out)
	}
	for _, command := range []string{"hook", "stop"} {
		if out := run(`{"conversationId":"missing","continuationActive":true}`, 0, command); strings.TrimSpace(out) != "{}" {
			t.Errorf("expected empty Antigravity %s response: %s", command, out)
		}
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ internal/importcheck/ /go.mod /go.sum
func TestProjectImportGuards(t *testing.T) {
	root := newToolProject(t)
	run := func(args ...string) string { return runProjectCommand(t, root, true, args...) }
	write := func(name, content string) {
		t.Helper()
		clitest.WriteFileAll(t, filepath.Join(root, name), content)
	}
	const manifest = "primitives/app/primitive.yml"
	write(manifest, clitest.ReadFile(t, root, manifest)+`imports:
  - deny: storage
    from: [model]
    why: Keep the model independent of storage.
    instead: Pass a value.
`)
	write("model/model.go", "package model\n")
	write("model/gen.go", "//go:build tools\n\npackage main\n")
	write("storage/store.go", "package storage\n")
	if out := runProjectCommand(t, root, false, "gofastr", "primitives", "check"); !strings.Contains(out, "gofastr primitives gen") {
		t.Errorf("missing generation hint: %s", out)
	}
	run("gofastr", "primitives", "gen")
	run("gofastr", "primitives", "gen", "--check")
	run("go", "test", "-count=1", "./model")
	write("model/model.go", "package model\nimport _ \"local/app/storage\"\n")
	if out := runProjectCommand(t, root, false, "go", "test", "-count=1", "./model"); !strings.Contains(out, "Keep the model independent of storage.") {
		t.Fatalf("expected the ban to fail the generated test: %s", out)
	}
	write("model/model.go", "package model\n")
	run("go", "test", "-count=1", "./model")
}

func TestInitKeepsProjectRulesAndHooks(t *testing.T) {
	root := inPlaceDir(t, "keep-rules")
	runProjectCommand(t, root, true, "git", "init", "-q")
	const custom = "version: 1\nprimitives:\n  strict: false\nisolation:\n  enabled: false\n"
	clitest.WriteTestFile(t, filepath.Join(root, settings.FileName), custom)
	paths := []string{"primitives/app/primitive.yml", ".codex/hooks.json", ".claude/settings.json", ".mcp.json", ".git/hooks/pre-commit"}
	for _, name := range paths {
		clitest.WriteFileAll(t, filepath.Join(root, name), "mine\n")
	}
	for _, args := range [][]string{{".", "--force"}, {".", "--reinit", "--force"}} {
		if code := runInitCode(t, args...); code != -1 {
			t.Fatalf("%v exited %d", args, code)
		}
		for _, name := range paths {
			if got := clitest.ReadFile(t, root, name); got != "mine\n" {
				t.Errorf("%v overwrote %s: %s", args, name, got)
			}
		}
		if got := clitest.ReadFile(t, root, settings.FileName); got != custom {
			t.Errorf("%v overwrote the project settings: %s", args, got)
		}
		filepermtest.AssertOwnerOnly(t, filepath.Join(root, settings.FileName), 0o600)
		if clitest.FileExists(root, "primitives/northstars/architecture.yml") {
			t.Errorf("%v mixed stock rules into an existing registry", args)
		}
	}
}

func TestInitPreservesExistingMainTest(t *testing.T) {
	root := inPlaceDir(t, "keep-tests")
	const mine = "package main\n\nimport \"testing\"\n\nfunc TestExisting(t *testing.T) {}\n"
	clitest.WriteTestFile(t, filepath.Join(root, "main_test.go"), mine)
	if code := runInitCode(t, ".", "--force"); code != -1 {
		t.Fatalf("init exited %d", code)
	}
	if clitest.ReadFile(t, root, "main_test.go") != mine {
		t.Fatal("init replaced the existing test")
	}
	checkProjectOwnership(t, root)
}

func TestInitRejectsIncompatibleStarterTests(t *testing.T) {
	root := inPlaceDir(t, "keep-starter")
	if code := runInitCode(t, ".", "--template=barebones"); code != -1 {
		t.Fatalf("first init exited %d", code)
	}
	main := clitest.ReadFile(t, root, "main.go")
	test := clitest.ReadFile(t, root, "main_test.go")
	if code := runInitCode(t, ".", "--template=ui", "--force"); code != 1 {
		t.Errorf("incompatible template exited %d", code)
	}
	if clitest.ReadFile(t, root, "main.go") != main || clitest.ReadFile(t, root, "main_test.go") != test || clitest.FileExists(root, ".claude/settings.json") {
		t.Fatal("changed the starter before detecting its incompatible tests")
	}
	if code := runInitCode(t, ".", "--template=barebones", "--force"); code != -1 {
		t.Errorf("same-template init exited %d", code)
	}
}

func TestInitProtectsCustomizedStarterTests(t *testing.T) {
	root := inPlaceDir(t, "customized-starter")
	if code := runInitCode(t, ".", "--template=barebones"); code != -1 {
		t.Fatalf("first init exited %d", code)
	}
	main := clitest.ReadFile(t, root, "main.go")
	file := filepath.Join(root, "main_test.go")
	original := clitest.ReadFile(t, root, "main_test.go") + "\nfunc TestLocal(t *testing.T) {}\n"
	clitest.WriteTestFile(t, file, original)
	if code := runInitCode(t, ".", "--template=ui", "--force"); code != 1 {
		t.Fatalf("overwrote a starter with incompatible tests, exit %d", code)
	}
	if clitest.ReadFile(t, root, "main.go") != main || clitest.ReadFile(t, root, "main_test.go") != original {
		t.Fatal("incompatible template changed the project")
	}
	edited := strings.Replace(original, "URL for a bare port", "local assertion", 1)
	clitest.WriteTestFile(t, file, edited)
	if code := runInitCode(t, ".", "--template=ui", "--force"); code != 1 {
		t.Fatalf("overwrote helpers used by an edited starter test, exit %d", code)
	}
	if clitest.ReadFile(t, root, "main.go") != main || clitest.ReadFile(t, root, "main_test.go") != edited {
		t.Fatal("template switch changed the project before checking test dependencies")
	}
	portTest, _, ok := strings.Cut(original, "func TestServerURL")
	if !ok {
		t.Fatal("missing barebones server test")
	}
	adapted := portTest + "func TestServerURL(t *testing.T) { t.Setenv(\"PORT\", \"9010\") }\nfunc TestLocal(t *testing.T) {}\n"
	clitest.WriteTestFile(t, file, adapted)
	if code := runInitCode(t, ".", "--template=ui", "--force"); code != -1 || clitest.ReadFile(t, root, "main_test.go") != adapted {
		t.Fatalf("template switch should keep independently adapted tests, exit %d", code)
	}
	loadStarterRegistry(t, root)
}

func TestInitAvoidsDuplicateStarterTests(t *testing.T) {
	root := inPlaceDir(t, "own-tests")
	const test = "package main\nimport \"testing\"\nfunc TestPortOverride(t *testing.T) {}\n"
	clitest.WriteTestFile(t, filepath.Join(root, "config_test.go"), test)
	if code := runInitCode(t, ".", "--template=barebones"); code != -1 {
		t.Fatalf("init exited %d", code)
	}
	if clitest.ReadFile(t, root, "config_test.go") != test || clitest.FileExists(root, "main_test.go") || strings.Contains(clitest.ReadFile(t, root, "primitives/app/primitive.yml"), "TestPortOverride") {
		t.Error("init duplicated or claimed the project's existing test")
	}
}

func TestReinitLeavesOlderProjectsAlone(t *testing.T) {
	root := inPlaceDir(t, "legacy")
	const module = "module example.test/legacy\n\ngo 1.27\n"
	clitest.WriteTestFile(t, filepath.Join(root, "go.mod"), module)
	runProjectCommand(t, root, true, "git", "init", "-q")
	if code := runInitCode(t, ".", "--reinit"); code != -1 {
		t.Fatalf("reinit exited %d", code)
	}
	if got := clitest.ReadFile(t, root, "go.mod"); got != module {
		t.Errorf("reinit changed go.mod: %s", got)
	}
	for _, name := range []string{"primitives", ".git/hooks/pre-commit", ".claude/settings.json", ".mcp.json", ".codex/hooks.json"} {
		if clitest.FileExists(root, name) {
			t.Errorf("reinit created %s", name)
		}
	}
}

func TestInitPreflightsProjectRulesAndHooks(t *testing.T) {
	for _, name := range []string{"primitives", ".codex"} {
		t.Run(name, func(t *testing.T) { initRefusesLinkedOut(t, name) })
	}
	for _, name := range []string{"primitives/app", "primitives/northstars", settings.FileName, ".codex/hooks.json", ".claude/settings.json", ".mcp.json", "main_test.go"} {
		t.Run(name, func(t *testing.T) {
			root := inPlaceDir(t, "linked")
			checkLinkedDefault(t, root, name)
		})
	}
}

func checkLinkedDefault(t *testing.T, root, name string) {
	t.Helper()
	out := t.TempDir()
	initDotSymlink(t, out, name)
	if code := runInitCode(t, ".", "--force"); code != 1 {
		t.Errorf("init with %s linked out exited %d", name, code)
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) > 0 {
		t.Errorf("wrote through %s: %v, %v", name, entries, err)
	}
	for _, path := range []string{"main.go", "primitives/northstars/architecture.yml", ".codex/hooks.json"} {
		if path != name && clitest.FileExists(root, path) {
			t.Errorf("created %s before checking %s", path, name)
		}
	}
}

func TestInitSeedsUnclaimedPrimitivesDirectory(t *testing.T) {
	root := inPlaceDir(t, "empty-registry")
	if err := os.Mkdir("primitives", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("primitives/.gitkeep", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := runInitCode(t, "."); code != -1 {
		t.Fatalf("init exited %d", code)
	}
	for _, name := range []string{"primitives/app/primitive.yml", "primitives/northstars/architecture.yml", "primitives/.gitkeep"} {
		if !clitest.FileExists(root, name) {
			t.Errorf("missing %s", name)
		}
	}
}

func TestInitChecksRetainedTestHelpers(t *testing.T) {
	root := inPlaceDir(t, "test-helper")
	if code := runInitCode(t, ".", "--template=barebones"); code != -1 {
		t.Fatalf("first init exited %d", code)
	}
	main := clitest.ReadFile(t, root, "main.go")
	tests := clitest.ReadFile(t, root, "main_test.go")
	indirect := strings.Replace(tests, "func TestServerURL(t *testing.T) {", "func TestServerURL(t *testing.T) { checkServerURL(t) }\nfunc checkServerURL(t *testing.T) {", 1)
	clitest.WriteTestFile(t, filepath.Join(root, "main_test.go"), indirect)
	if code := runInitCode(t, ".", "--template=ui", "--force"); code != 1 {
		t.Fatalf("replaced helpers referenced indirectly by starter tests, exit %d", code)
	}
	if clitest.ReadFile(t, root, "main.go") != main || clitest.ReadFile(t, root, "main_test.go") != indirect {
		t.Fatal("changed starter files before detecting an incompatible test helper")
	}
}

func TestInitKeepsIndependentlyDeclaredHelpers(t *testing.T) {
	root := inPlaceDir(t, "own-helper")
	clitest.WriteTestFile(t, filepath.Join(root, "config.go"), "package main\nfunc databaseURL() string { return \"local\" }\n")
	const test = "package main\nimport \"testing\"\nfunc TestDatabaseURL(t *testing.T) { _ = databaseURL() }\n"
	clitest.WriteTestFile(t, filepath.Join(root, "config_test.go"), test)
	if code := runInitCode(t, ".", "--template=ui"); code != -1 {
		t.Fatalf("rejected a test that uses its own databaseURL, exit %d", code)
	}
	if clitest.ReadFile(t, root, "config_test.go") != test {
		t.Fatal("changed project test")
	}
}
