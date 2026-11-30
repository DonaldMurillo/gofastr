// Package bareduration reports a bare positive integer constant
// implicitly converted to time.Duration: `Every(5)` is five nanoseconds.
// Multiply by the unit meant (`5 * time.Second`) or convert explicitly.
package bareduration

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "bareduration",
	Doc:  "forbids a bare positive integer constant implicitly converted to time.Duration (Every(5) is five nanoseconds); multiply by the unit meant (5 * time.Second) or convert explicitly",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if tv, ok := pass.TypesInfo.Types[x.Fun]; ok && tv.IsType() {
					return true
				}
				for _, a := range x.Args {
					check(pass, a)
				}
			case *ast.CompositeLit:
				for _, e := range x.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok {
						check(pass, kv.Value)
						continue
					}
					check(pass, e)
				}
			case *ast.AssignStmt:
				if x.Tok == token.ASSIGN && len(x.Lhs) == len(x.Rhs) {
					for _, r := range x.Rhs {
						check(pass, r)
					}
				}
			case *ast.ReturnStmt:
				for _, r := range x.Results {
					check(pass, r)
				}
			case *ast.SendStmt:
				check(pass, x.Value)
			case *ast.GenDecl:
				if x.Tok == token.CONST {
					return false
				}
			case *ast.ValueSpec:
				for _, v := range x.Values {
					check(pass, v)
				}
			}
			return true
		})
	}
	return nil, nil
}

func check(pass *analysis.Pass, e ast.Expr) {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil || !astx.IsNamed(tv.Type, "time", "Duration") {
		return
	}
	if tv.Value.Kind() != constant.Int || constant.Sign(tv.Value) <= 0 {
		return
	}
	if !bareLeaves(pass, e) {
		return
	}
	pass.Reportf(e.Pos(),
		"bare integer %s converted to time.Duration is %s nanoseconds: multiply by the unit meant (%s * time.Second) or convert explicitly with time.Duration(n)",
		types.ExprString(e), tv.Value.ExactString(), types.ExprString(e))
}

func bareLeaves(pass *analysis.Pass, e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		return x.Kind == token.INT
	case *ast.UnaryExpr:
		return bareLeaves(pass, x.X)
	case *ast.BinaryExpr:
		return bareLeaves(pass, x.X) && bareLeaves(pass, x.Y)
	case *ast.Ident:
		return untypedConst(pass.TypesInfo.Uses[x])
	case *ast.SelectorExpr:
		obj := pass.TypesInfo.Uses[x.Sel]
		if obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "math" {
			return false
		}
		return untypedConst(obj)
	}
	return false
}

func untypedConst(obj types.Object) bool {
	c, ok := obj.(*types.Const)
	if !ok {
		return false
	}
	b, ok := c.Type().(*types.Basic)
	return ok && b.Info()&types.IsUntyped != 0
}
