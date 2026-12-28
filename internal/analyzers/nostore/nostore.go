// Package nostore reports a 2xx response body written on a path that resolves
// the caller's identity (a session or current-user reader, an identity field or
// parameter) with no Cache-Control: no-store or private on that path. A shared
// or back/forward cache keys a cookie-authenticated response by URL alone, so
// set Cache-Control: no-store before writing a per-caller body.
package nostore

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/callgraph"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
)

var Analyzer = &analysis.Analyzer{
	Name: "nostore",
	Doc:  "reports a per-caller (principal-resolving) 2xx response written without a Cache-Control directive that suppresses shared storage",
	Run:  run,
}

const nostoreMsg = "2xx response for a resolved principal written without a Cache-Control directive that suppresses shared storage: a shared cache can replay one caller's body at another's URL — set Cache-Control: no-store before the write (the writeCredentialHeaders / admin-gate / mcp-transport spellings), or pin it once in the wrapper this handler is mounted behind"

var (
	resolverName  = regexp.MustCompile(`(?i)(currentuser|getuser|sessionfrom|tokenscopes|requireowner|requireauth|verifytoken|readsession|getsession|loadsession|resolvesession|currentsession|allowsession)`)
	resolverName2 = regexp.MustCompile(`(?i)session`)
	verifyish     = regexp.MustCompile(`(?i)(verify|require|auth|read|get|load|resolve|current|allow)`)
	identityType  = regexp.MustCompile(`(?i)(session|token)`)
)

var identityField = map[string]bool{
	"owner": true, "ownerid": true, "userid": true, "user": true,
	"principal": true, "principalid": true, "caller": true,
	"callerid": true, "sessionid": true,
}

var identityParam = map[string]bool{
	"sess": true, "session": true, "sessid": true, "sessionid": true,
	"userid": true, "user": true, "owner": true, "ownerid": true,
	"principal": true, "caller": true,
}

type sinkSite struct {
	node        ast.Node
	paramIdx    int
	afterStatus int
	body        *ast.BlockStmt
}

type family struct {
	fn           *types.Func
	decl         *ast.FuncDecl
	bodies       []*ast.BlockStmt
	callees      map[*family]bool
	resolves     bool
	cc           map[*ast.BlockStmt]ast.Stmt
	ccCallees    map[*family]bool
	sinks        []sinkSite
	callSites    []*ast.CallExpr
	passthrough  bool
	hasBodyWrite bool
	bindings     map[types.Object]ast.Expr
	decoded      map[types.Object]bool
	requests     map[types.Object]bool
	writers      map[types.Object]bool
}

type forwardPair struct {
	from types.Object
	to   types.Object
}

type analyzer struct {
	pass            *analysis.Pass
	families        []*family
	byFunc          map[*types.Func]*family
	wiredInto       map[types.Object]map[*family]bool
	forwards        []forwardPair
	floods          map[*family]map[*family]bool
	mounted         map[*ast.BlockStmt]bool
	mountedResolves map[*ast.BlockStmt]bool
}

func run(pass *analysis.Pass) (any, error) {
	a := newAnalyzer(pass)
	a.collectCallEdges()
	a.propagateCC()
	a.propagateWiring()
	a.collectSinksAndCCEdges()
	a.scanMountedHandlers()
	a.reportUncredited()
	return nil, nil
}

func newAnalyzer(pass *analysis.Pass) *analyzer {
	cg := callgraph.Build(pass)
	a := &analyzer{
		pass:            pass,
		byFunc:          map[*types.Func]*family{},
		wiredInto:       map[types.Object]map[*family]bool{},
		floods:          map[*family]map[*family]bool{},
		mounted:         map[*ast.BlockStmt]bool{},
		mountedResolves: map[*ast.BlockStmt]bool{},
	}
	for _, fn := range cg.Order {
		fd := cg.Decls[fn]
		fam := &family{
			fn:        fn,
			decl:      fd,
			bodies:    []*ast.BlockStmt{fd.Body},
			callees:   map[*family]bool{},
			cc:        map[*ast.BlockStmt]ast.Stmt{},
			ccCallees: map[*family]bool{},
			writers:   map[types.Object]bool{},
		}
		astx.CollectLiterals(fd.Body, &fam.bodies)
		a.families = append(a.families, fam)
		a.byFunc[fn] = fam
	}
	return a
}

func (a *analyzer) resolveFamily(fun ast.Expr) *family {
	if sel, ok := ast.Unparen(fun).(*ast.SelectorExpr); ok {
		if _, ok := sel.X.(*ast.Ident); !ok {
			return nil
		}
	}
	return a.resolveAnyFamily(fun)
}

