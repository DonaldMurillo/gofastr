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
	"slices"
	"strconv"
	"strings"
)

const envSettingPrefix = "GOFASTR_"

// envFile is one parsed Go file; dir is its package directory.
type envFile struct {
	rel, dir string
	syntax   *ast.File
	imports  map[string]string
}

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

type envList struct {
	file envFile
	lit  *ast.CompositeLit
}

// envScan keys its maps by package directory and name.
type envScan struct {
	fset    *token.FileSet
	files   []envFile
	consts  map[string]string
	same    map[string]string // a name declared as another one, by key
	lists   map[string]envList
	readers map[string][]envReader // by function, one per parameter it reads
}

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

// envApp names the app a file belongs to, or "" for the framework.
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
	scan := &envScan{fset: token.NewFileSet(), consts: map[string]string{}, same: map[string]string{}, lists: map[string]envList{}, readers: map[string][]envReader{}}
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
	for _, decl := range f.syntax.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok {
			for _, spec := range gen.Specs {
				s.declare(f, spec)
			}
		}
	}
}

func (s *envScan) declare(f envFile, spec ast.Spec) {
	values, ok := spec.(*ast.ValueSpec)
	if !ok {
		return
	}
	for i, name := range values.Names {
		if i >= len(values.Values) {
			break
		}
		key := f.dir + "." + name.Name
		if v, ok := envLiteral(values.Values[i]); ok {
			s.consts[key] = v
		} else if other := f.key(values.Values[i]); other != "" {
			s.same[key] = other
		}
		if lit, ok := values.Values[i].(*ast.CompositeLit); ok {
			s.lists[key] = envList{f, lit}
		}
	}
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

func envKeyDir(key string) string { return key[:strings.LastIndexByte(key, '.')] }

// findReaders adds the functions that forward a parameter to a reader.
func (s *envScan) findReaders() {
	s.readers["os.Getenv"], s.readers["os.LookupEnv"] = []envReader{{}}, []envReader{{}}
	for more := true; more; {
		more = false
		for _, f := range s.files {
			more = s.findReadersIn(f) || more
		}
	}
}

func (s *envScan) findReadersIn(f envFile) (more bool) {
	for _, decl := range f.syntax.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		key := f.dir + "." + fn.Name.Name
		for _, arg := range s.readArgs(f, fn) {
			if p, ok := arg.expr.(envParam); ok && !slices.Contains(s.readers[key], p.envReader) {
				s.readers[key], more = append(s.readers[key], p.envReader), true
			}
		}
	}
	return more
}

// envArg is an expression that names what a call reads, with the package
// of the reader it calls.
type envArg struct {
	expr   ast.Expr
	call   token.Pos
	reader string
}

// envName is a setting's name, with the packages that declare a constant for it on the way to the literal.
type envName struct {
	value string
	dirs  []string
}

type envParam struct {
	*ast.Ident
	envReader
}

// envScope holds what each local name stands for, or nil: a loop variable for its list, a parameter for an envParam.
type envScope map[string]ast.Expr

func (names envScope) value(e ast.Expr) ast.Expr {
	switch e := e.(type) {
	case *ast.Ident:
		if v, local := names[e.Name]; local {
			return v
		}
	case *ast.CompositeLit:
		lit := *e
		lit.Elts = nil
		for _, elt := range e.Elts {
			if v := names.value(elt); v != nil {
				lit.Elts = append(lit.Elts, v)
			}
		}
		return &lit
	}
	return e
}

func (names envScope) bind(name ast.Expr, value ast.Expr) {
	if id, ok := name.(*ast.Ident); ok {
		names[id.Name] = value
	}
}

func (names envScope) bindAll(left, right []ast.Expr) {
	values := make([]ast.Expr, len(left))
	if len(left) == len(right) {
		for i, e := range right {
			values[i] = names.value(e)
		}
	}
	for i, name := range left {
		names.bind(name, values[i])
	}
}

func envParams(fn *ast.FuncDecl) envScope {
	names, at := envScope{}, 0
	for _, field := range fn.Type.Params.List {
		_, rest := field.Type.(*ast.Ellipsis)
		for _, name := range field.Names {
			names[name.Name] = envParam{name, envReader{at, rest}}
			at++
		}
	}
	return names
}

