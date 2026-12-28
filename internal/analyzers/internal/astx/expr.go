package astx

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"iter"

	"golang.org/x/tools/go/analysis"
)

func Callee(pass *analysis.Pass, expr ast.Expr) *types.Func {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		fn, _ := pass.TypesInfo.Uses[e].(*types.Func)
		return fn
	case *ast.SelectorExpr:
		fn, _ := pass.TypesInfo.Uses[e.Sel].(*types.Func)
		return fn
	case *ast.IndexExpr:
		return Callee(pass, e.X)
	case *ast.IndexListExpr:
		return Callee(pass, e.X)
	}
	return nil
}

func QualifiedFunc(pass *analysis.Pass, fun ast.Expr) string {
	sel, ok := ast.Unparen(fun).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	pn, ok := pass.TypesInfo.ObjectOf(x).(*types.PkgName)
	if !ok {
		return ""
	}
	return pn.Imported().Path() + "." + sel.Sel.Name
}

func ArgAt(call *ast.CallExpr, i int) ast.Expr {
	if call != nil && i >= 0 && i < len(call.Args) {
		return call.Args[i]
	}
	return nil
}

func UnwrapConversion(pass *analysis.Pass, e ast.Expr) ast.Expr {
	for e != nil {
		e = ast.Unparen(e)
		call, ok := e.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return e
		}
		tv, ok := pass.TypesInfo.Types[call.Fun]
		if !ok || !tv.IsType() {
			return e
		}
		e = call.Args[0]
	}
	return nil
}

func IntConst(pass *analysis.Pass, e ast.Expr) (int64, bool) {
	if e == nil {
		return 0, false
	}
	tv, ok := pass.TypesInfo.Types[ast.Unparen(e)]
	if !ok || tv.Value == nil {
		return 0, false
	}
	return constant.Int64Val(constant.ToInt(tv.Value))
}

func BoolConst(pass *analysis.Pass, e ast.Expr) (bool, bool) {
	if e == nil {
		return false, false
	}
	tv, ok := pass.TypesInfo.Types[ast.Unparen(e)]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.Bool {
		return false, false
	}
	return constant.BoolVal(tv.Value), true
}

func IsBuiltin(pass *analysis.Pass, e ast.Expr, name string) bool {
	e = ast.Unparen(e)
	if call, ok := e.(*ast.CallExpr); ok {
		e = ast.Unparen(call.Fun)
	}
	id, ok := e.(*ast.Ident)
	if !ok || id.Name != name {
		return false
	}
	_, ok = pass.TypesInfo.ObjectOf(id).(*types.Builtin)
	return ok
}

func IsComparison(op token.Token) bool {
	switch op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return true
	}
	return false
}

// StructLitFields yields each field a struct literal sets with its value, in the order written.
func StructLitFields(pass *analysis.Pass, lit *ast.CompositeLit) iter.Seq2[*types.Var, ast.Expr] {
	return func(yield func(*types.Var, ast.Expr) bool) {
		if lit == nil {
			return
		}
		t := DerefAll(pass.TypesInfo.TypeOf(lit))
		if t == nil {
			return
		}
		st, ok := t.Underlying().(*types.Struct)
		if !ok {
			return
		}
		for i, elt := range lit.Elts {
			if field, val := litField(pass, st, i, elt); field != nil && !yield(field, val) {
				return
			}
		}
	}
}

func litField(pass *analysis.Pass, st *types.Struct, i int, elt ast.Expr) (*types.Var, ast.Expr) {
	if kv, ok := elt.(*ast.KeyValueExpr); ok {
		if id, ok := kv.Key.(*ast.Ident); ok {
			if v, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok && v.IsField() {
				return v, kv.Value
			}
		}
		return nil, nil
	}
	if i < st.NumFields() {
		return st.Field(i), elt
	}
	return nil, nil
}

func MentionsObj(pass *analysis.Pass, n ast.Node, obj types.Object) bool {
	if n == nil || obj == nil {
		return false
	}
	found := false
	ast.Inspect(n, func(cur ast.Node) bool {
		if found {
			return false
		}
		if id, ok := cur.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
			found = true
			return false
		}
		return true
	})
	return found
}

func MentionsAny(pass *analysis.Pass, n ast.Node, objs map[types.Object]bool) bool {
	if n == nil || len(objs) == 0 {
		return false
	}
	found := false
	ast.Inspect(n, func(cur ast.Node) bool {
		if found {
			return false
		}
		if id, ok := cur.(*ast.Ident); ok && objs[pass.TypesInfo.ObjectOf(id)] {
			found = true
			return false
		}
		return true
	})
	return found
}

func RootObj(pass *analysis.Pass, e ast.Expr) types.Object {
	for e != nil {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			return pass.TypesInfo.ObjectOf(x)
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if _, isPkg := pass.TypesInfo.ObjectOf(id).(*types.PkgName); isPkg {
					return pass.TypesInfo.ObjectOf(x.Sel)
				}
			}
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.SliceExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				e = x.X
				continue
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

func DiscardedCalls(node ast.Node) map[*ast.CallExpr]bool {
	out := map[*ast.CallExpr]bool{}
	if node == nil {
		return out
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.ExprStmt:
			if c, ok := ast.Unparen(s.X).(*ast.CallExpr); ok {
				out[c] = true
			}
		case *ast.GoStmt:
			out[s.Call] = true
		case *ast.DeferStmt:
			out[s.Call] = true
		case *ast.AssignStmt:
			if c := blankAssignedCall(s); c != nil {
				out[c] = true
			}
		}
		return true
	})
	return out
}

func blankAssignedCall(s *ast.AssignStmt) *ast.CallExpr {
	if len(s.Rhs) != 1 {
		return nil
	}
	c, ok := ast.Unparen(s.Rhs[0]).(*ast.CallExpr)
	if !ok {
		return nil
	}
	for _, l := range s.Lhs {
		if id, ok := l.(*ast.Ident); !ok || id.Name != "_" {
			return nil
		}
	}
	return c
}

func ConcatOperands(be *ast.BinaryExpr, out []ast.Expr) []ast.Expr {
	if inner, ok := be.X.(*ast.BinaryExpr); ok && inner.Op == token.ADD {
		out = ConcatOperands(inner, out)
	} else {
		out = append(out, be.X)
	}
	return append(out, be.Y)
}
