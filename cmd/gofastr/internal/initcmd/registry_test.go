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
	noErr(t, json.Unmarshal([]byte(clitest.ReadFile(t, root, ".mcp.json")), &config))
	if s := config.MCPServers["gofastr-dev"]; s.Command != "gofastr" || !slices.Equal(s.Args, []string{"dev", "mcp"}) {
		t.Errorf(".mcp.json gofastr-dev = %+v, want gofastr dev mcp", s)
	}
}

func checkStarterTests(t *testing.T, root string, tmpl initTemplate) {
	t.Helper()
	tests := []string{"TestPortOverride"}
	switch tmpl {
	case templateFullstack:
		tests = append(tests, "TestDatabaseURL", "TestLoginReturnPath", "TestPostsRequireSignIn")
	case templateBarebones:
		tests = append(tests, "TestServerURL", "TestStarterRoutes")
	}
	code, rules := clitest.ReadFile(t, root, "main_test.go"), clitest.ReadFile(t, root, "primitives/app/primitive.yml")
	for _, name := range tests {
		if !strings.Contains(code, "func "+name+"(") || !strings.Contains(rules, "test: .."+name) {
			t.Errorf("starter must provide and register %s", name)
		}
	}
}

func loadStarterRegistry(t *testing.T, root string) *primitives.Registry {
	t.Helper()
	reg, findings, err := primitives.Load(root)
	noErr(t, err)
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
	for _, name := range []string{
		"main.go", "main_test.go", "screens.go", "layout.go", "screens_auth.go", "entities/entities.go", "AGENTS.md",
		"gofastr.settings.yml", "static/.gitkeep", "migrations/.gitkeep", "primitives/app/primitive.yml",
	} {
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
	if clitest.FileExists(root, settings.FileName) {
		assertContainsAll(t, settings.FileName, clitest.ReadFile(t, root, settings.FileName), "primitives:\n  strict: true\n")
	}
	assertContainsAll(t, "architecture.yml", clitest.ReadFile(t, root, "primitives/northstars/architecture.yml"), "max_agents_lines:")
	assertContainsAll(t, "go.mod", clitest.ReadFile(t, root, "go.mod"), "tool "+project.GofastrModule+"/cmd/primitives")
	guide := clitest.ReadFile(t, root, "AGENTS.md")
	if len(guide) > 6*1024 {
		t.Errorf("expected a compact guide, got %d bytes", len(guide))
	}
	assertContainsAll(t, "AGENTS.md", guide,
		"app/rules-have-one-home", "gofastr primitives about", "gofastr primitives for", "gofastr primitives check",
		"primitives/", "Markdown", "comments", "strict by default", "under `primitives` in `gofastr.settings.yml`",
	)
	assertLacksAll(t, "AGENTS.md", guide, "go run ./cmd/primitives", "go tool primitives")
}

func checkAgentHooks(t *testing.T, root, name string) {
	t.Helper()
	var config struct {
		Hooks map[string][]struct {
			Hooks []struct{ Type, Command string }
		}
	}
	noErr(t, json.Unmarshal([]byte(clitest.ReadFile(t, root, name)), &config))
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
	waiveLocalGoModReplace(t, root)
	return root
}

func waiveLocalGoModReplace(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, "go.mod")
	data := clitest.ReadFile(t, root, "go.mod")
	lines := strings.Split(data, "\n")
	for i, ln := range lines {
		if strings.Contains(ln, "replace github.com/DonaldMurillo/gofastr =>") {
			lines[i] = ln + " // gofastr:allow(GOFASTR2206) test fixture local checkout replace"
		}
	}
	clitest.WriteTestFile(t, path, strings.Join(lines, "\n"))
}

