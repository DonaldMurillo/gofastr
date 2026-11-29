// Package settlectx reports an outcome write (an ack, a settle, a record,
// a mark, a claim's hand-back) made on the same cancellable context the
// work it records just ran under: when shutdown or the request's end
// cancels that context, the work has happened, the write fails, and the
// work runs again. It also reports an audit event written on the request's
// context after the change it records, and a host interface handed
// context.WithoutCancel with no bound. Record the outcome under
// context.WithTimeout(context.WithoutCancel(ctx), d), as internal/settle's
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
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name:      "settlectx",
	Doc:       "report outcome writes (ack, settle, record, mark) made on the same cancellable context a just-finished callback ran under",
	Run:       run,
	FactTypes: []analysis.Fact{(*runsCallback)(nil), (*detaches)(nil), (*audits)(nil)},
}

const advice = "record the outcome under a detached, bounded context: context.WithTimeout(context.WithoutCancel(ctx), d)"

type runsCallback struct{ Index []int }

func (*runsCallback) AFact() {}

func (f *runsCallback) String() string { return fmt.Sprintf("runsCallback%v", f.Index) }

type detaches struct{ Results []detachedResult }

type detachedResult struct {
	Index   int
	Bounded bool
}

func (*detaches) AFact() {}

func (f *detaches) String() string { return fmt.Sprintf("detaches%v", f.Results) }

func run(pass *analysis.Pass) (any, error) {
	var fns []*ast.FuncDecl
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				fns = append(fns, fn)
			}
		}
	}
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
	for _, obj := range slices.SortedFunc(maps.Keys(a.detaching), byPos) {
		pass.ExportObjectFact(obj, &detaches{Results: a.detaching[obj]})
	}
	for _, obj := range slices.SortedFunc(maps.Keys(a.runs), byPos) {
		pass.ExportObjectFact(obj, &runsCallback{Index: slices.Sorted(maps.Keys(a.runs[obj]))})
	}
	for _, obj := range slices.SortedFunc(maps.Keys(a.audit), byPos) {
		pass.ExportObjectFact(obj, &audits{Index: slices.Sorted(maps.Keys(a.audit[obj]))})
	}
	for _, fn := range fns {
		if pathflow.InTestFile(pass, fn) {
			continue
		}
		r := a.newResolver(fn.Body)
		a.checkBody(r, fn.Body)
		a.checkAudit(r, fn.Body)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok {
				a.checkBody(r, lit.Body)
				a.checkAudit(r, lit.Body)
			}
			return true
		})
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, value := range vs.Values {
					ast.Inspect(value, func(node ast.Node) bool {
						if literal, ok := node.(*ast.FuncLit); ok && literal.Body != nil {
							resolver := a.newResolver(literal.Body)
							a.checkBody(resolver, literal.Body)
							a.checkAudit(resolver, literal.Body)
							ast.Inspect(literal.Body, func(node ast.Node) bool {
								if inner, ok := node.(*ast.FuncLit); ok {
									a.checkBody(resolver, inner.Body)
									a.checkAudit(resolver, inner.Body)
								}
								return true
							})
							return false
						}
						return true
					})
				}
			}
		}
	}
	a.reportAuditHelpers()
	return nil, nil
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
	info := a.pass.TypesInfo
	add := func(id *ast.Ident, values []ast.Expr, index int, at ast.Node) {
		obj := info.Defs[id]
		if obj == nil {
			obj = info.Uses[id]
		}
		if obj == nil {
			return
		}
		var rhs ast.Expr
		var result int
		switch {
		case len(values) == 1:
			rhs, result = values[0], index
		case index < len(values):
			rhs = values[index]
		}
		if _, ok := ast.Unparen(rhs).(*ast.FuncLit); ok && rhs != nil {
			r.closures[obj] = true
		}
		if !isContext(obj.Type()) {
			return
		}
		r.assigns[obj] = append(r.assigns[obj], assign{at: at, rhs: rhs, result: result})
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				id, ok := ast.Unparen(lhs).(*ast.Ident)
				if !ok {
					continue
				}
				add(id, n.Rhs, i, n)
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				add(id, n.Values, i, n)
			}
		}
		return true
	})
	return r
}

func (r *resolver) classify(e ast.Expr, depth int) state {
	return r.classifyResult(e, 0, depth)
}

