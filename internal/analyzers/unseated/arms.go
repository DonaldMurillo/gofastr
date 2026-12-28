package unseated

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
)

// RecheckAnalyzer is the principal re-check arm (see the package doc).
var RecheckAnalyzer = &analysis.Analyzer{
	Name: "unrechecked",
	Doc:  "reports a long-lived stream for a resolved principal whose loop lacks a principal re-check on delivery or while idle, or whose connect-time authorization or tenant decision is never re-run on delivery",
	Run:  runRecheck,
}

// WriteDeadlineAnalyzer is the blocked-write arm (see the package doc).
var WriteDeadlineAnalyzer = &analysis.Analyzer{
	Name: "nowritedeadline",
	Doc:  "reports a client write inside a long-lived stream's park loop with no write deadline on its path, or a ResponseController deadline armed in the stream and never cleared",
	Run:  runWriteDeadline,
}

const (
	recheckMsg       = "long-lived stream for a resolved principal delivers from this loop with no principal re-check on its path: a session revoked, a token expired, or a user deleted after connect keeps receiving (and, on a socket, keeps acting) until the client disconnects — call handler.RecheckPrincipal before each delivery and on an idle ticker and close on refusal (the framework/crud event stream and core/mcp GET spelling), or re-run the connect-time resolver inside the loop"
	idleRecheckMsg   = "long-lived stream re-checks its principal only when this select delivers an event: while the stream is idle nothing re-checks, so a session revoked after connect holds its seat and goroutine (and a half-open connection is never found) until the next event happens to arrive — add a time-driven case (a keep-alive ticker) that calls handler.RecheckPrincipal and closes on refusal, beside the per-delivery check (core/mcp's GET stream, framework/crud's EventStream)"
	decisionMsg      = "connect-time decision %s is never re-run on this stream's delivery path: handler.RecheckPrincipal re-validates the identity, not this decision, so a principal whose access changes after connect (topic access removed, tenant left) keeps receiving — re-run it against the refreshed context before delivery and close or drop on refusal"
	deadlineMsg      = "client write in a long-lived stream's park loop with no write deadline on its path: an evicted, revoked, or shutting-down stream blocked on a client that stopped reading never leaves (WriteTimeout 0 is the SSE-heavy app posture) — arm http.ResponseController.SetWriteDeadline (or conn.SetWriteDeadline) per write, or cut with a past deadline from whatever closes the stream (core/mcp's GET stream, core/a2a's sseStream.write, core/stream's SSEBroker cut)"
	staleDeadlineMsg = "write deadline armed on an http.ResponseController in a long-lived stream and never cleared: on HTTP/2 the deadline is a stream timer that resets the stream when it fires, write pending or not, so the stream dies in its first idle gap longer than the deadline — clear it once the write is flushed with rc.SetWriteDeadline(time.Time{}) (core/stream's SSEWriter, core/a2a's sseStream, core/mcp's GET stream)"
)

var (
	resolverName      = regexp.MustCompile(`(?i)(currentuser|getuser$|getuser[^a]|sessionfrom|tokenscopes|requireowner|requireauth|verifytoken|readsession|getsession|loadsession|resolvesession|currentsession|allowsession|claimsfrom)`)
	tenantAccessor    = regexp.MustCompile(`^(Get)?Tenant(ID)?$`)
	identityFuncField = map[string]bool{
		"owner": true, "principal": true, "user": true, "caller": true,
		"identify": true, "identity": true, "authenticate": true,
		"subject": true, "authorize": true,
	}
)

type parkLoop struct {
	node  ast.Node
	body  *ast.BlockStmt
	reads bool
	fam   *family
}

type arms struct {
	*graph
	closures map[*family]map[types.Object]*ast.FuncLit
	sseOpen  map[*family]bool
	has      map[string]map[*family]bool
}

func newArms(pass *analysis.Pass) *arms {
	a := &arms{
		graph:    buildGraph(pass),
		closures: map[*family]map[types.Object]*ast.FuncLit{},
		sseOpen:  map[*family]bool{},
		has:      map[string]map[*family]bool{},
	}
	for _, fam := range a.families {
		a.closures[fam] = collectClosures(pass, fam)
		if a.famHas(fam, "newSSEWriter", a.isNewSSEWriter) {
			a.sseOpen[fam] = true
		}
	}
	return a
}

