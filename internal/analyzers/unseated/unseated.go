// Package unseated holds three analyzers over long-lived stream surfaces
// (an event stream, a websocket upgrade, a hijacked connection) and the
// park loops their package reaches. Analyzer (unseated) reports a stream
// admitted with no seat acquisition: admit through core/stream's seat
// policy. RecheckAnalyzer (unrechecked) reports a stream that resolves a
// principal and keeps delivering without handler.RecheckPrincipal, on an
// idle ticker too, or without re-running its connect-time decisions.
// WriteDeadlineAnalyzer (nowritedeadline) reports a stream write with no
// write deadline, and a write deadline armed and never cleared with
// rc.SetWriteDeadline(time.Time{}).
package unseated

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

var Analyzer = &analysis.Analyzer{
	Name: "unseated",
	Doc:  "reports a long-lived stream surface (text/event-stream, websocket Upgrade, Hijack) with a park loop reachable in the package and no seat acquisition on the path",
	Run:  run,
}

const unseatedMsg = "long-lived stream opened here with a park loop reachable in this package and no seat acquisition on the path: one principal can hold unbounded concurrent streams (a goroutine, a buffered channel, and per-socket pumps each) — admit through core/stream's seat policy (defaultSeatsPerPrincipal, SeatOverflowRefuse or SeatOverflowEvictOldest), the posture core/stream, core/mcp, and framework/crud already pin"

var (
	readLoopName   = regexp.MustCompile(`^(Read|ReadFrame|ReadMessage|ReadPacket|ReadJSON|Recv|Receive)$`)
	counterMapName = regexp.MustCompile(`(?i)(seat|subs|stream|peer)`)
)

type openSite struct {
	call   *ast.CallExpr
	result types.Object
}

type family struct {
	decl    *ast.FuncDecl
	bodies  []*ast.BlockStmt
	callees map[*family]bool
	opens   []openSite
	closed  map[types.Object]bool
	loops   []*parkLoop
	parks   bool
	seats   bool
}

type graph struct {
	pass     *analysis.Pass
	families []*family
	funcs    map[string][]*ast.FuncDecl
	methods  map[string][]*ast.FuncDecl
	byDecl   map[*ast.FuncDecl]*family
	floods   map[*family]map[*family]bool
}

func (g *graph) floodOf(f *family) map[*family]bool {
	if g.floods[f] == nil {
		g.floods[f] = flood(f)
	}
	return g.floods[f]
}

func (g *graph) resolve(call *ast.CallExpr) *family {
	if target := astx.ResolveCall(g.pass, call.Fun, g.funcs, g.methods); target != nil {
		return g.byDecl[target]
	}
	return nil
}

func (g *graph) parksAnywhere(f *family) bool {
	for r := range g.floodOf(f) {
		if r.parks {
			return true
		}
	}
	return false
}

func run(pass *analysis.Pass) (any, error) {
	g := buildGraph(pass)
	reported := map[ast.Node]bool{}
	for _, fam := range g.families {
		reportUnseatedFamily(g, fam, reported)
	}
	return nil, nil
}

func reportUnseatedFamily(g *graph, fam *family, reported map[ast.Node]bool) {
	reach := g.floodOf(fam)
	parked, seated := false, false
	for r := range reach {
		parked = parked || r.parks
		seated = seated || r.seats
	}
	if !parked || seated {
		return
	}
	for r := range reach {
		ownerParks := g.parksAnywhere(r)
		for _, site := range r.opens {
			if site.result != nil && r.closed[site.result] && !ownerParks {
				continue
			}
			if !reported[site.call] {
				reported[site.call] = true
				g.pass.Reportf(site.call.Pos(), "%s", unseatedMsg)
			}
		}
	}
}