func (r *resolver) classifyResult(e ast.Expr, result, depth int) state {
	if depth > 10 || e == nil {
		return state{}
	}
	info := r.a.pass.TypesInfo
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj := info.Uses[e]
		if obj == nil {
			obj = info.Defs[e]
		}
		return r.classifyLocal(obj, e, depth)
	case *ast.SelectorExpr:
		if sel, ok := info.Selections[e]; ok && sel.Kind() == types.FieldVal && isContext(sel.Obj().Type()) {
			return state{kind: live, root: sel.Obj()}
		}
		return state{}
	case *ast.CallExpr:
		t := info.TypeOf(e)
		if tuple, ok := t.(*types.Tuple); ok && result < tuple.Len() {
			t = tuple.At(result).Type()
		}
		if !isContext(t) {
			return state{}
		}
		fn := typeutil.StaticCallee(info, e)
		if fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "context" {
			switch fn.Name() {
			case "WithoutCancel":
				return state{kind: detached}
			case "Background", "TODO":
				return state{kind: fresh}
			case "WithTimeout", "WithDeadline", "WithTimeoutCause", "WithDeadlineCause":
				if len(e.Args) > 0 {
					s := r.classify(e.Args[0], depth+1)
					if s.kind == detached || s.kind == fresh {
						s.bounded = true
					}
					return s
				}
			}
		}
		if fn != nil {
			if ok, bounded := r.a.detachState(fn, result); ok {
				return state{kind: detached, bounded: bounded}
			}
		}
		if lit, ok := ast.Unparen(e.Fun).(*ast.FuncLit); ok {
			return r.classifyImmediate(lit, e, result, depth+1)
		}
		for _, arg := range e.Args {
			if t := info.TypeOf(arg); t != nil && isContext(t) {
				return r.classify(arg, depth+1)
			}
		}
		if s, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr); ok && s.Sel.Name == "Context" && len(e.Args) == 0 {
			if id, ok := ast.Unparen(s.X).(*ast.Ident); ok {
				if obj := info.Uses[id]; obj != nil {
					return state{kind: live, root: obj}
				}
			}
		}
		return state{}
	}
	return state{}
}

