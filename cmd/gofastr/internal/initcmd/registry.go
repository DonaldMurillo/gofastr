package initcmd

import (
	"embed"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/projectfs"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

var (
	//go:embed scaffold/architecture.yml.tmpl
	architectureYAML string
	//go:embed scaffold/primitive.yml.tmpl scaffold/main_test.go.tmpl
	starterSources embed.FS
	//go:embed scaffold/hooks.json.tmpl
	agentHooks string
	//go:embed scaffold/mcp.json.tmpl
	agentMCP string
	//go:embed scaffold/pre-commit.tmpl
	preCommitHook string
	//go:embed scaffold/pre-push.tmpl
	prePushHook string
	//go:embed scaffold/pr-review-findings.sh.tmpl
	prReviewGateScript string
	//go:embed scaffold/ci.yml.tmpl
	ciWorkflowTemplate string
)

type projectDefault struct {
	name, body string
	mode       os.FileMode
}

type starterFlags struct{ ui, fullstack, tests bool }

func (f starterFlags) eval(expr string) (bool, error) {
	switch expr {
	case ".UI":
		return f.ui, nil
	case "not .UI":
		return !f.ui, nil
	case ".Fullstack":
		return f.fullstack, nil
	case ".Tests":
		return f.tests, nil
	default:
		return false, fmt.Errorf("init: unsupported template condition %q", expr)
	}
}

func renderStarter(name string, tmpl initTemplate, tests bool) (projectDefault, error) {
	raw, err := starterSources.ReadFile("scaffold/" + path.Base(name) + ".tmpl")
	if err != nil {
		return projectDefault{}, err
	}
	flags := starterFlags{ui: tmpl.hasUI(), fullstack: tmpl.hasEntities(), tests: tests}
	body, err := evalStarterTemplate(string(raw), flags)
	return projectDefault{name: name, body: body}, err
}

type condFrame struct {
	parentActive bool
	branchTaken  bool
	active       bool
}

// evalStarterTemplate evaluates the if / else if / else / end blocks in
// scaffold/primitive.yml.tmpl and scaffold/main_test.go.tmpl without importing
// text/template (which disables Go linker method dead-code elimination).
func evalStarterTemplate(src string, flags starterFlags) (string, error) {
	var out strings.Builder
	out.Grow(len(src))
	var stack []condFrame
	rest := src
	trimNext := false
	for {
		start := strings.Index(rest, "{{")
		if start < 0 {
			writeIfActive(&out, stack, rest, trimNext)
			if len(stack) != 0 {
				return "", errors.New("init: unclosed template block")
			}
			return out.String(), nil
		}
		end := strings.Index(rest[start:], "}}")
		if end < 0 {
			return "", errors.New("init: unclosed template action")
		}
		seg := rest[:start]
		raw := rest[start+2 : start+end]
		trimLeft := strings.HasPrefix(raw, "-")
		trimRight := strings.HasSuffix(raw, "-")
		tag := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(raw, "-"), "-"))
		if trimLeft {
			seg = strings.TrimRight(seg, " \t\r\n")
		}
		writeIfActive(&out, stack, seg, trimNext)
		var err error
		stack, err = stepCondFrame(stack, tag, flags)
		if err != nil {
			return "", err
		}
		trimNext = trimRight
		rest = rest[start+end+2:]
	}
}

func writeIfActive(out *strings.Builder, stack []condFrame, seg string, trimLeft bool) {
	if len(stack) > 0 && !stack[len(stack)-1].active {
		return
	}
	if trimLeft {
		seg = strings.TrimLeft(seg, " \t\r\n")
	}
	out.WriteString(seg)
}

