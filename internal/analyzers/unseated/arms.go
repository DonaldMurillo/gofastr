package unseated

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"golang.org/x/tools/go/analysis"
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

const recheckMsg = "long-lived stream for a resolved principal delivers from this loop with no principal re-check on its path: a session revoked, a token expired, or a user deleted after connect keeps receiving (and, on a socket, keeps acting) until the client disconnects — call handler.RecheckPrincipal before each delivery and on an idle ticker and close on refusal (the framework/crud event stream and core/mcp GET spelling), or re-run the connect-time resolver inside the loop"

const idleRecheckMsg = "long-lived stream re-checks its principal only when this select delivers an event: while the stream is idle nothing re-checks, so a session revoked after connect holds its seat and goroutine (and a half-open connection is never found) until the next event happens to arrive — add a time-driven case (a keep-alive ticker) that calls handler.RecheckPrincipal and closes on refusal, beside the per-delivery check (core/mcp's GET stream, framework/crud's EventStream)"

const decisionMsg = "connect-time decision %s is never re-run on this stream's delivery path: handler.RecheckPrincipal re-validates the identity, not this decision, so a principal whose access changes after connect (topic access removed, tenant left) keeps receiving — re-run it against the refreshed context before delivery and close or drop on refusal"

const deadlineMsg = "client write in a long-lived stream's park loop with no write deadline on its path: an evicted, revoked, or shutting-down stream blocked on a client that stopped reading never leaves (WriteTimeout 0 is the SSE-heavy app posture) — arm http.ResponseController.SetWriteDeadline (or conn.SetWriteDeadline) per write, or cut with a past deadline from whatever closes the stream (core/mcp's GET stream, core/a2a's sseStream.write, core/stream's SSEBroker cut)"

const staleDeadlineMsg = "write deadline armed on an http.ResponseController in a long-lived stream and never cleared: on HTTP/2 the deadline is a stream timer that resets the stream when it fires, write pending or not, so the stream dies in its first idle gap longer than the deadline — clear it once the write is flushed with rc.SetWriteDeadline(time.Time{}) (core/stream's SSEWriter, core/a2a's sseStream, core/mcp's GET stream)"

var resolverName = regexp.MustCompile(`(?i)(currentuser|getuser$|getuser[^a]|sessionfrom|tokenscopes|requireowner|requireauth|verifytoken|readsession|getsession|loadsession|resolvesession|currentsession|allowsession|claimsfrom)`)

var identityFuncField = map[string]bool{
	"owner": true, "principal": true, "user": true, "caller": true,
	"identify": true, "identity": true, "authenticate": true,
	"subject": true, "authorize": true,
}

var tenantAccessor = regexp.MustCompile(`^(Get)?Tenant(ID)?$`)

type parkLoop struct {
	node  ast.Node
	body  *ast.BlockStmt
	reads bool
	fam   *family
}

type arms struct {
	*graph
	loops    map[*family][]*parkLoop
	closures map[*family]map[types.Object]*ast.FuncLit
	sseOpen  map[*family]bool
	has      map[string]map[*family]bool
}

