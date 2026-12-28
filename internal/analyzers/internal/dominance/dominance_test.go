package dominance_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
)

func TestDominatingCondsAndDominates(t *testing.T) {
	src := `package p
func f(x int) int {
	if x < 0 {
		return 0
	}
	if x > 10 {
		return x
	} else {
		return x + 1
	}
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	body := f.Decls[0].(*ast.FuncDecl).Body
	parents := dominance.Parents(body)
	secondIf := body.List[1].(*ast.IfStmt)
	thenRet := secondIf.Body.List[0]
	elseRet := secondIf.Else.(*ast.BlockStmt).List[0]

	thenConds := dominance.DominatingConds(thenRet, parents, body)
	if len(thenConds) != 2 || !thenConds[0].WantTrue || thenConds[1].WantTrue {
		t.Fatalf("thenConds=%+v want [true, false]", thenConds)
	}
	elseConds := dominance.DominatingConds(elseRet, parents, body)
	if len(elseConds) != 2 || elseConds[0].WantTrue || elseConds[1].WantTrue {
		t.Fatalf("elseConds=%+v want [false, false]", elseConds)
	}
	firstCond := body.List[0].(*ast.IfStmt).Cond
	if !dominance.Dominates(firstCond, thenRet, parents, body) {
		t.Error("first if cond should dominate thenRet")
	}
	if dominance.Dominates(thenRet, firstCond, parents, body) {
		t.Error("thenRet should not dominate firstCond")
	}
}
