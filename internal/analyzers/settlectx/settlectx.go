// Package settlectx reports an outcome write (an ack, a settle, a record,
// a mark, a claim's hand-back) made on the same cancellable context the
// work it records just ran under: when shutdown or the request's end
// cancels that context, the work has happened, the write fails, and the
// work runs again. It also reports an audit event written on the request's
// context after the change it records, and a host interface handed
// context.WithoutCancel with no bound. Record the outcome under
// context.WithTimeout(context.WithoutCancel(ctx), d), as core/settle's
// Context does.
package settlectx

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/cfg"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
)

var Analyzer = &analysis.Analyzer{
	Name:      "settlectx",
	Doc:       "report outcome writes (ack, settle, record, mark) made on the same cancellable context a just-finished callback ran under",
	Run:       run,
	FactTypes: []analysis.Fact{(*runsCallback)(nil), (*detaches)(nil), (*audits)(nil)},
}

const advice = "record the outcome under a detached, bounded context: context.WithTimeout(context.WithoutCancel(ctx), d)"

type runsCallback struct{ Index []int }

func (*runsCallback) AFact()           {}
func (f *runsCallback) String() string { return fmt.Sprintf("runsCallback%v", f.Index) }
func (f *runsCallback) indexes() []int { return f.Index }

type detaches struct{ Results []detachedResult }

type detachedResult struct {
	Index   int
	Bounded bool
}

func (*detaches) AFact()           {}
func (f *detaches) String() string { return fmt.Sprintf("detaches%v", f.Results) }

func run(pass *analysis.Pass) (any, error) {
	fns := allFuncDecls(pass)
	a := &analyzer{
		pass:       pass,
		runs:       map[*types.Func]map[int]bool{},
		detaching:  map[*types.Func][]detachedResult{},
		audit:      map[*types.Func]map[int]bool{},
		auditSinks: map[*types.Func][]*ast.CallExpr{},
		auditUses:  map[*types.Func]token.Pos{},
		reported:   map[token.Pos]bool{},
	}
	a.collectDetaching(fns)
	a.collectRuns(fns)
	a.collectAudits(fns)
	a.exportFacts()
	a.checkAllBodies(fns)
	a.reportAuditHelpers()
	return nil, nil
}

func allFuncDecls(pass *analysis.Pass) []*ast.FuncDecl {
	var fns []*ast.FuncDecl
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				fns = append(fns, fn)
			}
		}
	}
	return fns
}

func (a *analyzer) exportFacts() {
	det := map[*types.Func]*detaches{}
	for obj, res := range a.detaching {
		det[obj] = &detaches{Results: res}
	}
	facts.ExportSorted(a.pass, det)

	runs := map[*types.Func]*runsCallback{}
	for obj, idx := range a.runs {
		runs[obj] = &runsCallback{Index: slices.Sorted(maps.Keys(idx))}
	}
	facts.ExportSorted(a.pass, runs)

	aud := map[*types.Func]*audits{}
	for obj, idx := range a.audit {
		aud[obj] = &audits{Index: slices.Sorted(maps.Keys(idx))}
	}
	facts.ExportSorted(a.pass, aud)
}

func (a *analyzer) checkAllBodies(fns []*ast.FuncDecl) {
	for _, fn := range fns {
		if !astx.InTestFile(a.pass, fn) {
			a.checkRootBody(fn.Body)
		}
	}
	for _, f := range astx.ProdFiles(a.pass) {
		a.checkPackageVarLits(f)
	}
}

func (a *analyzer) checkRootBody(body *ast.BlockStmt) {
	r := a.newResolver(body)
	a.checkBody(r, body)
	a.checkAudit(r, body)
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok && lit.Body != nil {
			a.checkBody(r, lit.Body)
			a.checkAudit(r, lit.Body)
		}
		return true
	})
}

func (a *analyzer) checkPackageVarLits(f *ast.File) {
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			if vs, ok := spec.(*ast.ValueSpec); ok {
				a.checkValueSpecLits(vs)
			}
		}
	}
}

func (a *analyzer) checkValueSpecLits(vs *ast.ValueSpec) {
	for _, value := range vs.Values {
		ast.Inspect(value, func(node ast.Node) bool {
			if lit, ok := node.(*ast.FuncLit); ok && lit.Body != nil {
				a.checkRootBody(lit.Body)
				return false
			}
			return true
		})
	}
}

