package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

const envSettingPrefix = "GOFASTR_"

// envFile is one parsed Go file; dir is its package directory, relative to the root.
type envFile struct {
	rel, dir string
	syntax   *ast.File
	imports  map[string]string
}

// envRead is one call that reads a setting.
type envRead struct {
	name, dir, file string
	line            int
}

// envReader is a function that reads the variables a parameter names;
// rest is set when that parameter is variadic.
type envReader struct {
	param int
	rest  bool
}

// envList is a package-level list of names, with the file it is in.
type envList struct {
	file envFile
	lit  *ast.CompositeLit
}

// envScan holds what the reads resolve against, keyed by package directory
// and name.
type envScan struct {
	fset    *token.FileSet
	files   []envFile
	consts  map[string]string
	lists   map[string]envList
	readers map[string]envReader
}

// lintEnvReaders reports a GOFASTR_ variable that a second package of one
// program reads. An app's program is its own packages and the framework's.
func lintEnvReaders(root string) ([]finding, error) {
	scan, err := loadEnvFiles(root)
	if err != nil {
		return nil, err
	}
	scan.findReaders()
	byApp := map[string][]envRead{}
	for _, r := range scan.reads() {
		app := envApp(r.file)
		byApp[app] = append(byApp[app], r)
	}
	framework, out := secondReaders(nil, byApp[""])
	for app, reads := range byApp {
		if app != "" {
			_, more := secondReaders(framework, reads)
			out = append(out, more...)
		}
	}
	return out, nil
}

// secondReaders reports each read by a package other than the first that
// reads the setting, in base or in reads, and returns the first ones.
func secondReaders(base map[string]envRead, reads []envRead) (map[string]envRead, []finding) {
	first := map[string]envRead{}
	maps.Copy(first, base)
	var out []finding
	for _, r := range reads {
		prev, seen := first[r.name]
		switch {
		case !seen:
			first[r.name] = r
		case prev.dir != r.dir:
			out = append(out, finding{
				File: r.file,
				Line: r.line,
				Rule: "env-second-reader",
				Message: fmt.Sprintf("reads %s, which %s:%d reads too: two packages that read one setting come to disagree about it, so call one function from both (core/hostenv if a battery needs it)",
					r.name, prev.file, prev.line),
			})
		}
	}
	return first, out
}

// envApp names the app a file belongs to, or "" for the framework, whose
// readers every app also has.
func envApp(rel string) string {
	for _, dir := range []string{"examples/", "internal/testapps/"} {
		if rest, ok := strings.CutPrefix(rel, dir); ok {
			if name, _, ok := strings.Cut(rest, "/"); ok {
				return dir + name
			}
		}
	}
	return ""
}

func loadEnvFiles(root string) (*envScan, error) {
	module, err := envModule(root)
	if err != nil {
		return nil, err
	}
	scan := &envScan{fset: token.NewFileSet(), consts: map[string]string{}, lists: map[string]envList{}, readers: map[string]envReader{}}
	err = filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if file != root && !envShippedDir(file) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return nil
		}
		return scan.load(root, file, module)
	})
	return scan, err
}

// envShippedDir reports whether the files under dir are this module's code.
func envShippedDir(dir string) bool {
	name := filepath.Base(dir)
	if shouldSkipDir(name, false) || name == "testdata" || strings.HasPrefix(name, "_") {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err != nil
}

func (s *envScan) load(root, file, module string) error {
	syntax, err := parser.ParseFile(s.fset, file, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil // go-syntax reports it
	}
	rel, err := filepath.Rel(root, file)
	if err != nil {
		return err
	}
	rel = filepath.ToSlash(rel)
	s.add(envFile{rel: rel, dir: path.Dir(rel), syntax: syntax, imports: envImports(syntax, module)})
	return nil
}

func envModule(root string) (string, error) {
	body, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	for line := range strings.SplitSeq(string(body), "\n") {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.TrimSpace(name), nil
		}
	}
	return "", nil
}

// envImports maps the names a file gives its imports to "os" or to a
// package directory of this module.
func envImports(f *ast.File, module string) map[string]string {
	out := map[string]string{}
	for _, spec := range f.Imports {
		target, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(target)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if dir, ok := strings.CutPrefix(target, module+"/"); ok && module != "" {
			target = dir
		} else if target != "os" {
			continue
		}
		out[name] = target
	}
	return out
}

func (s *envScan) add(f envFile) {
	s.files = append(s.files, f)
	ast.Inspect(f.syntax, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if i >= len(spec.Values) {
				break
			}
			key := f.dir + "." + name.Name
			if v, ok := envLiteral(spec.Values[i]); ok {
				s.consts[key] = v
			}
			if lit, ok := spec.Values[i].(*ast.CompositeLit); ok {
				s.lists[key] = envList{f, lit}
			}
		}
		return true
	})
}

