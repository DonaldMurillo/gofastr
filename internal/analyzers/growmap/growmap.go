// Package growmap reports a write that adds a key derived from the caller's
// context or request to a map field of a long-lived struct when nothing in the
// package bounds the map: no len cap, no time-driven sweep and no deferred
// release. Refuse past a maximum or expire the entries on a ticker; a map
// bounded by construction carries //gofastr:allow(growmap) <why>.
package growmap

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "growmap",
	Doc:  "forbids growing a long-lived map keyed by the caller's identity (ctx, request) with no len cap and no time-driven sweep",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	var files []*ast.File
	for _, f := range pass.Files {
		if !pathflow.IsTestFile(pass, f) {
			files = append(files, f)
		}
	}
	lenChecked := map[*types.Var]bool{}
	swept := map[*types.Var]bool{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if be, ok := n.(*ast.BinaryExpr); ok {
				switch be.Op {
				case token.LSS, token.LEQ, token.GTR, token.GEQ, token.EQL, token.NEQ:
					for _, side := range []ast.Expr{be.X, be.Y} {
						if fv := lenOfField(pass, side); fv != nil && !lenVsZero(be) {
							lenChecked[fv] = true
						}
					}
				}
			}
			return true
		})
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			markSweeps(pass, fd.Body, swept)
		}
	}

	mentions := map[*types.Func]map[*types.Var]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			if fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func); ok {
				mentions[fn] = fieldsNamed(pass, fd.Body)
			}
		}
	}

	done := map[*types.Var]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			roots := identityParams(pass, fd.Type)
			released := deferReleased(pass, fd.Body, mentions)
			checkBody(pass, fd.Body, roots, lenChecked, swept, released, done)
		}
	}
	return nil, nil
}

func lenVsZero(be *ast.BinaryExpr) bool {
	for _, side := range []ast.Expr{be.X, be.Y} {
		if lit, ok := ast.Unparen(side).(*ast.BasicLit); ok && lit.Kind == token.INT && lit.Value == "0" {
			return true
		}
	}
	return false
}

func fieldsNamed(pass *analysis.Pass, body ast.Node) map[*types.Var]bool {
	out := map[*types.Var]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if fv := fieldOf(pass, sel); fv != nil {
				out[fv] = true
			}
		}
		return true
	})
	return out
}

func deferReleased(pass *analysis.Pass, body *ast.BlockStmt, mentions map[*types.Func]map[*types.Var]bool) map[*types.Var]bool {
	out := map[*types.Var]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		ds, ok := n.(*ast.DeferStmt)
		if !ok {
			return true
		}
		ast.Inspect(ds.Call, func(m ast.Node) bool {
			switch x := m.(type) {
			case *ast.SelectorExpr:
				if fv := fieldOf(pass, x); fv != nil {
					out[fv] = true
				}
			case *ast.Ident:
				if fn, ok := pass.TypesInfo.Uses[x].(*types.Func); ok {
					for fv := range mentions[fn] {
						out[fv] = true
					}
				}
			}
			return true
		})
		return true
	})
	return out
}

func identityParams(pass *analysis.Pass, ft *ast.FuncType) map[types.Object]bool {
	out := map[types.Object]bool{}
	for _, fl := range ft.Params.List {
		t := pass.TypesInfo.TypeOf(fl.Type)
		if !isIdentityType(t) {
			continue
		}
		for _, n := range fl.Names {
			if obj := pass.TypesInfo.Defs[n]; obj != nil {
				out[obj] = true
			}
		}
	}
	return out
}

func isIdentityType(t types.Type) bool {
	if t == nil {
		return false
	}
	if astx.IsNamed(types.Unalias(t), "context", "Context") {
		return true
	}
	if p, ok := t.(*types.Pointer); ok && astx.IsNamed(types.Unalias(p.Elem()), "net/http", "Request") {
		return true
	}
	return false
}

