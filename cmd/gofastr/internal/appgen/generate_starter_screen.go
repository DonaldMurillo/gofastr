package appgen

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/filelock"
)

const starterMain = "main.go"
const starterScreenLock = ".gofastr/screen-generation.lock"

func generateStarterScreen(bp appspec.AppSpec, opts GenerateOptions) (bool, error) {
	dir, err := starterOutputDir(opts)
	if err != nil {
		return true, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return true, err
	}
	defer root.Close()
	if !isStarterLayout(root) {
		return false, nil
	}
	if err := codegen.EnsureNoSymlinkPath(dir); err != nil {
		return true, err
	}
	if !opts.dryRun {
		lock, err := lockStarterScreens(root, dir)
		if err != nil {
			return true, err
		}
		defer lock.Close()
	}
	plan, err := planStarterScreen(root, dir, bp)
	if err != nil {
		return true, err
	}
	var updated []string
	if plan.mainAfter != nil {
		updated = []string{starterMain}
	}
	if !opts.dryRun {
		if err := writeStarterScreen(root, dir, plan); err != nil {
			return true, err
		}
	}
	reportStarterScreen(plan, updated, opts)
	return true, nil
}

func starterOutputDir(opts GenerateOptions) (string, error) {
	if opts.outputSet && filepath.Clean(opts.outputDir) != "." {
		return opts.outputDir, validateOutputDir(opts.outputDir)
	}
	return ".", nil
}

func refuseStarterAppSpecAdd(bp appspec.AppSpec, opts GenerateOptions) bool {
	if !opts.add {
		return false
	}
	dir := bp.App.OutputDir
	if opts.outputSet {
		dir = opts.outputDir
	}
	if dir == "" {
		dir = "."
	}
	if filepath.Clean(dir) != "." && validateOutputDir(dir) != nil {
		return false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	if !isStarterLayout(root) {
		return false
	}
	failGenerate(opts.json, errors.New("this project uses the gofastr init layout, which generate app --add and generate entity cannot extend; use gofastr generate screen <name> for screens, or add an entity in entities/entities.go"))
	cli.OsExit(1)
	return true
}

func lockStarterScreens(root *os.Root, dir string) (*os.File, error) {
	if err := root.Mkdir(".gofastr", 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err := codegen.EnsureNoSymlinkPath(filepath.Join(dir, starterScreenLock)); err != nil {
		return nil, err
	}
	if info, err := root.Lstat(starterScreenLock); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("screen generation lock is not a regular file")
	}
	lock, err := root.OpenFile(starterScreenLock, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	held, err := filelock.TryLock(lock)
	if err != nil || !held {
		lock.Close()
		if err != nil {
			return nil, fmt.Errorf("lock screen generation: %w", err)
		}
		return nil, errors.New("another screen is being generated in this project; retry")
	}
	return lock, nil
}

func isStarterLayout(root *os.Root) bool {
	_, screens := root.Lstat("screens.go")
	_, app := root.Lstat("app.go")
	_, register := root.Lstat("screens_register.go")
	return screens == nil && errors.Is(app, os.ErrNotExist) && errors.Is(register, os.ErrNotExist)
}

type starterScreenPlan struct {
	file       GeneratedFile
	mainBefore []byte
	mainAfter  []byte
	mount      string
}

func planStarterScreen(root *os.Root, dir string, bp appspec.AppSpec) (starterScreenPlan, error) {
	var plan starterScreenPlan
	mainSrc, err := ReadRegularSource(root, starterMain)
	if err != nil {
		return plan, err
	}
	fset := token.NewFileSet()
	main, err := parser.ParseFile(fset, starterMain, mainSrc, parser.AllErrors|parser.SkipObjectResolution)
	if err != nil {
		return plan, err
	}
	if main.Name.Name != "main" {
		return plan, fmt.Errorf("%s must declare package main", starterMain)
	}
	bp.MarkFragment()
	bp.SetPhraseApp(projectPhraseApp(dir))
	if err := appspec.ValidateAppSpec(bp); err != nil {
		return plan, err
	}
	screen := bp.Screens[0]
	file := renderAppSpecScreenSource(screen, bp, nil, bp.RouteApp().APIBase(), 0, false)
	file.Content = FormatGenerated(file.Name, file.Content)
	if _, err := root.Lstat(file.Name); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return plan, err
		}
		return plan, fmt.Errorf("%s already exists; not overwriting an owned screen", file.Name)
	}
	routes, uncertain := inspectScreenRoutes(root)
	if routes[appspec.RouteShape(screen.Route)] {
		return plan, fmt.Errorf("screen route %q is already registered", screen.Route)
	}
	if err := checkStarterScreenDecls(root, file); err != nil {
		return plan, err
	}
	stamped, err := StampGeneratedFiles("app", []GeneratedFile{file})
	if err != nil {
		return plan, err
	}
	plan.file = stamped[0]
	typeName := appspec.ToCamelCase(screen.Name) + "Screen"
	plan.mount = fmt.Sprintf("site.Register(%q, &%s{}, nil)", screen.Route, typeName)
	plan.mainBefore = mainSrc
	if !uncertain {
		plan.mainAfter = insertStarterMount(fset, main, mainSrc, plan.mount)
	}
	if plan.mainAfter != nil {
		if _, err := writableStarterMain(root); err != nil {
			return plan, err
		}
	}
	return plan, nil
}