func (a *arms) isNewSSEWriter(call *ast.CallExpr) bool {
	return a.isStreamFunc(call, "NewSSEWriter")
}

func (a *arms) opens(f *family) bool { return len(f.opens) > 0 || a.sseOpen[f] }

func (a *arms) famHas(f *family, key string, pred func(*ast.CallExpr) bool) bool {
	m := a.has[key]
	if m == nil {
		m = map[*family]bool{}
		a.has[key] = m
	}
	if v, ok := m[f]; ok {
		return v
	}
	found := false
	for _, body := range f.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			if !found {
				if call, ok := n.(*ast.CallExpr); ok && pred(call) {
					found = true
				}
			}
			return !found
		})
	}
	m[f] = found
	return found
}

func (a *arms) floodHas(f *family, key string, pred func(*ast.CallExpr) bool) bool {
	for r := range a.floodOf(f) {
		if a.famHas(r, key, pred) {
			return true
		}
	}
	return false
}

func (a *arms) reaches(root ast.Node, fam *family, key string, pred func(*ast.CallExpr) bool) bool {
	return a.reachesWalk(root, fam, key, pred, map[*ast.FuncLit]bool{})
}

func (a *arms) reachesWalk(root ast.Node, fam *family, key string, pred func(*ast.CallExpr) bool, seen map[*ast.FuncLit]bool) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if a.callReaches(call, fam, key, pred, seen) {
			found = true
			return false
		}
		return true
	})
	return found
}

func (a *arms) callReaches(call *ast.CallExpr, fam *family, key string, pred func(*ast.CallExpr) bool, seen map[*ast.FuncLit]bool) bool {
	if pred(call) {
		return true
	}
	if t := a.resolve(call); t != nil && a.floodHas(t, key, pred) {
		return true
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return false
	}
	lit := a.closures[fam][a.pass.TypesInfo.Uses[id]]
	if lit == nil || seen[lit] {
		return false
	}
	seen[lit] = true
	return a.reachesWalk(lit.Body, fam, key, pred, seen)
}

func (a *arms) inLoop(fam *family, pos token.Pos) bool {
	for _, l := range fam.loops {
		if pos >= l.node.Pos() && pos < l.node.End() {
			return true
		}
	}
	return false
}

func runRecheck(pass *analysis.Pass) (any, error) {
	a := newArms(pass)
	reportedLoop := map[ast.Node]bool{}
	reportedCall := map[ast.Node]bool{}
	for _, entry := range a.families {
		a.checkRecheckEntry(entry, reportedLoop, reportedCall)
	}
	return nil, nil
}

func (a *arms) checkRecheckEntry(entry *family, reportedLoop, reportedCall map[ast.Node]bool) {
	reach := a.floodOf(entry)
	opened, resolved, rechecked, delivery, all := a.collectStreamFacts(reach)
	if !opened || !resolved || len(delivery) == 0 {
		return
	}
	if !rechecked && !a.anyLoopResolves(all) {
		reportLoops(a.pass, delivery, reportedLoop, recheckMsg)
		return
	}
	if !a.anyTickRecheck(all) {
		a.reportIdleLoops(delivery, reportedLoop)
	}
	a.reportUnrerunDecisions(reach, all, reportedCall)
}

func (a *arms) collectStreamFacts(reach map[*family]bool) (opened, resolved, rechecked bool, delivery, all []*parkLoop) {
	for r := range reach {
		opened = opened || a.opens(r)
		resolved = resolved || a.famHas(r, "resolver", a.resolverCall)
		rechecked = rechecked || a.famHas(r, "recheck", a.recheckCall)
		for _, l := range r.loops {
			all = append(all, l)
			if l.reads || a.reaches(l.body, r, "anywrite", a.anyClientWrite) {
				delivery = append(delivery, l)
			}
		}
	}
	return
}

func (a *arms) anyLoopResolves(loops []*parkLoop) bool {
	for _, l := range loops {
		if a.reaches(l.body, l.fam, "resolver", a.resolverCall) {
			return true
		}
	}
	return false
}

func reportLoops(pass *analysis.Pass, loops []*parkLoop, reported map[ast.Node]bool, msg string) {
	for _, l := range loops {
		if !reported[l.node] {
			reported[l.node] = true
			pass.Reportf(l.node.Pos(), "%s", msg)
		}
	}
}

