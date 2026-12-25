// Package dominance provides the lexical statement-dominance walk the
// analyzers share: which statements and conditions of a body are sure to
// run before a given node.
package dominance

import (
	"go/ast"
	"go/token"
)

// Parents maps every node in body to its parent node.
func Parents(body ast.Node) map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			return true
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})
	return parents
}

// Prefix returns the statement lists that dominate node: for each
// enclosing block (BlockStmt, case or comm clause) on the path from node
// up to body, the statements before the one on the path.
func Prefix(node ast.Node, parents map[ast.Node]ast.Node, body ast.Node) [][]ast.Stmt {
	var out [][]ast.Stmt
	for cur := node; cur != nil; {
		p := parents[cur]
		if p == nil {
			break
		}
		if before := stmtsBefore(blockStmts(p), cur, node, parents); before != nil {
			out = append(out, before)
		}
		if p == body {
			break
		}
		cur = p
	}
	return out
}

func blockStmts(n ast.Node) []ast.Stmt {
	switch b := n.(type) {
	case *ast.BlockStmt:
		return b.List
	case *ast.CaseClause:
		return b.Body
	case *ast.CommClause:
		return b.Body
	}
	return nil
}

func stmtsBefore(stmts []ast.Stmt, cur, node ast.Node, parents map[ast.Node]ast.Node) []ast.Stmt {
	for i, st := range stmts {
		if st == cur || containsPath(st, node, parents) {
			return stmts[:i]
		}
	}
	return nil
}

// EnclosingIfConds returns the conditions of the enclosing if statements
// whose then-branch holds node: node executes only when each such
// condition held, so a bound in one of them dominates.
func EnclosingIfConds(node ast.Node, parents map[ast.Node]ast.Node, body ast.Node) []ast.Expr {
	var out []ast.Expr
	for cur := node; cur != nil; {
		p := parents[cur]
		if p == nil {
			break
		}
		if iff, ok := p.(*ast.IfStmt); ok && cur == iff.Body && p != body && iff.Cond != nil {
			out = append(out, iff.Cond)
		}
		if p == body {
			break
		}
		cur = p
	}
	return out
}

// Spine returns the parts of n that execute whenever n is reached: for
// an if, its Init and Cond; for loops and switches, their controlling
// expressions; for plain statements, their expressions — never the
// bodies of nested conditionals, select clauses, or function literals.
func Spine(n ast.Node) []ast.Node {
	var out []ast.Node
	if st, ok := n.(ast.Stmt); ok {
		collectStmtSpine(st, &out)
	} else {
		collectExprSpine(n, &out)
	}
	return out
}

func collectExprSpine(e ast.Node, out *[]ast.Node) {
	if e == nil {
		return
	}
	ast.Inspect(e, func(c ast.Node) bool {
		if c == nil {
			return true
		}
		if _, ok := c.(*ast.FuncLit); ok {
			return false
		}
		*out = append(*out, c)
		return true
	})
}

func collectExprListSpine(exprs []ast.Expr, out *[]ast.Node) {
	for _, e := range exprs {
		collectExprSpine(e, out)
	}
}

func collectStmtSpine(s ast.Stmt, out *[]ast.Node) {
	if s == nil {
		return
	}
	if ls, ok := s.(*ast.LabeledStmt); ok {
		collectStmtSpine(ls.Stmt, out)
		return
	}
	*out = append(*out, s)
	if collectControlSpine(s, out) {
		return
	}
	collectSimpleSpine(s, out)
}

func collectControlSpine(s ast.Stmt, out *[]ast.Node) bool {
	switch x := s.(type) {
	case *ast.IfStmt:
		collectStmtSpine(x.Init, out)
		collectExprSpine(x.Cond, out)
	case *ast.ForStmt:
		collectStmtSpine(x.Init, out)
		collectExprSpine(x.Cond, out)
	case *ast.RangeStmt:
		collectExprSpine(x.X, out)
	case *ast.SwitchStmt:
		collectStmtSpine(x.Init, out)
		collectExprSpine(x.Tag, out)
	case *ast.TypeSwitchStmt:
		collectStmtSpine(x.Init, out)
		collectStmtSpine(x.Assign, out)
	case *ast.BlockStmt:
		for _, inner := range x.List {
			collectStmtSpine(inner, out)
		}
	default:
		return false
	}
	return true
}

func collectSimpleSpine(s ast.Stmt, out *[]ast.Node) {
	switch x := s.(type) {
	case *ast.AssignStmt:
		collectExprListSpine(x.Lhs, out)
		collectExprListSpine(x.Rhs, out)
	case *ast.ExprStmt:
		collectExprSpine(x.X, out)
	case *ast.ReturnStmt:
		collectExprListSpine(x.Results, out)
	case *ast.DeferStmt:
		collectExprSpine(x.Call, out)
	case *ast.GoStmt:
		collectExprSpine(x.Call, out)
	case *ast.SendStmt:
		collectExprSpine(x.Chan, out)
		collectExprSpine(x.Value, out)
	case *ast.IncDecStmt:
		collectExprSpine(x.X, out)
	case *ast.DeclStmt:
		collectExprSpine(x.Decl, out)
	}
}

// IfStmtOf returns the if statement st carries: st itself when it is an
// *ast.IfStmt, or the statement a LabeledStmt chain ends in.
func IfStmtOf(st ast.Stmt) *ast.IfStmt {
	switch v := st.(type) {
	case *ast.IfStmt:
		return v
	case *ast.LabeledStmt:
		return IfStmtOf(v.Stmt)
	}
	return nil
}

// Diverges reports whether every path through st leaves the enclosing
// statement list without falling through: it ends in a return, a panic,
// a continue, or an os.Exit call, or is an if/else or block whose arms
// all diverge.
func Diverges(st ast.Stmt) bool {
	switch v := st.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return v.Tok == token.CONTINUE
	case *ast.ExprStmt:
		return exitsCall(v.X)
	case *ast.BlockStmt:
		return stmtListDiverges(v)
	case *ast.LabeledStmt:
		return Diverges(v.Stmt)
	case *ast.IfStmt:
		return v.Else != nil && Diverges(v.Body) && Diverges(v.Else)
	}
	return false
}

func stmtListDiverges(b *ast.BlockStmt) bool {
	return b != nil && len(b.List) > 0 && Diverges(b.List[len(b.List)-1])
}

func exitsCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name == "panic"
	case *ast.SelectorExpr:
		pkg, ok := fn.X.(*ast.Ident)
		return ok && pkg.Name == "os" && fn.Sel.Name == "Exit"
	}
	return false
}

func containsPath(st ast.Node, node ast.Node, parents map[ast.Node]ast.Node) bool {
	for c := node; c != nil; {
		p, ok := parents[c]
		if !ok || p == nil {
			return false
		}
		if p == st {
			return true
		}
		c = p
	}
	return false
}
