// Package setupexit reports the two ways a setup error in a package main
// that hands the process to framework.Main or framework.MainFunc fails to
// reach it: a process exit outside func main, and a call statement in
// setup code that drops the error it returns.
package setupexit

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

const frameworkPath = "github.com/DonaldMurillo/gofastr/framework"

var Analyzer = &analysis.Analyzer{
	Name: "setupexit",
	Doc:  "report log.Fatal, os.Exit and syscall.Exit outside func main, and call statements in setup code that drop an error, in an app run by framework.Main or framework.MainFunc",
	Run:  run,
}

type span struct{ from, to token.Pos }

func (s span) holds(p token.Pos) bool { return s.from <= p && p < s.to }

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Name() != "main" || !handsOff(pass) {
		return nil, nil
	}
	body, lits := mainBody(pass)
	if body == nil {
		return nil, nil
	}
	reportExits(pass, body, lits)
	reportDroppedErrors(pass, setupBodies(pass))
	return nil, nil
}

func reportExits(pass *analysis.Pass, body *span, lits []span) {
	var hits []*ast.Ident
	for id, obj := range pass.TypesInfo.Uses {
		if isExit(obj) && !inMain(id.Pos(), body, lits) && !inTestFile(pass, id.Pos()) {
			hits = append(hits, id)
		}
	}
	slices.SortFunc(hits, func(a, b *ast.Ident) int { return cmp.Compare(a.Pos(), b.Pos()) })
	for _, id := range hits {
		obj := pass.TypesInfo.Uses[id]
		pass.Reportf(id.Pos(), "%s.%s outside func main ends the process before framework.MainFunc can report the error: return the error to main instead", obj.Pkg().Name(), obj.Name())
	}
}

// setupBodies returns the bodies setup runs: func main's, the build
// function's handed to framework.Main or MainFunc (a declared function or
// a literal), and those of the package's functions they call directly,
// transitively. A function literal inside them is not followed, since a
// handler or hook it builds runs later, if at all.
func setupBodies(pass *analysis.Pass) []*ast.BlockStmt {
	decls := map[*types.Func]*ast.FuncDecl{}
	var files []*ast.File
	var bodies []*ast.BlockStmt
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		files = append(files, f)
		if main := indexDecls(pass, f, decls); main != nil {
			bodies = append(bodies, main)
		}
	}
	// Every file is indexed before any argument is resolved, so a build
	// function declared in a later file than the MainFunc call is found.
	for _, f := range files {
		bodies = append(bodies, buildArgs(pass, f, decls)...)
	}
	return reachable(pass, bodies, decls)
}

// indexDecls adds f's function declarations to decls and returns func
// main's body if f declares it.
func indexDecls(pass *analysis.Pass, f *ast.File, decls map[*types.Func]*ast.FuncDecl) *ast.BlockStmt {
	var main *ast.BlockStmt
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		if fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func); ok {
			decls[fn] = fd
		}
		if fd.Recv == nil && fd.Name.Name == "main" {
			main = fd.Body
		}
	}
	return main
}

// buildArgs returns the bodies of the functions f hands to framework.Main
// or MainFunc as arguments.
func buildArgs(pass *analysis.Pass, f *ast.File, decls map[*types.Func]*ast.FuncDecl) []*ast.BlockStmt {
	var bodies []*ast.BlockStmt
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !isFrameworkMain(typeutil.Callee(pass.TypesInfo, call)) {
			return true
		}
		for _, arg := range call.Args {
			if body := funcBody(pass, ast.Unparen(arg), decls); body != nil {
				bodies = append(bodies, body)
			}
		}
		return true
	})
	return bodies
}

func funcBody(pass *analysis.Pass, e ast.Expr, decls map[*types.Func]*ast.FuncDecl) *ast.BlockStmt {
	if lit, ok := e.(*ast.FuncLit); ok {
		return lit.Body
	}
	var id *ast.Ident
	switch x := e.(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	}
	if id == nil {
		return nil
	}
	if fn, ok := pass.TypesInfo.Uses[id].(*types.Func); ok && decls[fn] != nil {
		return decls[fn].Body
	}
	return nil
}

// reachable adds to roots the bodies of the package's functions they call
// directly, transitively, without entering function literals.
func reachable(pass *analysis.Pass, roots []*ast.BlockStmt, decls map[*types.Func]*ast.FuncDecl) []*ast.BlockStmt {
	seen := map[*ast.BlockStmt]bool{}
	var out []*ast.BlockStmt
	for len(roots) > 0 {
		body := roots[0]
		roots = roots[1:]
		if seen[body] {
			continue
		}
		seen[body] = true
		out = append(out, body)
		roots = append(roots, callees(pass, body, decls)...)
	}
	return out
}

// callees returns the bodies body runs as it goes: those of the package's
// functions it calls directly, and of the function literals it calls on
// the spot or defers. A literal started with go runs beside setup, so its
// error has no way back and it is not followed.
func callees(pass *analysis.Pass, body *ast.BlockStmt, decls map[*types.Func]*ast.FuncDecl) []*ast.BlockStmt {
	var out []*ast.BlockStmt
	started := map[*ast.CallExpr]bool{}
	inspectOwn(body, func(n ast.Node) {
		switch x := n.(type) {
		case *ast.GoStmt:
			started[x.Call] = true
		case *ast.CallExpr:
			if lit, ok := ast.Unparen(x.Fun).(*ast.FuncLit); ok && !started[x] {
				out = append(out, lit.Body)
			} else if fd := decls[typeutil.StaticCallee(pass.TypesInfo, x)]; fd != nil {
				out = append(out, fd.Body)
			}
		}
	})
	return out
}

