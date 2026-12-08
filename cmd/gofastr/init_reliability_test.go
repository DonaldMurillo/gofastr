package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// TestInitGeneratedProjectsBuild builds what `gofastr init` emits for each
// set of flags, checks that func main hands off to framework.MainFunc, and
// vets the project with the repo vettool. The default (sqlite, the sample entity) is
// initScaffoldTree, which the flat-layout check and the scaffold boot gate
// share; the others get a tree of their own.
func TestInitGeneratedProjectsBuild(t *testing.T) {
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/", "internal/analyzers/", "cmd/vettool/")
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin := BuildGofastrBin(t)

	t.Run("sqlite_default", func(t *testing.T) {
		project, _ := initScaffoldTree(t)
		checkMainHandsOff(t, project)
		vetWithRepoVettool(t, project)
	})
	cases := []struct {
		name string
		args []string
	}{
		{name: "no_entity", args: []string{"init", "uiapp", "--module=example.com/uiapp", "--no-entity"}},
		{name: "postgres_compile", args: []string{"init", "pgapp", "--module=example.com/pgapp", "--db=postgres"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			cmd := exec.Command(bin, tc.args...)
			cmd.Dir = work
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("gofastr %v: %v\n%s", tc.args, err, out)
			}

			project := filepath.Join(work, tc.args[1])
			prepareGeneratedModule(t, repoRoot, project)

			build := exec.Command("go", "build", ".")
			build.Dir = project
			build.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
			out, err = build.CombinedOutput()
			if err != nil {
				t.Fatalf("generated project did not build: %v\n%s", err, out)
			}
			checkMainHandsOff(t, project)
			vetWithRepoVettool(t, project)
		})
	}
}

// checkMainHandsOff fails unless the project's func main is the single
// statement framework.MainFunc(buildApp), so the setupexit analyzer that
// vetWithRepoVettool runs covers every setup line the project has.
func checkMainHandsOff(t *testing.T, project string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(project, "main.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv != nil || fd.Name.Name != "main" {
			continue
		}
		if len(fd.Body.List) == 1 && isMainFuncCall(fd.Body.List[0]) {
			return
		}
		t.Fatalf("%s: func main is not the single statement framework.MainFunc(buildApp)", project)
	}
	t.Fatalf("%s: main.go has no func main", project)
}

func isMainFuncCall(stmt ast.Stmt) bool {
	es, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "MainFunc" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	arg, argOK := call.Args[0].(*ast.Ident)
	return ok && argOK && pkg.Name == "framework" && arg.Name == "buildApp"
}

func TestInitGeneratedSQLiteMigrationsRunFromCLI(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin := BuildGofastrBin(t)
	work := t.TempDir()

	initCmd := exec.Command(bin, "init", "migrateapp", "--module=example.com/migrateapp")
	initCmd.Dir = work
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}

	project := filepath.Join(work, "migrateapp")
	prepareGeneratedModule(t, repoRoot, project)

	up := exec.Command(bin, "migrate", "up", "--db-url="+filepath.Join(project, "cli-migrate.db"))
	up.Dir = project
	if out, err := up.CombinedOutput(); err != nil {
		t.Fatalf("gofastr migrate up: %v\n%s", err, out)
	}

	status := exec.Command(bin, "migrate", "status", "--db-url="+filepath.Join(project, "cli-migrate.db"))
	status.Dir = project
	if out, err := status.CombinedOutput(); err != nil {
		t.Fatalf("gofastr migrate status: %v\n%s", err, out)
	}
}

func TestInitCreatesGitRepo(t *testing.T) {
	bin := BuildGofastrBin(t)
	work := t.TempDir()

	initCmd := exec.Command(bin, "init", "gitapp", "--module=example.com/gitapp")
	initCmd.Dir = work
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}

	project := filepath.Join(work, "gitapp")

	// git init should have created .git/
	gitDir := filepath.Join(project, ".git")
	if fi, err := os.Stat(gitDir); err != nil {
		t.Fatalf(".git directory not found: %v", err)
	} else if !fi.IsDir() {
		t.Fatalf(".git exists but is not a directory")
	}
}

