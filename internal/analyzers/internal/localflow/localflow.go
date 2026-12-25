// Package localflow provides intraprocedural variable definition indexing,
// single-assignment binding maps, identifier resolution, and local taint
// fixpoints for the repo analyzers.
package localflow

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// Def records one definition or write to a variable inside a function body.
type Def struct {
	Obj   types.Object
	Expr  ast.Expr    // RHS expression (nil for range vars or zero-value var specs)
	Pos   token.Pos   // statement or spec position
	End   token.Pos   // statement or spec end
	Stmt  ast.Node    // enclosing *ast.AssignStmt, *ast.ValueSpec, or *ast.RangeStmt
	Tok   token.Token // token.ASSIGN, token.DEFINE, token.VAR, or compound op
	Tuple bool        // true when a single RHS expression assigns multiple LHS targets
	Index int         // LHS position in the assignment or spec
}

// DefIndex indexes variable definitions, address-taking, and inc/dec
// mutations in a body in source order.
type DefIndex struct {
	defs   map[types.Object][]Def
	addr   map[types.Object]bool
	incDec map[types.Object]bool
}

// Defs indexes all variable definitions and mutations within body.
func Defs(pass *analysis.Pass, body ast.Node) *DefIndex {
	idx := &DefIndex{
		defs:   map[types.Object][]Def{},
		addr:   map[types.Object]bool{},
		incDec: map[types.Object]bool{},
	}
	if body == nil {
		return idx
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			recordPairs(pass, idx, x.Lhs, x.Rhs, x, x.Tok)
		case *ast.ValueSpec:
			recordPairs(pass, idx, x.Names, x.Values, x, token.VAR)
		case *ast.RangeStmt:
			idx.recordRange(pass, x)
		case *ast.IncDecStmt:
			idx.recordIncDec(pass, x)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				idx.recordAddr(pass, x.X)
			}
		}
		return true
	})
	return idx
}

func recordPairs[E ast.Expr](pass *analysis.Pass, idx *DefIndex, lhs []E, rhs []ast.Expr, stmt ast.Node, tok token.Token) {
	tuple := len(rhs) == 1 && len(lhs) > 1
	for i, l := range lhs {
		obj := identObj(pass, l)
		if obj == nil {
			continue
		}
		var expr ast.Expr
		switch {
		case len(lhs) == len(rhs):
			expr = rhs[i]
		case tuple:
			expr = rhs[0]
		}
		idx.defs[obj] = append(idx.defs[obj], Def{
			Obj: obj, Expr: expr, Pos: stmt.Pos(), End: stmt.End(),
			Stmt: stmt, Tok: tok, Tuple: tuple, Index: i,
		})
	}
}

func (idx *DefIndex) recordRange(pass *analysis.Pass, rs *ast.RangeStmt) {
	for i, lhs := range []ast.Expr{rs.Key, rs.Value} {
		obj := identObj(pass, lhs)
		if obj == nil {
			continue
		}
		idx.defs[obj] = append(idx.defs[obj], Def{
			Obj: obj, Pos: rs.Pos(), End: rs.End(),
			Stmt: rs, Tok: rs.Tok, Index: i,
		})
	}
}

func (idx *DefIndex) recordIncDec(pass *analysis.Pass, st *ast.IncDecStmt) {
	if obj := identObj(pass, st.X); obj != nil {
		idx.incDec[obj] = true
	}
}

func (idx *DefIndex) recordAddr(pass *analysis.Pass, e ast.Expr) {
	if obj := identObj(pass, e); obj != nil {
		idx.addr[obj] = true
	}
}

func identObj(pass *analysis.Pass, e ast.Expr) types.Object {
	if e == nil {
		return nil
	}
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok || id.Name == "_" {
		return nil
	}
	return pass.TypesInfo.ObjectOf(id)
}

// All returns all definitions recorded for obj in source order.
func (idx *DefIndex) All(obj types.Object) []Def {
	if idx == nil || obj == nil {
		return nil
	}
	return idx.defs[obj]
}

// Count returns the total number of write sites (definitions plus
// inc/dec mutations) recorded for obj.
func (idx *DefIndex) Count(obj types.Object) int {
	if idx == nil || obj == nil {
		return 0
	}
	n := len(idx.defs[obj])
	if idx.incDec[obj] {
		n++
	}
	return n
}