func (a *analyzer) resolveAnyFamily(fun ast.Expr) *family {
	fn := astx.Callee(a.pass, fun)
	if fn == nil {
		return nil
	}
	return a.byFunc[fn.Origin()]
}

func (a *analyzer) addWired(param types.Object, f *family) {
	if a.wiredInto[param] == nil {
		a.wiredInto[param] = map[*family]bool{}
	}
	a.wiredInto[param][f] = true
}

func (a *analyzer) collectCallEdges() {
	for _, fam := range a.families {
		scanFamily(a.pass, fam)
		for _, body := range fam.bodies {
			ast.Inspect(body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					a.recordCall(fam, call)
				}
				return true
			})
		}
	}
}

func (a *analyzer) recordCall(fam *family, call *ast.CallExpr) {
	fam.callSites = append(fam.callSites, call)
	if t := a.resolveFamily(call.Fun); t != nil && t != fam {
		fam.callees[t] = true
	}
	a.collectWiring(call, fam)
}

func (a *analyzer) propagateCC() {
	facts.Fixpoint(0, func() bool {
		changed := false
		for _, fam := range a.families {
			if a.propagateFamilyCC(fam) {
				changed = true
			}
		}
		return changed
	})
}

func (a *analyzer) propagateFamilyCC(fam *family) bool {
	changed := false
	for _, body := range fam.bodies {
		if a.propagateBodyCC(fam, body) {
			changed = true
		}
	}
	return changed
}

func (a *analyzer) propagateBodyCC(fam *family, body *ast.BlockStmt) bool {
	existing := fam.cc[body]
	for _, stmt := range body.List {
		if existing != nil && existing.Pos() <= stmt.Pos() {
			return false
		}
		if call := exprStmtCall(stmt); call != nil {
			if t := a.resolveFamily(call.Fun); t != nil && t.cc[t.decl.Body] != nil {
				fam.cc[body] = stmt
				return true
			}
		}
	}
	return false
}

func exprStmtCall(stmt ast.Stmt) *ast.CallExpr {
	es, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return nil
	}
	call, _ := ast.Unparen(es.X).(*ast.CallExpr)
	return call
}

func (a *analyzer) propagateWiring() {
	facts.Fixpoint(0, func() bool {
		changed := false
		for _, fp := range a.forwards {
			for f := range a.wiredInto[fp.from] {
				if !a.wiredInto[fp.to][f] {
					a.addWired(fp.to, f)
					changed = true
				}
			}
		}
		return changed
	})
	for param, fs := range a.wiredInto {
		owner := familyOwningParam(a.families, param)
		if owner == nil {
			continue
		}
		for f := range fs {
			owner.callees[f] = true
		}
	}
}

func (a *analyzer) collectSinksAndCCEdges() {
	helperSetsCC := func(call *ast.CallExpr) bool {
		t := a.resolveFamily(call.Fun)
		return t != nil && t.cc[t.decl.Body] != nil
	}
	for _, fam := range a.families {
		for _, body := range fam.bodies {
			fam.sinks = append(fam.sinks, bodySinks(a.pass, fam, body, helperSetsCC)...)
		}
		a.collectCCCallees(fam)
	}
}

func (a *analyzer) collectCCCallees(fam *family) {
	for _, call := range fam.callSites {
		if !fam.ccBefore(call) {
			continue
		}
		if t := a.resolveFamily(call.Fun); t != nil && t != fam {
			fam.ccCallees[t] = true
		}
		for target := range a.wiredTargets(call.Fun) {
			fam.ccCallees[target] = true
		}
	}
}

func (a *analyzer) wiredTargets(fun ast.Expr) map[*family]bool {
	callee := ast.Unparen(fun)
	if sel, ok := callee.(*ast.SelectorExpr); ok && sel.Sel.Name == "ServeHTTP" {
		callee = ast.Unparen(sel.X)
	}
	if id, ok := callee.(*ast.Ident); ok {
		return a.wiredInto[a.pass.TypesInfo.Uses[id]]
	}
	return nil
}

func (a *analyzer) floodOf(f *family) map[*family]bool {
	if a.floods[f] != nil {
		return a.floods[f]
	}
	seen := map[*family]bool{f: true}
	queue := []*family{f}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for next := range cur.callees {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	a.floods[f] = seen
	return seen
}

func (a *analyzer) uncreditedWalk(root *family, visit func(*family, uint64)) {
	type state struct {
		fam   *family
		quiet uint64
	}
	seen := map[state]bool{}
	var queue []state
	push := func(f *family, quiet uint64) {
		if st := (state{f, quiet}); !f.passthrough && !seen[st] {
			seen[st] = true
			queue = append(queue, st)
		}
	}
	push(root, 0)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visit(cur.fam, cur.quiet)
		a.expandWalk(cur.fam, cur.quiet, push)
	}
}

