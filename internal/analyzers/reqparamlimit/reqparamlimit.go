// Package reqparamlimit reports a limit-shaped value taken from a decoded
// request map (params["limit"] and its siblings) and passed, with no clamp
// in between, to a parameter whose name is limit-shaped: the client then
// sizes the server's work. Compare it with a constant or a max* bound, or
// cap it with min.
package reqparamlimit

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"strconv"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

const Doc = "report request-sourced limit-shaped map values passed to limit-shaped parameters without a clamp"

var Analyzer = &analysis.Analyzer{
	Name: "reqparamlimit",
	Doc:  Doc,
	Run:  run,
}

var nameRe = regexp.MustCompile(`(?i)^(limit|max|hits|count|page_?size|batch_?size|top|take)$`)

var maxRe = regexp.MustCompile(`(?i)^max`)

func run(pass *analysis.Pass) (any, error) {
	for _, b := range astx.AllBodies(pass.Files...) {
		w := &walker{pass: pass, tainted: map[string]string{}}
		w.block(b.List)
	}
	return nil, nil
}

type walker struct {
	pass    *analysis.Pass
	tainted map[string]string
}

func (w *walker) block(list []ast.Stmt) {
	for _, s := range list {
		w.stmt(s)
	}
}

func (w *walker) copy() map[string]string {
	c := make(map[string]string, len(w.tainted))
	for k, v := range w.tainted {
		c[k] = v
	}
	return c
}

func (w *walker) assign(name string, key string, tainted bool) {
	if name == "" || name == "_" {
		return
	}
	if tainted {
		w.tainted[name] = key
	} else {
		delete(w.tainted, name)
	}
}

func (w *walker) stmt(s ast.Stmt) {
	switch st := s.(type) {
	case *ast.AssignStmt:
		w.checkUses(st.Rhs)
		key, tainted := w.rhsTaint(st.Rhs)
		for _, lhs := range st.Lhs {
			if id, ok := ast.Unparen(lhs).(*ast.Ident); ok {
				w.assign(id.Name, key, tainted)
			}
		}
	case *ast.DeclStmt:
		gd, ok := st.Decl.(*ast.GenDecl)
		if !ok {
			return
		}
		for _, sp := range gd.Specs {
			vs, ok := sp.(*ast.ValueSpec)
			if !ok {
				continue
			}
			w.checkUses(vs.Values)
			key, tainted := w.rhsTaint(vs.Values)
			for _, n := range vs.Names {
				w.assign(n.Name, key, tainted)
			}
		}
	case *ast.ExprStmt:
		w.checkUses([]ast.Expr{st.X})
	case *ast.ReturnStmt:
		w.checkUses(st.Results)
	case *ast.SendStmt:
		w.checkUses([]ast.Expr{st.Value})
	case *ast.GoStmt:
		w.checkUses([]ast.Expr{st.Call})
	case *ast.DeferStmt:
		w.checkUses([]ast.Expr{st.Call})
	case *ast.IncDecStmt:
	case *ast.IfStmt:
		if st.Init != nil {
			w.stmt(st.Init)
		}
		for _, id := range w.clampIDs(st.Cond) {
			delete(w.tainted, id)
		}
		saved := w.tainted
		w.tainted = w.copy()
		w.block(st.Body.List)
		w.tainted = saved
		if st.Else != nil {
			w.tainted = w.copy()
			w.stmt(st.Else)
			w.tainted = saved
		}
	case *ast.TypeSwitchStmt:
		w.typeSwitch(st)
	case *ast.SwitchStmt:
		if st.Init != nil {
			w.stmt(st.Init)
		}
		if st.Tag != nil {
			w.checkUses([]ast.Expr{st.Tag})
		}
		for _, cc := range st.Body.List {
			cl, ok := cc.(*ast.CaseClause)
			if !ok {
				continue
			}
			for _, e := range cl.List {
				for _, id := range w.clampIDs(e) {
					delete(w.tainted, id)
				}
			}
			saved := w.tainted
			w.tainted = w.copy()
			w.block(cl.Body)
			w.tainted = saved
		}
	case *ast.ForStmt:
		if st.Init != nil {
			w.stmt(st.Init)
		}
		if st.Cond != nil {
			for _, id := range w.clampIDs(st.Cond) {
				delete(w.tainted, id)
			}
		}
		saved := w.tainted
		w.tainted = w.copy()
		w.block(st.Body.List)
		w.tainted = saved
	case *ast.RangeStmt:
		if st.X != nil {
			w.checkUses([]ast.Expr{st.X})
		}
		saved := w.tainted
		w.tainted = w.copy()
		w.block(st.Body.List)
		w.tainted = saved
	case *ast.SelectStmt:
		if st.Body == nil {
			return
		}
		for _, cc := range st.Body.List {
			cl, ok := cc.(*ast.CommClause)
			if !ok {
				continue
			}
			switch comm := cl.Comm.(type) {
			case *ast.ExprStmt:
				w.checkUses([]ast.Expr{comm.X})
			case *ast.AssignStmt:
				w.checkUses(comm.Rhs)
			}
			saved := w.tainted
			w.tainted = w.copy()
			w.block(cl.Body)
			w.tainted = saved
		}
	case *ast.BlockStmt:
		saved := w.tainted
		w.tainted = w.copy()
		w.block(st.List)
		w.tainted = saved
	case *ast.LabeledStmt:
		w.stmt(st.Stmt)
	}
}

