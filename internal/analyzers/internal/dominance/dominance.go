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
	cur := node
	for {
		p, ok := parents[cur]
		if !ok || p == nil {
			break
		}
		var stmts []ast.Stmt
		switch b := p.(type) {
		case *ast.BlockStmt:
			stmts = b.List
		case *ast.CaseClause:
			stmts = b.Body
		case *ast.CommClause:
			stmts = b.Body
		}
		if stmts != nil {
			for i, st := range stmts {
				if st == cur || containsPath(st, node, parents) {
					out = append(out, stmts[:i])
					break
				}
			}
		}
		if p == body {
			break
		}
		cur = p
	}
	return out
}

// EnclosingIfConds returns the conditions of the enclosing if statements
// whose then-branch holds node: node executes only when each such
// condition held, so a bound in one of them dominates.
func EnclosingIfConds(node ast.Node, parents map[ast.Node]ast.Node, body ast.Node) []ast.Expr {
	var out []ast.Expr
	cur := node
	for {
		p, ok := parents[cur]
		if !ok || p == nil {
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
	var expr func(ast.Node)
	var stmt func(ast.Stmt)

	expr = func(e ast.Node) {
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
			out = append(out, c)
			return true
		})
	}

	stmt = func(s ast.Stmt) {
		switch x := s.(type) {
		case *ast.IfStmt:
			out = append(out, x)
			stmt(x.Init)
			expr(x.Cond)
		case *ast.ForStmt:
			out = append(out, x)
			stmt(x.Init)
			expr(x.Cond)
		case *ast.RangeStmt:
			out = append(out, x)
			expr(x.X)
		case *ast.SwitchStmt:
			out = append(out, x)
			stmt(x.Init)
			expr(x.Tag)
		case *ast.TypeSwitchStmt:
			out = append(out, x)
			stmt(x.Init)
			stmt(x.Assign)
		case *ast.BlockStmt:
			out = append(out, x)
			for _, inner := range x.List {
				stmt(inner)
			}
		case *ast.AssignStmt:
			out = append(out, x)
			for _, e := range x.Lhs {
				expr(e)
			}
			for _, e := range x.Rhs {
				expr(e)
			}
		case *ast.ExprStmt:
			out = append(out, x)
			expr(x.X)
		case *ast.ReturnStmt:
			out = append(out, x)
			for _, e := range x.Results {
				expr(e)
			}
		case *ast.DeferStmt:
			out = append(out, x)
			expr(x.Call)
		case *ast.GoStmt:
			out = append(out, x)
			expr(x.Call)
		case *ast.SendStmt:
			out = append(out, x)
			expr(x.Chan)
			expr(x.Value)
		case *ast.IncDecStmt:
			out = append(out, x)
			expr(x.X)
		case *ast.DeclStmt:
			out = append(out, x)
			expr(x.Decl)
		case *ast.LabeledStmt:
			stmt(x.Stmt)
		case nil:
		default:
			out = append(out, s)
		}
	}

	if st, ok := n.(ast.Stmt); ok {
		stmt(st)
	} else {
		expr(n)
	}
	return out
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