func byPos(a, b *types.Func) int { return int(a.Pos() - b.Pos()) }

type analyzer struct {
	pass       *analysis.Pass
	runs       map[*types.Func]map[int]bool
	detaching  map[*types.Func][]detachedResult
	audit      map[*types.Func]map[int]bool
	auditSinks map[*types.Func][]*ast.CallExpr
	auditUses  map[*types.Func]token.Pos
	reported   map[token.Pos]bool
}

type kind int

const (
	unknown kind = iota
	live
	detached
	fresh
)

type state struct {
	kind    kind
	root    types.Object
	bounded bool
}

type assign struct {
	at     ast.Node
	rhs    ast.Expr
	result int
}

type resolver struct {
	a        *analyzer
	assigns  map[types.Object][]assign
	reaching func(types.Object, ast.Node) []assign
	litInput func(types.Object, int) state
	closures map[types.Object]bool
}

func (a *analyzer) newResolver(body *ast.BlockStmt) *resolver {
	r := &resolver{a: a, assigns: map[types.Object][]assign{}, closures: map[types.Object]bool{}}
	ast.Inspect(body, func(n ast.Node) bool {
		r.recordBindings(n)
		return true
	})
	return r
}

func (r *resolver) recordBindings(n ast.Node) {
	switch x := n.(type) {
	case *ast.AssignStmt:
		for i, lhs := range x.Lhs {
			if id, ok := ast.Unparen(lhs).(*ast.Ident); ok {
				r.recordBinding(id, x.Rhs, i, x)
			}
		}
	case *ast.ValueSpec:
		for i, id := range x.Names {
			r.recordBinding(id, x.Values, i, x)
		}
	}
}

func (r *resolver) recordBinding(id *ast.Ident, values []ast.Expr, index int, at ast.Node) {
	obj := r.a.pass.TypesInfo.ObjectOf(id)
	if obj == nil {
		return
	}
	rhs, result := assignValueAt(values, index)
	if rhs != nil {
		if _, ok := ast.Unparen(rhs).(*ast.FuncLit); ok {
			r.closures[obj] = true
		}
	}
	if isContext(obj.Type()) {
		r.assigns[obj] = append(r.assigns[obj], assign{at: at, rhs: rhs, result: result})
	}
}

func assignValueAt(values []ast.Expr, index int) (ast.Expr, int) {
	if len(values) == 1 {
		return values[0], index
	}
	if index < len(values) {
		return values[index], 0
	}
	return nil, 0
}

func (r *resolver) classify(e ast.Expr, depth int) state {
	return r.classifyResult(e, 0, depth)
}

func (r *resolver) classifyResult(e ast.Expr, result, depth int) state {
	if depth > 10 || e == nil {
		return state{}
	}
	info := r.a.pass.TypesInfo
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return r.classifyLocal(info.ObjectOf(x), x, depth)
	case *ast.SelectorExpr:
		if fv := astx.FieldOf(r.a.pass, x); fv != nil && isContext(fv.Type()) {
			return state{kind: live, root: fv}
		}
	case *ast.CallExpr:
		return r.classifyCall(x, result, depth)
	}
	return state{}
}

func (r *resolver) classifyCall(e *ast.CallExpr, result, depth int) state {
	info := r.a.pass.TypesInfo
	if !isContext(callResultType(info, e, result)) {
		return state{}
	}
	fn := typeutil.StaticCallee(info, e)
	if s, ok := r.classifyContextPkgCall(fn, e, depth); ok {
		return s
	}
	if fn != nil {
		if ok, bounded := r.a.detachState(fn, result); ok {
			return state{kind: detached, bounded: bounded}
		}
	}
	if lit, ok := ast.Unparen(e.Fun).(*ast.FuncLit); ok {
		return r.classifyImmediate(lit, e, result, depth+1)
	}
	if s, ok := r.classifyContextArg(e, depth); ok {
		return s
	}
	return r.classifyContextMethod(e)
}

func callResultType(info *types.Info, e *ast.CallExpr, result int) types.Type {
	t := info.TypeOf(e)
	if tuple, ok := t.(*types.Tuple); ok && result < tuple.Len() {
		return tuple.At(result).Type()
	}
	return t
}

