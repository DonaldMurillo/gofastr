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
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
)

var Analyzer = &analysis.Analyzer{
	Name: "wrapwriter",
	Doc:  "report ResponseWriter wrappers that hide the connection or flush errors from http.ResponseController, header mutations after the next handler ran, and wrappers whose Flush/ReadFrom skip the latch Write/WriteHeader set (or that hide ReadFrom)",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	rw := httpshape.ResponseWriterIface(pass)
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
	for _, body := range astx.AllBodies(astx.ProdFiles(pass)...) {
		checkBody(pass, body)
	}
	return nil, nil
}

func dispatchedWrappers(pass *analysis.Pass, rw *types.Interface, dispatched map[*types.Named]bool) iter.Seq2[*ast.Ident, *types.Named] {
	return func(yield func(*ast.Ident, *types.Named) bool) {
		for _, f := range astx.ProdFiles(pass) {
			for node := range ast.Preorder(f) {
				name, named := wrapperTypeSpec(pass, node, rw, dispatched)
				if name != nil && !yield(name, named) {
					return
				}
			}
		}
	}
}

func wrapperTypeSpec(pass *analysis.Pass, node ast.Node, rw *types.Interface, dispatched map[*types.Named]bool) (*ast.Ident, *types.Named) {
	ts, ok := node.(*ast.TypeSpec)
	if !ok {
		return nil, nil
	}
	tn, ok := pass.TypesInfo.Defs[ts.Name].(*types.TypeName)
	if !ok || tn.IsAlias() {
		return nil, nil
	}
	named, ok := tn.Type().(*types.Named)
	if !ok || !dispatched[named] {
		return nil, nil
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok || !wrapsWriter(st, rw) || !types.Implements(types.NewPointer(named), rw) {
		return nil, nil
	}
	return ts.Name, named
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
		out.recordArg(pass, arg, assigned, decls)
	}
	return out
}

func (d dispatchIndex) recordArg(pass *analysis.Pass, arg ast.Expr, assigned map[types.Object][]types.Type, decls map[*types.Func]*ast.FuncDecl) {
	d.record(pass.TypesInfo.TypeOf(arg))
	switch x := ast.Unparen(arg).(type) {
	case *ast.Ident:
		for _, t := range assigned[pass.TypesInfo.ObjectOf(x)] {
			d.record(t)
		}
	case *ast.CallExpr:
		if fn := astx.Callee(pass, x.Fun); fn != nil {
			d.recordReturns(pass, decls[fn.Origin()])
		}
	}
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
	if n, ok := types.Unalias(astx.DerefAll(t)).(*types.Named); ok {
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
	for _, f := range astx.ProdFiles(pass) {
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
		if fieldWrapsWriter(st.Field(i).Type(), rw, seen) {
			return true
		}
	}
	return false
}

func fieldWrapsWriter(ft types.Type, rw *types.Interface, seen map[*types.Struct]bool) bool {
	if _, ok := ft.Underlying().(*types.Interface); ok {
		return types.Implements(ft, rw)
	}
	deref := astx.Deref(ft)
	inner, ok := deref.Underlying().(*types.Struct)
	return ok && types.Implements(types.NewPointer(deref), rw) && wrapsWriterSeen(inner, rw, seen)
}

func declaresIntercept(named *types.Named) bool {
	for i := range named.NumMethods() {
		if name := named.Method(i).Name(); name == "Write" || name == "WriteHeader" {
			return true
		}
	}
	return false
}

func hasUnwrap(mset *types.MethodSet) bool {
	sel := mset.Lookup(nil, "Unwrap")
	if sel == nil {
		return false
	}
	fn, ok := sel.Obj().(*types.Func)
	if !ok {
		return false
	}
	sig := fn.Signature()
	return sig.Params().Len() == 0 && sig.Results().Len() == 1 &&
		astx.IsNamed(sig.Results().At(0).Type(), "net/http", "ResponseWriter")
}

type dispatch struct {
	call   *ast.CallExpr
	stmt   ast.Stmt
	writer types.Object
	alias  types.Object
}

func checkBody(pass *analysis.Pass, body *ast.BlockStmt) {
	if body == nil {
		return
	}
	parents := dominance.Parents(body)
	dispatches := collectDispatches(pass, body, parents)
	if len(dispatches) == 0 {
		return
	}
	reported := map[token.Pos]bool{}
	report := func(at ast.Node) {
		if !reported[at.Pos()] {
			reported[at.Pos()] = true
			pass.Reportf(at.Pos(),
				"wrapwriter: response header changed after the next handler ran; once the handler writes, the header is already sent and this change never reaches the client (set it before calling the handler, or in the wrapper's WriteHeader)")
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			if lit, ok := ast.Unparen(x.Call.Fun).(*ast.FuncLit); ok {
				checkDeferredMutations(pass, x, lit, dispatches, parents, report)
				return false
			}
		case *ast.CallExpr:
			checkCallMutations(pass, x, dispatches, parents, body, report)
		}
		return true
	})
}