func gitCommitProject(t *testing.T, dir string, success bool, msg string) string {
	t.Helper()
	return runProjectCommand(t, dir, success, "git", "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-qm", msg)
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCheckerFromJunction(t *testing.T) {
	root := newToolProject(t)
	runProjectCommand(t, root, true, "git", "add", "-A")
	link := filepath.Join(t.TempDir(), "rules")
	clitest.LinkProjectDir(t, link, filepath.Join(root, "primitives", "app"))
	for _, path := range []string{"primitive.yml", filepath.Join(link, "primitive.yml")} {
		assertContainsAll(t, path, runProjectCommand(t, link, true, "gofastr", "primitives", "for", path), "app:", "primitives/app/primitive.yml")
	}
	runProjectCommand(t, link, true, "gofastr", "primitives", "check", "--staged", "--json")
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectLookupBeforeTidy(t *testing.T) {
	root := scaffoldApp(t, "myapp", "--template=minimal")
	clitest.UseLocalGoFastr(t, root)
	before := clitest.ReadFile(t, root, "go.mod")
	bin := clitest.BuildGofastrBinary(t)
	for _, workspace := range []bool{false, true} {
		if workspace {
			t.Setenv("GOWORK", "auto")
			runProjectCommand(t, root, true, "go", "work", "init", ".")
		}
		assertContainsAll(t, "lookup", runProjectCommand(t, root, true, bin, "primitives", "for", "main.go"), "architecture", "gofastr primitives show")
	}
	runProjectCommand(t, root, true, "git", "add", "-A")
	runProjectCommand(t, root, true, bin, "primitives", "check", "--staged")
	if clitest.ReadFile(t, root, "go.mod") != before || clitest.FileExists(root, "go.sum") || clitest.FileExists(root, "go.work.sum") {
		t.Error("looking up rules changed the app's dependencies")
	}
	clitest.WriteTestFile(t, filepath.Join(root, "go.sum"), "pending\n")
	runProjectCommand(t, root, true, "git", "add", "-N", "go.sum")
	runProjectCommand(t, root, true, bin, "primitives", "check", "--staged")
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
	_, helper, found := strings.Cut(clitest.ReadFile(t, root, "main.go"), "func getEnv(")
	if !found {
		t.Fatal("missing port helper")
	}
	clitest.WriteTestFile(t, filepath.Join(root, "main.go"), "package main\nimport \"os\"\nfunc getEnv("+helper)
	writePortOnlyStarter(t, root)
	clitest.WriteTestFile(t, filepath.Join(root, "gofastr.settings.yml"), "version: 1\n")
	clitest.WriteFileAll(t, filepath.Join(root, "static/index.html"), "<title>Home</title>")
	runProjectCommand(t, root, true, "go", "mod", "edit", "-droprequire="+project.GofastrModule)
	before := clitest.ReadFile(t, root, "go.mod")
	runProjectCommand(t, root, true, "git", "add", "-A")
	bin := clitest.BuildGofastrBinary(t)
	runProjectCommand(t, root, true, bin, "primitives", "for", "main.go")
	runProjectCommand(t, root, true, bin, "primitives", "check", "--staged")
	assertContainsAll(t, "prove", runProjectCommand(t, root, true, bin, "primitives", "prove"), "1 proven")
	if before != clitest.ReadFile(t, root, "go.mod") || clitest.FileExists(root, "go.sum") {
		t.Error("looking up a locally replaced checker modified the project")
	}
}

// The UI starter's port test and its registry need only the standard library.
func writePortOnlyStarter(t *testing.T, root string) {
	t.Helper()
	for _, name := range []string{"main_test.go", "primitives/app/primitive.yml"} {
		file, err := renderStarter(name, templateUI, true)
		if err != nil {
			t.Fatal(err)
		}
		clitest.WriteTestFile(t, filepath.Join(root, name), file.body)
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
		initDotSymlink(t, root, filepath.Join(parent, "alias"))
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
	for k, v := range map[string]string{"GOOS": "js", "GOARCH": "wasm", "CGO_ENABLED": "1", "CC": "not-a-host-c-compiler", "GOAMD64": "invalid-cross-target"} {
		t.Setenv(k, v)
	}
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
	assertContainsAll(t, "missing tool", runProjectCommand(t, root, false, "gofastr", "primitives", "list"), "go get -tool")
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectLookupFromNestedModule(t *testing.T) {
	root := newToolProject(t)
	dir := filepath.Join(root, "tui")
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.org/tui\n\ngo 1.27\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "cmd/main.go"), "package main\n")
	clitest.WriteFileAll(t, filepath.Join(root, "primitives/client/primitive.yml"), "primitive: client\nsummary: Client.\ncode: [tui/]\n")
	out := runProjectCommand(t, filepath.Join(dir, "cmd"), true, "gofastr", "primitives", "for", "main.go", "../../main.go")
	assertContainsAll(t, "nested lookup", out, "tui/cmd/main.go", "gofastr primitives show client", "gofastr primitives show app")
	if clitest.FileExists(dir, "go.sum") {
		t.Error("parent checker modified the nested module")
	}
	clitest.WriteFileAll(t, filepath.Join(dir, "primitives/tui/primitive.yml"), "primitive: tui\nsummary: Nested.\ncode: [cmd/]\n")
	assertContainsAll(t, "separate registry", runProjectCommand(t, dir, false, "gofastr", "primitives", "list"), "go get -tool")
}

func TestInitCitesProjectInvariant(t *testing.T) {
	root := inPlaceDir(t, "own-rules")
	clitest.WriteFileAll(t, filepath.Join(root, "primitives/guide/primitive.yml"), "primitive: guide\nsummary: Shared guide.\ncode: [AGENTS.md]\ninvariants:\n  - id: short\n    rule: Keep the guide short.\n    judge: Is the guide too long?\n")
	if code := runInitCode(t, "."); code != -1 {
		t.Fatalf("init exited %d", code)
	}
	guide := clitest.ReadFile(t, root, "AGENTS.md")
	assertContainsAll(t, "AGENTS.md", guide, "guide/short")
	assertLacksAll(t, "AGENTS.md", guide, "app/rules-have-one-home")
	if clitest.FileExists(root, "primitives/config.yml") {
		t.Error("init added a second settings file")
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ cmd/mutate/ internal/primitives/ /primitives/registry.go /go.mod /go.sum
func TestPrimitivesInPlainModule(t *testing.T) {
	root := t.TempDir()
	bin := clitest.BuildGofastrBinary(t)
	write := func(path, content string) { clitest.WriteFileAll(t, filepath.Join(root, path), content) }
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
	write("primitives/limits/primitive.yml", "primitive: limits\nsummary: Enforce limits.\ncode: [\"*.go\"]\ninvariants:\n  - id: upper-bound\n    rule: Never return more than three.\n    enforced_by:\n      - test: ..TestLimit\n")
	write("primitives/northstars/design.yml", "northstar: design\nsummary: Respect bounds.\nwhen: [editing limits]\ncovers: [limits]\ndecisions:\n  - id: cap\n    date: 2026-12-20\n    status: accepted\n    decision: Cap the result.\n    rejected:\n      - option: Return an error.\n        why: Callers can accept smaller results.\n")
	run("go", "mod", "tidy")
	run("go", "test", "-count=1", ".")
	run(bin, "primitives", "lint")
	for _, vendored := range []bool{false, true} {
		if vendored {
			run("go", "mod", "vendor")
		}
		assertContainsAll(t, "prove", run(bin, "primitives", "prove"), "1 file(s) with changed guards", "1 proven")
		if clitest.ReadFile(t, root, "limit.go") != source {
			t.Error("prove did not restore limit.go")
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
	noErr(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waitForMutation(t, root, source, done, &output)
	assertContainsAll(t, "prove output", output.String(), "main.go:")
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
			if current, err := os.ReadFile(filepath.Join(root, "main.go")); err == nil && len(current) > 0 && string(current) != source {
				return
			}
		}
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCommitHookChecksIndex(t *testing.T) {
	root := newToolProject(t)
	run := func(args ...string) string { return runProjectCommand(t, root, true, args...) }
	for _, args := range [][]string{{"about", "application"}, {"for", "main.go"}, {"check"}} {
		assertContainsAll(t, strings.Join(args, " "), run(append([]string{"gofastr", "primitives"}, args...)...), "architecture")
	}
	assertContainsAll(t, "prove --plan", run("gofastr", "primitives", "prove", "--plan"), "TestServerURL")
	run("git", "add", "-A")
	gitCommitProject(t, root, true, "project checks")
	main, path := clitest.ReadFile(t, root, "main.go"), filepath.Join(root, "main.go")
	clitest.WriteTestFile(t, path, main+strings.Repeat("// work log\n", 100))
	run("git", "add", "main.go")
	clitest.WriteTestFile(t, path, main)
	assertContainsAll(t, "comment finding", gitCommitProject(t, root, false, "project checks"), "Go comments")
	run("git", "add", "main.go")
	for i := range 6 {
		writeFileMode(t, filepath.Join(root, strings.Repeat("a", i+1)+".md"), "notes\n", 0o600)
	}
	run("git", "add", "a.md")
	gitCommitProject(t, root, true, "project checks")
	run("git", "add", "-A")
	assertContainsAll(t, "markdown finding", gitCommitProject(t, root, false, "project checks"), "Markdown files")
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectNestedCommitHook(t *testing.T) {
	root := newToolProject(t)
	repo := filepath.Dir(root)
	noErr(t, os.RemoveAll(filepath.Join(root, ".git")))
	runProjectCommand(t, repo, true, "git", "init", "-q")
	dir := filepath.Join(repo, "my app")
	noErr(t, os.Rename(root, dir))
	command := primitives.HookCommand(dir)
	assertContainsAll(t, "install-hooks", runProjectCommand(t, dir, false, "gofastr", "primitives", "install-hooks"), command)
	writeFileMode(t, filepath.Join(repo, ".git", "hooks", "pre-commit"), "#!/bin/sh\n"+command+"\n", 0o700)
	runProjectCommand(t, repo, true, "git", "add", "-A")
	gitCommitProject(t, repo, true, "nested project")
	clitest.WriteTestFile(t, filepath.Join(dir, "AGENTS.md"), "1. See `app/unknown`.\n")
	runProjectCommand(t, repo, true, "git", "add", "-A")
	assertContainsAll(t, "nested hook", gitCommitProject(t, repo, false, "nested project"), "app/unknown")
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCheckerUsesStagedRoot(t *testing.T) {
	root := newToolProject(t)
	parent := filepath.Dir(root)
	noErr(t, os.Rename(filepath.Join(root, ".git"), filepath.Join(parent, ".git")))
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
			noErr(t, os.Rename(src, src+".pending"))
			defer func() { noErr(t, os.Rename(src+".pending", src)) }()
			assertContainsAll(t, name, runProjectCommand(t, root, false, "gofastr", "primitives", "check", "--staged", "--json"), "app/unknown")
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
	original, file := clitest.ReadFile(t, root, checker), filepath.Join(root, checker)
	clitest.WriteTestFile(t, file, "not a Go package\n")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOFLAGS", "-mod=vendor")
	runProjectCommand(t, root, true, "gofastr", "primitives", "check", "--staged")
	runProjectCommand(t, root, true, "git", "add", "-f", checker)
	clitest.WriteTestFile(t, file, original)
	assertContainsAll(t, "broken staged tool", runProjectCommand(t, root, false, "gofastr", "primitives", "check", "--staged"), "main.go")
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectCheckerUsesStagedModule(t *testing.T) {
	root := newToolProject(t)
	run := func(args ...string) string { return runProjectCommand(t, root, true, args...) }
	for _, extra := range []string{"--bad", "--staged", "--base"} {
		assertContainsAll(t, extra, runProjectCommand(t, root, false, "gofastr", "primitives", "check", "--staged", extra), "Usage: gofastr primitives check")
	}
	assertContainsAll(t, "staged go.mod", runProjectCommand(t, root, false, "gofastr", "primitives", "check", "--staged"), "staged go.mod")
	run("git", "add", "-A")
	run("go", "mod", "edit", "-droptool="+primitives.ToolPath)
	run("gofastr", "primitives", "check", "--staged")
	assertLacksAll(t, "working go.mod", clitest.ReadFile(t, root, "go.mod"), "tool "+primitives.ToolPath)
	run("git", "add", "go.mod")
	run("go", "mod", "edit", "-tool="+primitives.ToolPath)
	assertContainsAll(t, "missing staged checker", runProjectCommand(t, root, false, "gofastr", "primitives", "check", "--staged"), "go get -tool")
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
	clitest.WriteTestFile(t, filepath.Join(root, "main.go"), clitest.ReadFile(t, root, "main.go")+strings.Repeat("// work log\n", 100))
	assertContainsAll(t, "check --json", run("", 1, "check", "--json"), `"problems"`, "Go comments")
	assertContainsAll(t, "check usage", run("", 2, "check", "--staged", "--json", "--bad"), "Usage: gofastr primitives check")
	assertContainsAll(t, "stop", run(`{"session_id":"first"}`, 0, "stop"), `"decision":"block"`, "Go comments")
	if out := run(`{"stop_hook_active":true}`, 0, "stop"); out != "" {
		t.Errorf("already blocked session must be able to stop: %s", out)
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestProjectAgentWithBrokenPluginRegistry(t *testing.T) {
	root := newToolProject(t)
	t.Setenv("GOFASTR_PLUGIN_CONFIG", t.TempDir())
	run := agentCommand(t, root)
	assertContainsAll(t, "stop", run(`{"session_id":"broken"}`, 0, "stop"), `"decision":"block"`, "plugin")
	if out := run(`{"stop_hook_active":true}`, 0, "stop"); out != "" {
		t.Errorf("blocked repeat stop: %s", out)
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
	assertContainsAll(t, "stop broken mod", run(`{"session_id":"broken"}`, 0, "stop"), `"decision":"block"`, "go.mod")
	if out := run(`{"stop_hook_active":true}`, 0, "stop"); out != "" {
		t.Errorf("repeat Stop blocked on broken module: %s", out)
	}
	if out := run(`{"session_id":"broken"}`, 0, "hook"); out != "" {
		t.Errorf("failed PostToolUse should be quiet: %s", out)
	}
	noErr(t, os.Rename(filepath.Join(root, "primitives"), filepath.Join(root, "pending")))
	assertContainsAll(t, "missing registry", run(`{"conversationId":"missing"}`, 0, "stop"), `"decision":"continue"`, "primitives/")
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
	write := func(name, content string) { clitest.WriteFileAll(t, filepath.Join(root, name), content) }
	const manifest = "primitives/app/primitive.yml"
	write(manifest, clitest.ReadFile(t, root, manifest)+"imports:\n  - deny: storage\n    from: [model]\n    why: Keep the model independent of storage.\n    instead: Pass a value.\n")
	write("model/model.go", "package model\n")
	write("model/gen.go", "//go:build tools\n\npackage main\n")
	write("storage/store.go", "package storage\n")
	assertContainsAll(t, "gen hint", runProjectCommand(t, root, false, "gofastr", "primitives", "check"), "gofastr primitives gen")
	run("gofastr", "primitives", "gen")
	run("gofastr", "primitives", "gen", "--check")
	run("go", "test", "-count=1", "./model")
	write("model/model.go", "package model\nimport _ \"local/app/storage\"\n")
	assertContainsAll(t, "import ban", runProjectCommand(t, root, false, "go", "test", "-count=1", "./model"), "Keep the model independent of storage.")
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
		if clitest.ReadFile(t, root, settings.FileName) != custom || clitest.FileExists(root, "primitives/northstars/architecture.yml") {
			t.Errorf("%v altered settings or mixed stock rules", args)
		}
		filepermtest.AssertOwnerOnly(t, filepath.Join(root, settings.FileName), 0o600)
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
	main, test := clitest.ReadFile(t, root, "main.go"), clitest.ReadFile(t, root, "main_test.go")
	if code := runInitCode(t, ".", "--template=ui", "--force"); code != 1 {
		t.Errorf("incompatible template exited %d", code)
	}
	if clitest.ReadFile(t, root, "main.go") != main || clitest.ReadFile(t, root, "main_test.go") != test || clitest.FileExists(root, ".claude/settings.json") {
		t.Fatal("changed the starter before detecting incompatible tests")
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
	main, file := clitest.ReadFile(t, root, "main.go"), filepath.Join(root, "main_test.go")
	original := clitest.ReadFile(t, root, "main_test.go") + "\nfunc TestLocal(t *testing.T) {}\n"
	for _, body := range []string{original, strings.Replace(original, "URL for a bare port", "local assertion", 1)} {
		clitest.WriteTestFile(t, file, body)
		if code := runInitCode(t, ".", "--template=ui", "--force"); code != 1 {
			t.Fatalf("overwrote starter with incompatible tests, exit %d", code)
		}
		if clitest.ReadFile(t, root, "main.go") != main || clitest.ReadFile(t, root, "main_test.go") != body {
			t.Fatal("incompatible template changed the project")
		}
	}
	writePortOnlyStarter(t, root)
	adapted := clitest.ReadFile(t, root, "main_test.go") + "func TestServerURL(t *testing.T) { t.Setenv(\"PORT\", \"9010\") }\nfunc TestLocal(t *testing.T) {}\n"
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
	if clitest.ReadFile(t, root, "go.mod") != module {
		t.Error("reinit changed go.mod")
	}
	for _, name := range []string{"primitives", ".git/hooks/pre-commit", ".githooks/pre-commit", ".githooks/pre-push", "scripts/pr-review-findings.sh", ".github/workflows/ci.yml", ".claude/settings.json", ".mcp.json", ".codex/hooks.json"} {
		if clitest.FileExists(root, name) {
			t.Errorf("reinit created %s", name)
		}
	}
}

func TestInitGuardrailsAndOptInCI(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := scaffoldApp(t, "guarded", "--template=fullstack")
	for _, rel := range []string{".githooks/pre-commit", ".githooks/pre-push", "scripts/pr-review-findings.sh"} {
		info, err := os.Stat(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			t.Errorf("%s is not executable: %v", rel, info.Mode())
		}
	}
	if clitest.FileExists(root, ".github/workflows/ci.yml") {
		t.Error("default init must not create .github/workflows/ci.yml (private repo CI is opt-in)")
	}
	if got := strings.TrimSpace(runProjectCommand(t, root, true, "git", "config", "--get", "core.hooksPath")); got != ".githooks" {
		t.Errorf("core.hooksPath = %q, want .githooks", got)
	}
	withCI := scaffoldApp(t, "withci", "--template=minimal", "--ci")
	if !clitest.FileExists(withCI, ".github/workflows/ci.yml") {
		t.Error("init --ci did not create .github/workflows/ci.yml")
	}
	assertContainsAll(t, "ci.yml", clitest.ReadFile(t, withCI, ".github/workflows/ci.yml"), "gofastr verify --strict", "go test -race")
	if code := runInitCode(t, "badguard", "--guardrails"); code != 2 {
		t.Errorf("init --guardrails without --reinit exited %d, want 2", code)
	}
	conflictDir := inPlaceDir(t, "local-hook-conflict")
	runProjectCommand(t, conflictDir, true, "git", "init", "-q")
	clitest.WriteFileAll(t, filepath.Join(conflictDir, ".git/hooks/pre-push"), "#!/bin/sh\necho lfs\n")
	out, code := capExitStdout(t, func() { RunInit([]string{".", "--template=barebones"}) })
	if code != -1 {
		t.Fatalf("init with existing local pre-push exited %d:\n%s", code, out)
	}
	if !strings.Contains(out, "Tracked Git hooks (.githooks/) were NOT enabled") {
		t.Errorf("expected warning about tracked hooks fallback, got:\n%s", out)
	}
}

func TestReinitGuardrailsAndOptInCI(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := inPlaceDir(t, "legacy-upgrade")
	const module = "module example.test/legacy\n\ngo 1.27\n\nrequire github.com/DonaldMurillo/gofastr v0.50.0\n"
	clitest.WriteTestFile(t, filepath.Join(root, "go.mod"), module)
	runProjectCommand(t, root, true, "git", "init", "-q")
	const customHook = "#!/bin/sh\necho custom\ngofastr primitives check --staged\n"
	clitest.WriteFileAll(t, filepath.Join(root, ".githooks/pre-commit"), customHook)
	noErr(t, os.Chmod(filepath.Join(root, ".githooks/pre-commit"), 0o755))
	if code := runInitCode(t, ".", "--reinit", "--guardrails"); code != -1 {
		t.Fatalf("reinit --guardrails exited %d", code)
	}
	if got := clitest.ReadFile(t, root, ".githooks/pre-commit"); got != customHook {
		t.Errorf("reinit --guardrails overwrote custom pre-commit hook: %q", got)
	}
	for _, rel := range []string{".githooks/pre-push", "scripts/pr-review-findings.sh", ".claude/settings.json", ".codex/hooks.json", settings.FileName} {
		if !clitest.FileExists(root, rel) {
			t.Errorf("reinit --guardrails missing %s", rel)
		}
	}
	if clitest.FileExists(root, ".github/workflows/ci.yml") {
		t.Error("reinit --guardrails must not create .github/workflows/ci.yml without --ci")
	}
	if got := strings.TrimSpace(runProjectCommand(t, root, true, "git", "config", "--get", "core.hooksPath")); got != ".githooks" {
		t.Errorf("core.hooksPath = %q, want .githooks", got)
	}
	if code := runInitCode(t, ".", "--reinit", "--ci"); code != -1 {
		t.Fatalf("reinit --ci exited %d", code)
	}
	if !clitest.FileExists(root, ".github/workflows/ci.yml") {
		t.Error("reinit --ci did not create .github/workflows/ci.yml")
	}
	assertReinitGuardrailsPreservesCustomOnboarding(t, module)
}

func assertReinitGuardrailsPreservesCustomOnboarding(t *testing.T, module string) {
	t.Helper()
	customRoot := inPlaceDir(t, "legacy-custom-agents")
	clitest.WriteTestFile(t, filepath.Join(customRoot, "go.mod"), module)
	const customAgents = "# Custom Repo Instructions\n\nDo not overwrite me.\n"
	const customSkill = "---\nname: gofastr-host\n---\n\n# Hand-written skill\n"
	clitest.WriteTestFile(t, filepath.Join(customRoot, "AGENTS.md"), customAgents)
	clitest.WriteFileAll(t, filepath.Join(customRoot, ".claude/skills/gofastr-host/SKILL.md"), customSkill)
	runProjectCommand(t, customRoot, true, "git", "init", "-q")
	out, code := capExitStdout(t, func() { RunInit([]string{".", "--reinit", "--guardrails"}) })
	if code != -1 {
		t.Fatalf("reinit --guardrails with custom onboarding files exited %d:\n%s", code, out)
	}
	if strings.Contains(out, "All AI onboarding files refreshed") || !strings.Contains(out, "Customized onboarding files were kept untouched") {
		t.Errorf("expected partial refresh message, got:\n%s", out)
	}
	if got := clitest.ReadFile(t, customRoot, "AGENTS.md"); got != customAgents {
		t.Errorf("reinit --guardrails overwrote custom AGENTS.md: %q", got)
	}
	if got := clitest.ReadFile(t, customRoot, ".claude/skills/gofastr-host/SKILL.md"); got != customSkill {
		t.Errorf("reinit --guardrails overwrote custom SKILL.md: %q", got)
	}
	for _, rel := range []string{".githooks/pre-commit", ".githooks/pre-push", "scripts/pr-review-findings.sh", settings.FileName} {
		if !clitest.FileExists(customRoot, rel) {
			t.Errorf("reinit --guardrails with custom onboarding files missing %s", rel)
		}
	}
	if code := runInitCode(t, ".", "--reinit"); code != 1 {
		t.Errorf("plain --reinit with custom onboarding files exited %d, want 1", code)
	}
	// Malformed marker pairs still error even with --guardrails.
	clitest.WriteTestFile(t, filepath.Join(customRoot, "AGENTS.md"), "<!-- gofastr-batteries:end -->\n<!-- gofastr-batteries:start -->\n")
	if code := runInitCode(t, ".", "--reinit", "--guardrails"); code != 1 {
		t.Errorf("reinit --guardrails with reversed markers exited %d, want 1", code)
	}
}

func TestReinitGuardrailsUpgradesLegacyHookAndWarnsOnCustomHook(t *testing.T) {
	// Legacy gofastr pre-commit hook upgrades cleanly to .githooks/.
	legacy := inPlaceDir(t, "legacy-hook-upgrade")
	clitest.WriteFileAll(t, filepath.Join(legacy, "go.mod"), "module example.test/legacy\n\ngo 1.26\n\ntool "+primitives.ToolPath+"\n")
	runProjectCommand(t, legacy, true, "git", "init", "-q")
	noErr(t, primitives.InstallHook(legacy))
	if code := runInitCode(t, ".", "--reinit", "--guardrails"); code != -1 {
		t.Fatalf("reinit --guardrails on legacy hook exited %d", code)
	}
	if got := strings.TrimSpace(runProjectCommand(t, legacy, true, "git", "config", "--get", "core.hooksPath")); got != ".githooks" {
		t.Errorf("core.hooksPath = %q, want .githooks after upgrading legacy hook", got)
	}

	// Custom local hook warns loudly instead of claiming hooks are enabled.
	custom := inPlaceDir(t, "custom-hook-warn")
	clitest.WriteFileAll(t, filepath.Join(custom, "go.mod"), "module example.test/custom\n\ngo 1.26\n")
	runProjectCommand(t, custom, true, "git", "init", "-q")
	clitest.WriteFileAll(t, filepath.Join(custom, ".git/hooks/pre-push"), "#!/bin/sh\necho custom\n")
	out, code := capExitStdout(t, func() { RunInit([]string{".", "--reinit", "--guardrails"}) })
	if code != -1 {
		t.Fatalf("reinit --guardrails with custom hook exited %d:\n%s", code, out)
	}
	if !strings.Contains(out, "tracked hooks were NOT enabled") || !strings.Contains(out, "git config core.hooksPath .githooks") {
		t.Errorf("expected explicit warning and hooksPath command, got:\n%s", out)
	}
}

func TestPrePushHookSkipsRemovedPackages(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pre-push hook uses POSIX sh")
	}
	root := inPlaceDir(t, "prepush-deleted-pkg")
	clitest.WriteFileAll(t, filepath.Join(root, "go.mod"), "module example.test/prepush\n\ngo 1.26\n")
	clitest.WriteFileAll(t, filepath.Join(root, "keeppkg/keep.go"), "package keeppkg\nfunc Val() int { return 1 }\n")
	clitest.WriteFileAll(t, filepath.Join(root, "keeppkg/keep_test.go"), "package keeppkg\nimport \"testing\"\nfunc TestVal(t *testing.T) { if Val() < 1 { t.Fatal(\"bad\") } }\n")
	clitest.WriteFileAll(t, filepath.Join(root, "oldpkg/old.go"), "package oldpkg\nfunc Old() int { return 0 }\n")
	clitest.WriteFileAll(t, filepath.Join(root, ".githooks/pre-commit"), preCommitHook)
	clitest.WriteFileAll(t, filepath.Join(root, ".githooks/pre-push"), prePushHook)
	runProjectCommand(t, root, true, "git", "init", "-q")
	runProjectCommand(t, root, true, "git", "config", "user.email", "test@example.com")
	runProjectCommand(t, root, true, "git", "config", "user.name", "Test")
	runProjectCommand(t, root, true, "git", "add", ".")

	binDir := filepath.Dir(clitest.BuildGofastrBinary(t))
	// First commit (unborn HEAD) runs full contract verification: bad file fails, clean file passes.
	clitest.WriteFileAll(t, filepath.Join(root, "keeppkg/leak.go"), "package keeppkg\nconst leak = \"/Users/dom/secret\"\n")
	runProjectCommand(t, root, true, "git", "add", "keeppkg/leak.go")
	if out, err := runHookScript(root, ".githooks/pre-commit", binDir, "", nil); err == nil || !strings.Contains(out, "GOFASTR2206") {
		t.Fatalf("pre-commit hook did not verify staged files before first commit: err=%v\n%s", err, out)
	}
	noErr(t, os.Remove(filepath.Join(root, "keeppkg/leak.go")))
	runProjectCommand(t, root, true, "git", "rm", "-q", "-f", "keeppkg/leak.go")
	if out, err := runHookScript(root, ".githooks/pre-commit", binDir, "", nil); err != nil {
		t.Fatalf("pre-commit hook failed on clean first commit: %v\n%s", err, out)
	}
	runProjectCommand(t, root, true, "git", "commit", "-q", "-m", "initial")
	baseSHA := strings.TrimSpace(runProjectCommand(t, root, true, "git", "rev-parse", "HEAD"))

	noErr(t, os.RemoveAll(filepath.Join(root, "oldpkg")))
	clitest.WriteTestFile(t, filepath.Join(root, "keeppkg/keep.go"), "package keeppkg\nfunc Val() int { return 2 }\n")
	clitest.WriteFileAll(t, filepath.Join(root, "constrained/only_other.go"), "//go:build ignore_prepush_test_tag\n\npackage constrained\n")
	runProjectCommand(t, root, true, "git", "add", "-A")
	runProjectCommand(t, root, true, "git", "commit", "-q", "-m", "remove oldpkg, update keeppkg, add build-constrained pkg")
	headSHA := strings.TrimSpace(runProjectCommand(t, root, true, "git", "rev-parse", "HEAD"))

	assertPrePushCases(t, root, binDir, baseSHA, headSHA)
}

func runHookScript(root, relHook, binDir, stdin string, extraEnv []string) (string, error) {
	cmd := exec.Command("sh", filepath.Join(root, filepath.FromSlash(relHook)))
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(append(os.Environ(), "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH")), extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func assertPrePushCases(t *testing.T, root, binDir, baseSHA, headSHA string) {
	t.Helper()
	const zero = "0000000000000000000000000000000000000000"
	runProjectCommand(t, root, true, "git", "tag", "-a", "v1.0.0", "-m", "release", baseSHA)
	tagSHA := strings.TrimSpace(runProjectCommand(t, root, true, "git", "rev-parse", "refs/tags/v1.0.0"))
	rangeStdin := "refs/heads/main " + headSHA + " refs/heads/main " + baseSHA + "\n"
	for _, tc := range []struct {
		name     string
		stdin    string
		extra    []string
		wantFail bool
		wantSub  string
	}{
		{name: "remote range skips removed and build-constrained pkgs", stdin: rangeStdin, wantSub: "keeppkg"},
		{name: "cgo disabled falls back to plain go test", stdin: rangeStdin, extra: []string{"CGO_ENABLED=0"}, wantSub: "skipping -race"},
		{name: "annotated tag push is accepted", stdin: "refs/tags/v1.0.0 " + tagSHA + " refs/tags/v1.0.0 " + zero + "\n"},
		{name: "non-HEAD push is refused", stdin: "refs/heads/other " + baseSHA + " refs/heads/other " + zero + "\n", wantFail: true, wantSub: "refusing to push"},
	} {
		out, err := runHookScript(root, ".githooks/pre-push", binDir, tc.stdin, tc.extra)
		if (err != nil) != tc.wantFail || (tc.wantSub != "" && !strings.Contains(out, tc.wantSub)) {
			t.Fatalf("%s: err=%v (wantFail=%v), want %q in:\n%s", tc.name, err, tc.wantFail, tc.wantSub, out)
		}
	}

	// Without origin/main or a known remote SHA, a docs-only final commit falls back to full tests instead of HEAD~1.
	clitest.WriteFileAll(t, filepath.Join(root, "README.md"), "# docs\n")
	runProjectCommand(t, root, true, "git", "add", "README.md")
	runProjectCommand(t, root, true, "git", "commit", "-q", "-m", "docs")
	docsSHA := strings.TrimSpace(runProjectCommand(t, root, true, "git", "rev-parse", "HEAD"))
	out, err := runHookScript(root, ".githooks/pre-push", binDir, "refs/heads/main "+docsSHA+" refs/heads/main "+zero+"\n", nil)
	if err != nil || !strings.Contains(out, "keeppkg") {
		t.Fatalf("unknown push range did not run full tests on keeppkg (%v):\n%s", err, out)
	}
}

func TestInitPreflightsProjectRulesAndHooks(t *testing.T) {
	for _, name := range []string{"primitives", ".codex"} {
		t.Run(name, func(t *testing.T) { initRefusesLinkedOut(t, name) })
	}
	for _, name := range []string{"primitives/app", "primitives/northstars", settings.FileName, ".githooks/pre-commit", "scripts/pr-review-findings.sh", ".codex/hooks.json", ".claude/settings.json", ".mcp.json", "main_test.go"} {
		t.Run(name, func(t *testing.T) { checkLinkedDefault(t, inPlaceDir(t, "linked"), name) })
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
	noErr(t, os.Mkdir("primitives", 0o700))
	writeFileMode(t, "primitives/.gitkeep", "", 0o600)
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
	indirect := strings.Replace(clitest.ReadFile(t, root, "main_test.go"), "func TestServerURL(t *testing.T) {", "func TestServerURL(t *testing.T) { checkServerURL(t) }\nfunc checkServerURL(t *testing.T) {", 1)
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
