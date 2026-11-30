// Package tightenshared reports an owner-only os.Chmod or
// fileperm.Restrict of a caller-named directory after os.MkdirAll, or
// after an os.Mkdir whose EEXIST is tolerated: both leave an existing
// directory in place, so the tighten rewrites a directory somebody else
// owns. Tighten only a directory this call created (when os.Mkdir's error
// is nil) and refuse an existing one that is too open.
package tightenshared

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "tightenshared",
	Doc:  "report an owner-only chmod or fileperm.Restrict of a caller-named directory after os.MkdirAll, which rewrites a directory the call did not create",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if ok && fn.Body != nil {
				checkFunc(pass, fn)
			}
		}
	}
	return nil, nil
}

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl) {
	params := pathflow.ParamObjects(pass, fn)
	bound := pathflow.Bindings(pass, fn.Body)
	parents := dominance.Parents(fn.Body)
	key := func(e ast.Expr) string {
		return types.ExprString(pathflow.Resolve(pass, e, bound, 0))
	}
	var calls []*ast.CallExpr
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			calls = append(calls, c)
		}
		return true
	})
	made := map[string]*ast.CallExpr{}
	mkdirs := map[string]mkdirArm{}
	reported := map[string]bool{}
	for _, c := range calls {
		if len(c.Args) == 0 {
			continue
		}
		k := key(c.Args[0])
		switch q := pathflow.QualifiedFunc(pass, c.Fun); {
		case q == "os.MkdirAll":
			if made[k] == nil {
				made[k] = c
			}
		case q == "os.Mkdir":
			if _, seen := mkdirs[k]; !seen && made[k] == nil {
				mkdirs[k] = mkdirArm{call: c, errObj: errVarOf(pass, c, parents)}
			}
		case isTighten(pass, c, q):
			armed := made[k] != nil
			if !armed {
				if m, ok := mkdirs[k]; ok && errExistTolerated(pass, m, c.Pos(), fn.Body) && !createdGuard(pass, m, c, parents, bound, fn.Body) {
					armed = true
				}
			}
			if !armed || reported[k] || !callerNamed(pass, c.Args[0], bound, params, 0) {
				continue
			}
			reported[k] = true
			pass.Reportf(c.Pos(),
				"tightenshared: %s tightens the caller-named directory %s after os.MkdirAll, which leaves an existing directory in place: a shared parent (/var/log) loses its group access, or the call fails on a directory another user owns; tighten only a directory this call created (os.Mkdir, and tighten when its error is nil) and refuse an existing one that is too open",
				shortName(q), types.ExprString(c.Args[0]))
		}
	}
}

type mkdirArm struct {
	call   *ast.CallExpr
	errObj types.Object
}

func createdGuard(pass *analysis.Pass, m mkdirArm, c *ast.CallExpr, parents map[ast.Node]ast.Node, bound map[types.Object]ast.Expr, body *ast.BlockStmt) bool {
	if m.errObj == nil {
		return false
	}
	for cur := ast.Node(c); cur != nil; cur = parents[cur] {
		ifs, ok := parents[cur].(*ast.IfStmt)
		if !ok || cur != ifs.Body || ifs.Pos() < m.call.End() {
			continue
		}
		if isErrNil(pass, ifs.Cond, m.errObj, bound, 0) && !assignedBetween(pass, body, m.errObj, m.call.End(), ifs.Cond.Pos()) {
			return true
		}
	}
	return false
}

func isErrNil(pass *analysis.Pass, e ast.Expr, obj types.Object, bound map[types.Object]ast.Expr, depth int) bool {
	if depth > 4 {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		if b, ok := bound[pass.TypesInfo.ObjectOf(x)]; ok {
			return isErrNil(pass, b, obj, bound, depth+1)
		}
	case *ast.BinaryExpr:
		if x.Op != token.EQL {
			return false
		}
		isObj := func(e ast.Expr) bool {
			id, ok := ast.Unparen(e).(*ast.Ident)
			return ok && pass.TypesInfo.ObjectOf(id) == obj
		}
		isNil := func(e ast.Expr) bool {
			id, ok := ast.Unparen(e).(*ast.Ident)
			return ok && id.Name == "nil"
		}
		return (isObj(x.X) && isNil(x.Y)) || (isNil(x.X) && isObj(x.Y))
	}
	return false
}

func errVarOf(pass *analysis.Pass, call *ast.CallExpr, parents map[ast.Node]ast.Node) types.Object {
	assign, ok := parents[call].(*ast.AssignStmt)
	if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || assign.Rhs[0] != call {
		return nil
	}
	id, ok := assign.Lhs[0].(*ast.Ident)
	if !ok {
		return nil
	}
	obj := pass.TypesInfo.ObjectOf(id)
	if _, isNil := obj.(*types.Nil); obj == nil || isNil {
		return nil
	}
	return obj
}

func errExistTolerated(pass *analysis.Pass, m mkdirArm, pos token.Pos, body *ast.BlockStmt) bool {
	if m.errObj == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || call.Pos() <= m.call.Pos() || call.Pos() >= pos || len(call.Args) == 0 {
			return true
		}
		q := pathflow.QualifiedFunc(pass, call.Fun)
		if q != "os.IsExist" && q != "errors.Is" {
			return true
		}
		if q == "errors.Is" && !mentionsErrExist(call) {
			return true
		}
		if mentionsObject(pass, call.Args[0], m.errObj) {
			found = true
			return false
		}
		return true
	})
	return found
}

func mentionsErrExist(call *ast.CallExpr) bool {
	if len(call.Args) < 2 {
		return false
	}
	found := false
	ast.Inspect(call.Args[1], func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "ErrExist" {
			found = true
		}
		return !found
	})
	return found
}

func mentionsObject(pass *analysis.Pass, e ast.Expr, obj types.Object) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || found {
			return !found
		}
		if pass.TypesInfo.ObjectOf(id) == obj {
			found = true
		}
		return !found
	})
	return found
}

func isTighten(pass *analysis.Pass, c *ast.CallExpr, q string) bool {
	if len(c.Args) != 2 {
		return false
	}
	tv, ok := pass.TypesInfo.Types[c.Args[1]]
	if !ok || tv.Value == nil {
		return false
	}
	switch {
	case q == "os.Chmod":
		m, ok := constant.Uint64Val(constant.ToInt(tv.Value))
		return ok && m&0o077 == 0
	case strings.HasSuffix(q, "fileperm.Restrict"):
		return tv.Value.Kind() == constant.Bool && constant.BoolVal(tv.Value)
	}
	return false
}

func callerNamed(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool, depth int) bool {
	if depth > 8 {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(x)
		if params[obj] {
			return true
		}
		if b, ok := bound[obj]; ok {
			return callerNamed(pass, b, bound, params, depth+1)
		}
	case *ast.CallExpr:
		if pathflow.QualifiedFunc(pass, x.Fun) == "path/filepath.Dir" && len(x.Args) == 1 {
			return callerNamed(pass, x.Args[0], bound, params, depth+1)
		}
	}
	return false
}

func shortName(q string) string {
	if i := strings.LastIndex(q, "/"); i >= 0 {
		return q[i+1:]
	}
	return q
}

func assignedBetween(pass *analysis.Pass, body *ast.BlockStmt, obj types.Object, from, to token.Pos) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok || found || st.Pos() < from || st.Pos() >= to {
			return !found
		}
		for _, lhs := range st.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
				found = true
			}
		}
		return !found
	})
	return found
}
