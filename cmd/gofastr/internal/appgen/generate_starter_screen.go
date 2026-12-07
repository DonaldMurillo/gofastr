package appgen

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

const starterMain = "main.go"

func generateStarterScreen(bp appspec.AppSpec, opts GenerateOptions) (bool, error) {
	dir := "."
	if opts.outputSet && filepath.Clean(opts.outputDir) != "." {
		if err := validateOutputDir(opts.outputDir); err != nil {
			return true, err
		}
		dir = opts.outputDir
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
	if registeredScreenRoutes(dir)[appspec.RouteShape(screen.Route)] {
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
	plan.mainAfter = insertStarterMount(fset, main, mainSrc, plan.mount)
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
	if host == "" || len(FuncBody(main, "main")) == 0 {
		return nil
	}
	var pos token.Pos
	for _, stmt := range FuncBody(main, "main") {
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
		path, _ := strconv.Unquote(imp.Path.Value)
		if path != importPath {
			continue
		}
		if imp.Name == nil {
			return filepath.Base(path)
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

func updateStarterMain(root *os.Root, plan starterScreenPlan) error {
	info, err := root.Lstat(starterMain)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o200 == 0 {
		return fmt.Errorf("%s is not a writable regular file", starterMain)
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
		printAdditiveFilesJSON([]GeneratedFile{plan.file}, nil, updated)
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
		cli.Fprintf(os.Stderr, "Couldn't identify the starter's UI mount. Register the screen before mounting your UI host: %s\n", plan.mount)
	}
}
