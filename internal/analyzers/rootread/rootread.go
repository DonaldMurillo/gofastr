// Package rootread reports a read under a caller-supplied root whose
// containment is lexical only: os.Open, os.ReadFile, os.ReadDir, os.Stat
// or a read-only os.OpenFile on a path built under the root, directly or
// one same-package helper deep, and an fs.FS read of a request-named file
// on a caller-supplied fs in a scope that serves HTTP. A symlinked
// directory component leads such a read out of the root. Read through
// os.OpenRoot, or read the filepath.EvalSymlinks result after checking it
// is under the resolved root, or open the leaf with O_NOFOLLOW.
package rootread

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name:      "rootread",
	Doc:       "forbids reads under a root whose containment is lexical only: prefer os.OpenRoot (kernel-enforced containment), or read the filepath.EvalSymlinks result after checking it is under the resolved root, or open the leaf with O_NOFOLLOW",
	Run:       run,
	FactTypes: []analysis.Fact{new(symlinkGuard)},
}

type symlinkGuard struct{}

func (*symlinkGuard) AFact()         {}
func (*symlinkGuard) String() string { return "symlinkGuard" }

const readMsg = "read under a root with lexical containment only: a symlinked directory component escapes the root undetected; read through os.OpenRoot, or read the filepath.EvalSymlinks result after checking it is under the resolved root, or open the leaf with O_NOFOLLOW"

func run(pass *analysis.Pass) (any, error) {
	pkgFuncs := astx.CollectFuncs(pass)
	isGuard := pathflow.SymlinkGuards(pass, func() analysis.Fact { return new(symlinkGuard) })
	helpers := pathflow.HelperSinkParams(pass, pkgFuncs, readSinksOf, resolvedReadHere, isGuard)
	for _, fn := range astx.FuncsWithBodies(pass) {
		checkFunc(pass, fn, pkgFuncs, isGuard, helpers)
	}
	return nil, nil
}

func osReadSink(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr) ast.Expr {
	switch astx.QualifiedFunc(pass, call.Fun) {
	case "os.Open", "os.ReadFile", "os.ReadDir", "os.Stat":
		return astx.ArgAt(call, 0)
	case "os.OpenFile":
		flags := pathflow.Resolve(pass, astx.ArgAt(call, 1), bound, 0)
		if !pathflow.HasWriteFlag(flags) && !pathflow.FlagMentions(flags, "O_NOFOLLOW") {
			return astx.ArgAt(call, 0)
		}
	}
	return nil
}

func readSinksOf(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr, pkgFuncs map[string][]*ast.FuncDecl, helpers map[*ast.FuncDecl]map[int]bool) []pathflow.SinkArg {
	if p := osReadSink(pass, call, bound); p != nil {
		return []pathflow.SinkArg{{Path: p}}
	}
	return pathflow.HelperSinkArgs(pass, call, pkgFuncs, helpers)
}

func resolvedReadHere(pass *analysis.Pass, body *ast.BlockStmt, s pathflow.SinkArg, bound map[types.Object]ast.Expr, isGuard pathflow.GuardFunc, sink ast.Node) bool {
	return pathflow.GuardsPath(pass, body, s.Path, bound, isGuard, sink) ||
		pathflow.SymlinkResolved(pass, s.Path, bound, body, sink)
}

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl, pkgFuncs map[string][]*ast.FuncDecl, isGuard pathflow.GuardFunc, helpers map[*ast.FuncDecl]map[int]bool) {
	bound := pathflow.PathBindings(pass, fn.Body)
	parents := dominance.Parents(fn.Body)
	params := pathflow.CallerParams(pass, fn, bound)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		pathflow.ReportSink(pass, fn.Body, call, bound, params, pkgFuncs, isGuard, helpers, readSinksOf, resolvedReadHere, "read", readMsg)
		checkFSReadSink(pass, fn, call, parents, bound, params, isGuard)
		return true
	})
}

func checkFSReadSink(pass *analysis.Pass, fn *ast.FuncDecl, call *ast.CallExpr, parents map[ast.Node]ast.Node, bound map[types.Object]ast.Expr, params map[types.Object]bool, isGuard pathflow.GuardFunc) {
	recv, name := fsReadSink(pass, call)
	if recv == nil || !servesHTTP(pass, call, parents, fn) {
		return
	}
	if callerSuppliedFS(pass, recv, bound, params) &&
		!pathflow.GuardsPath(pass, fn.Body, name, bound, isGuard, call) &&
		pathflow.MentionsParam(pass, name, bound, params, 0) {
		pass.Reportf(call.Pos(), "%s", readMsg)
	}
}

func servesHTTP(pass *analysis.Pass, call ast.Node, parents map[ast.Node]ast.Node, fn *ast.FuncDecl) bool {
	if fieldListServesHTTP(pass, fn.Type.Params) {
		return true
	}
	for cur := call; cur != nil; {
		p := parents[cur]
		if p == nil || p == fn.Body {
			return false
		}
		if lit, ok := p.(*ast.FuncLit); ok && lit.Type != nil && fieldListServesHTTP(pass, lit.Type.Params) {
			return true
		}
		cur = p
	}
	return false
}

func fieldListServesHTTP(pass *analysis.Pass, list *ast.FieldList) bool {
	if list == nil {
		return false
	}
	for _, f := range list.List {
		for _, name := range f.Names {
			obj, ok := pass.TypesInfo.ObjectOf(name).(*types.Var)
			if ok && (httpshape.IsRequest(obj.Type()) || httpshape.IsResponseWriter(obj.Type())) {
				return true
			}
		}
	}
	return false
}

func fsReadSink(pass *analysis.Pass, call *ast.CallExpr) (recv, name ast.Expr) {
	switch astx.QualifiedFunc(pass, call.Fun) {
	case "io/fs.ReadFile", "io/fs.Stat", "io/fs.ReadDir":
		if len(call.Args) >= 2 {
			return call.Args[0], call.Args[1]
		}
		return nil, nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Open" || len(call.Args) != 1 {
		return nil, nil
	}
	t := pass.TypesInfo.TypeOf(sel.X)
	if astx.IsNamedDeref(t, "io/fs", "FS") || astx.IsNamedDeref(t, "net/http", "Dir") {
		return sel.X, call.Args[0]
	}
	return nil, nil
}

func callerSuppliedFS(pass *analysis.Pass, recv ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool) bool {
	switch x := recv.(type) {
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(x)
		if v, ok := obj.(*types.Var); ok && params[obj] && !v.IsField() {
			return true
		}
		return dirFSCallFromParam(pass, bound[obj], bound, params)
	case *ast.SelectorExpr:
		return astx.FieldOf(pass, x) != nil
	}
	return false
}

func dirFSCallFromParam(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	q := astx.QualifiedFunc(pass, call.Fun)
	if q != "os.DirFS" && q != "net/http.Dir" {
		return false
	}
	for _, a := range call.Args {
		if pathflow.MentionsParam(pass, a, bound, params, 0) {
			return true
		}
	}
	return false
}