func (r *resolver) classifyContextPkgCall(fn *types.Func, e *ast.CallExpr, depth int) (state, bool) {
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "context" {
		return state{}, false
	}
	switch fn.Name() {
	case "WithoutCancel":
		return state{kind: detached}, true
	case "Background", "TODO":
		return state{kind: fresh}, true
	case "WithTimeout", "WithDeadline", "WithTimeoutCause", "WithDeadlineCause":
		if len(e.Args) > 0 {
			s := r.classify(e.Args[0], depth+1)
			if s.kind == detached || s.kind == fresh {
				s.bounded = true
			}
			return s, true
		}
	}
	return state{}, false
}

func (r *resolver) classifyContextArg(e *ast.CallExpr, depth int) (state, bool) {
	for _, arg := range e.Args {
		if t := r.a.pass.TypesInfo.TypeOf(arg); t != nil && isContext(t) {
			return r.classify(arg, depth+1), true
		}
	}
	return state{}, false
}

func (r *resolver) classifyContextMethod(e *ast.CallExpr) state {
	s, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr)
	if !ok || s.Sel.Name != "Context" || len(e.Args) != 0 {
		return state{}
	}
	if id, ok := ast.Unparen(s.X).(*ast.Ident); ok {
		if obj := r.a.pass.TypesInfo.Uses[id]; obj != nil {
			return state{kind: live, root: obj}
		}
	}
	return state{}
}

func (r *resolver) classifyImmediate(lit *ast.FuncLit, call *ast.CallExpr, index, depth int) state {
	nested := r.a.newResolver(lit.Body)
	nested.useReturnPaths(lit.Body)
	sig := r.a.pass.TypesInfo.TypeOf(lit).(*types.Signature)
	nested.litInput = func(obj types.Object, d int) state {
		return r.resolveLitInput(lit, call, sig, obj, d)
	}
	var result state
	obj := sig.Results().At(index)
	for _, ret := range returnStatements(lit.Body) {
		candidate := nested.classifyReturn(ret, obj, index, depth)
		if candidate.kind == detached && !candidate.bounded {
			return candidate
		}
		if result.kind == unknown || candidate.kind == detached {
			result = candidate
		}
	}
	return result
}

func (r *resolver) resolveLitInput(lit *ast.FuncLit, call *ast.CallExpr, sig *types.Signature, obj types.Object, depth int) state {
	if obj.Pos() < lit.Pos() || obj.Pos() >= lit.End() {
		return r.classifyLocal(obj, call, depth)
	}
	params := sig.Params()
	for i := range min(params.Len(), len(call.Args)) {
		if params.At(i) == obj {
			return r.classify(call.Args[i], depth)
		}
	}
	return state{}
}

func (r *resolver) classifyLocal(obj types.Object, use ast.Node, depth int) state {
	if depth > 10 || obj == nil || !isContext(obj.Type()) {
		return state{}
	}
	if r.reaching != nil {
		return r.classifyReaching(obj, use, depth)
	}
	last := latestAssignBefore(r.assigns[obj], use.Pos())
	if last == nil {
		return state{kind: live, root: obj}
	}
	return r.classifyResult(last.rhs, last.result, depth+1)
}

func (r *resolver) classifyReaching(obj types.Object, use ast.Node, depth int) state {
	values := r.reaching(obj, use)
	if len(values) == 0 && r.litInput != nil {
		return r.litInput(obj, depth+1)
	}
	var result state
	for _, value := range values {
		candidate := r.classifyResult(value.rhs, value.result, depth+1)
		if candidate.kind == detached && !candidate.bounded {
			return candidate
		}
		if result.kind == unknown || candidate.kind == detached {
			result = candidate
		}
	}
	return result
}

func latestAssignBefore(list []assign, pos token.Pos) *assign {
	var last *assign
	for i := range list {
		as := &list[i]
		if as.at.End() <= pos && (last == nil || as.at.End() > last.at.End()) {
			last = as
		}
	}
	return last
}

func returnStatements(body *ast.BlockStmt) []*ast.ReturnStmt {
	var returns []*ast.ReturnStmt
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns = append(returns, n)
		}
		return true
	})
	return returns
}