func checkBody(pass *analysis.Pass, body *ast.BlockStmt, roots map[types.Object]bool, lenChecked, swept, released, done map[*types.Var]bool) {
	assigns := map[types.Object][]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			if len(s.Lhs) == len(s.Rhs) {
				for i, l := range s.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
							assigns[obj] = append(assigns[obj], s.Rhs[i])
						}
					}
				}
			} else if len(s.Rhs) == 1 {
				for _, l := range s.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
							assigns[obj] = append(assigns[obj], s.Rhs[0])
						}
					}
				}
			}
		case *ast.ValueSpec:
			for i, id := range s.Names {
				if i < len(s.Values) {
					if obj := pass.TypesInfo.Defs[id]; obj != nil {
						assigns[obj] = append(assigns[obj], s.Values[i])
					}
				}
			}
		}
		return true
	})

	report := func(idx *ast.IndexExpr) {
		if len(roots) == 0 {
			return
		}
		fv := longLivedMapField(pass, idx.X)
		if fv == nil || lenChecked[fv] || swept[fv] || released[fv] || done[fv] {
			return
		}
		if !derivesFrom(pass, idx.Index, roots, assigns, 0) {
			return
		}
		done[fv] = true
		pass.Reportf(idx.Pos(), "%s grows by a key derived from the caller (context or request) and nothing bounds it: no len(%s) cap in the package and no time-driven sweep deletes from it, so a caller minting identities (peer addresses) grows it without limit; refuse past a max or expire it on a ticker", fv.Name(), fv.Name())
	}

	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.FuncLit:
			inner := identityParams(pass, s.Type)
			for k := range roots {
				inner[k] = true
			}
			checkBody(pass, s.Body, inner, lenChecked, swept, released, done)
			return false
		case *ast.AssignStmt:
			if s.Tok == token.DEFINE {
				return true
			}
			for _, l := range s.Lhs {
				if idx, ok := l.(*ast.IndexExpr); ok {
					report(idx)
				}
			}
		case *ast.IncDecStmt:
			if idx, ok := s.X.(*ast.IndexExpr); ok {
				report(idx)
			}
		}
		return true
	})
}

func longLivedMapField(pass *analysis.Pass, e ast.Expr) *types.Var {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	fv, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Var)
	if !ok || !fv.IsField() {
		return nil
	}
	if _, ok := fv.Type().Underlying().(*types.Map); !ok {
		return nil
	}
	base := pass.TypesInfo.TypeOf(sel.X)
	if _, ok := base.(*types.Pointer); ok {
		return fv
	}
	if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
		if v, ok := pass.TypesInfo.Uses[id].(*types.Var); ok && v.Parent() == pass.Pkg.Scope() {
			return fv
		}
	}
	return nil
}

func derivesFrom(pass *analysis.Pass, e ast.Expr, roots map[types.Object]bool, assigns map[types.Object][]ast.Expr, depth int) bool {
	if depth > 6 || e == nil {
		return false
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		obj := pass.TypesInfo.Uses[id]
		if obj == nil {
			return true
		}
		if roots[obj] {
			found = true
			return false
		}
		if v, ok := obj.(*types.Var); ok && !v.IsField() {
			for _, rhs := range assigns[obj] {
				if derivesFrom(pass, rhs, roots, assigns, depth+1) {
					found = true
					return false
				}
			}
		}
		return true
	})
	return found
}

func lenOfField(pass *analysis.Pass, e ast.Expr) *types.Var {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return nil
	}
	if b, ok := pass.TypesInfo.Uses[id].(*types.Builtin); !ok || b.Name() != "len" {
		return nil
	}
	return fieldOf(pass, call.Args[0])
}

func fieldOf(pass *analysis.Pass, e ast.Expr) *types.Var {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	fv, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Var)
	if !ok || !fv.IsField() {
		return nil
	}
	return fv
}

func markSweeps(pass *analysis.Pass, body *ast.BlockStmt, swept map[*types.Var]bool) {
	parent := dominance.Parents(body)
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			id, ok := x.Fun.(*ast.Ident)
			if !ok || len(x.Args) == 0 {
				return true
			}
			b, ok := pass.TypesInfo.Uses[id].(*types.Builtin)
			if !ok || (b.Name() != "delete" && b.Name() != "clear") {
				return true
			}
			if fv := fieldOf(pass, x.Args[0]); fv != nil && timeDrivenAt(pass, parent, x) {
				swept[fv] = true
			}
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				if fv := fieldOf(pass, l); fv != nil {
					if _, ok := fv.Type().Underlying().(*types.Map); ok && timeDrivenAt(pass, parent, x) {
						swept[fv] = true
					}
				}
			}
		}
		return true
	})
}