type envWalk struct {
	scan *envScan
	file envFile
	args []envArg
}

func (s *envScan) readArgs(f envFile, decl ast.Decl) []envArg {
	w := &envWalk{scan: s, file: f}
	if fn, ok := decl.(*ast.FuncDecl); !ok {
		w.walk(decl, envScope{})
	} else if fn.Body != nil {
		w.walk(fn.Body, envParams(fn))
	}
	return w.args
}

// walk reads n, whose names are in scope until it ends.
func (w *envWalk) walk(n ast.Node, names envScope) {
	ast.Inspect(n, func(c ast.Node) bool {
		if c != n && envOpensScope(c) {
			w.walk(c, maps.Clone(names))
			return false
		}
		if w.declares(c, names) {
			return false
		}
		if call, ok := c.(*ast.CallExpr); ok {
			w.call(call, names)
		}
		return true
	})
}

func envOpensScope(n ast.Node) bool {
	switch n.(type) {
	case *ast.BlockStmt, *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.CaseClause, *ast.CommClause:
		return true
	}
	return false
}

// declares reads all of c when c declares names.
func (w *envWalk) declares(c ast.Node, names envScope) bool {
	switch c := c.(type) {
	case *ast.ValueSpec:
		left := make([]ast.Expr, len(c.Names))
		for i, name := range c.Names {
			left[i] = name
		}
		w.assign(left, c.Values, names)
	case *ast.AssignStmt:
		w.assign(c.Lhs, c.Rhs, names)
	case *ast.RangeStmt:
		w.walk(c.X, names)
		in := maps.Clone(names)
		for _, e := range []ast.Expr{c.Key, c.Value} {
			if e != nil {
				w.walk(e, names)
			}
		}
		in.bind(c.Key, nil)
		in.bind(c.Value, names.value(c.X))
		w.walk(c.Body, in)
	case *ast.FuncLit:
		in := maps.Clone(names)
		for _, field := range c.Type.Params.List {
			for _, name := range field.Names {
				in.bind(name, nil)
			}
		}
		w.walk(c.Body, in)
	default:
		return false
	}
	return true
}

func (w *envWalk) assign(left, right []ast.Expr, names envScope) {
	for _, e := range slices.Concat(right, left) {
		w.walk(e, names)
	}
	names.bindAll(left, right)
}

// hides reports whether a local name stands in front of the function e names.
func (names envScope) hides(e ast.Expr) bool {
	if sel, ok := e.(*ast.SelectorExpr); ok {
		e = sel.X
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	_, local := names[id.Name]
	return local
}

func (w *envWalk) call(n *ast.CallExpr, names envScope) {
	if names.hides(n.Fun) {
		return
	}
	callee := w.file.key(n.Fun)
	for _, r := range w.scan.readers[callee] {
		args := n.Args[min(r.param, len(n.Args)):]
		if !r.rest {
			args = args[:min(1, len(args))]
		}
		for _, arg := range args {
			if e := names.value(arg); e != nil {
				w.args = append(w.args, envArg{e, n.Pos(), envKeyDir(callee)})
			}
		}
	}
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
					if slices.Contains(name.dirs, arg.reader) {
						dir = arg.reader
					}
					out = append(out, envRead{name: name.value, dir: dir, file: f.rel, line: s.fset.Position(arg.call).Line})
				}
			}
		}
	}
	return out
}

// declared follows key through names declared as one another, and lists their packages.
func (s *envScan) declared(key string) (last string, dirs []string) {
	seen := map[string]bool{}
	for ; key != "" && !seen[key]; key = s.same[key] {
		seen[key], last = true, key
		dirs = append(dirs, envKeyDir(key))
	}
	return last, dirs
}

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
	key, dirs := s.declared(f.key(e))
	if v := s.consts[key]; v != "" {
		return []envName{{v, dirs}}
	}
	if list, ok := s.lists[key]; ok {
		return s.names(list.file, list.lit)
	}
	return nil
}