func (a *arms) reportIdleLoops(delivery []*parkLoop, reported map[ast.Node]bool) {
	for _, l := range delivery {
		if loopSelect(l) != nil && !reported[l.node] && a.reaches(l.body, l.fam, "recheckany", a.recheckAny) {
			reported[l.node] = true
			a.pass.Reportf(l.node.Pos(), "%s", idleRecheckMsg)
		}
	}
}

func (a *arms) reportUnrerunDecisions(reach map[*family]bool, all []*parkLoop, reportedCall map[ast.Node]bool) {
	for r := range reach {
		for _, body := range r.bodies {
			a.reportBodyDecisions(r, body, all, reportedCall)
		}
	}
}

func (a *arms) reportBodyDecisions(r *family, body *ast.BlockStmt, all []*parkLoop, reportedCall map[ast.Node]bool) {
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || reportedCall[call] || a.inLoop(r, call.Pos()) {
			return true
		}
		name, ok := a.decisionName(call)
		if !ok || a.loopsRerun(all, name) {
			return true
		}
		reportedCall[call] = true
		a.pass.Reportf(call.Pos(), decisionMsg, name)
		return true
	})
}

func (a *arms) loopsRerun(all []*parkLoop, name string) bool {
	same := func(c *ast.CallExpr) bool { return astx.CalleeName(c.Fun) == name }
	for _, l := range all {
		if a.reaches(l.body, l.fam, "name:"+name, same) {
			return true
		}
	}
	return false
}

func (a *arms) recheckAny(call *ast.CallExpr) bool {
	return a.recheckCall(call) || a.resolverCall(call)
}

func (a *arms) anyTickRecheck(loops []*parkLoop) bool {
	for _, l := range loops {
		if a.tickRecheck(l) {
			return true
		}
	}
	return false
}

func (a *arms) tickRecheck(l *parkLoop) bool {
	if rs, ok := l.node.(*ast.RangeStmt); ok {
		return timeChan(a.pass, rs.X) && a.reaches(l.body, l.fam, "recheckany", a.recheckAny)
	}
	sel := loopSelect(l)
	if sel == nil {
		return false
	}
	ticks, direct := a.selectTickRecheck(sel, l.fam)
	if direct {
		return true
	}
	if !ticks {
		return false
	}
	return a.siblingRecheck(sel, l)
}

func (a *arms) selectTickRecheck(sel *ast.SelectStmt, fam *family) (ticks, rechecks bool) {
	for _, cl := range sel.Body.List {
		cc, ok := cl.(*ast.CommClause)
		if !ok || !timeCase(a.pass, cc) {
			continue
		}
		ticks = true
		for _, st := range cc.Body {
			if a.reaches(st, fam, "recheckany", a.recheckAny) {
				return true, true
			}
		}
	}
	return ticks, false
}

func (a *arms) siblingRecheck(sel *ast.SelectStmt, l *parkLoop) bool {
	parents := dominance.Parents(l.body)
	for child, parent := ast.Node(sel), parents[sel]; parent != nil; child, parent = parent, parents[parent] {
		for _, st := range stmtListOf(parent) {
			if st != child && a.reaches(st, l.fam, "recheckany", a.recheckAny) {
				return true
			}
		}
	}
	return false
}

func stmtListOf(n ast.Node) []ast.Stmt {
	switch scope := n.(type) {
	case *ast.BlockStmt:
		return scope.List
	case *ast.CaseClause:
		return scope.Body
	case *ast.CommClause:
		return scope.Body
	}
	return nil
}

func loopSelect(l *parkLoop) *ast.SelectStmt {
	var found *ast.SelectStmt
	ast.Inspect(l.body, func(n ast.Node) bool {
		if found != nil {
			return false
		}
		switch e := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SelectStmt:
			found = e
			return false
		}
		return true
	})
	return found
}

func timeCase(pass *analysis.Pass, cc *ast.CommClause) bool {
	var x ast.Expr
	switch c := cc.Comm.(type) {
	case *ast.ExprStmt:
		x = c.X
	case *ast.AssignStmt:
		if len(c.Rhs) == 1 {
			x = c.Rhs[0]
		}
	}
	recv, ok := x.(*ast.UnaryExpr)
	return ok && recv.Op == token.ARROW && timeChan(pass, recv.X)
}

func timeChan(pass *analysis.Pass, e ast.Expr) bool {
	ch, ok := underlyingChan(pass.TypesInfo.TypeOf(e))
	return ok && astx.IsNamed(ch.Elem(), "time", "Time")
}