func stepCondFrame(stack []condFrame, tag string, flags starterFlags) ([]condFrame, error) {
	parentActive := len(stack) == 0 || stack[len(stack)-1].active
	if expr, ok := strings.CutPrefix(tag, "if "); ok {
		cond, err := flags.eval(strings.TrimSpace(expr))
		if err != nil {
			return nil, err
		}
		active := parentActive && cond
		return append(stack, condFrame{parentActive: parentActive, branchTaken: cond, active: active}), nil
	}
	if len(stack) == 0 {
		return nil, fmt.Errorf("init: unexpected template directive %q", tag)
	}
	top := &stack[len(stack)-1]
	if expr, ok := strings.CutPrefix(tag, "else if "); ok {
		cond, err := flags.eval(strings.TrimSpace(expr))
		if err != nil {
			return nil, err
		}
		take := !top.branchTaken && cond
		top.branchTaken = top.branchTaken || cond
		top.active = top.parentActive && take
		return stack, nil
	}
	switch tag {
	case "else":
		top.active = top.parentActive && !top.branchTaken
		top.branchTaken = true
		return stack, nil
	case "end":
		return stack[:len(stack)-1], nil
	default:
		return nil, fmt.Errorf("init: unsupported template directive %q", tag)
	}
}

type testReferences struct {
	declared map[string]bool
	usedBy   map[string]string
}

func mainSource(data []byte) *ast.File {
	file, _ := parser.ParseFile(token.NewFileSet(), "", data, 0)
	if file == nil || file.Name.Name != "main" {
		return nil
	}
	return file
}

func (tests testReferences) record(name string, data []byte) {
	file := mainSource(data)
	if file == nil {
		return
	}
	for id := range file.Scope.Objects {
		tests.declared[id] = true
	}
	if strings.HasSuffix(name, "_test.go") {
		for _, id := range file.Unresolved {
			tests.usedBy[id.Name] = name
		}
	}
}