func (a *analyzer) expandWalk(cur *family, quiet uint64, push func(*family, uint64)) {
	named := map[*family]bool{}
	for _, call := range cur.callSites {
		a.expandCallSite(cur, call, quiet, named, push)
	}
	for next := range cur.callees {
		if !named[next] && !a.ccOK(next) {
			push(next, 0)
		}
	}
}

func (a *analyzer) expandCallSite(cur *family, call *ast.CallExpr, quiet uint64, named map[*family]bool, push func(*family, uint64)) {
	target := a.resolveFamily(call.Fun)
	if target != nil {
		named[target] = true
	}
	if cur.ccBefore(call) {
		return
	}
	plain := passesWriter(a.pass, call)
	if target != nil && target != cur && (plain || !a.ccOK(target)) {
		push(target, quietArgs(a.pass, cur, call, quiet))
	}
	for wired := range a.wiredTargets(call.Fun) {
		if plain || !a.ccOK(wired) {
			push(wired, 0)
		}
	}
}

func (a *analyzer) resolverOK(h *family) bool {
	for r := range a.floodOf(h) {
		if r.resolves {
			return true
		}
	}
	for _, f := range a.families {
		if f.resolves && a.floodOf(f)[h] {
			return true
		}
	}
	return false
}

func (a *analyzer) keepSink(r *family, sink sinkSite) bool {
	idx := sink.paramIdx
	if idx < 0 {
		idx = sink.afterStatus
	}
	if idx < 0 {
		return true
	}
	anyConst, any2xx := a.callSiteStatuses(r, idx)
	return !anyConst || any2xx
}

func (a *analyzer) callSiteStatuses(r *family, idx int) (anyConst, any2xx bool) {
	for _, w := range a.families {
		for _, site := range w.callSites {
			if len(site.Args) <= idx || a.resolveFamily(site.Fun) != r {
				continue
			}
			switch status2xx(a.pass, site.Args[idx]) {
			case statusYes:
				anyConst, any2xx = true, true
			case statusNo:
				anyConst = true
			}
		}
	}
	return anyConst, any2xx
}

func (a *analyzer) scanMountedHandlers() {
	for _, fam := range a.families {
		parents := dominance.Parents(fam.decl.Body)
		for n, parent := range parents {
			lit, ok := n.(*ast.FuncLit)
			if !ok || !mountedHandler(a.pass, lit, parent, parents) {
				continue
			}
			a.mounted[lit.Body] = true
			a.mountedResolves[lit.Body] = a.mountedBodyResolves(lit.Body)
		}
	}
}

func (a *analyzer) mountedBodyResolves(body *ast.BlockStmt) bool {
	if bodyResolves(a.pass, body) {
		return true
	}
	for callNode := range ast.Preorder(body) {
		call, ok := callNode.(*ast.CallExpr)
		if !ok {
			continue
		}
		target := a.resolveFamily(call.Fun)
		if target == nil {
			continue
		}
		for fam := range a.floodOf(target) {
			if fam.resolves {
				return true
			}
		}
	}
	return false
}

func (a *analyzer) reportUncredited() {
	reported := map[ast.Node]bool{}
	for _, fam := range a.families {
		if !a.resolverOK(fam) || a.ccOK(fam) {
			continue
		}
		a.uncreditedWalk(fam, func(r *family, quiet uint64) {
			a.reportFamilySinks(r, quiet, reported)
		})
	}
}

func (a *analyzer) reportFamilySinks(r *family, quiet uint64, reported map[ast.Node]bool) {
	for _, sink := range r.sinks {
		if (a.mounted[sink.body] && !a.mountedResolves[sink.body]) || !a.keepSink(r, sink) || reported[sink.node] {
			continue
		}
		if quietBit(quiet, sink.paramIdx) || quietBit(quiet, sink.afterStatus) {
			continue
		}
		reported[sink.node] = true
		a.pass.Reportf(sink.node.Pos(), "%s", nostoreMsg)
	}
}

func mountedHandler(pass *analysis.Pass, lit *ast.FuncLit, parent ast.Node, parents map[ast.Node]ast.Node) bool {
	node := ast.Node(lit)
	for ; parent != nil; node, parent = parent, parents[parent] {
		switch expr := parent.(type) {
		case *ast.ParenExpr:
			continue
		case *ast.CallExpr:
			if pass.TypesInfo.Types[expr.Fun].IsType() {
				continue
			}
			return isMountCall(pass, expr, node)
		default:
			return false
		}
	}
	return false
}