func (a *arms) recheckCall(call *ast.CallExpr) bool {
	fn, ok := astx.CalleeFunc(a.pass, call.Fun)
	return ok && fn.Name() == "RecheckPrincipal" && fn.Pkg() != nil &&
		strings.HasSuffix(fn.Pkg().Path(), "core/handler")
}

func (a *arms) resolverCall(call *ast.CallExpr) bool {
	name := astx.CalleeName(call.Fun)
	if name == "" || name == "RecheckPrincipal" {
		return false
	}
	if resolverName.MatchString(name) || strings.Contains(strings.ToLower(name), "authorize") ||
		astx.PkgFuncName(a.pass, call.Fun) == "auth.Verify" {
		return true
	}
	return a.isIdentityFieldCall(call, name)
}

func (a *arms) isIdentityFieldCall(call *ast.CallExpr, name string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !identityFuncField[strings.ToLower(name)] || astx.FieldOf(a.pass, sel) == nil {
		return false
	}
	for _, arg := range call.Args {
		if t := a.pass.TypesInfo.TypeOf(arg); t != nil && astx.IsNamed(astx.Deref(t), "net/http", "Request") {
			return true
		}
	}
	return false
}

func (a *arms) decisionName(call *ast.CallExpr) (string, bool) {
	name := astx.CalleeName(call.Fun)
	if name == "" {
		return "", false
	}
	if strings.Contains(strings.ToLower(name), "authorize") {
		return name, true
	}
	if tenantAccessor.MatchString(name) && a.hasContextArg(call) {
		return name, true
	}
	return "", false
}

func (a *arms) hasContextArg(call *ast.CallExpr) bool {
	for _, arg := range call.Args {
		if t := a.pass.TypesInfo.TypeOf(arg); t != nil && astx.IsNamed(t, "context", "Context") {
			return true
		}
	}
	return false
}

func runWriteDeadline(pass *analysis.Pass) (any, error) {
	a := newArms(pass)
	reported := map[ast.Node]bool{}
	for _, entry := range a.families {
		a.checkDeadlineEntry(entry, reported)
	}
	return nil, nil
}

func (a *arms) checkDeadlineEntry(entry *family, reported map[ast.Node]bool) {
	reach := a.floodOf(entry)
	opened, parks := false, false
	for r := range reach {
		opened = opened || a.opens(r)
		parks = parks || len(r.loops) > 0
	}
	if !opened {
		return
	}
	if parks {
		a.reportStaleDeadlines(reach, reported)
	}
	a.reportUnboundedLoopWrites(reach, reported)
}

func (a *arms) reportStaleDeadlines(reach map[*family]bool, reported map[ast.Node]bool) {
	for r := range reach {
		for _, site := range a.armedDeadlines(r) {
			if !reported[site.call] && !a.clearedAfter(r, site.call, site.body, reach, map[*family]bool{}) {
				reported[site.call] = true
				a.pass.Reportf(site.call.Pos(), "%s", staleDeadlineMsg)
			}
		}
	}
}

func (a *arms) reportUnboundedLoopWrites(reach map[*family]bool, reported map[ast.Node]bool) {
	for r := range reach {
		if len(r.loops) == 0 || a.floodHas(r, "deadline", deadlineCall) {
			continue
		}
		for _, l := range r.loops {
			if reported[l.node] {
				continue
			}
			if site := a.firstWrite(l); site != nil {
				reported[l.node] = true
				a.pass.Reportf(site.Pos(), "%s", deadlineMsg)
			}
		}
	}
}

func (a *arms) firstWrite(l *parkLoop) *ast.CallExpr {
	var site *ast.CallExpr
	ast.Inspect(l.body, func(n ast.Node) bool {
		if site != nil {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && a.reaches(call, l.fam, "rawwrite", a.unboundedWrite) {
			site = call
			return false
		}
		return true
	})
	return site
}

func deadlineCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "SetWriteDeadline" || sel.Sel.Name == "SetDeadline")
}

func (a *arms) controllerDeadline(call *ast.CallExpr) (ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "SetWriteDeadline" || len(call.Args) != 1 {
		return nil, false
	}
	if !astx.IsNamed(astx.Deref(a.pass.TypesInfo.TypeOf(sel.X)), "net/http", "ResponseController") {
		return nil, false
	}
	return call.Args[0], true
}