// inspectOwn visits the nodes of body outside the function literals in it.
func inspectOwn(body *ast.BlockStmt, visit func(ast.Node)) {
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if n != nil {
			visit(n)
		}
		return true
	})
}

// reportDroppedErrors reports each call statement in the setup bodies
// whose last result is an error, in source order.
func reportDroppedErrors(pass *analysis.Pass, bodies []*ast.BlockStmt) {
	var hits []*ast.CallExpr
	for _, body := range bodies {
		inspectOwn(body, func(n ast.Node) {
			if st, ok := n.(*ast.ExprStmt); ok {
				if call, ok := ast.Unparen(st.X).(*ast.CallExpr); ok && dropsError(pass, call) {
					hits = append(hits, call)
				}
			}
		})
	}
	slices.SortFunc(hits, func(a, b *ast.CallExpr) int { return cmp.Compare(a.Pos(), b.Pos()) })
	for _, call := range hits {
		pass.Reportf(call.Pos(), "%s drops the error it returns: setup must return it so framework.MainFunc can report it", types.ExprString(call.Fun))
	}
}

func dropsError(pass *analysis.Pass, call *ast.CallExpr) bool {
	t := pass.TypesInfo.TypeOf(call)
	if tuple, ok := t.(*types.Tuple); ok {
		if tuple.Len() == 0 {
			return false
		}
		t = tuple.At(tuple.Len() - 1).Type()
	}
	if t == nil || !types.Identical(t, types.Universe.Lookup("error").Type()) {
		return false
	}
	return !neverFails(pass, call)
}

// neverFails reports whether the call's error has nowhere useful to go or
// is always nil: an fmt Print function, an fmt Fprint function writing to
// os.Stdout or os.Stderr, or the Write, WriteByte, WriteRune or
// WriteString method of strings.Builder or bytes.Buffer.
func neverFails(pass *analysis.Pass, call *ast.CallExpr) bool {
	fn, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Func)
	if !ok || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "fmt":
		if strings.HasPrefix(fn.Name(), "Fprint") {
			return len(call.Args) > 0 && isStdStream(pass, call.Args[0])
		}
		return strings.HasPrefix(fn.Name(), "Print")
	case "strings", "bytes":
		return isBufferWrite(fn)
	}
	return false
}

// isStdStream reports whether e is os.Stdout or os.Stderr, written as a
// selector or, under a dot import of os, as a bare name.
func isStdStream(pass *analysis.Pass, e ast.Expr) bool {
	var id *ast.Ident
	switch x := ast.Unparen(e).(type) {
	case *ast.SelectorExpr:
		id = x.Sel
	case *ast.Ident:
		id = x
	default:
		return false
	}
	v, ok := pass.TypesInfo.Uses[id].(*types.Var)
	return ok && v.Pkg() != nil && v.Pkg().Path() == "os" && (v.Name() == "Stdout" || v.Name() == "Stderr")
}

func isBufferWrite(fn *types.Func) bool {
	switch fn.Name() {
	case "Write", "WriteByte", "WriteRune", "WriteString":
	default:
		return false
	}
	recv := fn.Signature().Recv()
	if recv == nil {
		return false
	}
	ptr, ok := recv.Type().(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := ptr.Elem().(*types.Named)
	return ok && (named.Obj().Name() == "Builder" || named.Obj().Name() == "Buffer")
}

// handsOff reports whether code of the package outside its _test.go files
// refers to framework.Main or framework.MainFunc, called from main, from a
// function main calls, or taken as a value.
func handsOff(pass *analysis.Pass) bool {
	for id, obj := range pass.TypesInfo.Uses {
		if isFrameworkMain(obj) && !inTestFile(pass, id.Pos()) {
			return true
		}
	}
	return false
}

// mainBody returns the span of func main's body and the spans of the
// function literals inside it.
func mainBody(pass *analysis.Pass) (*span, []span) {
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Name.Name != "main" || fd.Body == nil {
				continue
			}
			return &span{fd.Body.Pos(), fd.Body.End()}, literalSpans(fd.Body)
		}
	}
	return nil, nil
}

// literalSpans returns the spans of the function literals in main's body,
// except a literal main defers directly: it runs as main returns, so main
// owns its exit.
func literalSpans(body *ast.BlockStmt) []span {
	deferred := map[*ast.FuncLit]bool{}
	var lits []span
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.DeferStmt:
			if lit, ok := ast.Unparen(x.Call.Fun).(*ast.FuncLit); ok {
				deferred[lit] = true
			}
		case *ast.FuncLit:
			if !deferred[x] {
				lits = append(lits, span{x.Pos(), x.End()})
			}
		}
		return true
	})
	return lits
}

func isFrameworkMain(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != frameworkPath {
		return false
	}
	return fn.Name() == "Main" || fn.Name() == "MainFunc"
}

func isExit(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "os", "syscall":
		return fn.Name() == "Exit"
	case "log":
		switch fn.Name() {
		case "Fatal", "Fatalf", "Fatalln":
			return true
		}
	}
	return false
}

func inMain(p token.Pos, body *span, lits []span) bool {
	if !body.holds(p) {
		return false
	}
	for _, l := range lits {
		if l.holds(p) {
			return false
		}
	}
	return true
}

func inTestFile(pass *analysis.Pass, p token.Pos) bool {
	for _, f := range pass.Files {
		if f.FileStart <= p && p < f.FileEnd {
			return pathflow.IsTestFile(pass, f)
		}
	}
	return true
}
