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

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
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
	pkgFuncs := astx.CollectFuncs(pass)
	isGuard := pathflow.SymlinkGuards(pass, func() analysis.Fact { return new(symlinkGuard) })
	helpers := pathflow.HelperSinkParams(pass, pkgFuncs, sinksOf, resolvedHere, isGuard)
	for _, fn := range astx.FuncsWithBodies(pass) {
		checkFunc(pass, fn, pkgFuncs, isGuard, helpers)
	}
	return nil, nil
}

func osSink(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr) (ast.Expr, bool) {
	switch astx.QualifiedFunc(pass, call.Fun) {
	case "os.WriteFile", "os.Create", "os.Remove":
		return astx.ArgAt(call, 0), true
	case "os.Mkdir", "os.MkdirAll", "os.CreateTemp":
		return astx.ArgAt(call, 0), false
	case "os.Rename", "os.Link", "os.Symlink":
		return astx.ArgAt(call, 1), true
	case "os.OpenFile":
		flags := pathflow.Resolve(pass, astx.ArgAt(call, 1), bound, 0)
		if pathflow.HasWriteFlag(flags) && !pathflow.FlagMentions(flags, "O_NOFOLLOW") {
			return astx.ArgAt(call, 0), true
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

func resolvedHere(pass *analysis.Pass, body *ast.BlockStmt, s pathflow.SinkArg, bound map[types.Object]ast.Expr, isGuard pathflow.GuardFunc, sink ast.Node) bool {
	return pathflow.GuardsPath(pass, body, s.Path, bound, isGuard, sink) ||
		pathflow.SymlinkResolved(pass, s.Path, bound, body, sink) ||
		(makesDir(pass, sink) && pathflow.ContainedParent(pass, s.Path, bound, body, sink)) ||
		(s.Leaf && pathflow.LstatLeafCheck(pass, body, s.Path, bound, sink))
}

func makesDir(pass *analysis.Pass, sink ast.Node) bool {
	call, ok := sink.(*ast.CallExpr)
	return ok && astx.QualifiedFunc(pass, call.Fun) == "os.Mkdir"
}

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl, pkgFuncs map[string][]*ast.FuncDecl, isGuard pathflow.GuardFunc, helpers map[*ast.FuncDecl]map[int]bool) {
	bound := pathflow.PathBindings(pass, fn.Body)
	params := pathflow.CallerParams(pass, fn, bound)
	declParams := astx.ParamObjects(pass, fn.Type)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		pathflow.ReportSink(pass, fn.Body, call, bound, params, pkgFuncs, isGuard, helpers, sinksOf, resolvedHere, "write", writeMsg)
		checkZipEntry(pass, call, bound, declParams)
		return true
	})
}

func checkZipEntry(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr, declParams map[types.Object]bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Create" && sel.Sel.Name != "CreateHeader") {
		return
	}
	if !astx.IsNamedDeref(pass.TypesInfo.TypeOf(sel.X), "archive/zip", "Writer") {
		return
	}
	name := astx.ArgAt(call, 0)
	if sel.Sel.Name == "CreateHeader" {
		name = headerName(pass, name, bound)
	}
	if name != nil && !cleanedEntryName(pass, name, bound) && composedFromParam(pass, name, bound, declParams) {
		pass.Reportf(call.Pos(),
			"zip entry name built from a parameter without path.Clean: an uncleaned name can place entries outside the target directory on extract; path.Clean and reject \"..\" segments")
	}
}

func cleanedEntryName(pass *analysis.Pass, name ast.Expr, bound map[types.Object]ast.Expr) bool {
	return pathflow.MentionsCall(pass, name, bound, func(c *ast.CallExpr) bool {
		q := astx.QualifiedFunc(pass, c.Fun)
		return q == "path.Clean" || q == "path/filepath.Clean"
	}, 0)
}

func composedFromParam(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool) bool {
	switch x := pathflow.Resolve(pass, e, bound, 0).(type) {
	case *ast.BinaryExpr, *ast.CallExpr:
		return pathflow.MentionsParam(pass, x, bound, params, 0)
	}
	return false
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
	for f, val := range astx.StructLitFields(pass, lit) {
		if f.Name() == "Name" {
			return val
		}
	}
	return nil
}