func isMountCall(pass *analysis.Pass, expr *ast.CallExpr, node ast.Node) bool {
	fn := typeutil.StaticCallee(pass.TypesInfo, expr)
	if fn == nil {
		return false
	}
	isMux := astx.ReceiverIs(fn, "net/http", "ServeMux") && (fn.Name() == "HandleFunc" || fn.Name() == "Handle")
	isRouter := astx.ReceiverIs(fn, "github.com/DonaldMurillo/gofastr/core/router", "Router")
	return (isMux || isRouter) && slices.ContainsFunc(expr.Args, func(arg ast.Expr) bool { return arg == node })
}

func scanFamily(pass *analysis.Pass, fam *family) {
	for obj := range allParamObjects(pass, fam) {
		if httpshape.IsResponseWriter(obj.Type()) {
			fam.writers[obj] = true
		}
	}
	scanContext(pass, fam)
	if !fam.resolves {
		fam.resolves = identityParams(pass, fam)
	}
	for _, body := range fam.bodies {
		if !fam.resolves {
			fam.resolves = bodyResolves(pass, body)
		}
		if set := bodySetsCC(pass, body); set != nil {
			fam.cc[body] = set
		}
	}
}

func identityParams(pass *analysis.Pass, fam *family) bool {
	if fam.decl.Type.Params == nil {
		return false
	}
	hasReq := false
	for _, field := range fam.decl.Type.Params.List {
		if httpshape.IsRequest(pass.TypesInfo.TypeOf(field.Type)) {
			hasReq = true
			break
		}
	}
	if !hasReq {
		return false
	}
	for obj := range astx.ParamObjects(pass, fam.decl.Type) {
		if identityParam[strings.ToLower(obj.Name())] && identityType.MatchString(obj.Type().String()) {
			return true
		}
	}
	return false
}

func bodyResolves(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch e := n.(type) {
		case *ast.CallExpr:
			found = resolverCall(pass, e)
		case *ast.SelectorExpr:
			found = identityField[strings.ToLower(e.Sel.Name)]
		}
		return !found
	})
	return found
}

func resolverCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	if astx.PkgFuncName(pass, call.Fun) == "auth.Verify" {
		return true
	}
	name := astx.CalleeName(call.Fun)
	if name == "" {
		return false
	}
	low := strings.ToLower(name)
	return resolverName.MatchString(low) || (resolverName2.MatchString(low) && verifyish.MatchString(low))
}

func bodySetsCC(pass *analysis.Pass, body *ast.BlockStmt) ast.Stmt {
	for _, stmt := range body.List {
		if statementSetsCC(pass, stmt, nil) {
			return stmt
		}
	}
	return nil
}

func statementSetsCC(pass *analysis.Pass, stmt ast.Stmt, helperSetsCC func(*ast.CallExpr) bool) bool {
	switch st := stmt.(type) {
	case *ast.ExprStmt:
		call, ok := ast.Unparen(st.X).(*ast.CallExpr)
		return ok && (isCacheControlSet(pass, call) || (helperSetsCC != nil && helperSetsCC(call)))
	case *ast.IfStmt:
		every, suppress := everyArmSetsAnyCC(pass, st)
		return every && suppress
	}
	return false
}

func everyArmSetsAnyCC(pass *analysis.Pass, st *ast.IfStmt) (every, suppress bool) {
	every, suppress = blockSetsCC(pass, st.Body)
	if !every {
		return false, false
	}
	switch e := st.Else.(type) {
	case *ast.BlockStmt:
		ok, sup := blockSetsCC(pass, e)
		return ok, suppress || sup
	case *ast.IfStmt:
		ok, sup := everyArmSetsAnyCC(pass, e)
		return ok, suppress || sup
	}
	return false, false
}

func blockSetsCC(pass *analysis.Pass, b *ast.BlockStmt) (set, sup bool) {
	for _, stmt := range b.List {
		switch s := stmt.(type) {
		case *ast.ExprStmt:
			if call, ok := s.X.(*ast.CallExpr); ok && isCacheControlHeader(call) {
				set = true
				sup = sup || isCacheControlSet(pass, call)
			}
		case *ast.IfStmt:
			if e, su := everyArmSetsAnyCC(pass, s); e {
				set = true
				sup = sup || su
			}
		}
	}
	return set, sup
}

func isCacheControlHeader(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "Set" || sel.Sel.Name == "Add") &&
		len(call.Args) >= 2 && astx.EqualFoldStringLiteral(call.Args[0], "cache-control")
}

func isCacheControlSet(pass *analysis.Pass, call *ast.CallExpr) bool {
	if !isCacheControlHeader(call) {
		return false
	}
	v, ok := astx.StringConstant(pass, call.Args[1])
	return !ok || suppressesStorage(v)
}