func projectTests(root *os.Root, tmpl initTemplate) (testReferences, error) {
	tests := testReferences{declared: make(map[string]bool), usedBy: make(map[string]string)}
	names, err := fs.Glob(root.FS(), "*.go")
	if err != nil {
		return tests, err
	}
	replaced := scaffoldFiles(tmpl)
	for _, name := range names {
		if slices.Contains(replaced, name) || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		info, err := root.Lstat(name)
		if err != nil {
			return tests, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := root.ReadFile(name)
		if err != nil {
			return tests, err
		}
		tests.record(name, data)
	}
	return tests, nil
}

func starterTests(root *os.Root, tmpl initTemplate) (bool, error) {
	info, err := root.Lstat("main_test.go")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err == nil && !info.Mode().IsRegular() {
		return false, errors.New("main_test.go must be a regular file inside the project")
	}
	tests, err := projectTests(root, tmpl)
	if err != nil {
		return false, err
	}
	if err := checkStarterCompatibility(tmpl, tests); err != nil {
		return false, err
	}
	if info != nil || len(tests.declared) == 0 {
		return info == nil, nil
	}
	stock, err := renderStarter("main_test.go", tmpl, true)
	if err != nil {
		return false, err
	}
	target := mainSource([]byte(stock.body))
	if target == nil {
		return false, errors.New("starter tests must declare package main")
	}
	for name := range target.Scope.Objects {
		if tests.declared[name] {
			return false, nil
		}
	}
	return true, nil
}

func checkStarterCompatibility(tmpl initTemplate, tests testReferences) error {
	for _, dep := range []struct {
		starter initTemplate
		helper  string
	}{
		{templateBarebones, "newRouter"},
		{templateBarebones, "serverURL"},
		{templateBarebones, "listenAddr"},
		{templateFullstack, "databaseURL"},
		{templateFullstack, "newAPI"},
		{templateFullstack, "LoginScreen"},
	} {
		file := tests.usedBy[dep.helper]
		if dep.starter != tmpl && file != "" && !tests.declared[dep.helper] {
			return fmt.Errorf("%s uses %s from the %s starter. Keep --template=%s or adapt the test and project rules before switching to %s", file, dep.helper, dep.starter, dep.starter, tmpl)
		}
	}
	return nil
}

func starterRegistry(root *os.Root, tmpl initTemplate) ([]projectDefault, error) {
	tests, err := starterTests(root, tmpl)
	if err != nil {
		return nil, err
	}
	existing, err := primitives.HasProjectRules(root)
	if err != nil {
		return nil, err
	}
	if existing {
		cli.Info("Keeping existing primitives/ and its project rules.")
		return nil, nil
	}
	files := []projectDefault{
		{name: "primitives/northstars/architecture.yml", body: architectureYAML},
	}
	names := []string{"primitives/app/primitive.yml"}
	if tests {
		names = append(names, "main_test.go")
	}
	for _, name := range names {
		file, err := renderStarter(name, tmpl, tests)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, nil
}

func guardrailFiles(withFramework, withCI bool) []projectDefault {
	files := []projectDefault{
		{name: ".githooks/pre-commit", body: preCommitHook, mode: 0o755},
		{name: ".githooks/pre-push", body: prePushHook, mode: 0o755},
		{name: "scripts/pr-review-findings.sh", body: prReviewGateScript, mode: 0o755},
		{name: ".codex/hooks.json", body: fmt.Sprintf(agentHooks, ".*")},
	}
	if withFramework {
		files = append(files,
			projectDefault{name: ".claude/settings.json", body: fmt.Sprintf(agentHooks, "Edit|Write|MultiEdit|Bash")},
			projectDefault{name: ".mcp.json", body: agentMCP},
		)
	}
	if withCI {
		files = append(files, projectDefault{name: ".github/workflows/ci.yml", body: ciWorkflowTemplate})
	}
	return files
}

func projectDefaults(root *os.Root, tmpl initTemplate, withCI bool) ([]projectDefault, error) {
	files, err := starterRegistry(root, tmpl)
	if err != nil {
		return nil, err
	}
	files = append(files, guardrailFiles(tmpl.hasFrameworkOnboarding(), withCI)...)
	return files, nil
}

func writeProjectDefaults(dir string, tmpl initTemplate, withCI bool) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	files, err := projectDefaults(root, tmpl, withCI)
	if err != nil {
		return err
	}
	if err := validateDefaultTargets(root, files); err != nil {
		return err
	}
	if tmpl.hasUI() {
		writeSettingsFile(dir, "")
	}
	return writeDefaultFiles(root, files)
}

func writeReinitGuardrails(dir string, withFramework, withGuardrails, withCI bool) error {
	if !withGuardrails && !withCI {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var files []projectDefault
	if withGuardrails {
		files = guardrailFiles(withFramework, withCI)
	} else {
		files = []projectDefault{{name: ".github/workflows/ci.yml", body: ciWorkflowTemplate}}
	}
	if err := validateDefaultTargets(root, files); err != nil {
		return err
	}
	if withGuardrails && withFramework {
		if err := initializeSettings(dir); err != nil {
			return err
		}
	}
	return writeDefaultFiles(root, files)
}

func validateDefaultTargets(root *os.Root, files []projectDefault) error {
	for _, file := range files {
		if _, err := projectfs.Resolve(root, file.name); err != nil {
			return err
		}
		if info, err := root.Stat(file.name); err == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("%s must be a regular file", file.name)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func writeDefaultFiles(root *os.Root, files []projectDefault) error {
	for _, file := range files {
		if err := file.create(root); err != nil {
			return err
		}
	}
	return nil
}

func (file projectDefault) create(root *os.Root) error {
	//gofastr:allow(worldreadable) scaffolded project hooks and config directories use standard checkout permissions
	if err := root.MkdirAll(path.Dir(file.name), 0o755); err != nil {
		return err
	}
	mode := file.mode
	if mode == 0 {
		mode = 0o644
	}
	//gofastr:allow(worldreadable) scaffolded repo files and tracked .githooks scripts are non-secret checkout files
	f, err := root.OpenFile(file.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if errors.Is(err, fs.ErrExist) {
		cli.Info("Keeping existing %s. See `gofastr docs building-with-agents` for what to add to it.", file.name)
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(file.body)
	return errors.Join(err, f.Close())
}