func buildGraph(pass *analysis.Pass) *graph {
	g := &graph{
		pass:    pass,
		funcs:   map[string][]*ast.FuncDecl{},
		methods: map[string][]*ast.FuncDecl{},
		byDecl:  map[*ast.FuncDecl]*family{},
		floods:  map[*family]map[*family]bool{},
	}
	astx.EachTopFunc(pass, func(fd *ast.FuncDecl, _ *types.Func) {
		fam := &family{decl: fd, callees: map[*family]bool{}, bodies: []*ast.BlockStmt{fd.Body}}
		astx.CollectLiterals(fd.Body, &fam.bodies)
		g.families = append(g.families, fam)
		g.byDecl[fd] = fam
		indexFamilyDecl(g, fd)
	})
	for _, fam := range g.families {
		scanFamily(pass, fam)
		linkFamilyCallees(g, fam)
	}
	return g
}

func indexFamilyDecl(g *graph, fd *ast.FuncDecl) {
	if fd.Recv == nil {
		g.funcs[fd.Name.Name] = append(g.funcs[fd.Name.Name], fd)
		return
	}
	if base := astx.RecvBaseName(fd); base != "" {
		g.methods[base+"."+fd.Name.Name] = append(g.methods[base+"."+fd.Name.Name], fd)
	}
}

func linkFamilyCallees(g *graph, fam *family) {
	for _, body := range fam.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if t := g.resolve(call); t != nil && t != fam {
					fam.callees[t] = true
				}
			}
			return true
		})
	}
}

func scanFamily(pass *analysis.Pass, fam *family) {
	openResult := collectOpenResults(pass, fam)
	if len(openResult) > 0 {
		fam.closed = collectImmediateCloses(pass, fam)
	}
	fam.loops = collectLoops(pass, fam)
	fam.parks = len(fam.loops) > 0
	for _, body := range fam.bodies {
		scanFamilyBody(pass, fam, body, openResult)
	}
}

func collectOpenResults(pass *analysis.Pass, fam *family) map[*ast.CallExpr]types.Object {
	out := map[*ast.CallExpr]types.Object{}
	for _, body := range fam.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			if assign, ok := n.(*ast.AssignStmt); ok {
				recordOpenResults(pass, assign, out)
			}
			return true
		})
	}
	return out
}

func recordOpenResults(pass *analysis.Pass, assign *ast.AssignStmt, out map[*ast.CallExpr]types.Object) {
	for i, rhs := range assign.Rhs {
		call, ok := rhs.(*ast.CallExpr)
		if !ok || i >= len(assign.Lhs) || !isUpgradeOrHijack(call) {
			continue
		}
		if id, ok := assign.Lhs[i].(*ast.Ident); ok {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				out[call] = obj
			}
		}
	}
}

func collectImmediateCloses(pass *analysis.Pass, fam *family) map[types.Object]bool {
	closed := map[types.Object]bool{}
	for _, body := range fam.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			markStmtCloses(pass, n, closed)
			return true
		})
	}
	return closed
}

func markStmtCloses(pass *analysis.Pass, n ast.Node, closed map[types.Object]bool) {
	switch st := n.(type) {
	case *ast.ExprStmt:
		if call, ok := st.X.(*ast.CallExpr); ok {
			markImmediateClose(pass, call, closed)
		}
	case *ast.AssignStmt:
		for _, rhs := range st.Rhs {
			if call, ok := rhs.(*ast.CallExpr); ok {
				markImmediateClose(pass, call, closed)
			}
		}
	}
}

func scanFamilyBody(pass *analysis.Pass, fam *family, body *ast.BlockStmt, openResult map[*ast.CallExpr]types.Object) {
	name := fam.decl.Name.Name
	ast.Inspect(body, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.CallExpr:
			if isOpenSite(pass, e, name) {
				fam.opens = append(fam.opens, openSite{call: e, result: openResult[e]})
			}
			if seatCall(e) {
				fam.seats = true
			}
		case *ast.AssignStmt:
			scanHeaderMapOpens(pass, fam, e)
		case *ast.SelectorExpr:
			if seatSelector(pass, e) {
				fam.seats = true
			}
		case *ast.BinaryExpr:
			if counterCompare(pass, e) {
				fam.seats = true
			}
		}
		return true
	})
}

