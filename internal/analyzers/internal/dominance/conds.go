package dominance

import "go/ast"

// Cond is a condition expression known to hold with the given polarity
// (WantTrue == true means Expr evaluated true; false means Expr evaluated
// false) on every path reaching a node.
type Cond struct {
	Expr     ast.Expr
	WantTrue bool
}

// DominatingConds returns every condition known to hold at node within
// body: enclosing if then/else branches, tagless switch cases, and
// preceding sibling if-statements whose taken or else branch diverges.
func DominatingConds(node ast.Node, parents map[ast.Node]ast.Node, body ast.Node) []Cond {
	out := enclosingBranchConds(node, parents, body)
	for _, list := range Prefix(node, parents, body) {
		for _, st := range list {
			if c, ok := divergingIfCond(st); ok {
				out = append(out, c)
			}
		}
	}
	return out
}

func enclosingBranchConds(node ast.Node, parents map[ast.Node]ast.Node, body ast.Node) []Cond {
	var out []Cond
	for cur := node; cur != nil; {
		p := parents[cur]
		if p == nil {
			break
		}
		if c, ok := branchCond(cur, p, parents, body); ok {
			out = append(out, c)
		}
		if p == body {
			break
		}
		cur = p
	}
	return out
}

func branchCond(cur, p ast.Node, parents map[ast.Node]ast.Node, body ast.Node) (Cond, bool) {
	if p == body {
		return Cond{}, false
	}
	switch x := p.(type) {
	case *ast.IfStmt:
		if x.Cond == nil {
			return Cond{}, false
		}
		if cur == x.Body {
			return Cond{Expr: x.Cond, WantTrue: true}, true
		}
		if cur == x.Else {
			return Cond{Expr: x.Cond, WantTrue: false}, true
		}
	case *ast.CaseClause:
		if len(x.List) == 1 && isTaglessSwitch(parents[p], parents) {
			return Cond{Expr: x.List[0], WantTrue: true}, true
		}
	}
	return Cond{}, false
}

func isTaglessSwitch(block ast.Node, parents map[ast.Node]ast.Node) bool {
	if block == nil {
		return false
	}
	sw, ok := parents[block].(*ast.SwitchStmt)
	return ok && sw.Tag == nil
}

func divergingIfCond(st ast.Stmt) (Cond, bool) {
	iff := IfStmtOf(st)
	if iff == nil || iff.Cond == nil {
		return Cond{}, false
	}
	bodyDiv := Diverges(iff.Body)
	elseDiv := iff.Else != nil && Diverges(iff.Else)
	switch {
	case bodyDiv && !elseDiv:
		return Cond{Expr: iff.Cond, WantTrue: false}, true
	case elseDiv && !bodyDiv:
		return Cond{Expr: iff.Cond, WantTrue: true}, true
	}
	return Cond{}, false
}

// Dominates reports whether check executes before sink on every path
// through body: check sits inside the spine of a statement in Prefix or
// of an enclosing statement on the path from sink to body. A nil sink
// or nil body keeps the unordered posture (returns true).
func Dominates(check, sink ast.Node, parents map[ast.Node]ast.Node, body ast.Node) bool {
	if sink == nil || body == nil {
		return true
	}
	if check == nil || check.Pos() > sink.Pos() {
		return false
	}
	if parents == nil {
		parents = Parents(body)
	}
	for _, list := range Prefix(sink, parents, body) {
		for _, st := range list {
			if spineHolds(st, check) {
				return true
			}
		}
	}
	return enclosingSpineHolds(check, sink, parents, body)
}

func enclosingSpineHolds(check, sink ast.Node, parents map[ast.Node]ast.Node, body ast.Node) bool {
	for cur := sink; cur != nil; {
		p := parents[cur]
		if p == nil || p == body {
			return false
		}
		if st, ok := p.(ast.Stmt); ok && spineHolds(st, check) {
			return true
		}
		cur = p
	}
	return false
}

func spineHolds(n, check ast.Node) bool {
	for _, part := range Spine(n) {
		if e, ok := part.(ast.Expr); ok && e.Pos() <= check.Pos() && check.End() <= e.End() {
			return true
		}
	}
	return false
}
