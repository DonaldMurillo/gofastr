package condguard_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/condguard"
)

func parseExpr(t *testing.T, src string) ast.Expr {
	t.Helper()
	e, err := parser.ParseExpr(src)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestHoldsAndCompare(t *testing.T) {
	isPositive := func(e ast.Expr, wantTrue bool) bool {
		l, r, op, ok := condguard.Compare(e, wantTrue)
		if !ok {
			return false
		}
		lid, ok1 := l.(*ast.Ident)
		rlit, ok2 := r.(*ast.BasicLit)
		return ok1 && ok2 && lid.Name == "x" && rlit.Value == "0" && (op == token.GTR || op == token.GEQ)
	}
	if !condguard.Holds(parseExpr(t, "x > 0 && y == 1"), true, isPositive) {
		t.Error("x > 0 && y == 1 should prove x > 0 when true")
	}
	if !condguard.Holds(parseExpr(t, "x < 0 || y == 1"), false, isPositive) {
		t.Error("!(x < 0 || y == 1) should prove x >= 0")
	}
	if condguard.Holds(parseExpr(t, "x > 0 || y == 1"), true, isPositive) {
		t.Error("x > 0 || y == 1 should NOT prove x > 0")
	}
	if !condguard.Holds(parseExpr(t, "!(x < 0)"), true, isPositive) {
		t.Error("!(x < 0) should prove x >= 0")
	}
}
