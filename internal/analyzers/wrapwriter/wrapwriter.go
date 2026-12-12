// Package wrapwriter reports http.ResponseWriter wrapper mistakes, including
// Flush methods that hide errors from http.ResponseController.
// A wrapper that intercepts Write or WriteHeader with no
// Unwrap() http.ResponseWriter hides the connection from
// http.ResponseController, so Flush, Hijack and write deadlines fail
// behind it: add Unwrap. A wrapper that records what was sent in Write and
// WriteHeader but not in Flush or ReadFrom, or latches before the
// forwarded WriteHeader returns, records the wrong response. A header
// changed after the next handler ran never reaches the client: set it
// before the call, or in the wrapper's WriteHeader.
package wrapwriter

import (
	"go/ast"
	"go/token"
	"go/types"
	"iter"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "wrapwriter",
	Doc:  "report ResponseWriter wrappers that hide the connection or flush errors from http.ResponseController, header mutations after the next handler ran, and wrappers whose Flush/ReadFrom skip the latch Write/WriteHeader set (or that hide ReadFrom)",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	rw := responseWriterType(pass)
	if rw == nil {
		return nil, nil
	}
	dispatched := dispatchedTypes(pass)
	methods := indexMethods(pass)
	recoverReads := recoverReadFields(pass)
	reported := map[ast.Node]bool{}
	for name, named := range dispatchedWrappers(pass, rw, dispatched.named) {
		mset := types.NewMethodSet(types.NewPointer(named))
		checkLatch(pass, name.Name, mset, methods, recoverReads, reported)
		checkUnwrap(pass, name, named, mset)
		if dispatched.flushOnly[named] {
			pass.Reportf(name.Pos(),
				"wrapwriter: %s exposes Flush() without FlushError() error on the dispatched writer. http.ResponseController.Flush returns nil before trying Unwrap. Implement FlushError() error on that receiver and return the underlying flush error", name.Name)
		}
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, fn := range astx.AllFuncs(f) {
			checkBody(pass, astx.BodyOf(fn), rw)
		}
	}
	return nil, nil
}

func responseWriterType(pass *analysis.Pass) *types.Interface {
	var find func(p *types.Package, seen map[*types.Package]bool) *types.Interface
	find = func(p *types.Package, seen map[*types.Package]bool) *types.Interface {
		if seen[p] {
			return nil
		}
		seen[p] = true
		if p.Path() == "net/http" {
			if obj, ok := p.Scope().Lookup("ResponseWriter").(*types.TypeName); ok {
				if it, ok := obj.Type().Underlying().(*types.Interface); ok {
					return it
				}
			}
			return nil
		}
		for _, imp := range p.Imports() {
			if it := find(imp, seen); it != nil {
				return it
			}
		}
		return nil
	}
	return find(pass.Pkg, map[*types.Package]bool{})
}

func dispatchedWrappers(pass *analysis.Pass, rw *types.Interface, dispatched map[*types.Named]bool) iter.Seq2[*ast.Ident, *types.Named] {
	return func(yield func(*ast.Ident, *types.Named) bool) {
		for _, f := range pass.Files {
			if pathflow.IsTestFile(pass, f) {
				continue
			}
			for node := range ast.Preorder(f) {
				ts, ok := node.(*ast.TypeSpec)
				if !ok {
					continue
				}
				tn, ok := pass.TypesInfo.Defs[ts.Name].(*types.TypeName)
				if !ok || tn.IsAlias() {
					continue
				}
				named, ok := tn.Type().(*types.Named)
				if !ok || !dispatched[named] {
					continue
				}
				st, ok := named.Underlying().(*types.Struct)
				if !ok || !wrapsWriter(st, rw) {
					continue
				}
				if types.Implements(types.NewPointer(named), rw) && !yield(ts.Name, named) {
					return
				}
			}
		}
	}
}