func (r *resolver) classifyReturn(ret *ast.ReturnStmt, result *types.Var, index, depth int) state {
	switch len(ret.Results) {
	case 0:
		return r.classifyLocal(result, ret, depth)
	case 1:
		return r.classifyResult(ret.Results[0], index, depth)
	default:
		return r.classify(ret.Results[index], depth)
	}
}

func (r *resolver) useReturnPaths(body *ast.BlockStmt) {
	graph := cfg.New(body, func(call *ast.CallExpr) bool {
		return !astx.IsBuiltin(r.a.pass, call.Fun, "panic")
	})
	blocks, preds := indexCFG(graph)
	r.reaching = func(obj types.Object, use ast.Node) []assign {
		return traceReaching(r.assigns[obj], blocks, preds, blocks[use], use.Pos())
	}
}

func indexCFG(graph *cfg.CFG) (map[ast.Node]*cfg.Block, map[*cfg.Block][]*cfg.Block) {
	blocks := map[ast.Node]*cfg.Block{}
	preds := map[*cfg.Block][]*cfg.Block{}
	for _, block := range graph.Blocks {
		if !block.Live {
			continue
		}
		for _, next := range block.Succs {
			preds[next] = append(preds[next], block)
		}
		indexBlockNodes(block, blocks)
	}
	return blocks, preds
}

func indexBlockNodes(block *cfg.Block, blocks map[ast.Node]*cfg.Block) {
	for _, node := range block.Nodes {
		ast.Inspect(node, func(n ast.Node) bool {
			if _, nested := n.(*ast.FuncLit); nested {
				return false
			}
			if n != nil {
				blocks[n] = block
			}
			return true
		})
	}
}

func traceReaching(list []assign, blocks map[ast.Node]*cfg.Block, preds map[*cfg.Block][]*cfg.Block, start *cfg.Block, before token.Pos) []assign {
	var values []assign
	seen := map[*cfg.Block]bool{}
	var trace func(*cfg.Block, token.Pos)
	trace = func(block *cfg.Block, pos token.Pos) {
		if block == nil {
			return
		}
		if a, ok := latestAssignInBlock(list, blocks, block, pos); ok {
			values = append(values, a)
			return
		}
		for _, pred := range preds[block] {
			if !seen[pred] {
				seen[pred] = true
				trace(pred, token.NoPos)
			}
		}
	}
	trace(start, before)
	return values
}

func latestAssignInBlock(list []assign, blocks map[ast.Node]*cfg.Block, block *cfg.Block, before token.Pos) (assign, bool) {
	for i := len(list) - 1; i >= 0; i-- {
		a := list[i]
		if blocks[a.at] == block && (!before.IsValid() || a.at.End() <= before) {
			return a, true
		}
	}
	return assign{}, false
}

func isContext(t types.Type) bool {
	return astx.IsNamed(types.Unalias(t), "context", "Context")
}

func returnsContext(t types.Type) bool {
	if t == nil {
		return false
	}
	if tup, ok := t.(*types.Tuple); ok {
		for v := range tup.Variables() {
			if isContext(v.Type()) {
				return true
			}
		}
		return false
	}
	return isContext(t)
}

func (a *analyzer) detachState(fn *types.Func, index int) (isDetach, bounded bool) {
	fn = fn.Origin()
	results := a.detaching[fn]
	if fn.Pkg() != a.pass.Pkg {
		fact, ok := facts.HasFact[detaches](a.pass, fn)
		if !ok {
			return false, false
		}
		results = fact.Results
	}
	for _, result := range results {
		if result.Index == index {
			return true, result.Bounded
		}
	}
	return false, false
}

type contextHelper struct {
	fn       *types.Func
	resolver *resolver
	returns  []*ast.ReturnStmt
}

func (a *analyzer) collectDetaching(fns []*ast.FuncDecl) {
	helpers := a.buildContextHelpers(fns)
	facts.Fixpoint(0, func() bool {
		changed := false
		for _, h := range helpers {
			if res := h.detachedResults(); len(res) != 0 && !slices.Equal(a.detaching[h.fn], res) {
				a.detaching[h.fn] = res
				changed = true
			}
		}
		return changed
	})
}

