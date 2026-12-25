package settlectx

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
)

type audits struct{ Index []int }

func (*audits) AFact()           {}
func (f *audits) String() string { return fmt.Sprintf("audits%v", f.Index) }
func (f *audits) indexes() []int { return f.Index }

// indexFact is a fact that marks parameters of a function by index.
type indexFact interface {
	analysis.Fact
	indexes() []int
}

func (a *analyzer) isAuditCall(call *ast.CallExpr) bool {
	iface, fn := a.ifaceMethod(call)
	if fn == nil {
		return false
	}
	name := iface.Obj().Name()
	return strings.HasSuffix(name, "Sink") || strings.HasSuffix(name, "Auditor") ||
		strings.HasSuffix(fn.Name(), "Event") || strings.Contains(fn.Name(), "Audit")
}

func (a *analyzer) ifaceMethod(call *ast.CallExpr) (*types.Named, *types.Func) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, nil
	}
	s, ok := a.pass.TypesInfo.Selections[sel]
	if !ok || s.Kind() != types.MethodVal {
		return nil, nil
	}
	fn, ok := s.Obj().(*types.Func)
	if !ok {
		return nil, nil
	}
	named, ok := types.Unalias(astx.Deref(s.Recv())).(*types.Named)
	if !ok {
		return nil, nil
	}
	if _, ok := named.Underlying().(*types.Interface); !ok {
		return nil, nil
	}
	return named, fn
}

func hostIface(named *types.Named) bool {
	pkg := named.Obj().Pkg()
	return pkg != nil && named.Obj().Exported() && !stdlibPath(pkg.Path())
}

func stdlibPath(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return stdlibRoots[first]
}

var stdlibRoots = map[string]bool{
	"archive": true, "bufio": true, "bytes": true, "compress": true, "container": true,
	"context": true, "crypto": true, "database": true, "debug": true, "embed": true,
	"encoding": true, "errors": true, "expvar": true, "flag": true, "fmt": true,
	"go": true, "hash": true, "html": true, "image": true, "index": true, "io": true,
	"iter": true, "log": true, "maps": true, "math": true, "mime": true, "net": true,
	"os": true, "path": true, "plugin": true, "reflect": true, "regexp": true,
	"runtime": true, "slices": true, "sort": true, "strconv": true, "strings": true,
	"sync": true, "syscall": true, "testing": true, "text": true, "time": true,
	"unicode": true, "unique": true, "unsafe": true, "weak": true,
}

func (a *analyzer) factIndexes(
	fn *types.Func,
	local map[*types.Func]map[int]bool,
	fact indexFact,
) map[int]bool {
	fn = fn.Origin()
	if idx, ok := local[fn]; ok {
		return idx
	}
	if fn.Pkg() == a.pass.Pkg || !a.pass.ImportObjectFact(fn, fact) {
		return nil
	}
	out := map[int]bool{}
	for _, i := range fact.indexes() {
		out[i] = true
	}
	return out
}

func (a *analyzer) auditIndexes(fn *types.Func) map[int]bool {
	return a.factIndexes(fn, a.audit, new(audits))
}

func (a *analyzer) auditCtxArgs(call *ast.CallExpr) (args []ast.Expr, helper *types.Func) {
	info := a.pass.TypesInfo
	var idx map[int]bool
	if a.isAuditCall(call) {
		idx = nil
	} else if fn := typeutil.StaticCallee(info, call); fn != nil {
		if idx = a.auditIndexes(fn); len(idx) == 0 {
			return nil, nil
		}
		helper = fn.Origin()
	} else {
		return nil, nil
	}
	for i, arg := range call.Args {
		if idx != nil && !idx[i] {
			continue
		}
		if t := info.TypeOf(arg); t != nil && isContext(t) {
			args = append(args, arg)
		}
	}
	return args, helper
}

func (a *analyzer) collectAudits(fns []*ast.FuncDecl) {
	facts.Fixpoint(0, func() bool {
		changed := false
		for _, fn := range fns {
			if a.scanFuncAudits(fn) {
				changed = true
			}
		}
		return changed
	})
}

func (a *analyzer) scanFuncAudits(fn *ast.FuncDecl) bool {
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
		switch x := n.(type) {
		case *ast.FuncLit, *ast.GoStmt:
			return false
		case *ast.CallExpr:
			if a.markAuditCall(obj, r, params, x) {
				changed = true
			}
		}
		return true
	})
	return changed
}

func (a *analyzer) markAuditCall(obj *types.Func, r *resolver, params map[types.Object]int, call *ast.CallExpr) bool {
	args, _ := a.auditCtxArgs(call)
	changed := false
	for _, arg := range args {
		s := r.classify(arg, 0)
		pi, ok := params[s.root]
		if s.kind != live || !ok {
			continue
		}
		if !slices.Contains(a.auditSinks[obj], call) {
			a.auditSinks[obj] = append(a.auditSinks[obj], call)
		}
		if a.audit[obj][pi] {
			continue
		}
		if a.audit[obj] == nil {
			a.audit[obj] = map[int]bool{}
		}
		a.audit[obj][pi] = true
		changed = true
	}
	return changed
}

func ctxParams(pass *analysis.Pass, fn *ast.FuncDecl) map[types.Object]int {
	params := astx.ParamIndexes(pass, fn.Type)
	for obj := range params {
		if !isContext(obj.Type()) {
			delete(params, obj)
		}
	}
	return params
}