func (r *resolver) classifyImmediate(lit *ast.FuncLit, call *ast.CallExpr, index, depth int) state {
	nested := r.a.newResolver(lit.Body)
	nested.useReturnPaths(lit.Body)
	sig := r.a.pass.TypesInfo.TypeOf(lit).(*types.Signature)
	nested.litInput = func(obj types.Object, depth int) state {
		if obj.Pos() < lit.Pos() || obj.Pos() >= lit.End() {
			return r.classifyLocal(obj, call, depth)
		}
		params := sig.Params()
		for i := 0; i < min(params.Len(), len(call.Args)); i++ {
			if params.At(i) == obj {
				return r.classify(call.Args[i], depth)
			}
		}
		return state{}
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

func (r *resolver) classifyLocal(obj types.Object, use ast.Node, depth int) state {
	if depth > 10 || obj == nil || !isContext(obj.Type()) {
		return state{}
	}
	if r.reaching != nil {
		var result state
		values := r.reaching(obj, use)
		if len(values) == 0 && r.litInput != nil {
			return r.litInput(obj, depth+1)
		}
		for _, value := range values {
			candidate := r.classifyResult(value.rhs, value.result, depth+1)
			if candidate.kind == detached && !candidate.bounded {
				return candidate
			}
			if result.kind == 0 || candidate.kind == detached {
				result = candidate
			}
		}
		return result
	}
	var last *assign
	for i := range r.assigns[obj] {
		as := &r.assigns[obj][i]
		if as.at.End() <= use.Pos() && (last == nil || as.at.End() > last.at.End()) {
			last = as
		}
	}
	if last == nil {
		return state{kind: live, root: obj}
	}
	return r.classifyResult(last.rhs, last.result, depth+1)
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
		id, ok := ast.Unparen(call.Fun).(*ast.Ident)
		return !ok || r.a.pass.TypesInfo.Uses[id] != types.Universe.Lookup("panic")
	})
	blocks := map[ast.Node]*cfg.Block{}
	preds := map[*cfg.Block][]*cfg.Block{}
	for _, block := range graph.Blocks {
		if !block.Live {
			continue
		}
		for _, next := range block.Succs {
			preds[next] = append(preds[next], block)
		}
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

	r.reaching = func(obj types.Object, use ast.Node) []assign {
		var values []assign
		seen := map[*cfg.Block]bool{}
		var trace func(*cfg.Block, token.Pos)
		trace = func(block *cfg.Block, before token.Pos) {
			if block == nil {
				return
			}
			for i := len(r.assigns[obj]) - 1; i >= 0; i-- {
				a := r.assigns[obj][i]
				if blocks[a.at] == block && (!before.IsValid() || a.at.End() <= before) {
					values = append(values, a)
					return
				}
			}
			for _, pred := range preds[block] {
				if !seen[pred] {
					seen[pred] = true
					trace(pred, token.NoPos)
				}
			}
		}
		trace(blocks[use], use.Pos())
		return values
	}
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
		var fact detaches
		if !a.pass.ImportObjectFact(fn, &fact) {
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

func (a *analyzer) collectDetaching(fns []*ast.FuncDecl) {
	type contextHelper struct {
		fn       *types.Func
		resolver *resolver
		returns  []*ast.ReturnStmt
	}
	var helpers []contextHelper
	for _, fn := range fns {
		obj, ok := a.pass.TypesInfo.Defs[fn.Name].(*types.Func)
		if !ok || !returnsContext(obj.Signature().Results()) {
			continue
		}
		helper := contextHelper{fn: obj, resolver: a.newResolver(fn.Body), returns: returnStatements(fn.Body)}
		helper.resolver.useReturnPaths(fn.Body)
		helpers = append(helpers, helper)
	}
	for changed := true; changed; {
		changed = false
		for _, helper := range helpers {
			var detachedResults []detachedResult
			results := helper.fn.Signature().Results()
			for i := 0; i < results.Len(); i++ {
				obj := results.At(i)
				if !isContext(obj.Type()) {
					continue
				}
				detach, bounded := false, true
				for _, ret := range helper.returns {
					returned := helper.resolver.classifyReturn(ret, obj, i, 0)
					if returned.kind == detached {
						detach = true
						bounded = bounded && returned.bounded
					}
				}
				if detach {
					detachedResults = append(detachedResults, detachedResult{Index: i, Bounded: bounded})
				}
			}
			if len(detachedResults) != 0 && !slices.Equal(a.detaching[helper.fn], detachedResults) {
				a.detaching[helper.fn] = detachedResults
				changed = true
			}
		}
	}
}

func (a *analyzer) runsIndexes(fn *types.Func) map[int]bool {
	return a.factIndexes(fn, a.runs, func(fn *types.Func) ([]int, bool) {
		var f runsCallback
		if !a.pass.ImportObjectFact(fn, &f) {
			return nil, false
		}
		return f.Index, true
	})
}

func (a *analyzer) collectRuns(fns []*ast.FuncDecl) {
	for changed := true; changed; {
		changed = false
		for _, fn := range fns {
			obj, ok := a.pass.TypesInfo.Defs[fn.Name].(*types.Func)
			if !ok {
				continue
			}
			params := ctxParams(a.pass, fn)
			if len(params) == 0 {
				continue
			}
			r := a.newResolver(fn.Body)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				for _, root := range a.workRoots(r, call) {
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
				return true
			})
		}
	}
}

func (a *analyzer) workRoots(r *resolver, call *ast.CallExpr) []types.Object {
	info := a.pass.TypesInfo
	var idx map[int]bool
	if isFuncValueCall(info, call) && !r.isClosure(call) {
		idx = nil
	} else if fn := typeutil.StaticCallee(info, call); fn != nil {
		idx = a.runsIndexes(fn)
		if len(idx) == 0 {
			return nil
		}
	} else {
		return nil
	}
	var roots []types.Object
	for i, arg := range call.Args {
		if idx != nil && !idx[i] {
			continue
		}
		t := info.TypeOf(arg)
		if t == nil || !isContext(t) {
			continue
		}
		if s := r.classify(arg, 0); s.kind == live {
			roots = append(roots, s.root)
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
	info := a.pass.TypesInfo
	var works []work
	var cands []candidate
	var visit func(n ast.Node, deferred, spawned bool)
	visit = func(n ast.Node, deferred, spawned bool) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.DeferStmt:
				visit(n.Call, true, false)
				return false
			case *ast.GoStmt:
				return false
			case *ast.CallExpr:
				if roots := a.workRoots(r, n); len(roots) > 0 {
					if !deferred && !spawned {
						works = append(works, work{end: n.End(), roots: roots, call: n})
					}
					return true
				}
				if roots := a.claimRoots(r, n); len(roots) > 0 && !deferred && !spawned {
					works = append(works, work{end: n.End(), roots: roots, call: n, claim: true})
				}
				fn := typeutil.StaticCallee(info, n)
				if fn == nil {
					if f, ok := typeutil.Callee(info, n).(*types.Func); ok {
						fn = f
					}
				}
				if fn != nil && errorOnly(fn) {
					cands = append(cands, candidate{call: n, fn: fn, deferred: deferred})
				}
			}
			return true
		})
	}
	visit(body, false, false)
	if len(works) == 0 {
		return
	}
	statusAt := statusWrites(info, body)
	for _, c := range cands {
		for _, w := range slices.Backward(works) {
			if !c.deferred && w.end > c.call.Pos() {
				continue
			}
			if a.consider(r, c, w, statusAt) {
				break
			}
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
		t := info.TypeOf(arg)
		if t == nil || !isContext(t) {
			continue
		}
		s := r.classify(arg, 0)
		switch {
		case s.kind == live && slices.Contains(w.roots, s.root):
			if !settle || sharesTx(info, c.call, w.call) {
				return false
			}
			a.reported[c.call.Pos()] = true
			if w.claim {
				a.pass.Reportf(c.call.Pos(), "%s hands back the claim taken on line %d on the context the claim ran under; once shutdown or the request's end cancels it, this write fails and the claim stays held, its attempt spent, until the lease expires: %s",
					c.fn.Name(), a.pass.Fset.Position(w.call.Pos()).Line, advice)
				return true
			}
			a.pass.Reportf(c.call.Pos(), "%s records an outcome on the context the callback on line %d ran under; once shutdown or the request's end cancels it, the work has happened, this write fails, and the work runs again: %s",
				c.fn.Name(), a.pass.Fset.Position(w.call.Pos()).Line, advice)
			return true
		case (s.kind == detached || s.kind == fresh) && !s.bounded && settle:
			what := "context.WithoutCancel with no timeout"
			if s.kind == fresh {
				what = "context.Background()"
			}
			a.reported[c.call.Pos()] = true
			a.pass.Reportf(c.call.Pos(), "%s records an outcome under %s; a blocked write outlives shutdown: %s",
				c.fn.Name(), what, advice)
			return true
		}
	}
	return false
}

func statusWrites(info *types.Info, body *ast.BlockStmt) map[types.Object][]token.Pos {
	out := map[types.Object][]token.Pos{}
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, lhs := range as.Lhs {
			sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
			if !ok || !statusField(sel.Sel.Name) {
				continue
			}
			if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
				if obj := info.Uses[id]; obj != nil {
					out[obj] = append(out[obj], as.Pos())
				}
			}
		}
		return true
	})
	return out
}