func timeDrivenAt(pass *analysis.Pass, parent map[ast.Node]ast.Node, node ast.Node) bool {
	var top ast.Node
	for prev, n := node, parent[node]; n != nil; prev, n = n, parent[n] {
		if _, ok := n.(*ast.BlockStmt); ok {
			top = prev
		}
		switch a := n.(type) {
		case *ast.IfStmt:
			if timeCompares(pass, a.Cond) {
				return true
			}
		case *ast.CommClause:
			if timeChannelCase(pass, a.Comm) {
				return true
			}
		case *ast.RangeStmt:
			if clockChan(pass, a.X) {
				return true
			}
		case *ast.ForStmt:
			if clockGated(pass, a.Body, top) {
				return true
			}
		}
	}
	return false
}

func timeCompares(pass *analysis.Pass, cond ast.Expr) bool {
	found := false
	ast.Inspect(cond, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
		if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "time" {
			return true
		}
		switch fn.Name() {
		case "Since", "Until", "Before", "After", "Sub",
			"Now", "Unix", "UnixMicro", "UnixMilli", "UnixNano", "Compare":
			found = true
		}
		return true
	})
	return found
}

func timeChannelCase(pass *analysis.Pass, comm ast.Stmt) bool {
	var chans []ast.Expr
	switch c := comm.(type) {
	case *ast.AssignStmt:
		for _, r := range c.Rhs {
			if u, ok := r.(*ast.UnaryExpr); ok && u.Op == token.ARROW {
				chans = append(chans, u.X)
			}
		}
	case *ast.ExprStmt:
		if u, ok := c.X.(*ast.UnaryExpr); ok && u.Op == token.ARROW {
			chans = append(chans, u.X)
		}
	}
	for _, ch := range chans {
		if isTimeChan(pass.TypesInfo.TypeOf(ch)) {
			return true
		}
	}
	return false
}

func isTimeChan(t types.Type) bool {
	ch, ok := t.Underlying().(*types.Chan)
	if !ok {
		return false
	}
	n, ok := ch.Elem().(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "time" && n.Obj().Name() == "Time"
}

func clockChan(pass *analysis.Pass, e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.SelectorExpr:
		if x.Sel.Name != "C" {
			return false
		}
		t := pass.TypesInfo.TypeOf(x.X)
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		n, ok := t.(*types.Named)
		return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "time" && (n.Obj().Name() == "Ticker" || n.Obj().Name() == "Timer")
	case *ast.CallExpr:
		sel, ok := x.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
		return ok && fn.Pkg() != nil && fn.Pkg().Path() == "time" && (fn.Name() == "Tick" || fn.Name() == "After")
	}
	return false
}

func clockGated(pass *analysis.Pass, body *ast.BlockStmt, top ast.Node) bool {
	for _, st := range body.List {
		if st == top {
			return false
		}
		switch x := st.(type) {
		case *ast.ExprStmt, *ast.AssignStmt:
			if timeChannelCase(pass, st) {
				return true
			}
		case *ast.SelectStmt:
			if selectWaitsOnClock(pass, x) {
				return true
			}
		}
	}
	return false
}

func selectWaitsOnClock(pass *analysis.Pass, sel *ast.SelectStmt) bool {
	clock := false
	for _, c := range sel.Body.List {
		cc, ok := c.(*ast.CommClause)
		if !ok {
			continue
		}
		if cc.Comm != nil && timeChannelCase(pass, cc.Comm) {
			clock = true
			continue
		}
		if !leavesIteration(cc.Body) {
			return false
		}
	}
	return clock
}

func leavesIteration(list []ast.Stmt) bool {
	if len(list) == 0 {
		return false
	}
	switch x := list[len(list)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return x.Tok == token.CONTINUE || x.Tok == token.GOTO || (x.Tok == token.BREAK && x.Label != nil)
	case *ast.ExprStmt:
		call, ok := x.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		id, ok := call.Fun.(*ast.Ident)
		return ok && id.Name == "panic"
	}
	return false
}