func scanHeaderMapOpens(pass *analysis.Pass, fam *family, e *ast.AssignStmt) {
	for _, lhs := range e.Lhs {
		if idx, ok := lhs.(*ast.IndexExpr); ok && headerMapOpen(pass, idx, e) {
			if call, ok := idx.X.(*ast.CallExpr); ok {
				fam.opens = append(fam.opens, openSite{call: call})
			}
		}
	}
}

func markImmediateClose(pass *analysis.Pass, call *ast.CallExpr, closed map[types.Object]bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !strings.HasPrefix(sel.Sel.Name, "Close") {
		return
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
			closed[obj] = true
		}
	}
}

func isUpgradeOrHijack(call *ast.CallExpr) bool {
	name := astx.CalleeName(call.Fun)
	return name == "Upgrade" || name == "Hijack"
}

func isOpenSite(pass *analysis.Pass, call *ast.CallExpr, familyName string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		id, ok := call.Fun.(*ast.Ident)
		return ok && id.Name == "Upgrade"
	}
	switch sel.Sel.Name {
	case "Set", "Add":
		return len(call.Args) >= 2 && astx.EqualFoldStringLiteral(call.Args[0], "content-type") && litContains(pass, call.Args[1], "text/event-stream")
	case "Upgrade":
		return true
	case "Hijack":
		return familyName != "Hijack" && familyName != "Upgrade"
	}
	return false
}

func litContains(pass *analysis.Pass, e ast.Expr, want string) bool {
	s, ok := astx.StringConstant(pass, e)
	return ok && strings.Contains(s, want)
}

func headerMapOpen(pass *analysis.Pass, idx *ast.IndexExpr, as *ast.AssignStmt) bool {
	call, ok := idx.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 || len(as.Rhs) != 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Header" {
		return false
	}
	if s, ok := astx.StringConstant(pass, idx.Index); !ok || !strings.EqualFold(s, "content-type") {
		return false
	}
	comp, ok := ast.Unparen(as.Rhs[0]).(*ast.CompositeLit)
	if !ok {
		return false
	}
	for _, el := range comp.Elts {
		if litContains(pass, el, "text/event-stream") {
			return true
		}
	}
	return false
}

func seatCall(call *ast.CallExpr) bool {
	name := astx.CalleeName(call.Fun)
	return name != "" && strings.Contains(strings.ToLower(name), "seat")
}

func seatSelector(pass *analysis.Pass, sel *ast.SelectorExpr) bool {
	if strings.Contains(strings.ToLower(sel.Sel.Name), "seat") {
		return false
	}
	if tv, ok := pass.TypesInfo.Types[sel.X]; ok {
		named := streamNamed(tv.Type)
		return named != nil && strings.Contains(strings.ToLower(named.Obj().Name()), "seat")
	}
	return false
}

func streamNamed(t types.Type) *types.Named {
	named := astx.NamedOf(t)
	if named == nil || named.Obj() == nil || named.Obj().Pkg() == nil ||
		!strings.HasSuffix(named.Obj().Pkg().Path(), "core/stream") {
		return nil
	}
	return named
}

func counterCompare(pass *analysis.Pass, be *ast.BinaryExpr) bool {
	if !astx.IsComparison(be.Op) || be.Op == token.NEQ {
		return false
	}
	l, other := lenCompareOperands(pass, be)
	if l == nil || len(l.Args) != 1 {
		return false
	}
	if lit, ok := other.(*ast.BasicLit); ok && lit.Kind == token.INT && lit.Value == "0" {
		return false
	}
	base := indexBase(l.Args[0])
	return base != "" && counterMapName.MatchString(base)
}

func lenCompareOperands(pass *analysis.Pass, be *ast.BinaryExpr) (*ast.CallExpr, ast.Expr) {
	if l, ok := ast.Unparen(be.X).(*ast.CallExpr); ok && astx.IsBuiltin(pass, l.Fun, "len") {
		return l, be.Y
	}
	if l, ok := ast.Unparen(be.Y).(*ast.CallExpr); ok && astx.IsBuiltin(pass, l.Fun, "len") {
		return l, be.X
	}
	return nil, nil
}