func (a *analyzer) buildContextHelpers(fns []*ast.FuncDecl) []contextHelper {
	var helpers []contextHelper
	for _, fn := range fns {
		obj, ok := a.pass.TypesInfo.Defs[fn.Name].(*types.Func)
		if !ok || !returnsContext(obj.Signature().Results()) {
			continue
		}
		r := a.newResolver(fn.Body)
		r.useReturnPaths(fn.Body)
		helpers = append(helpers, contextHelper{fn: obj, resolver: r, returns: returnStatements(fn.Body)})
	}
	return helpers
}

func (h contextHelper) detachedResults() []detachedResult {
	var out []detachedResult
	results := h.fn.Signature().Results()
	for i := range results.Len() {
		obj := results.At(i)
		if !isContext(obj.Type()) {
			continue
		}
		if detach, bounded := h.classifyResultIndex(obj, i); detach {
			out = append(out, detachedResult{Index: i, Bounded: bounded})
		}
	}
	return out
}

func (h contextHelper) classifyResultIndex(obj *types.Var, i int) (detach, bounded bool) {
	bounded = true
	for _, ret := range h.returns {
		if returned := h.resolver.classifyReturn(ret, obj, i, 0); returned.kind == detached {
			detach = true
			bounded = bounded && returned.bounded
		}
	}
	return detach, bounded
}

func (a *analyzer) runsIndexes(fn *types.Func) map[int]bool {
	return a.factIndexes(fn, a.runs, new(runsCallback))
}

func (a *analyzer) collectRuns(fns []*ast.FuncDecl) {
	facts.Fixpoint(0, func() bool {
		changed := false
		for _, fn := range fns {
			if a.scanFuncRuns(fn) {
				changed = true
			}
		}
		return changed
	})
}

func (a *analyzer) scanFuncRuns(fn *ast.FuncDecl) bool {
	obj, ok := a.pass.TypesInfo.Defs[fn.Name].(*types.Func)
	if !ok {
		return false
	}
	params := ctxParams(a.pass, fn)
	if len(params) == 0 {
		return false
	}
	r := a.newResolver(fn.Body)
	changed := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if a.markRunRoots(obj, params, a.workRoots(r, call)) {
				changed = true
			}
		}
		return true
	})
	return changed
}

func (a *analyzer) markRunRoots(obj *types.Func, params map[types.Object]int, roots []types.Object) bool {
	changed := false
	for _, root := range roots {
		pi, ok := params[root]
		if !ok || a.runs[obj][pi] {
			continue
		}
		if a.runs[obj] == nil {
			a.runs[obj] = map[int]bool{}
		}
		a.runs[obj][pi] = true
		changed = true
	}
	return changed
}

func (a *analyzer) workRoots(r *resolver, call *ast.CallExpr) []types.Object {
	info := a.pass.TypesInfo
	var idx map[int]bool
	if isFuncValueCall(info, call) && !r.isClosure(call) {
		idx = nil
	} else if fn := typeutil.StaticCallee(info, call); fn != nil {
		if idx = a.runsIndexes(fn); len(idx) == 0 {
			return nil
		}
	} else {
		return nil
	}
	return liveContextArgRoots(info, r, call.Args, idx)
}

func liveContextArgRoots(info *types.Info, r *resolver, args []ast.Expr, idx map[int]bool) []types.Object {
	var roots []types.Object
	for i, arg := range args {
		if idx != nil && !idx[i] {
			continue
		}
		if t := info.TypeOf(arg); t != nil && isContext(t) {
			if s := r.classify(arg, 0); s.kind == live {
				roots = append(roots, s.root)
			}
		}
	}
	return roots
}

func (r *resolver) isClosure(call *ast.CallExpr) bool {
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	return ok && r.closures[r.a.pass.TypesInfo.Uses[id]]
}

func isFuncValueCall(info *types.Info, call *ast.CallExpr) bool {
	tv, ok := info.Types[call.Fun]
	if !ok || tv.IsType() || tv.IsBuiltin() {
		return false
	}
	if _, ok := tv.Type.Underlying().(*types.Signature); !ok {
		return false
	}
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		_, isVar := info.Uses[f].(*types.Var)
		return isVar
	case *ast.SelectorExpr:
		if sel, ok := info.Selections[f]; ok {
			return sel.Kind() == types.FieldVal
		}
		_, isVar := info.Uses[f.Sel].(*types.Var)
		return isVar
	case *ast.IndexExpr:
		_, isFunc := typeutil.Callee(info, call).(*types.Func)
		return !isFunc
	}
	return false
}

