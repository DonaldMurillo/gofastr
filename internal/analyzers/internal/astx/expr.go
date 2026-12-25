package astx

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// Callee resolves a call target expression to its *types.Func, stripping
// parentheses and generic type-argument index expressions.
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

// QualifiedFunc renders a package-qualified selector callee as
// "importpath.Func", resolving aliased imports through the type checker.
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

// ArgAt returns call's i-th argument, or nil if out of range.
func ArgAt(call *ast.CallExpr, i int) ast.Expr {
	if call != nil && i >= 0 && i < len(call.Args) {
		return call.Args[i]
	}
	return nil
}

// UnwrapConversion strips parentheses and single-argument type
// conversions (e.g. T(x)) from e.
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

// IntConst returns the exact int64 constant value of e, if it has one.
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

// BoolConst returns the boolean constant value of e, if it has one.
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

// IsBuiltin reports whether e is the predeclared builtin name or a call
// to it, unwrapping parentheses.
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

// IsComparison reports whether op is one of the six Go comparison
// operators (==, !=, <, <=, >, >=).
func IsComparison(op token.Token) bool {
	switch op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return true
	}
	return false
}

// StructLitFields maps each struct field initialized by lit (keyed or
// positional) to its value expression. Returns nil if lit is not a
// struct literal.
func StructLitFields(pass *analysis.Pass, lit *ast.CompositeLit) map[*types.Var]ast.Expr {
	if lit == nil {
		return nil
	}
	t := DerefAll(pass.TypesInfo.TypeOf(lit))
	if t == nil {
		return nil
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	out := make(map[*types.Var]ast.Expr, len(lit.Elts))
	for i, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			recordKeyedField(pass, kv, out)
			continue
		}
		if i < st.NumFields() {
			out[st.Field(i)] = elt
		}
	}
	return out
}

func recordKeyedField(pass *analysis.Pass, kv *ast.KeyValueExpr, out map[*types.Var]ast.Expr) {
	id, ok := kv.Key.(*ast.Ident)
	if !ok {
		return
	}
	if v, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok && v.IsField() {
		out[v] = kv.Value
	}
}

// MentionsObj reports whether any identifier inside n resolves to obj.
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

// MentionsAny reports whether any identifier inside n resolves to an
// object present in objs.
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

// RootObj follows field selectors, indexing, slicing, dereferencing,
// addressing, and parentheses down to the root identifier's object.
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

// DiscardedCalls collects every call inside node whose results are
// ignored: expression statements, go/defer calls, and single-RHS
// assignments whose every LHS is the blank identifier _.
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

// ConcatOperands flattens a left-associated ADD chain, leftmost first.
func ConcatOperands(be *ast.BinaryExpr, out []ast.Expr) []ast.Expr {
	if inner, ok := be.X.(*ast.BinaryExpr); ok && inner.Op == token.ADD {
		out = ConcatOperands(inner, out)
	} else {
		out = append(out, be.X)
	}
	return append(out, be.Y)
}
