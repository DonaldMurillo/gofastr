// Package deferreset reports state set before a call that can panic
// (ServeHTTP, Hijack, a host callback) and reset after it outside a
// defer: a panic skips the reset and the state stays set for every later
// caller. Reset in a defer, or recover, reset and re-panic.
package deferreset

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "deferreset",
	Doc:  "report state set before a call that can panic and reset after it outside a defer",
	Run:  run,
}

var (
	setVerbs   = map[string]bool{"begin": true, "claim": true, "acquire": true, "reserve": true}
	resetVerbs = map[string]bool{"release": true, "finish": true, "end": true, "done": true, "abort": true, "complete": true, "unclaim": true}
)

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Body != nil {
					checkUnit(pass, d.Body, d.Type)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, v := range vs.Values {
						if lit, ok := ast.Unparen(v).(*ast.FuncLit); ok && lit.Body != nil {
							checkUnit(pass, lit.Body, lit.Type)
						}
					}
				}
			}
		}
	}
	return nil, nil
}

func checkUnit(pass *analysis.Pass, body *ast.BlockStmt, ft *ast.FuncType) {
	params := map[types.Object]bool{}
	addParams(pass, ft, params)
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			addParams(pass, lit.Type, params)
		}
		return true
	})
	check(pass, body, params)
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			check(pass, lit.Body, params)
		}
		return true
	})
}

type event struct {
	pos  token.Pos
	kind int
	key  string
	desc string
	verb string
}

const (
	evSet = iota
	evCall
	evReset
)

func check(pass *analysis.Pass, body *ast.BlockStmt, params map[types.Object]bool) {
	var events []event
	deferredFlags := map[string]bool{}
	deferredVerbs := map[string]bool{}
	inDefer := map[ast.Node]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if d, ok := n.(*ast.DeferStmt); ok {
			lit, _ := ast.Unparen(d.Call.Fun).(*ast.FuncLit)
			ast.Inspect(d.Call, func(m ast.Node) bool {
				inDefer[m] = true
				if fl, ok := m.(*ast.FuncLit); ok && fl != lit {
					return false
				}
				switch m := m.(type) {
				case *ast.AssignStmt:
					if key, val, ok := boolFieldAssign(pass, m); ok && !val {
						deferredFlags[key] = true
					}
				case *ast.CallExpr:
					if resetVerbs[astx.FirstWord(calleeName(m))] {
						deferredVerbs[verbKey(m)] = true
					}
				}
				return true
			})
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		return true
	})
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok || inDefer[n] {
			return false
		}
		switch n := n.(type) {
		case *ast.GoStmt:
			return false
		case *ast.AssignStmt:
			if key, val, ok := boolFieldAssign(pass, n); ok {
				kind := evReset
				if val {
					kind = evSet
				}
				events = append(events, event{pos: n.Pos(), kind: kind, key: key, desc: key})
			}
		case *ast.CallExpr:
			if isContextDone(pass, n) {
				return true
			}
			name := calleeName(n)
			switch {
			case canPanicInto(pass, n, params):
				events = append(events, event{pos: n.Pos(), kind: evCall, desc: types.ExprString(n.Fun)})
			case setVerbs[astx.FirstWord(name)]:
				events = append(events, event{pos: n.Pos(), kind: evSet, desc: name})
			case resetVerbs[astx.FirstWord(name)]:
				events = append(events, event{pos: n.Pos(), kind: evReset, desc: name, verb: verbKey(n)})
			}
		}
		return true
	})
	reported := map[string]bool{}
	for i, set := range events {
		if set.kind != evSet {
			continue
		}
		var call *event
		for j := i + 1; j < len(events); j++ {
			e := &events[j]
			switch {
			case e.kind == evCall && call == nil:
				call = e
			case e.kind == evReset && call != nil && matches(set, *e):
				if set.key != "" && deferredFlags[set.key] || set.key == "" && deferredVerbs[e.verb] {
					break
				}
				id := set.desc + "@" + pass.Fset.Position(set.pos).String()
				if reported[id] {
					break
				}
				reported[id] = true
				pass.Reportf(e.pos, "deferreset: %s undoes %s (line %d) after %s outside a defer; a panic in %s skips it and the state stays set for every later caller: reset in a defer, or recover, reset and re-panic",
					e.desc, set.desc, pass.Fset.Position(set.pos).Line, call.desc, call.desc)
			case e.kind == evReset && call == nil && matches(set, *e):
				j = len(events)
			}
		}
	}
}

func verbKey(call *ast.CallExpr) string {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		return types.ExprString(sel.X)
	}
	return types.ExprString(call.Fun)
}

func isContextDone(pass *analysis.Pass, call *ast.CallExpr) bool {
	fn, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == "context" && fn.Name() == "Done"
}

func matches(set, reset event) bool {
	return set.key == reset.key
}

func boolFieldAssign(pass *analysis.Pass, as *ast.AssignStmt) (key string, val, ok bool) {
	if len(as.Lhs) != 1 || len(as.Rhs) != 1 || as.Tok != token.ASSIGN {
		return "", false, false
	}
	sel, isSel := ast.Unparen(as.Lhs[0]).(*ast.SelectorExpr)
	if !isSel {
		return "", false, false
	}
	s, found := pass.TypesInfo.Selections[sel]
	if !found || s.Kind() != types.FieldVal {
		return "", false, false
	}
	if b, isBasic := s.Type().Underlying().(*types.Basic); !isBasic || b.Kind() != types.Bool {
		return "", false, false
	}
	id, isIdent := ast.Unparen(as.Rhs[0]).(*ast.Ident)
	if !isIdent || (id.Name != "true" && id.Name != "false") {
		return "", false, false
	}
	return types.ExprString(sel), id.Name == "true", true
}

func canPanicInto(pass *analysis.Pass, call *ast.CallExpr, params map[types.Object]bool) bool {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		if fun.Sel.Name == "ServeHTTP" || fun.Sel.Name == "Hijack" {
			return true
		}
		s, ok := pass.TypesInfo.Selections[fun]
		if ok && s.Kind() == types.FieldVal {
			_, isFunc := s.Type().Underlying().(*types.Signature)
			return isFunc
		}
	case *ast.Ident:
		v, ok := pass.TypesInfo.Uses[fun].(*types.Var)
		if !ok {
			return false
		}
		_, isFunc := v.Type().Underlying().(*types.Signature)
		return isFunc && params[v]
	}
	return false
}

func addParams(pass *analysis.Pass, ft *ast.FuncType, out map[types.Object]bool) {
	if ft == nil || ft.Params == nil {
		return
	}
	for _, field := range ft.Params.List {
		for _, id := range field.Names {
			if obj := pass.TypesInfo.Defs[id]; obj != nil {
				out[obj] = true
			}
		}
	}
}

func calleeName(call *ast.CallExpr) string {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}