type work struct {
	end   token.Pos
	roots []types.Object
	call  *ast.CallExpr
	claim bool
}

type candidate struct {
	call     *ast.CallExpr
	fn       *types.Func
	deferred bool
}

func (a *analyzer) checkBody(r *resolver, body *ast.BlockStmt) {
	works, cands := a.collectWorksAndCands(r, body)
	if len(works) == 0 {
		return
	}
	statusAt := statusWrites(a.pass.TypesInfo, body)
	for _, c := range cands {
		a.matchCandidate(r, c, works, statusAt)
	}
}

func (a *analyzer) collectWorksAndCands(r *resolver, body *ast.BlockStmt) ([]work, []candidate) {
	var works []work
	var cands []candidate
	var visit func(n ast.Node, deferred bool)
	visit = func(n ast.Node, deferred bool) {
		ast.Inspect(n, func(cur ast.Node) bool {
			switch x := cur.(type) {
			case *ast.FuncLit, *ast.GoStmt:
				return false
			case *ast.DeferStmt:
				visit(x.Call, true)
				return false
			case *ast.CallExpr:
				a.classifyBodyCall(r, x, deferred, &works, &cands)
			}
			return true
		})
	}
	visit(body, false)
	return works, cands
}

func (a *analyzer) classifyBodyCall(r *resolver, call *ast.CallExpr, deferred bool, works *[]work, cands *[]candidate) {
	if roots := a.workRoots(r, call); len(roots) > 0 {
		if !deferred {
			*works = append(*works, work{end: call.End(), roots: roots, call: call})
		}
		return
	}
	if roots := a.claimRoots(r, call); len(roots) > 0 && !deferred {
		*works = append(*works, work{end: call.End(), roots: roots, call: call, claim: true})
	}
	if fn := callFunc(a.pass.TypesInfo, call); fn != nil && errorOnly(fn) {
		*cands = append(*cands, candidate{call: call, fn: fn, deferred: deferred})
	}
}

func callFunc(info *types.Info, call *ast.CallExpr) *types.Func {
	if fn := typeutil.StaticCallee(info, call); fn != nil {
		return fn
	}
	fn, _ := typeutil.Callee(info, call).(*types.Func)
	return fn
}

func (a *analyzer) matchCandidate(r *resolver, c candidate, works []work, statusAt map[types.Object][]token.Pos) {
	for _, w := range slices.Backward(works) {
		if !c.deferred && w.end > c.call.Pos() {
			continue
		}
		if a.consider(r, c, w, statusAt) {
			return
		}
	}
}

func (a *analyzer) consider(r *resolver, c candidate, w work, statusAt map[types.Object][]token.Pos) bool {
	info := a.pass.TypesInfo
	settle := settleName(c.fn.Name()) || recordsStatus(info, c.call, w.end, statusAt)
	if w.claim {
		settle = releaseName(c.fn.Name())
	}
	for _, arg := range c.call.Args {
		if t := info.TypeOf(arg); t == nil || !isContext(t) {
			continue
		}
		if handled, stop := a.reportConsiderArg(r.classify(arg, 0), c, w, settle); stop {
			return handled
		}
	}
	return false
}

func (a *analyzer) reportConsiderArg(s state, c candidate, w work, settle bool) (matched, stop bool) {
	switch {
	case s.kind == live && slices.Contains(w.roots, s.root):
		if !settle || sharesTx(a.pass.TypesInfo, c.call, w.call) {
			return false, true
		}
		a.reported[c.call.Pos()] = true
		if w.claim {
			a.pass.Reportf(c.call.Pos(), "%s hands back the claim taken on line %d on the context the claim ran under; once shutdown or the request's end cancels it, this write fails and the claim stays held, its attempt spent, until the lease expires: %s",
				c.fn.Name(), a.pass.Fset.Position(w.call.Pos()).Line, advice)
			return true, true
		}
		a.pass.Reportf(c.call.Pos(), "%s records an outcome on the context the callback on line %d ran under; once shutdown or the request's end cancels it, the work has happened, this write fails, and the work runs again: %s",
			c.fn.Name(), a.pass.Fset.Position(w.call.Pos()).Line, advice)
		return true, true
	case (s.kind == detached || s.kind == fresh) && !s.bounded && settle:
		what := "context.WithoutCancel with no timeout"
		if s.kind == fresh {
			what = "context.Background()"
		}
		a.reported[c.call.Pos()] = true
		a.pass.Reportf(c.call.Pos(), "%s records an outcome under %s; a blocked write outlives shutdown: %s",
			c.fn.Name(), what, advice)
		return true, true
	}
	return false, false
}

