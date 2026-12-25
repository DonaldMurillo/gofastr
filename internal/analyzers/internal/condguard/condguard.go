// Package condguard evaluates boolean guard expressions with polarity
// propagation (!, &&, ||) and normalized comparisons for the repo
// analyzers.
package condguard

import (
	"go/ast"
	"go/token"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

// Holds reports whether knowing expr evaluated to wantTrue implies the
// property checked by leaf. It propagates polarity through parentheses,
// unary !, &&, and ||.
func Holds(expr ast.Expr, wantTrue bool, leaf func(e ast.Expr, wantTrue bool) bool) bool {
	if expr == nil {
		return false
	}
	u := ast.Unparen(expr)
	if un, ok := u.(*ast.UnaryExpr); ok && un.Op == token.NOT {
		return Holds(un.X, !wantTrue, leaf)
	}
	if be, ok := u.(*ast.BinaryExpr); ok && (be.Op == token.LAND || be.Op == token.LOR) {
		return holdsLogical(be, wantTrue, leaf)
	}
	return leaf(u, wantTrue)
}

func holdsLogical(be *ast.BinaryExpr, wantTrue bool, leaf func(ast.Expr, bool) bool) bool {
	// Knowing (A && B) is true or (A || B) is false means BOTH sides hold.
	conjunctive := (be.Op == token.LAND && wantTrue) || (be.Op == token.LOR && !wantTrue)
	if conjunctive {
		return Holds(be.X, wantTrue, leaf) || Holds(be.Y, wantTrue, leaf)
	}
	return Holds(be.X, wantTrue, leaf) && Holds(be.Y, wantTrue, leaf)
}

// Compare extracts a comparison expression normalized for wantTrue: when
// wantTrue is false, the operator is logically negated.
func Compare(expr ast.Expr, wantTrue bool) (left, right ast.Expr, op token.Token, ok bool) {
	be, ok := ast.Unparen(expr).(*ast.BinaryExpr)
	if !ok || !astx.IsComparison(be.Op) {
		return nil, nil, token.ILLEGAL, false
	}
	op = be.Op
	if !wantTrue {
		op = NegateOp(op)
	}
	return be.X, be.Y, op, true
}

// NegateOp returns the logical negation of a comparison operator.
func NegateOp(op token.Token) token.Token {
	switch op {
	case token.EQL:
		return token.NEQ
	case token.NEQ:
		return token.EQL
	case token.LSS:
		return token.GEQ
	case token.LEQ:
		return token.GTR
	case token.GTR:
		return token.LEQ
	case token.GEQ:
		return token.LSS
	}
	return op
}

// FlipOp returns the comparison operator obtained by swapping operands
// (e.g. a < b becomes b > a).
func FlipOp(op token.Token) token.Token {
	switch op {
	case token.LSS:
		return token.GTR
	case token.GTR:
		return token.LSS
	case token.LEQ:
		return token.GEQ
	case token.GEQ:
		return token.LEQ
	}
	return op
}