func suppressesStorage(v string) bool {
	for d := range strings.SplitSeq(v, ",") {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "no-store" || d == "private" {
			return true
		}
	}
	return false
}

func scanContext(pass *analysis.Pass, fam *family) {
	fam.bindings = map[types.Object]ast.Expr{}
	fam.decoded = map[types.Object]bool{}
	fam.requests = map[types.Object]bool{}
	for obj := range allParamObjects(pass, fam) {
		if httpshape.IsRequest(obj.Type()) {
			fam.requests[obj] = true
		}
	}
	for _, body := range fam.bodies {
		scanBodyContext(pass, fam, body)
	}
	for _, body := range fam.bodies {
		if bodyHasWrite(pass, fam, body) {
			fam.hasBodyWrite = true
			return
		}
	}
}

func scanBodyContext(pass *analysis.Pass, fam *family, body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.CallExpr:
			if headerPassthrough(pass, fam, e) {
				fam.passthrough = true
			}
			recordDecodedTargets(pass, fam, e)
		case *ast.AssignStmt:
			recordAssignBindings(pass, fam, e)
		case *ast.RangeStmt:
			if rangeSetsWriterHeaders(pass, fam, e) {
				fam.passthrough = true
			}
		}
		return true
	})
}

func recordDecodedTargets(pass *analysis.Pass, fam *family, call *ast.CallExpr) {
	if !astx.MentionsAny(pass, call, fam.requests) {
		return
	}
	for _, arg := range call.Args {
		un, ok := arg.(*ast.UnaryExpr)
		if !ok || un.Op != token.AND {
			continue
		}
		if id, ok := un.X.(*ast.Ident); ok {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				fam.decoded[obj] = true
			}
		}
	}
}

func recordAssignBindings(pass *analysis.Pass, fam *family, e *ast.AssignStmt) {
	if len(e.Rhs) != len(e.Lhs) {
		return
	}
	for i, lhs := range e.Lhs {
		if id, ok := lhs.(*ast.Ident); ok {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				fam.bindings[obj] = e.Rhs[i]
			}
		}
	}
}

func bodyHasWrite(pass *analysis.Pass, fam *family, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if found || !ok {
			return !found
		}
		if sinkWrite(pass, fam, call) || sinkPrint(pass, fam, call) || sinkRespond(pass, fam, call) {
			found = true
		} else if sinkEncode(pass, fam, call) && !isAckEncode(pass, fam, call) {
			found = true
		}
		return !found
	})
	return found
}

func isAckEncode(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	if len(call.Args) != 1 {
		return false
	}
	lit, ok := ast.Unparen(call.Args[0]).(*ast.CompositeLit)
	return ok && fam.ackLiteral(pass, lit)
}

func headerPassthrough(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Copy" && len(call.Args) >= 2 && isWriterHeader(pass, fam, call.Args[0])
}

func rangeSetsWriterHeaders(pass *analysis.Pass, fam *family, rng *ast.RangeStmt) bool {
	found := false
	ast.Inspect(rng.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if found || !ok {
			return !found
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if ok && (sel.Sel.Name == "Set" || sel.Sel.Name == "Add") && isWriterHeader(pass, fam, sel.X) {
			found = true
		}
		return !found
	})
	return found
}

func isWriterHeader(pass *analysis.Pass, fam *family, e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Header" && isWriterValue(pass, fam, sel.X)
}

func (fam *family) ackLiteral(pass *analysis.Pass, lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		e := elt
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			e = kv.Value
		}
		if !fam.ackValue(pass, e, 0) {
			return false
		}
	}
	return true
}

func (fam *family) ackValue(pass *analysis.Pass, e ast.Expr, depth int) bool {
	if depth > 4 {
		return false
	}
	switch v := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		return fam.ackIdent(pass, v, depth)
	case *ast.SelectorExpr:
		id, ok := v.X.(*ast.Ident)
		return ok && fam.decoded[pass.TypesInfo.Uses[id]]
	case *ast.CallExpr:
		return requestAccessor(pass, v, fam)
	case *ast.CompositeLit:
		return fam.ackLiteral(pass, v)
	}
	return false
}

func (fam *family) ackIdent(pass *analysis.Pass, v *ast.Ident, depth int) bool {
	switch v.Name {
	case "true", "false", "nil":
		return true
	}
	bound, ok := fam.bindings[pass.TypesInfo.Uses[v]]
	return ok && fam.ackValue(pass, bound, depth+1)
}

func requestAccessor(pass *analysis.Pass, call *ast.CallExpr, fam *family) bool {
	switch astx.CalleeName(call.Fun) {
	case "Param", "PathValue", "FormValue", "PostFormValue", "Cookie":
		return astx.MentionsAny(pass, call, fam.requests)
	}
	return false
}

