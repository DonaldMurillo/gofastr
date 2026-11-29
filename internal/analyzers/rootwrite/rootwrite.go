// Package rootwrite reports a write under a caller-supplied root whose
// containment is lexical only: os.WriteFile, os.Create, os.Remove,
// os.Mkdir, os.MkdirAll, os.CreateTemp, a write-flag os.OpenFile or the
// destination of os.Rename, os.Link or os.Symlink on a path built under
// the root, directly or through a same-package write helper. A symlinked
// directory component leads such a write out of the root. Write through
// os.OpenRoot, or write the filepath.EvalSymlinks result after checking it
// is under the resolved root. It also reports a zip entry name assembled
// from a parameter with no path.Clean.
package rootwrite

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name:      "rootwrite",
	Doc:       "forbids writes under a root whose containment is lexical only: prefer os.OpenRoot (kernel-enforced containment), or write the filepath.EvalSymlinks result after checking it is under the resolved root; and path.Clean zip entry names",
	Run:       run,
	FactTypes: []analysis.Fact{new(symlinkGuard)},
}

type symlinkGuard struct{}

func (*symlinkGuard) AFact()         {}
func (*symlinkGuard) String() string { return "symlinkGuard" }

const writeMsg = "write under a root with lexical containment only: a symlinked directory component escapes the root undetected; write through os.OpenRoot, or write the filepath.EvalSymlinks result after checking it is under the resolved root"

func run(pass *analysis.Pass) (any, error) {
	pkgFuncs := pathflow.CollectFuncs(pass)
	isGuard := pathflow.SymlinkGuards(pass, func() analysis.Fact { return new(symlinkGuard) })
	helpers := writeHelpers(pass, pkgFuncs, isGuard)
	for _, fn := range pathflow.FuncsWithBodies(pass) {
		checkFunc(pass, fn, pkgFuncs, isGuard, helpers)
	}
	return nil, nil
}

func osSink(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr) (ast.Expr, bool) {
	switch pathflow.QualifiedFunc(pass, call.Fun) {
	case "os.WriteFile", "os.Create", "os.Remove":
		return pathflow.ArgAt(call, 0), true
	case "os.Mkdir", "os.MkdirAll", "os.CreateTemp":
		return pathflow.ArgAt(call, 0), false
	case "os.Rename", "os.Link", "os.Symlink":
		return pathflow.ArgAt(call, 1), true
	case "os.OpenFile":
		flags := pathflow.Resolve(pass, pathflow.ArgAt(call, 1), bound, 0)
		if pathflow.HasWriteFlag(flags) && !pathflow.FlagMentions(flags, "O_NOFOLLOW") {
			return pathflow.ArgAt(call, 0), true
		}
	}
	return nil, false
}

func sinksOf(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr, pkgFuncs map[string][]*ast.FuncDecl, helpers map[*ast.FuncDecl]map[int]bool) []pathflow.SinkArg {
	if p, leaf := osSink(pass, call, bound); p != nil {
		return []pathflow.SinkArg{{Path: p, Leaf: leaf}}
	}
	return pathflow.HelperSinkArgs(pass, call, pkgFuncs, helpers)
}

func writeHelpers(pass *analysis.Pass, pkgFuncs map[string][]*ast.FuncDecl, isGuard pathflow.GuardFunc) map[*ast.FuncDecl]map[int]bool {
	return pathflow.HelperSinkParams(pass, pkgFuncs, sinksOf, resolvedHere, isGuard)
}

func resolvedHere(pass *analysis.Pass, body *ast.BlockStmt, s pathflow.SinkArg, bound map[types.Object]ast.Expr, evals []*ast.CallExpr, isGuard pathflow.GuardFunc, sink ast.Node) bool {
	return pathflow.GuardsPath(pass, body, s.Path, bound, isGuard, sink) ||
		pathflow.SymlinkResolved(pass, s.Path, bound, evals, body, sink) ||
		(makesDir(pass, sink) && pathflow.ContainedParent(pass, s.Path, bound, body, sink)) ||
		(s.Leaf && pathflow.LstatLeafCheck(pass, body, s.Path, bound, sink))
}

func makesDir(pass *analysis.Pass, sink ast.Node) bool {
	call, ok := sink.(*ast.CallExpr)
	if !ok {
		return false
	}
	q := pathflow.QualifiedFunc(pass, call.Fun)
	return q == "os.Mkdir"
}

func callerParams(pass *analysis.Pass, fn *ast.FuncDecl) map[types.Object]bool {
	params := pathflow.ParamObjects(pass, fn)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		lit, ok := n.(*ast.FuncLit)
		if !ok || lit.Type.Params == nil {
			return true
		}
		for _, f := range lit.Type.Params.List {
			for _, name := range f.Names {
				if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
					params[obj] = true
				}
			}
		}
		return true
	})
	return params
}

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl, pkgFuncs map[string][]*ast.FuncDecl, isGuard pathflow.GuardFunc, helpers map[*ast.FuncDecl]map[int]bool) {
	bound := pathflow.PathBindings(pass, fn.Body)
	params := callerParams(pass, fn)
	pathflow.AddRangeVars(pass, fn.Body, bound, params)
	declParams := pathflow.ParamObjects(pass, fn)
	evals := pathflow.EvalSymlinkCalls(pass, fn.Body)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		for _, s := range sinksOf(pass, call, bound, pkgFuncs, helpers) {
			if s.Path == nil || resolvedHere(pass, fn.Body, s, bound, evals, isGuard, call) ||
				!pathflow.JoinsUnderRooty(pass, s.Path, bound, params, pkgFuncs, isGuard) {
				continue
			}
			if s.Helper != "" {
				pass.Reportf(call.Pos(), "%s (the write happens in %s)", writeMsg, s.Helper)
			} else {
				pass.Reportf(call.Pos(), "%s", writeMsg)
			}
			break
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if ok && (sel.Sel.Name == "Create" || sel.Sel.Name == "CreateHeader") && isZipWriter(pass, sel.X) {
			var name ast.Expr
			if sel.Sel.Name == "Create" {
				name = pathflow.ArgAt(call, 0)
			} else {
				name = headerName(pass, pathflow.ArgAt(call, 0), bound)
			}
			if name != nil && !cleanedEntryName(pass, name, bound) && composedFromParam(pass, name, bound, declParams) {
				pass.Reportf(call.Pos(),
					"zip entry name built from a parameter without path.Clean: an uncleaned name can place entries outside the target directory on extract; path.Clean and reject \"..\" segments")
			}
		}
		return true
	})
}

func cleanedEntryName(pass *analysis.Pass, name ast.Expr, bound map[types.Object]ast.Expr) bool {
	isClean := func(c *ast.CallExpr) bool {
		q := pathflow.QualifiedFunc(pass, c.Fun)
		return q == "path.Clean" || q == "path/filepath.Clean"
	}
	return pathflow.MentionsCall(pass, name, bound, isClean, 0)
}

func composedFromParam(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool) bool {
	e = pathflow.Resolve(pass, e, bound, 0)
	switch x := e.(type) {
	case *ast.BinaryExpr:
		return pathflow.MentionsParam(pass, x, bound, params, 0)
	case *ast.CallExpr:
		return pathflow.MentionsParam(pass, x, bound, params, 0)
	default:
		return false
	}
}

func headerName(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr) ast.Expr {
	e = pathflow.Resolve(pass, e, bound, 0)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = u.X
	}
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Name" {
			return kv.Value
		}
	}
	return nil
}

func isZipWriter(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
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
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "archive/zip" && obj.Name() == "Writer"
}