func checkUnwrap(pass *analysis.Pass, name *ast.Ident, named *types.Named, mset *types.MethodSet) {
	if declaresIntercept(named) && !hasUnwrap(mset) {
		pass.Reportf(name.Pos(),
			"wrapwriter: %s wraps http.ResponseWriter and intercepts Write/WriteHeader with no Unwrap() http.ResponseWriter; http.ResponseController cannot reach Flush, Hijack or SetWriteDeadline through it, so SSE eviction, streaming and websocket upgrades behind it fail (add Unwrap, and decide streaming explicitly if it buffers)",
			name.Name)
	}
}

type dispatchIndex struct {
	named     map[*types.Named]bool
	flushOnly map[*types.Named]bool
}

func dispatchedTypes(pass *analysis.Pass) dispatchIndex {
	args, assigned := dispatchInputs(pass)
	decls := astx.FuncDecls(pass)
	out := dispatchIndex{named: map[*types.Named]bool{}, flushOnly: map[*types.Named]bool{}}
	for _, arg := range args {
		out.record(pass.TypesInfo.TypeOf(arg))
		switch x := ast.Unparen(arg).(type) {
		case *ast.Ident:
			for _, t := range assigned[pass.TypesInfo.ObjectOf(x)] {
				out.record(t)
			}
		case *ast.CallExpr:
			if fn, ok := astx.CalleeFunc(pass, x.Fun); ok {
				out.recordReturns(pass, decls[fn.Origin()])
			}
		}
	}
	return out
}

func (d dispatchIndex) recordReturns(pass *analysis.Pass, fd *ast.FuncDecl) {
	if fd == nil {
		return
	}
	ast.Inspect(fd.Body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			for _, res := range n.Results {
				d.record(pass.TypesInfo.TypeOf(res))
			}
		}
		return true
	})
}

func (d dispatchIndex) record(t types.Type) {
	t = types.Unalias(t)
	if n, ok := types.Unalias(astx.Deref(t)).(*types.Named); ok {
		name := n.Origin()
		d.named[name] = true
		d.flushOnly[name] = d.flushOnly[name] || dropsFlushError(t)
	}
}

var (
	flushSignature      = types.NewSignatureType(nil, nil, nil, nil, nil, false)
	flushErrorSignature = types.NewSignatureType(nil, nil, nil, nil,
		types.NewTuple(types.NewVar(token.NoPos, nil, "", types.Universe.Lookup("error").Type())), false)
)

func dropsFlushError(t types.Type) bool {
	methods := types.NewMethodSet(t)
	flush := methods.Lookup(nil, "Flush")
	if flush == nil || !types.Identical(flush.Type(), flushSignature) {
		return false
	}
	withError := methods.Lookup(nil, "FlushError")
	return withError == nil || !types.Identical(withError.Type(), flushErrorSignature)
}

func dispatchInputs(pass *analysis.Pass) ([]ast.Expr, map[types.Object][]types.Type) {
	assigned := map[types.Object][]types.Type{}
	var args []ast.Expr
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for node := range ast.Preorder(f) {
			switch n := node.(type) {
			case *ast.AssignStmt:
				recordAssignments(pass, assigned, n.Lhs, n.Rhs)
			case *ast.ValueSpec:
				recordAssignments(pass, assigned, n.Names, n.Values)
			case *ast.CallExpr:
				if isDispatch(pass, n) {
					args = append(args, n.Args[0])
				}
			}
		}
	}
	return args, assigned
}

func recordAssignments[E ast.Expr](pass *analysis.Pass, assigned map[types.Object][]types.Type, lhs []E, rhs []ast.Expr) {
	if len(lhs) != len(rhs) {
		return
	}
	for i, expr := range lhs {
		if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
			obj := pass.TypesInfo.ObjectOf(id)
			assigned[obj] = append(assigned[obj], pass.TypesInfo.TypeOf(rhs[i]))
		}
	}
}

func wrapsWriter(st *types.Struct, rw *types.Interface) bool {
	return wrapsWriterSeen(st, rw, map[*types.Struct]bool{})
}

