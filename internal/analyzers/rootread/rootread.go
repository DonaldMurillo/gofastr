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

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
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
	pkgFuncs := pathflow.CollectFuncs(pass)
	isGuard := pathflow.SymlinkGuards(pass, func() analysis.Fact { return new(symlinkGuard) })
	helpers := readHelpers(pass, pkgFuncs, isGuard)
	for _, fn := range pathflow.FuncsWithBodies(pass) {
		checkFunc(pass, fn, pkgFuncs, isGuard, helpers)
	}
	return nil, nil
}

func osReadSink(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr) ast.Expr {
	switch pathflow.QualifiedFunc(pass, call.Fun) {
	case "os.Open", "os.ReadFile", "os.ReadDir", "os.Stat":
		return pathflow.ArgAt(call, 0)
	case "os.OpenFile":
		flags := pathflow.Resolve(pass, pathflow.ArgAt(call, 1), bound, 0)
		if !pathflow.HasWriteFlag(flags) && !pathflow.FlagMentions(flags, "O_NOFOLLOW") {
			return pathflow.ArgAt(call, 0)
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

func readHelpers(pass *analysis.Pass, pkgFuncs map[string][]*ast.FuncDecl, isGuard pathflow.GuardFunc) map[*ast.FuncDecl]map[int]bool {
	return pathflow.HelperSinkParams(pass, pkgFuncs, readSinksOf, resolvedReadHere, isGuard)
}

func resolvedReadHere(pass *analysis.Pass, body *ast.BlockStmt, s pathflow.SinkArg, bound map[types.Object]ast.Expr, evals []*ast.CallExpr, isGuard pathflow.GuardFunc, sink ast.Node) bool {
	return pathflow.GuardsPath(pass, body, s.Path, bound, isGuard, sink) ||
		pathflow.SymlinkResolved(pass, s.Path, bound, evals, body, sink)
}

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl, pkgFuncs map[string][]*ast.FuncDecl, isGuard pathflow.GuardFunc, helpers map[*ast.FuncDecl]map[int]bool) {
	bound := pathflow.PathBindings(pass, fn.Body)
	evals := pathflow.EvalSymlinkCalls(pass, fn.Body)
	parents := dominance.Parents(fn.Body)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}

		params, httpServing := scopeOf(pass, call, parents, fn, bound)

		for _, s := range readSinksOf(pass, call, bound, pkgFuncs, helpers) {
			if s.Path == nil || resolvedReadHere(pass, fn.Body, s, bound, evals, isGuard, call) ||
				!pathflow.JoinsUnderRooty(pass, s.Path, bound, params, pkgFuncs, isGuard) {
				continue
			}
			if s.Helper != "" {
				pass.Reportf(call.Pos(), "%s (the read happens in %s)", readMsg, s.Helper)
			} else {
				pass.Reportf(call.Pos(), "%s", readMsg)
			}
			break
		}

		if recv, name := fsReadSink(pass, call); recv != nil && httpServing &&
			callerSuppliedFS(pass, recv, bound, params) &&
			!pathflow.GuardsPath(pass, fn.Body, name, bound, isGuard, call) &&
			pathflow.MentionsParam(pass, name, bound, params, 0) {
			pass.Reportf(call.Pos(), "%s", readMsg)
		}
		return true
	})
}

func scopeOf(pass *analysis.Pass, call ast.Node, parents map[ast.Node]ast.Node, fn *ast.FuncDecl, bound map[types.Object]ast.Expr) (map[types.Object]bool, bool) {
	params := map[types.Object]bool{}
	serving := false
	for cur := ast.Node(call); cur != nil; {
		p, ok := parents[cur]
		if !ok || p == nil {
			break
		}
		if lit, ok := p.(*ast.FuncLit); ok && lit.Type != nil && lit.Type.Params != nil {
			serving = serving || fieldListServesHTTP(pass, lit.Type.Params)
			collectParams(pass, lit.Type.Params, params)
		}
		if p == fn.Body {
			break
		}
		cur = p
	}
	collectParams(pass, fn.Type.Params, params)
	pathflow.AddRangeVars(pass, fn.Body, bound, params)
	if fn.Type.Params != nil && fieldListServesHTTP(pass, fn.Type.Params) {
		serving = true
	}
	return params, serving
}

func collectParams(pass *analysis.Pass, list *ast.FieldList, out map[types.Object]bool) {
	if list == nil {
		return
	}
	for _, f := range list.List {
		for _, name := range f.Names {
			if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
				out[obj] = true
			}
		}
	}
}

func fieldListServesHTTP(pass *analysis.Pass, list *ast.FieldList) bool {
	for _, f := range list.List {
		for _, name := range f.Names {
			obj, ok := pass.TypesInfo.ObjectOf(name).(*types.Var)
			if ok && isHTTPType(obj.Type()) {
				return true
			}
		}
	}
	return false
}

func fsReadSink(pass *analysis.Pass, call *ast.CallExpr) (recv, name ast.Expr) {
	switch pathflow.QualifiedFunc(pass, call.Fun) {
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
	if isDiskFSType(pass, pass.TypesInfo.TypeOf(sel.X)) {
		return sel.X, call.Args[0]
	}
	return nil, nil
}

func isDiskFSType(pass *analysis.Pass, t types.Type) bool {
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil {
		return false
	}
	switch obj.Pkg().Path() + "." + obj.Name() {
	case "io/fs.FS", "net/http.Dir":
		return true
	}
	return false
}

func callerSuppliedFS(pass *analysis.Pass, recv ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool) bool {
	switch x := recv.(type) {
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(x)
		if v, ok := obj.(*types.Var); ok && params[obj] && !v.IsField() {
			return true
		}
		b, ok := bound[obj]
		if !ok {
			return false
		}
		call, ok := b.(*ast.CallExpr)
		if !ok {
			return false
		}
		switch pathflow.QualifiedFunc(pass, call.Fun) {
		case "os.DirFS", "net/http.Dir":
			for _, a := range call.Args {
				if pathflow.MentionsParam(pass, a, bound, params, 0) {
					return true
				}
			}
		}
		return false
	case *ast.SelectorExpr:
		obj := pass.TypesInfo.ObjectOf(x.Sel)
		v, ok := obj.(*types.Var)
		return ok && v.IsField()
	default:
		return false
	}
}

func isHTTPType(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil {
		return false
	}
	return obj.Pkg().Path() == "net/http" && (obj.Name() == "Request" || obj.Name() == "ResponseWriter")
}