func bodySinks(pass *analysis.Pass, fam *family, body *ast.BlockStmt, helperSetsCC func(*ast.CallExpr) bool) []sinkSite {
	allNon2xx := allConstWriteHeadersNon2xx(pass, body)
	parent := dominance.Parents(body)
	var sinks []sinkSite
	ast.Inspect(body, func(n ast.Node) bool {
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || (allNon2xx && errorStatusBefore(pass, fam, call, parent, body)) {
			return true
		}
		site, ok := classifySinkCall(pass, fam, call, parent, body)
		if ok && !ccPrefixDominates(pass, call, parent, body, helperSetsCC) {
			sinks = append(sinks, site)
		}
		return true
	})
	return sinks
}

func allConstWriteHeadersNon2xx(pass *analysis.Pass, body *ast.BlockStmt) bool {
	hasConst, allNon2xx := false, true
	ast.Inspect(body, func(n ast.Node) bool {
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		if i, ok := constWriteHeaderArg(pass, n); ok {
			hasConst = true
			if litStatusInt(i) == statusYes {
				allNon2xx = false
			}
		}
		return true
	})
	return hasConst && allNon2xx
}

func constWriteHeaderArg(pass *analysis.Pass, n ast.Node) (int64, bool) {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return 0, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "WriteHeader" {
		return 0, false
	}
	return astx.IntConst(pass, call.Args[0])
}

func classifySinkCall(pass *analysis.Pass, fam *family, call *ast.CallExpr, parent map[ast.Node]ast.Node, body *ast.BlockStmt) (sinkSite, bool) {
	if sinkHeader(pass, fam, call) {
		if !fam.hasBodyWrite {
			return sinkSite{}, false
		}
		return sinkSite{node: call, paramIdx: statusParamIdx(pass, fam, call), afterStatus: -1, body: body}, true
	}
	if sinkEncode(pass, fam, call) {
		if isAckEncode(pass, fam, call) {
			return sinkSite{}, false
		}
		return sinkSite{node: call, paramIdx: -1, afterStatus: statusParamBefore(pass, fam, call, parent, body), body: body}, true
	}
	if sinkWrite(pass, fam, call) || sinkPrint(pass, fam, call) || sinkRespond(pass, fam, call) {
		return sinkSite{node: call, paramIdx: -1, afterStatus: statusParamBefore(pass, fam, call, parent, body), body: body}, true
	}
	return sinkSite{}, false
}

func ccPrefixDominates(pass *analysis.Pass, call *ast.CallExpr, parent map[ast.Node]ast.Node, body *ast.BlockStmt, helperSetsCC func(*ast.CallExpr) bool) bool {
	return prefixAnyStmt(call, parent, body, func(stmt ast.Stmt) bool {
		return statementSetsCC(pass, stmt, helperSetsCC)
	})
}

func prefixAnyStmt(node ast.Node, parent map[ast.Node]ast.Node, body *ast.BlockStmt, match func(ast.Stmt) bool) bool {
	for _, list := range dominance.Prefix(node, parent, body) {
		for _, stmt := range list {
			if match(stmt) {
				return true
			}
		}
	}
	return false
}

func errorStatusBefore(pass *analysis.Pass, fam *family, n ast.Node, parent map[ast.Node]ast.Node, body *ast.BlockStmt) bool {
	return prefixAnyStmt(n, parent, body, func(st ast.Stmt) bool {
		call := writeHeaderCall(pass, fam, st)
		return call != nil && len(call.Args) == 1 && status2xx(pass, call.Args[0]) == statusNo
	})
}

func statusParamBefore(pass *analysis.Pass, fam *family, n ast.Node, parent map[ast.Node]ast.Node, body *ast.BlockStmt) int {
	idx := -1
	prefixAnyStmt(n, parent, body, func(st ast.Stmt) bool {
		call := writeHeaderCall(pass, fam, st)
		if call == nil {
			return false
		}
		idx = statusParamIdx(pass, fam, call)
		return idx >= 0
	})
	return idx
}

