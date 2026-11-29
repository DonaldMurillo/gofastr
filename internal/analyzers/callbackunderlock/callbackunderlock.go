// Package callbackunderlock reports a call through a func-typed struct
// field, a map element or a map-derived local while a sync.Mutex or
// sync.RWMutex is held: a blocking or panicking callback wedges every
// other user of the lock. Snapshot under the lock and call outside it.
package callbackunderlock

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "callbackunderlock",
	Doc:  "report calls through func-typed fields/map elements while a sync mutex is held",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			checkBody(pass, fn, fn.Body)
		}
	}
	return nil, nil
}

type lockEvent struct {
	pos  token.Pos
	key  string
	lock bool
}

func checkBody(pass *analysis.Pass, fn *ast.FuncDecl, body *ast.BlockStmt) {
	events, calls, deferredRelease := scanLocks(pass, body)
	mapDerived := mapDerivedBindings(pass, body)
	recv := receiverName(fn)
	inLoop, ownBatch := callsInsideLoops(pass, body, recv)

	for i := range calls {
		call := &calls[i]
		_, desc, ok := funcValueCallee(pass, call, mapDerived)
		if !ok {
			continue
		}
		for _, key := range heldKeys(events, call.Pos()) {
			if serializedOneShot(deferredRelease, inLoop, ownBatch, key, desc, call) {
				continue
			}
			pass.Reportf(call.Pos(),
				"callbackunderlock: %s is called while %s is held; a blocking or panicking callback wedges every other user of the mutex (snapshot under the lock, invoke outside)",
				desc, key)
			break
		}
	}
}

func serializedOneShot(deferredRelease map[string]bool, inLoop, ownBatch map[token.Pos]bool, key, desc string, call *ast.CallExpr) bool {
	if !deferredRelease[key] {
		return false
	}
	if ownBatch[call.Pos()] {
		return true
	}
	if inLoop[call.Pos()] {
		return false
	}
	lockRoot, _, ok := strings.Cut(key, ".")
	if !ok || lockRoot == "" {
		return false
	}
	calleeRoot, _, _ := strings.Cut(desc, ".")
	return calleeRoot == lockRoot
}

func rootIdent(e ast.Expr) string {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			return x.Name
		case *ast.SelectorExpr:
			e = x.X
		default:
			return ""
		}
	}
}

func receiverName(fn *ast.FuncDecl) string {
	if fn == nil || fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	names := fn.Recv.List[0].Names
	if len(names) == 0 {
		return ""
	}
	return names[0].Name
}

func callsInsideLoops(pass *analysis.Pass, body *ast.BlockStmt, recv string) (map[token.Pos]bool, map[token.Pos]bool) {
	inLoop := map[token.Pos]bool{}
	ownBatch := map[token.Pos]bool{}
	mark := func(own bool, stmt ast.Stmt) {
		ast.Inspect(stmt, func(x ast.Node) bool {
			if call, ok := x.(*ast.CallExpr); ok {
				inLoop[call.Pos()] = true
				if own {
					ownBatch[call.Pos()] = true
				}
			}
			if _, ok := x.(*ast.FuncLit); ok {
				return false
			}
			return true
		})
	}
	ast.Inspect(body, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ForStmt:
			mark(false, x)
			return false
		case *ast.RangeStmt:
			isMap := isMapTyped(pass, x.X)
			mark(!isMap && recv != "" && rootIdent(x.X) == recv, x)
			return false
		}
		return true
	})
	return inLoop, ownBatch
}

func scanLocks(pass *analysis.Pass, body *ast.BlockStmt) ([]lockEvent, []ast.CallExpr, map[string]bool) {
	var events []lockEvent
	var calls []ast.CallExpr
	deferredRelease := map[string]bool{}
	async := map[token.Pos]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.DeferStmt:
			async[n.Call.Pos()] = true
			if sel, ok := ast.Unparen(n.Call.Fun).(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "Unlock", "RUnlock":
					if s, ok := pass.TypesInfo.Selections[sel]; ok {
						if obj := s.Obj(); obj.Pkg() != nil && obj.Pkg().Path() == "sync" {
							deferredRelease[types.ExprString(sel.X)] = true
						}
					}
				}
			}
		case *ast.GoStmt:
			async[n.Call.Pos()] = true
		}
		return true
	})
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if async[call.Pos()] {
			return true
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			calls = append(calls, *call)
			return true
		}
		switch sel.Sel.Name {
		case "Lock", "RLock", "Unlock", "RUnlock":
		default:
			calls = append(calls, *call)
			return true
		}
		s, ok := pass.TypesInfo.Selections[sel]
		if !ok {
			calls = append(calls, *call)
			return true
		}
		obj := s.Obj()
		if obj.Pkg() == nil || obj.Pkg().Path() != "sync" {
			calls = append(calls, *call)
			return true
		}
		events = append(events, lockEvent{
			pos:  call.Pos(),
			key:  types.ExprString(sel.X),
			lock: sel.Sel.Name == "Lock" || sel.Sel.Name == "RLock",
		})
		return true
	})
	return events, calls, deferredRelease
}

func heldKeys(events []lockEvent, pos token.Pos) []string {
	last := map[string]bool{}
	var order []string
	for _, e := range events {
		if e.pos >= pos {
			break
		}
		if _, seen := last[e.key]; !seen {
			order = append(order, e.key)
		}
		last[e.key] = e.lock
	}
	var held []string
	for _, key := range order {
		if last[key] {
			held = append(held, key)
		}
	}
	return held
}

func funcValueCallee(pass *analysis.Pass, call *ast.CallExpr, mapDerived map[types.Object]bool) (types.Object, string, bool) {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		s, ok := pass.TypesInfo.Selections[fun]
		if !ok || s.Kind() != types.FieldVal {
			return nil, "", false
		}
		if !isSignature(s.Type()) {
			return nil, "", false
		}
		if field, ok := s.Obj().(*types.Var); ok && (astx.IsCancelFunc(field.Type()) || astx.IsClockFunc(field.Type()) || astx.IsPrintfFunc(field.Type())) {
			return nil, "", false
		}
		return s.Obj(), types.ExprString(fun), true
	case *ast.IndexExpr:
		if !isMapTyped(pass, fun.X) {
			return nil, "", false
		}
		if isSignature(pass.TypesInfo.TypeOf(fun)) {
			return nil, types.ExprString(fun), true
		}
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(fun)
		if obj != nil && mapDerived[obj] {
			return obj, fun.Name, true
		}
	}
	return nil, "", false
}

func mapDerivedBindings(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.RangeStmt:
			if !isMapTyped(pass, n.X) {
				return true
			}
			if id, ok := n.Value.(*ast.Ident); ok {
				if obj := pass.TypesInfo.Defs[id]; obj != nil {
					out[obj] = true
				}
			}
		case *ast.AssignStmt:
			var ids []*ast.Ident
			for _, lhs := range n.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					ids = append(ids, id)
				}
			}
			for i, rhs := range n.Rhs {
				idx, ok := ast.Unparen(rhs).(*ast.IndexExpr)
				if !ok || !isMapTyped(pass, idx.X) {
					continue
				}
				if i < len(ids) {
					if obj := pass.TypesInfo.Defs[ids[i]]; obj != nil {
						out[obj] = true
					}
				}
			}
		}
		return true
	})
	return out
}

func isMapTyped(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Map)
	return ok
}

func isSignature(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}