func (w *walker) typeSwitch(st *ast.TypeSwitchStmt) {
	vn, key, isEx := w.typeSwitchExtract(st)
	if isEx {
		w.tainted[vn] = key
	}
	type clauseOut struct {
		assigned map[string]bool
		taint    map[string]string
	}
	var outs []clauseOut
	for _, cc := range st.Body.List {
		cl, ok := cc.(*ast.CaseClause)
		if !ok {
			continue
		}
		saved := w.tainted
		w.tainted = w.copy()
		w.block(cl.Body)
		outs = append(outs, clauseOut{assigned: assignedIdents(cl.Body), taint: w.tainted})
		w.tainted = saved
	}
	if isEx {
		delete(w.tainted, vn)
		for _, o := range outs {
			for id := range o.assigned {
				if k, ok := o.taint[id]; ok {
					w.tainted[id] = k
				}
			}
		}
	}
}

func (w *walker) typeSwitchExtract(ts *ast.TypeSwitchStmt) (string, string, bool) {
	if ts.Assign == nil {
		return "", "", false
	}
	as, ok := ts.Assign.(*ast.AssignStmt)
	if !ok || len(as.Rhs) != 1 || len(as.Lhs) != 1 {
		return "", "", false
	}
	assert, ok := as.Rhs[0].(*ast.TypeAssertExpr)
	if !ok || assert.Type != nil {
		return "", "", false
	}
	id, ok := as.Lhs[0].(*ast.Ident)
	if !ok {
		return "", "", false
	}
	key, ok := w.extractKey(assert.X)
	if !ok {
		return "", "", false
	}
	return id.Name, key, true
}

func (w *walker) extractKey(x ast.Expr) (string, bool) {
	idx, ok := x.(*ast.IndexExpr)
	if !ok {
		return "", false
	}
	lit, ok := idx.Index.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	key, err := strconv.Unquote(lit.Value)
	if err != nil || !nameRe.MatchString(key) {
		return "", false
	}
	mt, ok := w.pass.TypesInfo.TypeOf(idx.X).Underlying().(*types.Map)
	if !ok {
		return "", false
	}
	if b, ok := mt.Key().(*types.Basic); !ok || b.Info()&types.IsString == 0 {
		return "", false
	}
	itf, ok := mt.Elem().Underlying().(*types.Interface)
	if !ok || itf.NumMethods() != 0 {
		return "", false
	}
	return key, true
}

func (w *walker) rhsTaint(exprs []ast.Expr) (string, bool) {
	clamped, found := false, false
	var key string
	for _, e := range exprs {
		ast.Inspect(e, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			switch n2 := n.(type) {
			case *ast.Ident:
				if k, ok := w.tainted[n2.Name]; ok && !found {
					found, key = true, k
				}
			case *ast.CallExpr:
				if b, ok := typeutil.Callee(w.pass.TypesInfo, n2).(*types.Builtin); ok && (b.Name() == "min" || b.Name() == "max") {
					clamped = true
				}
			case *ast.TypeAssertExpr:
				if k, ok := w.extractKey(n2.X); ok && !found {
					found, key = true, k
				}
			case *ast.IndexExpr:
				if k, ok := w.extractKey(n2); ok && !found {
					found, key = true, k
				}
			}
			return true
		})
	}
	if clamped {
		return "", false
	}
	return key, found
}