func forLoopParks(loop *ast.ForStmt) bool {
	blocks := false
	ast.Inspect(loop.Body, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		if nodeParks(n) {
			blocks = true
			return false
		}
		return true
	})
	return blocks
}

func nodeParks(n ast.Node) bool {
	switch e := n.(type) {
	case *ast.SelectStmt:
		return selectHasRecv(e)
	case *ast.AssignStmt:
		return assignHasRecv(e)
	case *ast.ExprStmt:
		return isRecvExpr(e.X)
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		return ok && readLoopName.MatchString(sel.Sel.Name)
	}
	return false
}

func selectHasRecv(sel *ast.SelectStmt) bool {
	for _, cl := range sel.Body.List {
		if comm, ok := cl.(*ast.CommClause); ok && comm.Comm != nil && receiveShaped(comm.Comm) {
			return true
		}
	}
	return false
}

func assignHasRecv(a *ast.AssignStmt) bool {
	for _, rhs := range a.Rhs {
		if isRecvExpr(rhs) {
			return true
		}
	}
	return false
}

func isRecvExpr(e ast.Expr) bool {
	recv, ok := e.(*ast.UnaryExpr)
	return ok && recv.Op == token.ARROW
}

func bodyBlocks(pass *analysis.Pass, body ast.Node) bool {
	blocks := false
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SelectStmt:
			if !selectHasDefault(e) {
				blocks = true
				return false
			}
			visitSelectClauses(e, visit)
			return false
		default:
			if nodeBlocks(pass, n) {
				blocks = true
			}
		}
		return !blocks
	}
	ast.Inspect(body, visit)
	return blocks
}

func visitSelectClauses(sel *ast.SelectStmt, visit func(ast.Node) bool) {
	for _, cl := range sel.Body.List {
		comm, ok := cl.(*ast.CommClause)
		if !ok {
			continue
		}
		for _, x := range commOperands(comm.Comm) {
			ast.Inspect(x, visit)
		}
		for _, st := range comm.Body {
			ast.Inspect(st, visit)
		}
	}
}

func nodeBlocks(pass *analysis.Pass, n ast.Node) bool {
	switch e := n.(type) {
	case *ast.SendStmt:
		return true
	case *ast.UnaryExpr:
		return e.Op == token.ARROW
	case *ast.RangeStmt:
		_, ok := underlyingChan(pass.TypesInfo.TypeOf(e.X))
		return ok
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		return ok && readLoopName.MatchString(sel.Sel.Name)
	}
	return false
}

func selectHasDefault(s *ast.SelectStmt) bool {
	for _, cl := range s.Body.List {
		if comm, ok := cl.(*ast.CommClause); ok && comm.Comm == nil {
			return true
		}
	}
	return false
}

func commOperands(comm ast.Stmt) []ast.Expr {
	recvOf := func(x ast.Expr) []ast.Expr {
		if recv, ok := ast.Unparen(x).(*ast.UnaryExpr); ok && recv.Op == token.ARROW {
			return []ast.Expr{recv.X}
		}
		return nil
	}
	switch c := comm.(type) {
	case *ast.ExprStmt:
		return recvOf(c.X)
	case *ast.AssignStmt:
		if len(c.Rhs) == 1 {
			return append(recvOf(c.Rhs[0]), c.Lhs...)
		}
	case *ast.SendStmt:
		return []ast.Expr{c.Chan, c.Value}
	}
	return nil
}

func receiveShaped(comm ast.Stmt) bool {
	switch c := comm.(type) {
	case *ast.ExprStmt:
		return isRecvExpr(c.X)
	case *ast.AssignStmt:
		return assignHasRecv(c)
	}
	return false
}

func flood(f *family) map[*family]bool {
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
	return seen
}

func underlyingChan(t types.Type) (*types.Chan, bool) {
	if t == nil {
		return nil, false
	}
	c, ok := t.Underlying().(*types.Chan)
	return c, ok
}

func indexBase(e ast.Expr) string {
	switch v := ast.Unparen(e).(type) {
	case *ast.IndexExpr:
		return indexBase(v.X)
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return v.Sel.Name
	}
	return ""
}