func wrapsWriterSeen(st *types.Struct, rw *types.Interface, seen map[*types.Struct]bool) bool {
	if seen[st] {
		return false
	}
	seen[st] = true
	for i := range st.NumFields() {
		ft := st.Field(i).Type()
		if _, ok := ft.Underlying().(*types.Interface); ok {
			if types.Implements(ft, rw) {
				return true
			}
			continue
		}
		inner, ok := astx.Deref(ft).Underlying().(*types.Struct)
		if ok && types.Implements(types.NewPointer(astx.Deref(ft)), rw) && wrapsWriterSeen(inner, rw, seen) {
			return true
		}
	}
	return false
}

func declaresIntercept(named *types.Named) bool {
	for i := range named.NumMethods() {
		switch named.Method(i).Name() {
		case "Write", "WriteHeader":
			return true
		}
	}
	return false
}

func hasUnwrap(mset *types.MethodSet) bool {
	for i := range mset.Len() {
		fn, ok := mset.At(i).Obj().(*types.Func)
		if !ok || fn.Name() != "Unwrap" {
			continue
		}
		sig := fn.Type().(*types.Signature)
		if sig.Params().Len() == 0 && sig.Results().Len() == 1 &&
			astx.IsNamed(sig.Results().At(0).Type(), "net/http", "ResponseWriter") {
			return true
		}
	}
	return false
}

type dispatch struct {
	call   *ast.CallExpr
	stmt   ast.Stmt
	writer types.Object
	alias  types.Object
}

func checkBody(pass *analysis.Pass, body *ast.BlockStmt, rw *types.Interface) {
	if body == nil {
		return
	}
	parents := dominance.Parents(body)
	passThrough := passThroughBindings(pass, body)
	var dispatches []dispatch
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || !isDispatch(pass, call) {
			return true
		}
		id, ok := ast.Unparen(call.Args[0]).(*ast.Ident)
		if !ok {
			return true
		}
		obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
		if !ok {
			return true
		}
		st, ok := parents[call].(ast.Stmt)
		if !ok {
			return true
		}
		dispatches = append(dispatches, dispatch{call: call, stmt: st, writer: obj, alias: passThrough[obj]})
		return true
	})
	if len(dispatches) == 0 {
		return
	}
	reported := map[token.Pos]bool{}
	report := func(at ast.Node) {
		if reported[at.Pos()] {
			return
		}
		reported[at.Pos()] = true
		pass.Reportf(at.Pos(),
			"wrapwriter: response header changed after the next handler ran; once the handler writes, the header is already sent and this change never reaches the client (set it before calling the handler, or in the wrapper's WriteHeader)")
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			lit, ok := ast.Unparen(n.Call.Fun).(*ast.FuncLit)
			if !ok {
				return true
			}
			for _, d := range dispatches {
				if parents[d.stmt] != parents[n] || d.stmt.Pos() < n.Pos() {
					continue
				}
				for _, m := range headerMutations(pass, lit.Body) {
					if matchesWriter(pass, m, d) {
						report(m)
					}
				}
			}
			return false
		case *ast.CallExpr:
			if !isHeaderCall(pass, n) || !mutates(pass, n, parents) {
				return true
			}
			for _, d := range dispatches {
				if matchesWriter(pass, n, d) && dominates(d.stmt, n, parents, body) {
					report(n)
				}
			}
		}
		return true
	})
}

func isDispatch(pass *analysis.Pass, call *ast.CallExpr) bool {
	if len(call.Args) != 2 {
		return false
	}
	fun := ast.Unparen(call.Fun)
	if sel, ok := fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ServeHTTP" {
		fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
		return ok && handlerSig(fn.Type())
	}
	var obj types.Object
	switch f := fun.(type) {
	case *ast.Ident:
		obj = pass.TypesInfo.Uses[f]
	case *ast.SelectorExpr:
		obj = pass.TypesInfo.Uses[f.Sel]
	}
	v, ok := obj.(*types.Var)
	return ok && handlerSig(v.Type())
}