func (a *arms) clearedDeadline(call *ast.CallExpr) bool {
	arg, ok := a.controllerDeadline(call)
	if !ok {
		return false
	}
	lit, ok := ast.Unparen(arg).(*ast.CompositeLit)
	return ok && len(lit.Elts) == 0 && astx.IsNamed(a.pass.TypesInfo.TypeOf(lit), "time", "Time")
}

type armedSite struct {
	call *ast.CallExpr
	body ast.Node
}

func (a *arms) clearedAfter(f *family, site, body ast.Node, reach, seen map[*family]bool) bool {
	if a.clearFollows(f, site, body) {
		return true
	}
	if seen[f] {
		return false
	}
	seen[f] = true
	defer delete(seen, f)
	callers := 0
	for g := range reach {
		n, ok := a.callersClear(g, f, reach, seen)
		if !ok {
			return false
		}
		callers += n
	}
	return callers > 0
}

func (a *arms) callersClear(g, target *family, reach, seen map[*family]bool) (int, bool) {
	count, ok := 0, true
	for _, gb := range g.bodies {
		ast.Inspect(gb, func(n ast.Node) bool {
			call, isCall := n.(*ast.CallExpr)
			if !isCall || !ok || a.resolve(call) != target {
				return ok
			}
			count++
			if !a.clearedAfter(g, call, gb, reach, seen) {
				ok = false
			}
			return true
		})
		if !ok {
			return 0, false
		}
	}
	return count, true
}

func (a *arms) clearFollows(f *family, site, body ast.Node) bool {
	scope := a.clearScope(f, site, body)
	found := false
	var path []ast.Node
	ast.Inspect(scope, func(n ast.Node) bool {
		if n == nil {
			path = path[:len(path)-1]
			return false
		}
		if found {
			return false
		}
		if a.nodeClears(n, f, site, body, path) {
			found = true
			return false
		}
		if _, isDefer := n.(*ast.DeferStmt); isDefer {
			return false
		}
		path = append(path, n)
		return true
	})
	return found
}

func (a *arms) clearScope(f *family, site, body ast.Node) ast.Node {
	for _, l := range f.loops {
		if site.Pos() >= l.body.Pos() && site.End() <= l.body.End() {
			return a.innermostPark(l.body, site)
		}
	}
	return body
}

func (a *arms) nodeClears(n ast.Node, f *family, site, body ast.Node, path []ast.Node) bool {
	switch x := n.(type) {
	case *ast.DeferStmt:
		return !a.onExitBranch(path, site) && !a.waitsAfter(body, site) &&
			a.reaches(x.Call, f, "cleardeadline", a.clearedDeadline)
	case *ast.CallExpr:
		return x.Pos() > site.End() && !a.onExitBranch(path, site) &&
			a.reaches(x, f, "cleardeadline", a.clearedDeadline)
	}
	return false
}

func (a *arms) waitsAfter(body, site ast.Node) bool {
	waits := false
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil || waits {
			return false
		}
		if _, lit := n.(*ast.FuncLit); lit || n.End() <= site.Pos() {
			return false
		}
		if n.Pos() > site.End() {
			waits = bodyBlocks(a.pass, n)
			return false
		}
		waits = a.enclosingLoopBlocks(n)
		return !waits
	})
	return waits
}

func (a *arms) enclosingLoopBlocks(n ast.Node) bool {
	switch l := n.(type) {
	case *ast.ForStmt:
		return bodyBlocks(a.pass, l.Body)
	case *ast.RangeStmt:
		_, overChan := underlyingChan(a.pass.TypesInfo.TypeOf(l.X))
		return overChan || bodyBlocks(a.pass, l.Body)
	}
	return false
}

func (a *arms) onExitBranch(path []ast.Node, site ast.Node) bool {
	for i := len(path) - 1; i > 0; i-- {
		n := path[i]
		if n.Pos() <= site.Pos() && site.End() <= n.End() {
			continue
		}
		if a.leaves(stmtListOf(n), path[1:i]) {
			return true
		}
	}
	return false
}

func (a *arms) leaves(list []ast.Stmt, inner []ast.Node) bool {
	if len(list) == 0 {
		return false
	}
	switch s := list[len(list)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		if s.Tok == token.BREAK || s.Tok == token.CONTINUE {
			return !branchTargetIn(s, inner)
		}
		return s.Tok == token.GOTO
	case *ast.ExprStmt:
		call, ok := s.X.(*ast.CallExpr)
		return ok && astx.IsBuiltin(a.pass, call.Fun, "panic")
	}
	return false
}