func newArms(pass *analysis.Pass) *arms {
	a := &arms{
		graph:    buildGraph(pass),
		loops:    map[*family][]*parkLoop{},
		closures: map[*family]map[types.Object]*ast.FuncLit{},
		sseOpen:  map[*family]bool{},
		has:      map[string]map[*family]bool{},
	}
	for _, fam := range a.families {
		a.loops[fam] = collectLoops(pass, fam)
		a.closures[fam] = collectClosures(pass, fam)
		for _, body := range fam.bodies {
			ast.Inspect(body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && a.isStreamFunc(call, "NewSSEWriter") {
					a.sseOpen[fam] = true
				}
				return true
			})
		}
	}
	return a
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
			if found {
				return false
			}
			if call, ok := n.(*ast.CallExpr); ok && pred(call) {
				found = true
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
	seenLits := map[*ast.FuncLit]bool{}
	var walk func(n ast.Node) bool
	walk = func(n ast.Node) bool {
		found := false
		ast.Inspect(n, func(n ast.Node) bool {
			if found {
				return false
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if pred(call) {
				found = true
				return false
			}
			if t := a.resolve(call); t != nil && a.floodHas(t, key, pred) {
				found = true
				return false
			}
			if id, ok := call.Fun.(*ast.Ident); ok {
				if lit := a.closures[fam][a.pass.TypesInfo.Uses[id]]; lit != nil && !seenLits[lit] {
					seenLits[lit] = true
					if walk(lit.Body) {
						found = true
						return false
					}
				}
			}
			return true
		})
		return found
	}
	return walk(root)
}

func (a *arms) inLoop(fam *family, pos token.Pos) bool {
	for _, l := range a.loops[fam] {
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
		reach := a.floodOf(entry)
		opened, resolved, rechecked := false, false, false
		var delivery, all []*parkLoop
		for r := range reach {
			if a.opens(r) {
				opened = true
			}
			if a.famHas(r, "resolver", a.resolverCall) {
				resolved = true
			}
			if a.famHas(r, "recheck", a.recheckCall) {
				rechecked = true
			}
			for _, l := range a.loops[r] {
				all = append(all, l)
				if l.reads || a.reaches(l.body, r, "anywrite", a.anyClientWrite) {
					delivery = append(delivery, l)
				}
			}
		}
		if !opened || !resolved || len(delivery) == 0 {
			continue
		}
		for _, l := range all {
			if !rechecked && a.reaches(l.body, l.fam, "resolver", a.resolverCall) {
				rechecked = true
			}
		}
		if !rechecked {
			for _, l := range delivery {
				if !reportedLoop[l.node] {
					reportedLoop[l.node] = true
					pass.Reportf(l.node.Pos(), "%s", recheckMsg)
				}
			}
			continue
		}
		if !a.anyTickRecheck(all) {
			for _, l := range delivery {
				if sel := loopSelect(l); sel != nil && !reportedLoop[l.node] && a.reaches(l.body, l.fam, "recheckany", a.recheckAny) {
					reportedLoop[l.node] = true
					pass.Reportf(l.node.Pos(), "%s", idleRecheckMsg)
				}
			}
		}
		for r := range reach {
			for _, body := range r.bodies {
				ast.Inspect(body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok || reportedCall[call] || a.inLoop(r, call.Pos()) {
						return true
					}
					name, ok := a.decisionName(call)
					if !ok {
						return true
					}
					rerun := false
					same := func(c *ast.CallExpr) bool { return astx.CalleeName(c.Fun) == name }
					for _, l := range all {
						if a.reaches(l.body, l.fam, "name:"+name, same) {
							rerun = true
							break
						}
					}
					if !rerun {
						reportedCall[call] = true
						pass.Reportf(call.Pos(), decisionMsg, name)
					}
					return true
				})
			}
		}
	}
	return nil, nil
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
	ticks := false
	for _, cl := range sel.Body.List {
		cc, ok := cl.(*ast.CommClause)
		if !ok || !timeCase(a.pass, cc) {
			continue
		}
		ticks = true
		for _, st := range cc.Body {
			if a.reaches(st, l.fam, "recheckany", a.recheckAny) {
				return true
			}
		}
	}
	if !ticks {
		return false
	}
	parents := dominance.Parents(l.body)
	for child, parent := ast.Node(sel), parents[sel]; parent != nil; child, parent = parent, parents[parent] {
		var stmts []ast.Stmt
		switch scope := parent.(type) {
		case *ast.BlockStmt:
			stmts = scope.List
		case *ast.CaseClause:
			stmts = scope.Body
		case *ast.CommClause:
			stmts = scope.Body
		}
		for _, st := range stmts {
			if st != child && a.reaches(st, l.fam, "recheckany", a.recheckAny) {
				return true
			}
		}
	}
	return false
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
	ch, ok := underlyingChan(typeOf(pass, e))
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
	if resolverName.MatchString(name) || strings.Contains(strings.ToLower(name), "authorize") {
		return true
	}
	if astx.PkgFuncName(a.pass, call.Fun) == "auth.Verify" {
		return true
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !identityFuncField[strings.ToLower(name)] {
		return false
	}
	if v, isVar := a.pass.TypesInfo.Uses[sel.Sel].(*types.Var); !isVar || !v.IsField() {
		return false
	}
	for _, arg := range call.Args {
		if t := typeOf(a.pass, arg); t != nil && astx.IsNamed(astx.Deref(t), "net/http", "Request") {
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
	if tenantAccessor.MatchString(name) {
		for _, arg := range call.Args {
			if t := typeOf(a.pass, arg); t != nil && astx.IsNamed(t, "context", "Context") {
				return name, true
			}
		}
	}
	return "", false
}

func runWriteDeadline(pass *analysis.Pass) (any, error) {
	a := newArms(pass)
	reported := map[ast.Node]bool{}
	for _, entry := range a.families {
		reach := a.floodOf(entry)
		opened, parks := false, false
		for r := range reach {
			opened = opened || a.opens(r)
			parks = parks || len(a.loops[r]) > 0
		}
		if !opened {
			continue
		}
		if parks {
			for r := range reach {
				for _, site := range a.armedDeadlines(r) {
					if !reported[site.call] && !a.clearedAfter(r, site.call, site.body, reach, map[*family]bool{}) {
						reported[site.call] = true
						pass.Reportf(site.call.Pos(), "%s", staleDeadlineMsg)
					}
				}
			}
		}
		for r := range reach {
			loops := a.loops[r]
			if len(loops) == 0 || a.floodHas(r, "deadline", deadlineCall) {
				continue
			}
			for _, l := range loops {
				if reported[l.node] {
					continue
				}
				if site := a.firstWrite(l); site != nil {
					reported[l.node] = true
					pass.Reportf(site.Pos(), "%s", deadlineMsg)
				}
			}
		}
	}
	return nil, nil
}

func (a *arms) firstWrite(l *parkLoop) *ast.CallExpr {
	var site *ast.CallExpr
	ast.Inspect(l.body, func(n ast.Node) bool {
		if site != nil {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if a.reaches(call, l.fam, "rawwrite", a.unboundedWrite) {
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
	if !astx.IsNamed(astx.Deref(typeOf(a.pass, sel.X)), "net/http", "ResponseController") {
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
	return ok && len(lit.Elts) == 0 && astx.IsNamed(typeOf(a.pass, lit), "time", "Time")
}

type armedSite struct {
	call *ast.CallExpr
	body ast.Node
}

func (a *arms) clearedAfter(f *family, site ast.Node, body ast.Node, reach map[*family]bool, seen map[*family]bool) bool {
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
		for _, gb := range g.bodies {
			ok := true
			ast.Inspect(gb, func(n ast.Node) bool {
				call, isCall := n.(*ast.CallExpr)
				if !isCall || !ok || a.resolve(call) != f {
					return ok
				}
				callers++
				if !a.clearedAfter(g, call, gb, reach, seen) {
					ok = false
				}
				return true
			})
			if !ok {
				return false
			}
		}
	}
	return callers > 0
}

func (a *arms) clearFollows(f *family, site ast.Node, body ast.Node) bool {
	scope := body
	for _, l := range a.loops[f] {
		if site.Pos() >= l.body.Pos() && site.End() <= l.body.End() {
			scope = a.innermostPark(l.body, site)
			break
		}
	}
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
		if d, ok := n.(*ast.DeferStmt); ok {
			if !a.onExitBranch(path, site) && !a.waitsAfter(body, site) &&
				a.reaches(d.Call, f, "cleardeadline", a.clearedDeadline) {
				found = true
			}
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && call.Pos() > site.End() && !a.onExitBranch(path, site) &&
			a.reaches(call, f, "cleardeadline", a.clearedDeadline) {
			found = true
			return false
		}
		path = append(path, n)
		return true
	})
	return found
}

func (a *arms) waitsAfter(body ast.Node, site ast.Node) bool {
	waits := false
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil || waits {
			return false
		}
		if _, lit := n.(*ast.FuncLit); lit {
			return false
		}
		if n.End() <= site.Pos() {
			return false
		}
		if n.Pos() > site.End() {
			waits = bodyBlocks(a.pass, n)
			return false
		}
		switch l := n.(type) {
		case *ast.ForStmt:
			waits = bodyBlocks(a.pass, l.Body)
		case *ast.RangeStmt:
			_, overChan := underlyingChan(typeOf(a.pass, l.X))
			waits = overChan || bodyBlocks(a.pass, l.Body)
		}
		return !waits
	})
	return waits
}

func (a *arms) onExitBranch(path []ast.Node, site ast.Node) bool {
	for i := len(path) - 1; i > 0; i-- {
		n := path[i]
		if n.Pos() <= site.Pos() && site.End() <= n.End() {
			continue
		}
		var list []ast.Stmt
		switch n := n.(type) {
		case *ast.BlockStmt:
			list = n.List
		case *ast.CaseClause:
			list = n.Body
		case *ast.CommClause:
			list = n.Body
		}
		if a.leaves(list, path[1:i]) {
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
		switch s.Tok {
		case token.BREAK, token.CONTINUE:
			return !branchTargetIn(s, inner)
		}
		return s.Tok == token.GOTO
	case *ast.ExprStmt:
		if call, ok := s.X.(*ast.CallExpr); ok {
			if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
				_, builtin := a.pass.TypesInfo.Uses[id].(*types.Builtin)
				return builtin && id.Name == "panic"
			}
		}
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
		switch inner[i].(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return true
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			if s.Tok == token.BREAK {
				return true
			}
		}
	}
	return false
}

func (a *arms) innermostPark(outer *ast.BlockStmt, site ast.Node) ast.Node {
	in := ast.Node(outer)
	ast.Inspect(outer, func(n ast.Node) bool {
		if n == nil || n.Pos() > site.Pos() || n.End() < site.End() {
			return false
		}
		var b *ast.BlockStmt
		switch st := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.RangeStmt:
			if _, ok := underlyingChan(typeOf(a.pass, st.X)); ok || bodyBlocks(a.pass, st.Body) {
				b = st.Body
			}
		case *ast.ForStmt:
			if forLoopBlocks(a.pass, st) {
				b = st.Body
			}
		}
		if b != nil && site.Pos() >= b.Pos() && site.End() <= b.End() {
			in = b
		}
		return true
	})
	return in
}

func (a *arms) armedDeadlines(f *family) []armedSite {
	var sites []armedSite
	for _, body := range f.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || a.clearedDeadline(call) {
				return true
			}
			arg, ok := a.controllerDeadline(call)
			if !ok {
				return true
			}
			if now, ok := ast.Unparen(arg).(*ast.CallExpr); ok && astx.PkgFuncName(a.pass, now.Fun) == "time.Now" {
				return true
			}
			sites = append(sites, armedSite{call: call, body: body})
			return true
		})
	}
	return sites
}

