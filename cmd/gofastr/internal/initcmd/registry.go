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
	"text/template"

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
)

type projectDefault struct {
	name, body string
}

func renderStarter(sources *template.Template, name string, tmpl initTemplate, tests bool) (projectDefault, error) {
	options := struct{ UI, Fullstack, Tests bool }{tmpl.hasUI(), tmpl.hasEntities(), tests}
	var b strings.Builder
	err := sources.ExecuteTemplate(&b, path.Base(name)+".tmpl", options)
	return projectDefault{name, b.String()}, err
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

func starterTests(root *os.Root, sources *template.Template, tmpl initTemplate) (bool, error) {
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
	stock, err := renderStarter(sources, "main_test.go", tmpl, true)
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
		{templateBarebones, "serverURL"},
		{templateBarebones, "listenAddr"},
		{templateFullstack, "databaseURL"},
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
	sources, err := template.ParseFS(starterSources, "scaffold/*.tmpl")
	if err != nil {
		return nil, err
	}
	tests, err := starterTests(root, sources, tmpl)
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
		{"primitives/northstars/architecture.yml", architectureYAML},
	}
	names := []string{"primitives/app/primitive.yml"}
	if tests {
		names = append(names, "main_test.go")
	}
	for _, name := range names {
		file, err := renderStarter(sources, name, tmpl, tests)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, nil
}

func projectDefaults(root *os.Root, tmpl initTemplate) ([]projectDefault, error) {
	files, err := starterRegistry(root, tmpl)
	if err != nil {
		return nil, err
	}
	files = append(files, projectDefault{".codex/hooks.json", fmt.Sprintf(agentHooks, ".*")})
	if tmpl.hasFrameworkOnboarding() {
		files = append(files, projectDefault{".claude/settings.json", fmt.Sprintf(agentHooks, "Edit|Write|MultiEdit|Bash")},
			projectDefault{".mcp.json", agentMCP})
	}
	return files, nil
}

func writeProjectDefaults(dir string, tmpl initTemplate) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	files, err := projectDefaults(root, tmpl)
	if err != nil {
		return err
	}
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
	if tmpl.hasUI() {
		writeSettingsFile(dir, "")
	}
	for _, file := range files {
		if err := file.create(root); err != nil {
			return err
		}
	}
	return nil
}

func (file projectDefault) create(root *os.Root) error {
	if err := root.MkdirAll(path.Dir(file.name), 0o755); err != nil {
		return err
	}
	f, err := root.OpenFile(file.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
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