func writeHeaderCall(pass *analysis.Pass, fam *family, st ast.Stmt) *ast.CallExpr {
	call := exprStmtCall(st)
	if call == nil {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "WriteHeader" || !isWriterValue(pass, fam, sel.X) {
		return nil
	}
	return call
}

func (fam *family) ccBefore(node ast.Node) bool {
	for body, set := range fam.cc {
		if set.End() <= node.Pos() && node.End() <= body.End() {
			return true
		}
	}
	return false
}

func statusParamIdx(pass *analysis.Pass, fam *family, call *ast.CallExpr) int {
	if len(call.Args) != 1 {
		return -1
	}
	id, ok := ast.Unparen(call.Args[0]).(*ast.Ident)
	if !ok {
		return -1
	}
	if idx, ok := astx.ParamIndexes(pass, fam.decl.Type)[pass.TypesInfo.Uses[id]]; ok {
		return idx
	}
	return -1
}

func sinkWrite(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Write" && isWriterValue(pass, fam, sel.X)
}

func sinkEncode(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Encode" {
		return false
	}
	newEnc, ok := sel.X.(*ast.CallExpr)
	if !ok || len(newEnc.Args) != 1 {
		return false
	}
	id, ok := newEnc.Fun.(*ast.SelectorExpr)
	return ok && id.Sel.Name == "NewEncoder" && isWriterValue(pass, fam, newEnc.Args[0])
}

func sinkHeader(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "WriteHeader" || !isWriterValue(pass, fam, sel.X) || len(call.Args) != 1 {
		return false
	}
	return status2xx(pass, call.Args[0]) != statusNo
}

func sinkPrint(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	switch sel.Sel.Name {
	case "Fprint", "Fprintf", "Fprintln", "WriteString":
		return isWriterValue(pass, fam, call.Args[0])
	}
	return false
}

func sinkRespond(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && strings.HasPrefix(sel.Sel.Name, "Respond") && len(call.Args) > 0 && isWriterValue(pass, fam, call.Args[0])
}

const (
	statusYes = iota
	statusNo
	statusVar
)

func status2xx(pass *analysis.Pass, e ast.Expr) int {
	if i, ok := astx.IntConst(pass, e); ok {
		return litStatusInt(i)
	}
	return statusVar
}

func litStatusInt(n int64) int {
	if n >= 200 && n <= 299 && n != 204 && n != 205 {
		return statusYes
	}
	return statusNo
}

func isWriterValue(pass *analysis.Pass, fam *family, e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	obj := pass.TypesInfo.Uses[id]
	if obj == nil {
		return false
	}
	if fam.writers[obj] {
		return true
	}
	if bid, ok := fam.bindings[obj].(*ast.Ident); ok {
		return fam.writers[pass.TypesInfo.Uses[bid]]
	}
	return false
}

func (a *analyzer) ccOK(fam *family) bool {
	if fam.passthrough {
		return true
	}
	for _, other := range a.families {
		if other.ccCallees[fam] {
			return true
		}
	}
	return false
}

func (a *analyzer) collectWiring(call *ast.CallExpr, fam *family) {
	calleeFamily, calleeParams := a.wiringCalleeParams(call, fam)
	if len(calleeParams) == 0 || len(call.Args) == 0 {
		return
	}
	for i, arg := range call.Args {
		if i >= len(calleeParams) {
			break
		}
		a.wireArg(arg, fam, calleeFamily, calleeParams[i])
	}
}

func (a *analyzer) wiringCalleeParams(call *ast.CallExpr, fam *family) (*family, []types.Object) {
	if target := a.resolveFamily(call.Fun); target != nil {
		return target, funcTypeParams(a.pass, target.decl.Type)
	}
	if id, ok := call.Fun.(*ast.Ident); ok {
		if lit := boundLiteral(a.pass, fam, id); lit != nil {
			return nil, funcTypeParams(a.pass, lit.Type)
		}
	}
	return nil, nil
}

func (a *analyzer) wireArg(arg ast.Expr, fam, calleeFamily *family, param types.Object) {
	switch arg.(type) {
	case *ast.SelectorExpr, *ast.Ident:
		if hf := a.handlerFamilyOf(arg); hf != nil {
			a.bindWired(calleeFamily, param, hf)
		} else if obj := funcTypedParam(a.pass, arg); obj != nil {
			a.forwards = append(a.forwards, forwardPair{from: obj, to: param})
		}
	case *ast.CallExpr:
		if hf := a.handlerFamilyOf(arg); hf != nil {
			a.bindWired(calleeFamily, param, hf)
		}
	}
}

func (a *analyzer) bindWired(calleeFamily *family, param types.Object, hf *family) {
	if calleeFamily != nil {
		calleeFamily.callees[hf] = true
	}
	a.addWired(param, hf)
}

func (a *analyzer) handlerFamilyOf(e ast.Expr) *family {
	t := a.pass.TypesInfo.TypeOf(e)
	if t == nil {
		return nil
	}
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || !httpshape.IsHandlerSig(sig) {
		return nil
	}
	expr := ast.Unparen(e)
	if call, ok := expr.(*ast.CallExpr); ok {
		return a.resolveAnyFamily(call.Fun)
	}
	return a.resolveAnyFamily(expr)
}