var rawWriteMethod = map[string]bool{
	"Write": true, "WriteString": true, "WriteByte": true, "WriteRune": true,
	"Flush": true, "ReadFrom": true,
}

var sseWriterMethod = map[string]bool{
	"WriteEvent": true, "WriteData": true, "WriteComment": true,
	"WriteError": true, "Flush": true, "SetRetry": true,
}

var wsWriteMethod = map[string]bool{
	"Write": true, "WriteString": true, "WriteJSON": true,
}

func (a *arms) unboundedWrite(call *ast.CallExpr) bool {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		t := typeOf(a.pass, sel.X)
		name := sel.Sel.Name
		if rawWriteMethod[name] && clientWriter(t) {
			return true
		}
		if name == "Encode" {
			if inner, ok := ast.Unparen(sel.X).(*ast.CallExpr); ok && astx.PkgFuncName(a.pass, inner.Fun) == "json.NewEncoder" && len(inner.Args) == 1 {
				return clientWriter(typeOf(a.pass, inner.Args[0]))
			}
		}
	}
	switch astx.PkgFuncName(a.pass, call.Fun) {
	case "fmt.Fprint", "fmt.Fprintf", "fmt.Fprintln", "io.WriteString", "io.Copy", "io.CopyN", "io.CopyBuffer":
		return len(call.Args) > 0 && clientWriter(typeOf(a.pass, call.Args[0]))
	}
	return false
}

