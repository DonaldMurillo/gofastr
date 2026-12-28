package analyzers

import (
	"go/ast"
	"go/token"
	"slices"
)

// guardUses finds the router variables of one file that a guard was passed
// to with Use, which covers every route on that router and its sub-groups,
// registered before it or, when no return lies between, after.
type guardUses struct {
	file    *ast.File
	imports map[string]string
	sites   []guardUse
}

// guardUse is a Use that always runs when its variable's block does.
type guardUse struct {
	on    *ast.Ident
	block *ast.BlockStmt
}

func collectGuardUses(file *ast.File, imports map[string]string) *guardUses {
	u := &guardUses{file: file, imports: imports}
	ast.Inspect(file, func(n ast.Node) bool {
		block, ok := n.(*ast.BlockStmt)
		if !ok {
			return true
		}
		for _, stmt := range block.List {
			if s, ok := stmt.(*ast.ExprStmt); ok {
				if on := u.guardedByUse(s.X); on != nil {
					u.sites = append(u.sites, guardUse{on: on, block: block})
				}
			}
		}
		return true
	})
	return u
}

// guardedByUse is the variable a statement such as r.Use(guard) or
// app.Router().Use(guard) guards, or nil.
func (u *guardUses) guardedByUse(e ast.Expr) *ast.Ident {
	guarded := false
	for {
		e = unparen(e)
		if id, ok := e.(*ast.Ident); ok && guarded {
			return id
		}
		recv, method, call, ok := selectorCall(e)
		if !ok || method != "Use" && method != "Router" {
			return nil
		}
		guarded = guarded || method == "Use" && u.anyGuard(call.Args)
		e = recv
	}
}

func (u *guardUses) anyGuard(mw []ast.Expr) bool {
	return slices.ContainsFunc(mw, func(e ast.Expr) bool { return isGuard(u.imports, e) })
}

// covers reports whether every request to a route on recv passes a guard
// that was given to Use on recv or on a router above it.
func (u *guardUses) covers(recv ast.Expr) bool { return u.coversAt(recv, recv.Pos()) }

// coversAt is covers for a route registered at pos. A Use written after the
// route counts only when no return between the two can leave the block with
// the route registered and the guard not.
func (u *guardUses) coversAt(recv ast.Expr, pos token.Pos) bool {
	if len(u.sites) == 0 {
		return false
	}
	id, ok := unparen(recv).(*ast.Ident)
	if !ok {
		above, method, call, ok := selectorCall(unparen(recv))
		return ok && (method == "Use" && u.anyGuard(call.Args) ||
			(method == "Use" || method == "Router" || method == "Group") && u.coversAt(above, pos))
	}
	v := u.variable(id)
	if v.declared == nil {
		return false
	}
	return slices.ContainsFunc(u.sites, func(s guardUse) bool {
		return s.on.Name == id.Name && s.block == v.block && u.variable(s.on).declared == v.declared &&
			!returnsBetween(s.block, pos, s.on.Pos())
	}) || v.value != nil && u.coversAt(v.value, pos)
}

// returnsBetween reports that the Use at use may not run though the route at
// route is registered: a return of block's own function, a goto past the Use,
// or a break or continue of a loop or switch around block lies between the
// two, or a goto before the Use lands between it and a later route. A route
// in a loop inside block counts from the loop's start, since a later pass can
// leave from a statement written above it.
func returnsBetween(block *ast.BlockStmt, route, use token.Pos) bool {
	s := leaveScan{from: loopStart(block, route), to: use, labels: blockLabels(block)}
	s.scan(block, false, false)
	return s.found || s.gotoLandsBefore(block, route)
}

type leaveScan struct {
	from, to token.Pos
	labels   map[string]token.Pos // the labels written in the block
	found    bool
}

// loopStart is the start of the outermost loop in block that holds pos, or
// pos when none does.
func loopStart(block *ast.BlockStmt, pos token.Pos) token.Pos {
	start := pos
	ast.Inspect(block, func(n ast.Node) bool {
		if n == nil || start != pos || pos < n.Pos() || n.End() <= pos {
			return false
		}
		switch n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ForStmt, *ast.RangeStmt:
			start = n.Pos()
		}
		return true
	})
	return start
}

