package suite

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// TestRepoAnalyzersAreGuarded: every repoAnalyzers element is
// allow.Guard(pkg.Var), so a //gofastr:allow marker silences its site.
func TestRepoAnalyzersAreGuarded(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "suite.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	ast.Inspect(file, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "repoAnalyzers" {
			return true
		}
		for _, elt := range vs.Values[0].(*ast.CompositeLit).Elts {
			checked++
			if !isAllowGuard(elt) {
				t.Errorf("repoAnalyzers element %s is not allow.Guard(pkg.Analyzer)", exprName(elt))
			}
		}
		return false
	})
	if checked != len(repoAnalyzers) {
		t.Fatalf("walked %d elements, repoAnalyzers holds %d", checked, len(repoAnalyzers))
	}
}

func isAllowGuard(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Guard" {
		return false
	}
	recv, ok := sel.X.(*ast.Ident)
	return ok && recv.Name == "allow"
}

func exprName(e ast.Expr) string {
	if call, ok := e.(*ast.CallExpr); ok {
		return exprName(call.Fun) + "(...)"
	}
	if sel, ok := e.(*ast.SelectorExpr); ok {
		if id, ok := sel.X.(*ast.Ident); ok {
			return id.Name + "." + sel.Sel.Name
		}
	}
	return "?"
}