func (w *walker) argTaint(arg ast.Expr) (string, bool) {
	var key string
	found := false
	ast.Inspect(arg, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		switch e := n.(type) {
		case *ast.Ident:
			if k, ok := w.tainted[e.Name]; ok && !found {
				found, key = true, k
			}
		case *ast.TypeAssertExpr:
			if k, ok := w.extractKey(e.X); ok && !found {
				found, key = true, k
			}
		case *ast.IndexExpr:
			if k, ok := w.extractKey(e); ok && !found {
				found, key = true, k
			}
		}
		return true
	})
	return key, found
}

func (w *walker) checkUses(exprs []ast.Expr) {
	for _, e := range exprs {
		ast.Inspect(e, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			if call, ok := n.(*ast.CallExpr); ok {
				w.checkCall(call)
			}
			return true
		})
	}
}

const (
	calleeBuiltin = iota
	calleeResolved
	calleeUnresolved
)

func (w *walker) callee(call *ast.CallExpr) (int, *types.Signature, string) {
	if tv, ok := w.pass.TypesInfo.Types[call.Fun]; ok && tv.IsType() {
		return calleeBuiltin, nil, ""
	}
	switch fn := typeutil.Callee(w.pass.TypesInfo, call).(type) {
	case *types.Builtin:
		return calleeBuiltin, nil, ""
	case *types.Func:
		if sig, ok := fn.Type().(*types.Signature); ok {
			return calleeResolved, sig, fn.Name()
		}
	}
	if tv, ok := w.pass.TypesInfo.Types[call.Fun]; ok && tv.Type != nil {
		if sig, ok := tv.Type.Underlying().(*types.Signature); ok {
			return calleeResolved, sig, ""
		}
	}
	return calleeUnresolved, nil, ""
}

func paramNameAt(sig *types.Signature, i int) string {
	params := sig.Params()
	n := params.Len()
	if n == 0 {
		return ""
	}
	if sig.Variadic() && i >= n-1 {
		i = n - 1
	}
	if i >= n {
		return ""
	}
	return params.At(i).Name()
}

func (w *walker) checkCall(call *ast.CallExpr) {
	if call.Ellipsis.IsValid() {
		return
	}
	kind, sig, fnName := w.callee(call)
	if kind == calleeBuiltin {
		return
	}
	for i, arg := range call.Args {
		key, tainted := w.argTaint(arg)
		if !tainted {
			continue
		}
		if kind == calleeResolved {
			name := paramNameAt(sig, i)
			if nameRe.MatchString(name) {
				if fnName == "" {
					fnName = "callee"
				}
				w.pass.Reportf(arg.Pos(), "reqparamlimit: request-sourced params[%q] passed unclamped to %s's %q parameter; clamp it against a constant or max* bound before the call, or cap it with min/max", key, fnName, name)
				return
			}
		} else if i == len(call.Args)-1 {
			w.pass.Reportf(arg.Pos(), "reqparamlimit: request-sourced params[%q] passed unclamped to the final parameter of an unresolved callee; clamp it against a constant or max* bound before the call", key)
			return
		}
	}
}

func (w *walker) clampIDs(cond ast.Expr) []string {
	var cleared []string
	ast.Inspect(cond, func(n ast.Node) bool {
		bin, ok := n.(*ast.BinaryExpr)
		if !ok {
			return true
		}
		switch bin.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		default:
			return true
		}
		lx, rx := ast.Unparen(bin.X), ast.Unparen(bin.Y)
		if li, ok := lx.(*ast.Ident); ok && w.tainted[li.Name] != "" && isBound(rx) {
			cleared = append(cleared, li.Name)
		}
		if ri, ok := rx.(*ast.Ident); ok && w.tainted[ri.Name] != "" && isBound(lx) {
			cleared = append(cleared, ri.Name)
		}
		return true
	})
	return cleared
}

func isBound(e ast.Expr) bool {
	e = ast.Unparen(e)
	if _, ok := e.(*ast.BasicLit); ok {
		return true
	}
	if id, ok := e.(*ast.Ident); ok {
		return maxRe.MatchString(id.Name)
	}
	if sel, ok := e.(*ast.SelectorExpr); ok {
		return maxRe.MatchString(sel.Sel.Name)
	}
	return false
}

func assignedIdents(list []ast.Stmt) map[string]bool {
	m := map[string]bool{}
	for _, s := range list {
		ast.Inspect(s, func(n ast.Node) bool {
			if as, ok := n.(*ast.AssignStmt); ok {
				for _, l := range as.Lhs {
					if id, ok := ast.Unparen(l).(*ast.Ident); ok && id.Name != "_" {
						m[id.Name] = true
					}
				}
			}
			return true
		})
	}
	return m
}
