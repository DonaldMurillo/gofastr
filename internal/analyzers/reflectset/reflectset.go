// Package reflectset reports a reflect.Value Set-family call on a struct
// field value (Field, FieldByIndex, or FieldByName and FieldByNameFunc with
// a caller-supplied name) that no CanSet call in the same function checks:
// an unexported field panics at Set. Check CanSet and report the wiring
// error.
package reflectset

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "reflectset",
	Doc:  "forbids reflect Set/SetString/… on an indexed Field value without a CanSet check; an unexported field panics at Set",
	Run:  run,
}

var setMethods = map[string]bool{
	"Set":        true,
	"SetString":  true,
	"SetInt":     true,
	"SetUint":    true,
	"SetBool":    true,
	"SetFloat":   true,
	"SetComplex": true,
	"SetPointer": true,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			checkFunc(pass, fn.Body)
		}
	}
	return nil, nil
}

func checkFunc(pass *analysis.Pass, body *ast.BlockStmt) {
	bound := bindings(pass, body)

	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !setMethods[sel.Sel.Name] {
			return true
		}
		if !isReflectValue(pass, sel.X) {
			return true
		}
		origin := fieldOrigin(pass, sel.X, bound)
		if origin == "" {
			return true
		}
		if canSetChecked(pass, body, bound, origin) {
			return true
		}
		pass.Reportf(call.Pos(),
			"reflect %s on a field value without a CanSet check: an unexported field panics at Set; check CanSet and report the wiring error",
			sel.Sel.Name)
		return true
	})
}

func fieldOrigin(pass *analysis.Pass, recv ast.Expr, bound map[types.Object]ast.Expr) string {
	e := recv
	for range 8 {
		switch x := e.(type) {
		case *ast.Ident:
			b, ok := bound[pass.TypesInfo.ObjectOf(x)]
			if !ok {
				return ""
			}
			e = b
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return ""
			}
			switch sel.Sel.Name {
			case "Field", "FieldByIndex":
				return types.ExprString(e)
			case "FieldByName":
				if len(x.Args) == 1 && isStringLiteral(x.Args[0]) {
					return ""
				}
				return types.ExprString(e)
			case "FieldByNameFunc":
				if len(x.Args) == 1 {
					if _, ok := x.Args[0].(*ast.FuncLit); ok {
						return ""
					}
				}
				return types.ExprString(e)
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

func isStringLiteral(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Kind == token.STRING
}

func canSetChecked(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr, origin string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "CanSet" || !isReflectValue(pass, sel.X) {
			return true
		}
		if types.ExprString(sel.X) == origin {
			found = true
			return false
		}
		if id, ok := sel.X.(*ast.Ident); ok {
			if b, ok := bound[pass.TypesInfo.ObjectOf(id)]; ok {
				if types.ExprString(b) == origin {
					found = true
					return false
				}
			}
		}
		return true
	})
	return found
}

func isReflectValue(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	if t == nil {
		return false
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "reflect" && obj.Name() == "Value"
}

func bindings(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]ast.Expr {
	bound := map[types.Object]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok || len(st.Lhs) != 1 || len(st.Rhs) != 1 {
			return true
		}
		if id, ok := st.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				bound[obj] = st.Rhs[0]
			}
		}
		return true
	})
	return bound
}