func (a *arms) anyClientWrite(call *ast.CallExpr) bool {
	if a.unboundedWrite(call) {
		return true
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	t := typeOf(a.pass, sel.X)
	return wsWriteMethod[sel.Sel.Name] && streamType(t, "WebSocketConn") ||
		sseWriterMethod[sel.Sel.Name] && streamType(t, "SSEWriter")
}

func clientWriter(t types.Type) bool {
	if t == nil {
		return false
	}
	if astx.IsNamed(t, "net/http", "ResponseWriter") || astx.IsNamed(t, "net/http", "Flusher") {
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
	named := astx.NamedOf(t)
	return named != nil && named.Obj() != nil && named.Obj().Name() == name &&
		named.Obj().Pkg() != nil && strings.HasSuffix(named.Obj().Pkg().Path(), "core/stream")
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
		ast.Inspect(body, func(n ast.Node) bool {
			switch st := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.RangeStmt:
				if _, ok := underlyingChan(typeOf(pass, st.X)); ok {
					if id, isIdent := st.X.(*ast.Ident); isIdent {
						if obj := pass.TypesInfo.Uses[id]; obj != nil && chanParams[obj] {
							return true
						}
					}
					out = append(out, &parkLoop{node: st, body: st.Body, fam: fam})
					return false
				}
			case *ast.ForStmt:
				if forLoopParks(pass, st) {
					out = append(out, &parkLoop{node: st, body: st.Body, fam: fam, reads: loopReads(st.Body)})
					return false
				}
			}
			return true
		})
	}
	return out
}