func statusWrites(info *types.Info, body *ast.BlockStmt) map[types.Object][]token.Pos {
	out := map[types.Object][]token.Pos{}
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, lhs := range as.Lhs {
			if obj := statusWriteBase(info, lhs); obj != nil {
				out[obj] = append(out[obj], as.Pos())
			}
		}
		return true
	})
	return out
}

func statusWriteBase(info *types.Info, lhs ast.Expr) types.Object {
	sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
	if !ok || !statusField(sel.Sel.Name) {
		return nil
	}
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	if !ok {
		return nil
	}
	return info.Uses[id]
}

func statusField(name string) bool { return name == "Status" || name == "State" }

func recordsStatus(info *types.Info, call *ast.CallExpr, after token.Pos, statusAt map[types.Object][]token.Pos) bool {
	for _, arg := range call.Args {
		if argRecordsStatus(info, arg, after, call.Pos(), statusAt) {
			return true
		}
	}
	return false
}

func argRecordsStatus(info *types.Info, arg ast.Expr, after, before token.Pos, statusAt map[types.Object][]token.Pos) bool {
	arg = ast.Unparen(arg)
	if u, ok := arg.(*ast.UnaryExpr); ok && u.Op == token.AND {
		arg = ast.Unparen(u.X)
	}
	switch x := arg.(type) {
	case *ast.Ident:
		for _, p := range statusAt[info.Uses[x]] {
			if p > after && p < before {
				return true
			}
		}
	case *ast.CompositeLit:
		return litSetsStatusField(x)
	}
	return false
}

func litSetsStatusField(lit *ast.CompositeLit) bool {
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok && statusField(k.Name) {
				return true
			}
		}
	}
	return false
}

func sharesTx(info *types.Info, settle, w *ast.CallExpr) bool {
	txs := callTxObjects(info, w)
	for obj := range callTxObjects(info, settle) {
		if txs[obj] {
			return true
		}
	}
	return false
}

func callTxObjects(info *types.Info, c *ast.CallExpr) map[types.Object]bool {
	out := map[types.Object]bool{}
	exprs := slices.Clone(c.Args)
	if s, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok {
		exprs = append(exprs, s.X)
	}
	for _, e := range exprs {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok && isTx(info.TypeOf(id)) {
			out[info.Uses[id]] = true
		}
	}
	return out
}

func isTx(t types.Type) bool {
	if t == nil {
		return false
	}
	n, ok := types.Unalias(astx.Deref(t)).(*types.Named)
	return ok && n.Obj().Name() == "Tx"
}

func errorOnly(fn *types.Func) bool {
	res := fn.Signature().Results()
	return res.Len() == 1 && types.Identical(res.At(0).Type(), types.Universe.Lookup("error").Type())
}

var (
	settleVerbs = map[string]bool{
		"ack": true, "nack": true, "settle": true, "complete": true, "finish": true,
		"checkpoint": true, "record": true, "mark": true, "fail": true,
		"hand": true, "requeue": true,
	}
	releaseVerbs = map[string]bool{"release": true, "hand": true, "requeue": true, "unlock": true}
	claimVerbs   = map[string]bool{"claim": true, "dequeue": true, "acquire": true, "lease": true, "lock": true, "reserve": true}
)

func settleName(name string) bool  { return settleVerbs[astx.FirstWord(name)] }
func releaseName(name string) bool { return releaseVerbs[astx.FirstWord(name)] }

func (a *analyzer) claimRoots(r *resolver, call *ast.CallExpr) []types.Object {
	info := a.pass.TypesInfo
	fn, ok := typeutil.Callee(info, call).(*types.Func)
	if !ok || !claimVerbs[astx.FirstWord(fn.Name())] {
		return nil
	}
	return liveContextArgRoots(info, r, call.Args, nil)
}