func collectDispatches(pass *analysis.Pass, body *ast.BlockStmt, parents map[ast.Node]ast.Node) []dispatch {
	passThrough := passThroughBindings(pass, body)
	var out []dispatch
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || !isDispatch(pass, call) {
			return true
		}
		if d, ok := makeDispatch(pass, call, parents, passThrough); ok {
			out = append(out, d)
		}
		return true
	})
	return out
}

func makeDispatch(pass *analysis.Pass, call *ast.CallExpr, parents map[ast.Node]ast.Node, passThrough map[types.Object]types.Object) (dispatch, bool) {
	id, ok := ast.Unparen(call.Args[0]).(*ast.Ident)
	if !ok {
		return dispatch{}, false
	}
	obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok {
		return dispatch{}, false
	}
	st, ok := parents[call].(ast.Stmt)
	if !ok {
		return dispatch{}, false
	}
	return dispatch{call: call, stmt: st, writer: obj, alias: passThrough[obj]}, true
}

func checkDeferredMutations(pass *analysis.Pass, ds *ast.DeferStmt, lit *ast.FuncLit, dispatches []dispatch, parents map[ast.Node]ast.Node, report func(ast.Node)) {
	muts := headerMutations(pass, lit.Body)
	for _, d := range dispatches {
		if parents[d.stmt] != parents[ds] || d.stmt.Pos() < ds.Pos() {
			continue
		}
		for _, m := range muts {
			if matchesWriter(pass, m, d) {
				report(m)
			}
		}
	}
}

func checkCallMutations(pass *analysis.Pass, call *ast.CallExpr, dispatches []dispatch, parents map[ast.Node]ast.Node, body *ast.BlockStmt, report func(ast.Node)) {
	if !isHeaderCall(pass, call) || !mutates(pass, call, parents) {
		return
	}
	for _, d := range dispatches {
		if matchesWriter(pass, call, d) && stmtPrecedes(d.stmt, call, parents, body) {
			report(call)
		}
	}
}

func isDispatch(pass *analysis.Pass, call *ast.CallExpr) bool {
	if len(call.Args) != 2 {
		return false
	}
	fun := ast.Unparen(call.Fun)
	if sel, ok := fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ServeHTTP" {
		fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
		return ok && exactHandlerSig(fn.Type())
	}
	v, ok := calleeObj(pass, fun).(*types.Var)
	return ok && exactHandlerSig(v.Type())
}

func calleeObj(pass *analysis.Pass, fun ast.Expr) types.Object {
	switch f := fun.(type) {
	case *ast.Ident:
		return pass.TypesInfo.Uses[f]
	case *ast.SelectorExpr:
		return pass.TypesInfo.Uses[f.Sel]
	}
	return nil
}

func exactHandlerSig(t types.Type) bool {
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || sig.Params().Len() != 2 || sig.Results().Len() != 0 {
		return false
	}
	ptr, ok := sig.Params().At(1).Type().(*types.Pointer)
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
			recordPassThrough(pass, as.Lhs[i], rhs, out)
		}
		return true
	})
	return out
}

func recordPassThrough(pass *analysis.Pass, lhsExpr, rhs ast.Expr, out map[types.Object]types.Object) {
	id, ok := lhsExpr.(*ast.Ident)
	if !ok {
		return
	}
	lhs := pass.TypesInfo.ObjectOf(id)
	lit := unwrapCompositeLit(rhs)
	if lit == nil || lhs == nil {
		return
	}
	t := pass.TypesInfo.TypeOf(lit)
	if t == nil || !hasUnwrap(types.NewMethodSet(types.NewPointer(t))) {
		return
	}
	for _, val := range astx.StructLitFields(pass, lit) {
		if vid, ok := ast.Unparen(val).(*ast.Ident); ok {
			if obj, ok := pass.TypesInfo.ObjectOf(vid).(*types.Var); ok && astx.IsNamed(obj.Type(), "net/http", "ResponseWriter") {
				out[lhs] = obj
			}
		}
	}
}

func unwrapCompositeLit(e ast.Expr) *ast.CompositeLit {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = ast.Unparen(u.X)
	}
	lit, _ := e.(*ast.CompositeLit)
	return lit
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
	sig := fn.Signature()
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
		pe, ok := p.(*ast.ParenExpr)
		if !ok {
			break
		}
		p = parents[pe]
	}
	switch p := p.(type) {
	case *ast.SelectorExpr:
		_, isCall := parents[p].(*ast.CallExpr)
		return isCall && (p.Sel.Name == "Set" || p.Sel.Name == "Add" || p.Sel.Name == "Del")
	case *ast.IndexExpr:
		as, ok := parents[p].(*ast.AssignStmt)
		return ok && slices.Contains(as.Lhs, ast.Expr(p))
	case *ast.CallExpr:
		return pass.TypesInfo.Types[p.Fun].IsType()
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

func stmtPrecedes(st ast.Stmt, node ast.Node, parents map[ast.Node]ast.Node, body ast.Node) bool {
	for _, list := range dominance.Prefix(node, parents, body) {
		if slices.Contains(list, st) {
			return true
		}
	}
	return false
}