func loopReads(body *ast.BlockStmt) bool {
	reads := false
	ast.Inspect(body, func(n ast.Node) bool {
		if reads {
			return false
		}
		switch e := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok && readLoopName.MatchString(sel.Sel.Name) {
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
			switch st := n.(type) {
			case *ast.AssignStmt:
				if len(st.Lhs) != len(st.Rhs) {
					return true
				}
				for i, rhs := range st.Rhs {
					lit, ok := rhs.(*ast.FuncLit)
					id, isIdent := st.Lhs[i].(*ast.Ident)
					if ok && isIdent {
						if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
							out[obj] = lit
						}
					}
				}
			case *ast.ValueSpec:
				if len(st.Names) != len(st.Values) {
					return true
				}
				for i, v := range st.Values {
					if lit, ok := v.(*ast.FuncLit); ok {
						if obj := pass.TypesInfo.ObjectOf(st.Names[i]); obj != nil {
							out[obj] = lit
						}
					}
				}
			}
			return true
		})
	}
	return out
}

func chanParamsOf(pass *analysis.Pass, decl *ast.FuncDecl) map[types.Object]bool {
	out := map[types.Object]bool{}
	if decl.Type.Params == nil {
		return out
	}
	for _, field := range decl.Type.Params.List {
		for _, id := range field.Names {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				if _, ok := obj.Type().Underlying().(*types.Chan); ok {
					out[obj] = true
				}
			}
		}
	}
	return out
}