func blockLabels(block *ast.BlockStmt) map[string]token.Pos {
	labels := map[string]token.Pos{}
	ast.Inspect(block, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.LabeledStmt:
			labels[n.Label.Name] = n.Pos()
		}
		return true
	})
	return labels
}

// scan walks n. loop and breakable say whether a for, or a for, switch or
// select, inside the scanned block holds n, so a bare continue or break
// stays inside the block.
func (s *leaveScan) scan(n ast.Node, loop, breakable bool) {
	ast.Inspect(n, func(c ast.Node) bool {
		if c == nil || s.found {
			return false
		}
		if c == n {
			return true
		}
		switch c := c.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ForStmt, *ast.RangeStmt:
			s.scan(c, true, true)
			return false
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			s.scan(c, loop, true)
			return false
		case *ast.ReturnStmt:
			s.found = s.between(c.Pos())
		case *ast.BranchStmt:
			s.found = s.between(c.Pos()) && s.leaves(c, loop, breakable)
		}
		return true
	})
}

func (s *leaveScan) between(pos token.Pos) bool { return s.from < pos && pos < s.to }

// leaves reports whether b skips the Use: a goto to a label outside the block
// or after the Use, a break or continue to a label outside the block, or a
// bare one that no loop or switch inside the block takes.
func (s *leaveScan) leaves(b *ast.BranchStmt, loop, breakable bool) bool {
	if b.Tok == token.FALLTHROUGH {
		return false
	}
	if b.Label != nil {
		at, inside := s.labels[b.Label.Name]
		return !inside || b.Tok == token.GOTO && at > s.to
	}
	return b.Tok == token.BREAK && !breakable || b.Tok == token.CONTINUE && !loop
}

// gotoLandsBefore reports a goto written before the Use whose label stands
// between the Use and a route registered after it.
func (s *leaveScan) gotoLandsBefore(block *ast.BlockStmt, route token.Pos) bool {
	found := false
	ast.Inspect(block, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BranchStmt:
			at := token.NoPos
			if n.Label != nil {
				at = s.labels[n.Label.Name]
			}
			found = found || n.Tok == token.GOTO && n.Pos() < s.to && s.to < at && at <= route
		}
		return !found
	})
	return found
}

// variable is where a name was declared. declared is nil when the name is
// not a local or was assigned again before the use.
type variable struct {
	declared ast.Node
	block    *ast.BlockStmt
	value    ast.Expr
}

func (u *guardUses) variable(use *ast.Ident) (v variable) {
	i := slices.IndexFunc(u.file.Decls, func(d ast.Decl) bool { return d.Pos() <= use.Pos() && use.Pos() < d.End() })
	if i < 0 {
		return v
	}
	ast.PreorderStack(u.file.Decls[i], nil, func(n ast.Node, stack []ast.Node) bool {
		if n.Pos() >= use.Pos() {
			return false
		}
		if entityNameHidden(n, use) {
			v = variable{}
			switch f := n.(type) {
			case *ast.FuncDecl:
				v = variable{declared: f, block: f.Body}
			case *ast.FuncLit:
				v = variable{declared: f, block: f.Body}
			}
		} else if value, hit := entityBinding(n, stack, use); hit {
			v = variable{value: value}
			if a, ok := n.(*ast.AssignStmt); !ok || a.Tok == token.DEFINE {
				v.declared, v.block = n, declaringBlock(stack)
			}
		}
		return true
	})
	return v
}

// declaringBlock is the block a declaration under stack belongs to, or nil
// for one in the header of an if, for or switch.
func declaringBlock(stack []ast.Node) *ast.BlockStmt {
	for _, n := range slices.Backward(stack) {
		switch n := n.(type) {
		case *ast.BlockStmt:
			return n
		case *ast.GenDecl, *ast.DeclStmt:
		default:
			return nil
		}
	}
	return nil
}
