package check

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/sourcewalk"
)

// RegisteredBehaviorSources returns the JavaScript file behind every registry.RegisterBehavior call
// in the tree: for each call in a Go file under root (tests, dependencies, build outputs, testdata
// and hidden directories skipped), the source argument is followed to the package-level variable it
// names, and that variable's `//go:embed` directive names the file, resolved beside the Go file.
func RegisteredBehaviorSources(root string) ([]string, error) {
	root = filepath.Clean(root)
	var out []string
	seen := map[string]bool{}
	fset := token.NewFileSet()
	err := sourcewalk.Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (name == "vendor" || name == "node_modules" || name == "testdata" ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(raw), "RegisterBehavior") {
			return nil
		}
		files, err := behaviorSourcesInFile(fset, path, raw)
		if err != nil {
			return err
		}
		for _, f := range files {
			if !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

func behaviorSourcesInFile(fset *token.FileSet, path string, raw []byte) ([]string, error) {
	f, err := parser.ParseFile(fset, path, raw, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("registered behaviour: %w", err)
	}
	embeds := embedDirectives(fset, f)
	tarLookups := tarStringLookups(f)
	pkgName, dot := registryImport(f)
	if pkgName == "" && !dot {
		return nil, nil
	}
	var out []string
	var walkErr error
	ast.Inspect(f, func(n ast.Node) bool {
		if walkErr != nil {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || !isRegisterBehaviorCall(call, pkgName, dot) {
			return true
		}
		if len(call.Args) < 2 {
			return true
		}
		files, err := resolveBehaviorCallFiles(fset, path, call, embeds, tarLookups)
		if err != nil {
			walkErr = err
			return false
		}
		out = append(out, files...)
		return true
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return out, nil
}

func resolveBehaviorCallFiles(fset *token.FileSet, path string, call *ast.CallExpr, embeds map[string][]string, tarLookups map[string]string) ([]string, error) {
	pos := fset.Position(call.Pos())
	if entry, ok := mustStringArg(call.Args[1]); ok {
		return resolveTarBehaviorFile(pos, filepath.Dir(path), "MustString", entry)
	}
	ident := sourceIdent(call.Args[1])
	if ident == "" {
		return nil, fmt.Errorf("registered behaviour at %s: the source is not a variable this file embeds, so no lint can read it", pos)
	}
	if patterns, ok := embeds[ident]; ok {
		return resolveEmbedPatterns(pos, filepath.Dir(path), ident, patterns)
	}
	if entry, ok := tarLookups[ident]; ok {
		return resolveTarBehaviorFile(pos, filepath.Dir(path), ident, entry)
	}
	return nil, fmt.Errorf("registered behaviour at %s: %s carries no //go:embed directive, so no lint can read its module", pos, ident)
}

func resolveEmbedPatterns(pos token.Position, dir, ident string, patterns []string) ([]string, error) {
	var out []string
	for _, pat := range patterns {
		pat = strings.TrimPrefix(pat, "all:")
		matches, err := filepath.Glob(filepath.Join(dir, pat))
		if err != nil {
			return nil, fmt.Errorf("registered behaviour at %s: embed pattern %q: %w", pos, pat, err)
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("registered behaviour at %s: %s embeds %q, which is not there", pos, ident, pat)
		}
		out = append(out, matches...)
	}
	return out, nil
}

func resolveTarBehaviorFile(pos token.Position, dir, ident, entry string) ([]string, error) {
	if !fs.ValidPath(entry) {
		return nil, fmt.Errorf("registered behaviour at %s: %s reads invalid entry %q", pos, ident, entry)
	}
	if !dirHasTarGZEmbed(dir) {
		return nil, fmt.Errorf("registered behaviour at %s: %s reads %q via MustString without a //go:embed *.tar.gz archive in %s", pos, ident, entry, dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("registered behaviour at %s: open %s: %w", pos, dir, err)
	}
	defer root.Close()
	info, err := root.Stat(entry)
	if err != nil {
		return nil, fmt.Errorf("registered behaviour at %s: %s reads %q, which is not there", pos, ident, entry)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("registered behaviour at %s: %s reads %q, which is a directory", pos, ident, entry)
	}
	return []string{filepath.Join(dir, filepath.FromSlash(entry))}, nil
}

func tarStringLookups(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		collectSpecTarLookups(gd.Specs, out)
	}
	return out
}

func collectSpecTarLookups(specs []ast.Spec, out map[string]string) {
	for _, spec := range specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok || len(vs.Names) != len(vs.Values) {
			continue
		}
		for i, name := range vs.Names {
			if entry, ok := mustStringArg(vs.Values[i]); ok {
				out[name.Name] = entry
			}
		}
	}
}

func mustStringArg(expr ast.Expr) (string, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "MustString" {
		return "", false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil || s == "" {
		return "", false
	}
	return s, true
}

func dirHasTarGZEmbed(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	fset := token.NewFileSet()
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".go") || strings.HasSuffix(de.Name(), "_test.go") {
			continue
		}
		if fileHasTarGZEmbed(fset, filepath.Join(dir, de.Name())) {
			return true
		}
	}
	return false
}

func fileHasTarGZEmbed(fset *token.FileSet, path string) bool {
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil || !importsEmbed(f) {
		return false
	}
	for _, patterns := range embedDirectives(fset, f) {
		for _, pat := range patterns {
			if strings.HasSuffix(strings.TrimPrefix(pat, "all:"), ".tar.gz") {
				return true
			}
		}
	}
	return false
}

func importsEmbed(f *ast.File) bool {
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && p == "embed" {
			return true
		}
	}
	return false
}

const registryImportPath = "github.com/DonaldMurillo/gofastr/core-ui/registry"

func registryImport(f *ast.File) (name string, dot bool) {
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != registryImportPath {
			continue
		}
		if imp.Name == nil {
			return "registry", false
		}
		switch imp.Name.Name {
		case ".":
			return "", true
		case "_":
			continue
		}
		return imp.Name.Name, false
	}
	return "", false
}

func isRegisterBehaviorCall(call *ast.CallExpr, pkgName string, dot bool) bool {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		x, ok := fn.X.(*ast.Ident)
		return ok && pkgName != "" && x.Name == pkgName && fn.Sel.Name == "RegisterBehavior"
	case *ast.Ident:
		return dot && fn.Name == "RegisterBehavior"
	}
	return false
}