func envLiteral(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(lit.Value)
	return v, err == nil && strings.HasPrefix(v, envSettingPrefix)
}

// key names what an identifier or a selector refers to at package level.
func (f envFile) key(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return f.dir + "." + e.Name
	case *ast.SelectorExpr:
		if pkg, ok := e.X.(*ast.Ident); ok && f.imports[pkg.Name] != "" {
			return f.imports[pkg.Name] + "." + e.Sel.Name
		}
	}
	return ""
}

// envKeyDir is the package directory of a key.
func envKeyDir(key string) string { return key[:strings.LastIndexByte(key, '.')] }

// findReaders adds every function that hands one of its own parameters to
// a reader, until a pass adds none.
func (s *envScan) findReaders() {
	s.readers["os.Getenv"], s.readers["os.LookupEnv"] = envReader{}, envReader{}
	for known := 0; known != len(s.readers); {
		known = len(s.readers)
		for _, f := range s.files {
			s.findReadersIn(f)
		}
	}
}

func (s *envScan) findReadersIn(f envFile) {
	for _, decl := range f.syntax.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil {
			continue
		}
		if r, ok := s.forwards(f, fn); ok {
			s.readers[f.dir+"."+fn.Name.Name] = r
		}
	}
}

func (s *envScan) forwards(f envFile, fn *ast.FuncDecl) (envReader, bool) {
	params := map[string]envReader{}
	for _, field := range fn.Type.Params.List {
		_, rest := field.Type.(*ast.Ellipsis)
		for _, name := range field.Names {
			params[name.Name] = envReader{len(params), rest}
		}
	}
	for _, arg := range s.readArgs(f, fn) {
		if id, ok := arg.expr.(*ast.Ident); ok {
			if r, ok := params[id.Name]; ok {
				return r, true
			}
		}
	}
	return envReader{}, false
}

// envArg is an expression that names what a call reads, with the package
// of the reader it calls.
type envArg struct {
	expr   ast.Expr
	call   token.Pos
	reader string
}

// envName is a setting's name, with the package of its constant or "".
type envName struct{ value, dir string }

// readArgs returns what the calls of readers in decl name. A loop variable
// stands for the list it ranges over.
func (s *envScan) readArgs(f envFile, decl ast.Decl) []envArg {
	loops := map[string]ast.Expr{}
	var out []envArg
	ast.Inspect(decl, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.RangeStmt:
			if id, ok := n.Value.(*ast.Ident); ok {
				loops[id.Name] = n.X
			}
		case *ast.CallExpr:
			callee := f.key(n.Fun)
			for _, arg := range s.namedBy(callee, n.Args) {
				if id, ok := arg.(*ast.Ident); ok && loops[id.Name] != nil {
					arg = loops[id.Name]
				}
				out = append(out, envArg{arg, n.Pos(), envKeyDir(callee)})
			}
		}
		return true
	})
	return out
}

// namedBy returns the arguments that name what callee reads, if it reads.
func (s *envScan) namedBy(callee string, args []ast.Expr) []ast.Expr {
	r, ok := s.readers[callee]
	if !ok || r.param >= len(args) {
		return nil
	}
	if r.rest {
		return args[r.param:]
	}
	return args[r.param : r.param+1]
}

// reads lists every read of a setting. A package that declares both the
// name and the function that reads it is the reader, not its callers.
func (s *envScan) reads() []envRead {
	var out []envRead
	for _, f := range s.files {
		for _, decl := range f.syntax.Decls {
			for _, arg := range s.readArgs(f, decl) {
				for _, name := range s.names(f, arg.expr) {
					dir := f.dir
					if name.dir == arg.reader {
						dir = arg.reader
					}
					out = append(out, envRead{name: name.value, dir: dir, file: f.rel, line: s.fset.Position(arg.call).Line})
				}
			}
		}
	}
	return out
}

// names returns the settings e spells: a literal, a constant or a list.
func (s *envScan) names(f envFile, e ast.Expr) []envName {
	if v, ok := envLiteral(e); ok {
		return []envName{{value: v}}
	}
	if lit, ok := e.(*ast.CompositeLit); ok {
		var out []envName
		for _, elt := range lit.Elts {
			out = append(out, s.names(f, elt)...)
		}
		return out
	}
	key := f.key(e)
	if v := s.consts[key]; v != "" {
		return []envName{{v, envKeyDir(key)}}
	}
	if list, ok := s.lists[key]; ok {
		return s.names(list.file, list.lit)
	}
	return nil
}