// AddrTaken reports whether &obj appears anywhere in the indexed body.
func (idx *DefIndex) AddrTaken(obj types.Object) bool {
	return idx != nil && idx.addr[obj]
}

// LatestBefore returns the last plain single-value RHS expression
// assigned to obj strictly before pos.
func (idx *DefIndex) LatestBefore(obj types.Object, pos token.Pos) (ast.Expr, bool) {
	d, ok := idx.LatestDefBefore(obj, pos)
	if !ok || d.Expr == nil || d.Tuple || !isPlainBind(d.Tok) {
		return nil, false
	}
	return d.Expr, true
}

// LatestDefBefore returns the last definition of obj strictly before pos.
func (idx *DefIndex) LatestDefBefore(obj types.Object, pos token.Pos) (Def, bool) {
	if idx == nil || obj == nil {
		return Def{}, false
	}
	var best Def
	found := false
	for _, d := range idx.defs[obj] {
		if d.Pos >= pos {
			break
		}
		best, found = d, true
	}
	return best, found
}

func isPlainBind(tok token.Token) bool {
	return tok == token.ASSIGN || tok == token.DEFINE || tok == token.VAR
}

// SingleBindings maps each local defined exactly once in body by a plain
// single-value assignment or declaration (and never incremented/decremented)
// to its RHS expression.
func SingleBindings(pass *analysis.Pass, body ast.Node) map[types.Object]ast.Expr {
	idx := Defs(pass, body)
	out := map[types.Object]ast.Expr{}
	for obj, ds := range idx.defs {
		if len(ds) != 1 || idx.incDec[obj] {
			continue
		}
		d := ds[0]
		if d.Expr != nil && !d.Tuple && isPlainBind(d.Tok) {
			out[obj] = d.Expr
		}
	}
	return out
}

// LastBindings maps each local defined in body by a plain assignment or
// declaration to its last RHS expression in source order. Multi-value
// tuple assignments map each LHS to the single RHS call.
func LastBindings(pass *analysis.Pass, body ast.Node) map[types.Object]ast.Expr {
	idx := Defs(pass, body)
	out := map[types.Object]ast.Expr{}
	for obj, ds := range idx.defs {
		for _, d := range ds {
			if d.Expr != nil && isPlainBind(d.Tok) {
				out[obj] = d.Expr
			}
		}
	}
	return out
}

// Resolve follows identifier bindings in bound up to depth steps (8 when
// depth <= 0), stripping parentheses around identifiers.
func Resolve(pass *analysis.Pass, expr ast.Expr, bound map[types.Object]ast.Expr, depth int) ast.Expr {
	if depth <= 0 {
		depth = 8
	}
	for range depth {
		id, ok := ast.Unparen(expr).(*ast.Ident)
		if !ok {
			return expr
		}
		b, ok := bound[pass.TypesInfo.ObjectOf(id)]
		if !ok {
			return expr
		}
		expr = b
	}
	return expr
}

// TaintFixpoint propagates taint from seeds across all plain bindings in
// body until a fixpoint is reached. step receives each untainted
// variable and one of its RHS expressions and returns true when the
// variable becomes tainted.
func TaintFixpoint(
	pass *analysis.Pass,
	body ast.Node,
	seeds map[types.Object]bool,
	step func(obj types.Object, rhs ast.Expr, tainted map[types.Object]bool) bool,
) map[types.Object]bool {
	tainted := make(map[types.Object]bool, len(seeds))
	for obj, ok := range seeds {
		if ok {
			tainted[obj] = true
		}
	}
	idx := Defs(pass, body)
	for changed := true; changed; {
		changed = false
		for obj, ds := range idx.defs {
			if tainted[obj] {
				continue
			}
			if taintStepAny(obj, ds, tainted, step) {
				tainted[obj] = true
				changed = true
			}
		}
	}
	return tainted
}

func taintStepAny(
	obj types.Object,
	ds []Def,
	tainted map[types.Object]bool,
	step func(types.Object, ast.Expr, map[types.Object]bool) bool,
) bool {
	for _, d := range ds {
		if d.Expr != nil && step(obj, d.Expr, tainted) {
			return true
		}
	}
	return false
}