func TestInitWritesCLAUDEmd(t *testing.T) {
	bin := BuildGofastrBin(t)
	work := t.TempDir()

	initCmd := exec.Command(bin, "init", "claudeapp", "--module=example.com/claudeapp")
	initCmd.Dir = work
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}

	project := filepath.Join(work, "claudeapp")

	// CLAUDE.md should exist and reference key surfaces
	claude := filepath.Join(project, "CLAUDE.md")
	data, err := os.ReadFile(claude)
	if err != nil {
		t.Fatalf("CLAUDE.md not found: %v", err)
	}
	body := string(data)
	for _, substr := range []string{
		"AGENTS.md",
		"DESIGN.md",
		"gofastr-host",
		"gofastr agents sync",
		"gofastr docs",
		"gofastr docs --grep",
		"gofastr docs ui-composition-recipes",
	} {
		if !strings.Contains(body, substr) {
			t.Errorf("CLAUDE.md missing %q", substr)
		}
	}
}

func TestThemeInitGeneratedPackageBuildsFromCLI(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin := BuildGofastrBin(t)
	project := t.TempDir()
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatalf("repoGoVersion: %v", err)
	}
	goMod := "module example.com/themeapp\n\ngo " + goVersion + "\n"
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}

	theme := exec.Command(bin, "theme", "init")
	theme.Dir = project
	if out, err := theme.CombinedOutput(); err != nil {
		t.Fatalf("gofastr theme init: %v\n%s", err, out)
	}
	prepareGeneratedModule(t, repoRoot, project)

	test := exec.Command("go", "test", "-mod=mod", "./theme")
	test.Dir = project
	if out, err := test.CombinedOutput(); err != nil {
		t.Fatalf("generated theme package did not build: %v\n%s", err, out)
	}
}

func prepareGeneratedModule(t *testing.T, repoRoot, project string) {
	t.Helper()
	if err := setUpGeneratedModule(repoRoot, project); err != nil {
		t.Fatal(err)
	}
}

// setUpGeneratedModule points a generated project's go.mod at the working
// tree and tidies it.
func setUpGeneratedModule(repoRoot, project string) error {
	if err := clitest.CopyGoSum(repoRoot, project); err != nil {
		return fmt.Errorf("copy go.sum: %w", err)
	}
	if err := runIn(project, nil, "go", "mod", "edit",
		"-require=github.com/DonaldMurillo/gofastr@v0.0.0",
		"-replace=github.com/DonaldMurillo/gofastr="+repoRoot,
	); err != nil {
		return err
	}
	return runIn(project, nil, "go", "mod", "tidy")
}

// TestInitEmitsFlatOwnedLayout pins the scaffold-and-own contract from
// framework/ARCHITECTURE.md ("No gen/"): `gofastr init` emits a flat package
// main at the module root (main.go + screens.go), NOT a screens/ subpackage
// or a gen/ quarantine directory. The generated project must build.
func TestInitEmitsFlatOwnedLayout(t *testing.T) {
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/")
	// The default init, built: initScaffoldTree fails here when the
	// generated project does not build.
	project, _ := initScaffoldTree(t)

	// Flat package main at the module root.
	for _, rel := range []string{"main.go", "screens.go", "entities/entities.go"} {
		if _, err := os.Stat(filepath.Join(project, rel)); err != nil {
			t.Errorf("expected flat file %s: %v", rel, err)
		}
	}
	// No screens/ subpackage and no gen/ quarantine dir for owned scaffold.
	for _, rel := range []string{"screens", "screens/home.go", "gen", "gen/.gitkeep"} {
		if _, err := os.Stat(filepath.Join(project, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Errorf("init must not emit %s (scaffold-and-own flat contract): %v", rel, err)
		}
	}
	// screens.go is owned package main: HomeScreen lives beside main.go, no import.
	screens, err := os.ReadFile(filepath.Join(project, "screens.go"))
	if err != nil {
		t.Fatal(err)
	}
	screensSrc := string(screens)
	// Scaffold files are the app's own code, so they carry no "Code
	// generated" header: agent tooling reads that line as do-not-edit.
	if strings.Contains(screensSrc, "Code generated") {
		t.Errorf("screens.go must not carry a generated-code header:\n%s", screensSrc)
	}
	if !strings.Contains(screensSrc, "package main") || strings.Contains(screensSrc, "package screens") {
		t.Errorf("screens.go must be package main (HomeScreen beside main.go):\n%s", screensSrc)
	}
	mainSrc, err := os.ReadFile(filepath.Join(project, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainSrc), `"/screens"`) || strings.Contains(string(mainSrc), "screens.HomeScreen") {
		t.Errorf("main.go must not import a screens subpackage; HomeScreen is in package main:\n%s", mainSrc)
	}
}