func branchTargetIn(s *ast.BranchStmt, inner []ast.Node) bool {
	for i := len(inner) - 1; i >= 0; i-- {
		if s.Label != nil {
			if l, ok := inner[i].(*ast.LabeledStmt); ok && l.Label.Name == s.Label.Name {
				return true
			}
			continue
		}
		if unlabeledBranchMatches(s.Tok, inner[i]) {
			return true
		}
	}
	return false
}

func unlabeledBranchMatches(tok token.Token, n ast.Node) bool {
	switch n.(type) {
	case *ast.ForStmt, *ast.RangeStmt:
		return true
	case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		return tok == token.BREAK
	}
	return false
}

func (a *arms) innermostPark(outer *ast.BlockStmt, site ast.Node) ast.Node {
	in := ast.Node(outer)
	ast.Inspect(outer, func(n ast.Node) bool {
		if n == nil || n.Pos() > site.Pos() || n.End() < site.End() {
			return false
		}
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		if b := a.blockingLoopBody(n); b != nil && site.Pos() >= b.Pos() && site.End() <= b.End() {
			in = b
		}
		return true
	})
	return in
}

func (a *arms) blockingLoopBody(n ast.Node) *ast.BlockStmt {
	switch st := n.(type) {
	case *ast.RangeStmt:
		if _, ok := underlyingChan(a.pass.TypesInfo.TypeOf(st.X)); ok || bodyBlocks(a.pass, st.Body) {
			return st.Body
		}
	case *ast.ForStmt:
		if bodyBlocks(a.pass, st.Body) {
			return st.Body
		}
	}
	return nil
}

func (a *arms) armedDeadlines(f *family) []armedSite {
	var sites []armedSite
	for _, body := range f.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && a.isArmedDeadline(call) {
				sites = append(sites, armedSite{call: call, body: body})
			}
			return true
		})
	}
	return sites
}

func (a *arms) isArmedDeadline(call *ast.CallExpr) bool {
	if a.clearedDeadline(call) {
		return false
	}
	arg, ok := a.controllerDeadline(call)
	if !ok {
		return false
	}
	now, ok := ast.Unparen(arg).(*ast.CallExpr)
	return !ok || astx.PkgFuncName(a.pass, now.Fun) != "time.Now"
}

var (
	rawWriteMethod  = map[string]bool{"Write": true, "WriteString": true, "WriteByte": true, "WriteRune": true, "Flush": true, "ReadFrom": true}
	sseWriterMethod = map[string]bool{"WriteEvent": true, "WriteData": true, "WriteComment": true, "WriteError": true, "Flush": true, "SetRetry": true}
	wsWriteMethod   = map[string]bool{"Write": true, "WriteString": true, "WriteJSON": true}
)

func (a *arms) unboundedWrite(call *ast.CallExpr) bool {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && a.unboundedSelectorWrite(sel) {
		return true
	}
	switch astx.PkgFuncName(a.pass, call.Fun) {
	case "fmt.Fprint", "fmt.Fprintf", "fmt.Fprintln", "io.WriteString", "io.Copy", "io.CopyN", "io.CopyBuffer":
		return len(call.Args) > 0 && clientWriter(a.pass.TypesInfo.TypeOf(call.Args[0]))
	}
	return false
}

func (a *arms) unboundedSelectorWrite(sel *ast.SelectorExpr) bool {
	t := a.pass.TypesInfo.TypeOf(sel.X)
	if rawWriteMethod[sel.Sel.Name] && clientWriter(t) {
		return true
	}
	if sel.Sel.Name != "Encode" {
		return false
	}
	inner, ok := ast.Unparen(sel.X).(*ast.CallExpr)
	return ok && astx.PkgFuncName(a.pass, inner.Fun) == "json.NewEncoder" && len(inner.Args) == 1 &&
		clientWriter(a.pass.TypesInfo.TypeOf(inner.Args[0]))
}