func handlerSig(t types.Type) bool {
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || sig.Params().Len() != 2 || sig.Results().Len() != 0 {
		return false
	}
	p1 := sig.Params().At(1).Type()
	ptr, ok := p1.(*types.Pointer)
	return ok && astx.IsNamed(sig.Params().At(0).Type(), "net/http", "ResponseWriter") &&
		astx.IsNamed(ptr.Elem(), "net/http", "Request")
}

func passThroughBindings(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]types.Object {
	out := map[types.Object]types.Object{}
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != len(as.Rhs) {
			return true
		}
		for i, rhs := range as.Rhs {
			id, ok := as.Lhs[i].(*ast.Ident)
			if !ok {
				continue
			}
			lhs := pass.TypesInfo.ObjectOf(id)
			e := ast.Unparen(rhs)
			if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
				e = ast.Unparen(u.X)
			}
			lit, ok := e.(*ast.CompositeLit)
			if !ok || lhs == nil {
				continue
			}
			t := pass.TypesInfo.TypeOf(lit)
			if t == nil || !hasUnwrap(types.NewMethodSet(types.NewPointer(t))) {
				continue
			}
			for _, elt := range lit.Elts {
				v := elt
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					v = kv.Value
				}
				vid, ok := ast.Unparen(v).(*ast.Ident)
				if !ok {
					continue
				}
				if obj, ok := pass.TypesInfo.ObjectOf(vid).(*types.Var); ok && astx.IsNamed(obj.Type(), "net/http", "ResponseWriter") {
					out[lhs] = obj
				}
			}
		}
		return true
	})
	return out
}

func isHeaderCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Header" || len(call.Args) != 0 {
		return false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok {
		return false
	}
	sig := fn.Type().(*types.Signature)
	return sig.Recv() != nil && sig.Results().Len() == 1 &&
		astx.IsNamed(sig.Results().At(0).Type(), "net/http", "Header")
}

func headerMutations(pass *analysis.Pass, body *ast.BlockStmt) []*ast.CallExpr {
	parents := dominance.Parents(body)
	var out []*ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isHeaderCall(pass, call) && mutates(pass, call, parents) {
			out = append(out, call)
		}
		return true
	})
	return out
}

func mutates(pass *analysis.Pass, hc *ast.CallExpr, parents map[ast.Node]ast.Node) bool {
	p := parents[hc]
	for {
		if pe, ok := p.(*ast.ParenExpr); ok {
			p = parents[pe]
			continue
		}
		break
	}
	switch p := p.(type) {
	case *ast.SelectorExpr:
		switch p.Sel.Name {
		case "Set", "Add", "Del":
			_, ok := parents[p].(*ast.CallExpr)
			return ok
		}
	case *ast.IndexExpr:
		as, ok := parents[p].(*ast.AssignStmt)
		if !ok {
			return false
		}
		for _, lhs := range as.Lhs {
			if lhs == p {
				return true
			}
		}
	case *ast.CallExpr:
		if tv, ok := pass.TypesInfo.Types[p.Fun]; ok && tv.IsType() {
			return true
		}
	}
	return false
}

func matchesWriter(pass *analysis.Pass, hc *ast.CallExpr, d dispatch) bool {
	sel := ast.Unparen(hc.Fun).(*ast.SelectorExpr)
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	if !ok {
		return false
	}
	obj := pass.TypesInfo.ObjectOf(id)
	return obj != nil && (obj == d.writer || (d.alias != nil && obj == d.alias))
}

func dominates(st ast.Stmt, node ast.Node, parents map[ast.Node]ast.Node, body ast.Node) bool {
	for _, list := range dominance.Prefix(node, parents, body) {
		for _, s := range list {
			if s == st {
				return true
			}
		}
	}
	return false
}