func isRequest(obj types.Object) bool {
	return obj != nil && httpshape.IsRequest(obj.Type())
}

type auditChange struct {
	end   token.Pos
	root  types.Object
	line  int
	audit bool
}

func (a *analyzer) checkAudit(r *resolver, body *ast.BlockStmt) {
	if astx.InTestFile(a.pass, body) {
		return
	}
	var changes []auditChange
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit, *ast.GoStmt:
			return false
		case *ast.CallExpr:
			a.visitAuditCall(r, x, &changes)
		}
		return true
	})
}

func (a *analyzer) visitAuditCall(r *resolver, call *ast.CallExpr, changes *[]auditChange) {
	a.checkHostDetach(r, call)
	if args, helper := a.auditCtxArgs(call); len(args) > 0 {
		a.reportAuditArgs(r, call, args, helper, *changes)
		*changes = append(*changes, auditChange{end: call.End(), audit: true})
		return
	}
	a.recordChangeCall(r, call, changes)
}

func (a *analyzer) reportAuditArgs(r *resolver, call *ast.CallExpr, args []ast.Expr, helper *types.Func, changes []auditChange) {
	for _, arg := range args {
		s := r.classify(arg, 0)
		if s.kind != live || !isRequest(s.root) {
			continue
		}
		prior := latestPriorChange(changes, s.root, call.Pos())
		if prior == nil {
			continue
		}
		a.emitAuditFinding(call, helper, prior.line)
		return
	}
}

func latestPriorChange(changes []auditChange, root types.Object, pos token.Pos) *auditChange {
	var prior *auditChange
	for i := range changes {
		if changes[i].root == root && changes[i].end <= pos && !changes[i].audit {
			prior = &changes[i]
		}
	}
	return prior
}

func (a *analyzer) emitAuditFinding(call *ast.CallExpr, helper *types.Func, priorLine int) {
	if helper != nil && helper.Pkg() == a.pass.Pkg {
		if _, seen := a.auditUses[helper]; !seen {
			a.auditUses[helper] = call.Pos()
		}
		return
	}
	if a.reported[call.Pos()] {
		return
	}
	a.reported[call.Pos()] = true
	a.pass.Reportf(call.Pos(), "%s writes the audit event on the request's context after the change on line %d; a client that hangs up between them cancels the write and the change leaves no row: %s",
		calleeName(a.pass.TypesInfo, call), priorLine, advice)
}

func (a *analyzer) recordChangeCall(r *resolver, call *ast.CallExpr, changes *[]auditChange) {
	info := a.pass.TypesInfo
	if fn := typeutil.StaticCallee(info, call); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "context" {
		return
	}
	if returnsContext(info.TypeOf(call)) {
		return
	}
	line := a.pass.Fset.Position(call.Pos()).Line
	for _, root := range liveContextArgRoots(info, r, call.Args, nil) {
		*changes = append(*changes, auditChange{end: call.End(), root: root, line: line})
	}
}

func (a *analyzer) checkHostDetach(r *resolver, call *ast.CallExpr) {
	iface, fn := a.ifaceMethod(call)
	if fn == nil || !hostIface(iface) || a.reported[call.Pos()] {
		return
	}
	for _, arg := range call.Args {
		if t := a.pass.TypesInfo.TypeOf(arg); t == nil || !isContext(t) {
			continue
		}
		if s := r.classify(arg, 0); s.kind == detached && !s.bounded {
			a.reported[call.Pos()] = true
			a.pass.Reportf(call.Pos(), "%s hands a host %s context.WithoutCancel with no timeout; a blocking implementation holds this caller as long as its remote does: %s",
				fn.Name(), iface.Obj().Name(), advice)
			return
		}
	}
}

func (a *analyzer) reportAuditHelpers() {
	queue := slices.SortedFunc(maps.Keys(a.auditUses), byPos)
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		queue = a.reportAuditHelperSinks(fn, queue)
	}
}

func (a *analyzer) reportAuditHelperSinks(fn *types.Func, queue []*types.Func) []*types.Func {
	use := a.pass.Fset.Position(a.auditUses[fn])
	for _, sink := range a.auditSinks[fn] {
		if next := a.nextAuditHelper(sink); next != nil {
			if _, seen := a.auditUses[next]; !seen {
				a.auditUses[next] = a.auditUses[fn]
				queue = append(queue, next)
			}
			continue
		}
		if a.reported[sink.Pos()] {
			continue
		}
		a.reported[sink.Pos()] = true
		a.pass.Reportf(sink.Pos(), "%s writes the audit event on its caller's request context (%s:%d hands it r.Context() after a change); a client that hangs up cancels the write and the change leaves no row: %s",
			calleeName(a.pass.TypesInfo, sink), shortFile(use.Filename), use.Line, advice)
	}
	return queue
}

func (a *analyzer) nextAuditHelper(sink *ast.CallExpr) *types.Func {
	if a.isAuditCall(sink) {
		return nil
	}
	if h := typeutil.StaticCallee(a.pass.TypesInfo, sink); h != nil && h.Origin().Pkg() == a.pass.Pkg {
		return h.Origin()
	}
	return nil
}

func calleeName(info *types.Info, call *ast.CallExpr) string {
	if fn, ok := typeutil.Callee(info, call).(*types.Func); ok {
		return fn.Name()
	}
	return "call"
}

func shortFile(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[i+1:]
	}
	return path
}