func quietBit(quiet uint64, idx int) bool { return idx >= 0 && idx < 64 && quiet&(1<<idx) != 0 }

func quietArgs(pass *analysis.Pass, fam *family, call *ast.CallExpr, quiet uint64) uint64 {
	var out uint64
	params := astx.ParamIndexes(pass, fam.decl.Type)
	for i, arg := range call.Args {
		if i >= 64 {
			break
		}
		if status2xx(pass, arg) == statusNo {
			out |= 1 << i
			continue
		}
		if id, ok := ast.Unparen(arg).(*ast.Ident); ok {
			obj := pass.TypesInfo.Uses[id]
			if j, ok := params[obj]; ok && quietBit(quiet, j) && staysNon2xx(pass, fam, obj) {
				out |= 1 << i
			}
		}
	}
	return out
}

func staysNon2xx(pass *analysis.Pass, fam *family, obj types.Object) bool {
	for _, body := range fam.bodies {
		if !bodyKeepsNon2xx(pass, body, obj) {
			return false
		}
	}
	return true
}

func bodyKeepsNon2xx(pass *analysis.Pass, body *ast.BlockStmt, obj types.Object) bool {
	ok := true
	ast.Inspect(body, func(n ast.Node) bool {
		if !ok {
			return false
		}
		switch st := n.(type) {
		case *ast.AssignStmt:
			if !assignKeepsNon2xx(pass, st, obj) {
				ok = false
			}
		case *ast.IncDecStmt:
			if isObjIdent(pass, st.X, obj) {
				ok = false
			}
		case *ast.UnaryExpr:
			if st.Op == token.AND && isObjIdent(pass, st.X, obj) {
				ok = false
			}
		}
		return ok
	})
	return ok
}

func assignKeepsNon2xx(pass *analysis.Pass, st *ast.AssignStmt, obj types.Object) bool {
	for i, lhs := range st.Lhs {
		if !isObjIdent(pass, lhs, obj) {
			continue
		}
		if len(st.Lhs) != len(st.Rhs) || st.Tok != token.ASSIGN || status2xx(pass, st.Rhs[i]) != statusNo {
			return false
		}
	}
	return true
}

func isObjIdent(pass *analysis.Pass, e ast.Expr, obj types.Object) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && pass.TypesInfo.ObjectOf(id) == obj
}

func passesWriter(pass *analysis.Pass, call *ast.CallExpr) bool {
	return slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
		return httpshape.IsResponseWriter(pass.TypesInfo.TypeOf(arg))
	})
}

func funcTypedParam(pass *analysis.Pass, e ast.Expr) types.Object {
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil
	}
	obj := pass.TypesInfo.Uses[id]
	if obj == nil {
		return nil
	}
	if _, ok := obj.Type().Underlying().(*types.Signature); !ok {
		return nil
	}
	return obj
}

func boundLiteral(pass *analysis.Pass, fam *family, id *ast.Ident) *ast.FuncLit {
	obj := pass.TypesInfo.Uses[id]
	if obj == nil {
		return nil
	}
	for _, body := range fam.bodies {
		if lit := findBoundLit(pass, body, obj); lit != nil {
			return lit
		}
	}
	return nil
}

func findBoundLit(pass *analysis.Pass, body *ast.BlockStmt, obj types.Object) *ast.FuncLit {
	var found *ast.FuncLit
	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if found != nil || !ok || len(assign.Lhs) != len(assign.Rhs) {
			return found == nil
		}
		for i, lhs := range assign.Lhs {
			if lid, ok := lhs.(*ast.Ident); ok && pass.TypesInfo.Defs[lid] == obj {
				if lit, ok := assign.Rhs[i].(*ast.FuncLit); ok {
					found = lit
					return false
				}
			}
		}
		return true
	})
	return found
}

func familyOwningParam(families []*family, param types.Object) *family {
	for _, fam := range families {
		if fam.decl.Pos() <= param.Pos() && param.Pos() < fam.decl.End() {
			return fam
		}
	}
	return nil
}

func allParamObjects(pass *analysis.Pass, fam *family) map[types.Object]bool {
	out := astx.ParamObjects(pass, fam.decl.Type)
	for _, body := range fam.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok {
				for obj := range astx.ParamObjects(pass, lit.Type) {
					out[obj] = true
				}
			}
			return true
		})
	}
	return out
}

func funcTypeParams(pass *analysis.Pass, ft *ast.FuncType) []types.Object {
	if ft == nil || ft.Params == nil {
		return nil
	}
	var out []types.Object
	for _, field := range ft.Params.List {
		for _, id := range field.Names {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				out = append(out, obj)
			}
		}
	}
	return out
}