func (a *arms) anyClientWrite(call *ast.CallExpr) bool {
	if a.unboundedWrite(call) {
		return true
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	t := a.pass.TypesInfo.TypeOf(sel.X)
	return wsWriteMethod[sel.Sel.Name] && streamType(t, "WebSocketConn") ||
		sseWriterMethod[sel.Sel.Name] && streamType(t, "SSEWriter")
}

func clientWriter(t types.Type) bool {
	if t == nil {
		return false
	}
	if httpshape.IsResponseWriter(t) || astx.IsNamed(t, "net/http", "Flusher") {
		return true
	}
	d := astx.Deref(t)
	if astx.IsNamed(d, "net/http", "ResponseController") || astx.IsNamed(d, "bufio", "Writer") || astx.IsNamed(d, "bufio", "ReadWriter") {
		return true
	}
	if streamType(t, "WebSocketConn") {
		return false
	}
	obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "SetWriteDeadline")
	_, isFunc := obj.(*types.Func)
	return isFunc
}

func streamType(t types.Type, name string) bool {
	named := streamNamed(t)
	return named != nil && named.Obj().Name() == name
}

func (a *arms) isStreamFunc(call *ast.CallExpr, name string) bool {
	fn, ok := astx.CalleeFunc(a.pass, call.Fun)
	return ok && fn.Name() == name && fn.Pkg() != nil && strings.HasSuffix(fn.Pkg().Path(), "core/stream") &&
		fn.Type().(*types.Signature).Recv() == nil
}

func collectLoops(pass *analysis.Pass, fam *family) []*parkLoop {
	chanParams := chanParamsOf(pass, fam.decl)
	var out []*parkLoop
	for _, body := range fam.bodies {
		out = append(out, collectBodyLoops(pass, fam, body, chanParams)...)
	}
	return out
}

func collectBodyLoops(pass *analysis.Pass, fam *family, body *ast.BlockStmt, chanParams map[types.Object]bool) []*parkLoop {
	var out []*parkLoop
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.RangeStmt:
			if isParkRange(pass, st, chanParams) {
				out = append(out, &parkLoop{node: st, body: st.Body, fam: fam})
				return false
			}
		case *ast.ForStmt:
			if forLoopParks(st) {
				out = append(out, &parkLoop{node: st, body: st.Body, fam: fam, reads: loopReads(st.Body)})
				return false
			}
		}
		return true
	})
	return out
}

func isParkRange(pass *analysis.Pass, st *ast.RangeStmt, chanParams map[types.Object]bool) bool {
	if _, ok := underlyingChan(pass.TypesInfo.TypeOf(st.X)); !ok {
		return false
	}
	if id, ok := st.X.(*ast.Ident); ok {
		if obj := pass.TypesInfo.Uses[id]; obj != nil && chanParams[obj] {
			return false
		}
	}
	return true
}

func loopReads(body *ast.BlockStmt) bool {
	reads := false
	ast.Inspect(body, func(n ast.Node) bool {
		if reads {
			return false
		}
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && readLoopName.MatchString(sel.Sel.Name) {
				reads = true
			}
		}
		return !reads
	})
	return reads
}

func collectClosures(pass *analysis.Pass, fam *family) map[types.Object]*ast.FuncLit {
	out := map[types.Object]*ast.FuncLit{}
	for _, body := range fam.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			recordClosure(pass, n, out)
			return true
		})
	}
	return out
}

func recordClosure(pass *analysis.Pass, n ast.Node, out map[types.Object]*ast.FuncLit) {
	switch st := n.(type) {
	case *ast.AssignStmt:
		if len(st.Lhs) == len(st.Rhs) {
			for i, rhs := range st.Rhs {
				bindClosure(pass, st.Lhs[i], rhs, out)
			}
		}
	case *ast.ValueSpec:
		if len(st.Names) == len(st.Values) {
			for i, v := range st.Values {
				bindClosure(pass, st.Names[i], v, out)
			}
		}
	}
}

func bindClosure(pass *analysis.Pass, lhs, rhs ast.Expr, out map[types.Object]*ast.FuncLit) {
	lit, ok := rhs.(*ast.FuncLit)
	id, isIdent := lhs.(*ast.Ident)
	if !ok || !isIdent {
		return
	}
	if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
		out[obj] = lit
	}
}

func chanParamsOf(pass *analysis.Pass, decl *ast.FuncDecl) map[types.Object]bool {
	out := map[types.Object]bool{}
	for obj := range astx.ParamObjects(pass, decl.Type) {
		if _, ok := obj.Type().Underlying().(*types.Chan); ok {
			out[obj] = true
		}
	}
	return out
}