func sourceIdent(arg ast.Expr) string {
	switch e := arg.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.CallExpr:
		if fn, ok := e.Fun.(*ast.Ident); ok && fn.Name == "string" && len(e.Args) == 1 {
			if id, ok := e.Args[0].(*ast.Ident); ok {
				return id.Name
			}
		}
	}
	return ""
}

func embedDirectives(fset *token.FileSet, f *ast.File) map[string][]string {
	out := map[string][]string{}
	prevEnd := f.Name.End()
	for _, decl := range f.Decls {
		if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
			collectVarEmbeds(fset, f.Comments, prevEnd, gd, out)
		}
		prevEnd = decl.End()
	}
	return out
}

func collectVarEmbeds(fset *token.FileSet, comments []*ast.CommentGroup, prevDeclEnd token.Pos, gd *ast.GenDecl, out map[string][]string) {
	if !gd.Lparen.IsValid() {
		patterns := embedPatternsInRange(fset, comments, prevDeclEnd, gd.Pos())
		if len(gd.Specs) > 0 {
			patterns = append(patterns, embedPatternsInRange(fset, comments, gd.Pos(), gd.Specs[0].Pos())...)
		}
		recordSpecEmbeds(gd.Specs, patterns, out)
		return
	}
	groupPatterns := embedPatternsInRange(fset, comments, prevDeclEnd, gd.Pos())
	after := gd.Lparen
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			after = spec.End()
			continue
		}
		patterns := append(slices.Clone(groupPatterns), embedPatternsInRange(fset, comments, after, vs.Pos())...)
		recordSpecEmbeds([]ast.Spec{vs}, patterns, out)
		after = vs.End()
	}
}

func embedPatternsInRange(fset *token.FileSet, comments []*ast.CommentGroup, start, end token.Pos) []string {
	startLine := fset.PositionFor(start, false).Line
	var patterns []string
	for _, cg := range comments {
		if cg.Pos() <= start || cg.End() >= end {
			continue
		}
		for _, c := range cg.List {
			if fset.PositionFor(c.Pos(), false).Line <= startLine {
				continue
			}
			if rest, ok := strings.CutPrefix(c.Text, "//go:embed "); ok {
				patterns = append(patterns, embedPatterns(rest)...)
			}
		}
	}
	return patterns
}

func recordSpecEmbeds(specs []ast.Spec, patterns []string, out map[string][]string) {
	if len(patterns) == 0 {
		return
	}
	for _, spec := range specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, name := range vs.Names {
			out[name.Name] = append(out[name.Name], patterns...)
		}
	}
}

func embedPatterns(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		switch s[i] {
		case ' ', '\t':
			i++
		case '"', '`':
			q := s[i]
			j := i + 1
			for j < len(s) && s[j] != q {
				if q == '"' && s[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(s) {
				out = append(out, s[i+1:])
				return out
			}
			lit := s[i : j+1]
			if q == '"' {
				if u, err := strconv.Unquote(lit); err == nil {
					lit = u
				} else {
					lit = s[i+1 : j]
				}
			} else {
				lit = s[i+1 : j]
			}
			out = append(out, lit)
			i = j + 1
		default:
			j := i
			for j < len(s) && s[j] != ' ' && s[j] != '\t' {
				j++
			}
			out = append(out, s[i:j])
			i = j
		}
	}
	return out
}

// LintNoVarJSFiles runs the no-var lint over the given JavaScript files, for modules that do not
// live under a directory the walker covers: the registered behaviours.
func LintNoVarJSFiles(paths ...string) (*Result, error) {
	result := &Result{}
	for _, p := range paths {
		if err := scanJSFileForVar(p, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}