func statusField(name string) bool { return name == "Status" || name == "State" }

func recordsStatus(info *types.Info, call *ast.CallExpr, after token.Pos, statusAt map[types.Object][]token.Pos) bool {
	for _, arg := range call.Args {
		arg = ast.Unparen(arg)
		if u, ok := arg.(*ast.UnaryExpr); ok && u.Op == token.AND {
			arg = ast.Unparen(u.X)
		}
		switch arg := arg.(type) {
		case *ast.Ident:
			for _, p := range statusAt[info.Uses[arg]] {
				if p > after && p < call.Pos() {
					return true
				}
			}
		case *ast.CompositeLit:
			for _, el := range arg.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && statusField(k.Name) {
						return true
					}
				}
			}
		}
	}
	return false
}

func sharesTx(info *types.Info, settle, w *ast.CallExpr) bool {
	txs := map[types.Object]bool{}
	collect := func(c *ast.CallExpr, add bool) bool {
		exprs := slices.Clone(c.Args)
		if s, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok {
			exprs = append(exprs, s.X)
		}
		for _, e := range exprs {
			id, ok := ast.Unparen(e).(*ast.Ident)
			if !ok || !isTx(info.TypeOf(id)) {
				continue
			}
			obj := info.Uses[id]
			if add {
				txs[obj] = true
			} else if txs[obj] {
				return true
			}
		}
		return false
	}
	collect(w, true)
	return collect(settle, false)
}

func isTx(t types.Type) bool {
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Name() == "Tx"
}

func errorOnly(fn *types.Func) bool {
	res := fn.Signature().Results()
	return res.Len() == 1 && types.Identical(res.At(0).Type(), types.Universe.Lookup("error").Type())
}

var settleVerbs = map[string]bool{
	"ack": true, "nack": true, "settle": true, "complete": true, "finish": true,
	"checkpoint": true, "record": true, "mark": true, "fail": true,
	"hand": true, "requeue": true,
}

func settleName(name string) bool {
	return settleVerbs[astx.FirstWord(name)]
}

var releaseVerbs = map[string]bool{"release": true, "hand": true, "requeue": true, "unlock": true}

func releaseName(name string) bool {
	return releaseVerbs[astx.FirstWord(name)]
}

var claimVerbs = map[string]bool{"claim": true, "dequeue": true, "acquire": true, "lease": true, "lock": true, "reserve": true}

func (a *analyzer) claimRoots(r *resolver, call *ast.CallExpr) []types.Object {
	info := a.pass.TypesInfo
	fn, ok := typeutil.Callee(info, call).(*types.Func)
	if !ok || !claimVerbs[astx.FirstWord(fn.Name())] {
		return nil
	}
	var roots []types.Object
	for _, arg := range call.Args {
		if t := info.TypeOf(arg); t == nil || !isContext(t) {
			continue
		}
		if s := r.classify(arg, 0); s.kind == live {
			roots = append(roots, s.root)
		}
	}
	return roots
}