func checkStarterScreenDecls(root *os.Root, file GeneratedFile) error {
	parsed, err := parser.ParseFile(token.NewFileSet(), file.Name, file.Content, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	names := rootPackageNames(root)
	for _, name := range topLevelNames(parsed) {
		if slices.Contains(names, name) {
			return fmt.Errorf("cannot scaffold %s: %s is already declared", file.Name, name)
		}
	}
	return nil
}

func insertStarterMount(fset *token.FileSet, main *ast.File, src []byte, mount string) []byte {
	host := starterImportAlias(main, "github.com/DonaldMurillo/gofastr/framework/uihost")
	body := slices.Concat(FuncBody(main, "main"), FuncBody(main, "buildApp"))
	if host == "" || len(body) == 0 {
		return nil
	}
	var pos token.Pos
	for _, stmt := range body {
		if starterHostMount(stmt, host) {
			if pos.IsValid() {
				return nil
			}
			pos = stmt.Pos()
		}
	}
	if !pos.IsValid() {
		return nil
	}
	return insertStarterLine(fset.Position(pos).Offset, src, mount)
}

func starterImportAlias(file *ast.File, importPath string) string {
	for _, imp := range file.Imports {
		imported, _ := strconv.Unquote(imp.Path.Value)
		if imported != importPath {
			continue
		}
		if imp.Name == nil {
			return path.Base(imported)
		}
		if token.IsIdentifier(imp.Name.Name) && imp.Name.Name != "_" {
			return imp.Name.Name
		}
	}
	return ""
}

func starterHostMount(stmt ast.Stmt, host string) bool {
	expr, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	outer, ok := expr.X.(*ast.CallExpr)
	if !ok || len(outer.Args) != 1 {
		return false
	}
	sel, ok := outer.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Mount" {
		return false
	}
	inner, ok := outer.Args[0].(*ast.CallExpr)
	if !ok || len(inner.Args) == 0 {
		return false
	}
	newHost, ok := inner.Fun.(*ast.SelectorExpr)
	return ok && newHost.Sel.Name == "New" && starterIdent(newHost.X, host) && starterIdent(inner.Args[0], "site")
}

func starterIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}

func insertStarterLine(offset int, src []byte, line string) []byte {
	start := bytes.LastIndexByte(src[:offset], '\n') + 1
	indent := src[start:offset]
	if len(bytes.TrimSpace(indent)) != 0 {
		return nil
	}
	newline := "\n"
	if start >= 2 && src[start-2] == '\r' {
		newline = "\r\n"
	}
	out := slices.Concat(src[:start], indent, []byte(line+newline), src[start:])
	if _, err := parser.ParseFile(token.NewFileSet(), starterMain, out, parser.SkipObjectResolution); err != nil {
		return nil
	}
	return out
}

func writeStarterScreen(root *os.Root, dir string, plan starterScreenPlan) error {
	set, err := FileSetFromGeneratedFiles([]GeneratedFile{plan.file}, "app")
	if err != nil {
		return err
	}
	err = codegen.WriteFiles(set, codegen.WriteOptions{
		OutputRoot: dir, SkipManifest: true, Conflict: codegen.ConflictRefuse,
	})
	if err != nil || plan.mainAfter == nil {
		return err
	}
	if err := updateStarterMain(root, plan); err != nil {
		if data, readErr := ReadRegularSource(root, plan.file.Name); readErr == nil && string(data) == plan.file.Content {
			_ = root.Remove(plan.file.Name)
		}
		return err
	}
	return nil
}

func writableStarterMain(root *os.Root) (os.FileInfo, error) {
	info, err := root.Lstat(starterMain)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o200 == 0 {
		return nil, fmt.Errorf("%s is not a writable regular file", starterMain)
	}
	return info, nil
}

func updateStarterMain(root *os.Root, plan starterScreenPlan) error {
	info, err := writableStarterMain(root)
	if err != nil {
		return err
	}
	current, err := ReadRegularSource(root, starterMain)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, plan.mainBefore) {
		return fmt.Errorf("%s changed while generating the screen; retry", starterMain)
	}
	return atomicfile.WriteFileAt(root, starterMain, plan.mainAfter, info.Mode().Perm(), func(f *os.File) error {
		return f.Chmod(info.Mode().Perm())
	})
}

func reportStarterScreen(plan starterScreenPlan, updated []string, opts GenerateOptions) {
	if opts.json {
		var manual string
		if len(updated) == 0 {
			manual = plan.mount
		}
		printAdditiveFilesWithRegistrationJSON([]GeneratedFile{plan.file}, nil, updated, manual)
	} else if opts.dryRun {
		cli.Info("Would add %s.", plan.file.Name)
		if len(updated) != 0 {
			cli.Info("Would register the route in %s.", starterMain)
		}
	} else {
		cli.Success("Added %s.", plan.file.Name)
		if len(updated) != 0 {
			cli.Info("Registered the route in %s.", starterMain)
		}
	}
	if len(updated) == 0 {
		cli.Fprintf(os.Stderr, "Couldn't safely register this route automatically. Check for collisions before adding this line ahead of the UI host mount: %s\n", plan.mount)
	}
}
