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

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "unseated",
	Doc:  "reports a long-lived stream surface (text/event-stream, websocket Upgrade, Hijack) with a park loop reachable in the package and no seat acquisition on the path",
	Run:  run,
}

const unseatedMsg = "long-lived stream opened here with a park loop reachable in this package and no seat acquisition on the path: one principal can hold unbounded concurrent streams (a goroutine, a buffered channel, and per-socket pumps each) — admit through core/stream's seat policy (defaultSeatsPerPrincipal, SeatOverflowRefuse or SeatOverflowEvictOldest), the posture core/stream, core/mcp, and framework/crud already pin"

var readLoopName = regexp.MustCompile(`^(Read|ReadFrame|ReadMessage|ReadPacket|ReadJSON|Recv|Receive)$`)

var counterMapName = regexp.MustCompile(`(?i)(seat|subs|stream|peer)`)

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

func run(pass *analysis.Pass) (any, error) {
	g := buildGraph(pass)
	families := g.families
	floodOf := g.floodOf
	parksAnywhere := func(f *family) bool {
		for r := range floodOf(f) {
			if r.parks {
				return true
			}
		}
		return false
	}

	reported := map[ast.Node]bool{}
	for _, fam := range families {
		reach := floodOf(fam)
		parked, seated := false, false
		for r := range reach {
			if r.parks {
				parked = true
			}
			if r.seats {
				seated = true
			}
		}
		if !parked || seated {
			continue
		}
		for r := range reach {
			ownerParks := parksAnywhere(r)
			for _, site := range r.opens {
				if site.result != nil && r.closed != nil && r.closed[site.result] && !ownerParks {
					continue
				}
				if !reported[site.call] {
					reported[site.call] = true
					pass.Reportf(site.call.Pos(), "%s", unseatedMsg)
				}
			}
		}
	}
	return nil, nil
}

func buildGraph(pass *analysis.Pass) *graph {
	funcs := map[string][]*ast.FuncDecl{}
	methods := map[string][]*ast.FuncDecl{}
	var families []*family

	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fam := &family{decl: fd, callees: map[*family]bool{}}
			fam.bodies = append(fam.bodies, fd.Body)
			astx.CollectLiterals(fd.Body, &fam.bodies)
			families = append(families, fam)
			if fd.Recv == nil {
				funcs[fd.Name.Name] = append(funcs[fd.Name.Name], fd)
			} else if base := astx.RecvBaseName(fd); base != "" {
				methods[base+"."+fd.Name.Name] = append(methods[base+"."+fd.Name.Name], fd)
			}
		}
	}

	byDecl := map[*ast.FuncDecl]*family{}
	for _, fam := range families {
		byDecl[fam.decl] = fam
	}

	for _, fam := range families {
		scanFamily(pass, fam)
		for _, body := range fam.bodies {
			ast.Inspect(body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if target := astx.ResolveCall(pass, call.Fun, funcs, methods); target != nil {
					if t := byDecl[target]; t != nil && t != fam {
						fam.callees[t] = true
					}
				}
				return true
			})
		}
	}

	return &graph{pass: pass, families: families, funcs: funcs, methods: methods, byDecl: byDecl, floods: map[*family]map[*family]bool{}}
}

func scanFamily(pass *analysis.Pass, fam *family) {
	name := fam.decl.Name.Name
	chanParams := map[types.Object]bool{}
	if fam.decl.Type.Params != nil {
		for _, field := range fam.decl.Type.Params.List {
			for _, id := range field.Names {
				if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
					if _, ok := obj.Type().Underlying().(*types.Chan); ok {
						chanParams[obj] = true
					}
				}
			}
		}
	}

	openResult := map[*ast.CallExpr]types.Object{}
	for _, body := range fam.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, rhs := range assign.Rhs {
				call, ok := rhs.(*ast.CallExpr)
				if !ok || i >= len(assign.Lhs) || !isUpgradeOrHijack(call) {
					continue
				}
				if id, ok := assign.Lhs[i].(*ast.Ident); ok {
					if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
						openResult[call] = obj
					}
				}
			}
			return true
		})
	}
	if len(openResult) > 0 {
		fam.closed = map[types.Object]bool{}
		for _, body := range fam.bodies {
			ast.Inspect(body, func(n ast.Node) bool {
				switch st := n.(type) {
				case *ast.DeferStmt:
					return true
				case *ast.ExprStmt:
					if call, ok := st.X.(*ast.CallExpr); ok {
						markImmediateClose(pass, call, fam.closed)
					}
				case *ast.AssignStmt:
					for _, rhs := range st.Rhs {
						if call, ok := rhs.(*ast.CallExpr); ok {
							markImmediateClose(pass, call, fam.closed)
						}
					}
				}
				return true
			})
		}
	}

	for _, body := range fam.bodies {
		if !fam.parks {
			fam.parks = bodyParks(pass, body, chanParams)
		}
	}
	for _, body := range fam.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			switch e := n.(type) {
			case *ast.CallExpr:
				if isOpenSite(pass, e, name) {
					fam.opens = append(fam.opens, openSite{call: e, result: openResult[e]})
				}
				if seatCall(pass, e) {
					fam.seats = true
				}
			case *ast.AssignStmt:
				for _, lhs := range e.Lhs {
					if idx, ok := lhs.(*ast.IndexExpr); ok && headerMapOpen(pass, idx, e) {
						if call, ok := idx.X.(*ast.CallExpr); ok {
							fam.opens = append(fam.opens, openSite{call: call})
						}
					}
				}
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
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name == "Upgrade" || fun.Name == "Hijack"
	case *ast.SelectorExpr:
		return fun.Sel.Name == "Upgrade" || fun.Sel.Name == "Hijack"
	}
	return false
}

func isOpenSite(pass *analysis.Pass, call *ast.CallExpr, familyName string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "Upgrade" {
			return true
		}
		return false
	}
	switch sel.Sel.Name {
	case "Set", "Add":
		if len(call.Args) >= 2 && astx.EqualFoldStringLiteral(call.Args[0], "content-type") && litContains(pass, call.Args[1], "text/event-stream") {
			return true
		}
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
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Header" {
		return false
	}
	if s, ok := astx.StringConstant(pass, idx.Index); !ok || !strings.EqualFold(s, "content-type") {
		return false
	}
	if len(as.Rhs) != 1 {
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

func seatCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	var name string
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		name = fun.Name
	case *ast.SelectorExpr:
		if strings.Contains(strings.ToLower(fun.Sel.Name), "seat") {
			return true
		}
		if tv, ok := pass.TypesInfo.Types[fun.X]; ok && fromStreamPkg(tv.Type) && typeSaysSeat(tv.Type) {
			return true
		}
		return false
	default:
		return false
	}
	return strings.Contains(strings.ToLower(name), "seat")
}

func seatSelector(pass *analysis.Pass, sel *ast.SelectorExpr) bool {
	if strings.Contains(strings.ToLower(sel.Sel.Name), "seat") {
		return false
	}
	if tv, ok := pass.TypesInfo.Types[sel.X]; ok {
		return fromStreamPkg(tv.Type) && typeSaysSeat(tv.Type)
	}
	return false
}

func fromStreamPkg(t types.Type) bool {
	named := astx.NamedOf(t)
	return named != nil && named.Obj() != nil && named.Obj().Pkg() != nil &&
		strings.HasSuffix(named.Obj().Pkg().Path(), "core/stream")
}

func typeSaysSeat(t types.Type) bool {
	named := astx.NamedOf(t)
	return named != nil && named.Obj() != nil &&
		strings.Contains(strings.ToLower(named.Obj().Name()), "seat")
}

func counterCompare(pass *analysis.Pass, be *ast.BinaryExpr) bool {
	switch be.Op {
	case token.GEQ, token.GTR, token.EQL, token.LSS, token.LEQ:
	default:
		return false
	}
	l, ok := ast.Unparen(be.X).(*ast.CallExpr)
	if !ok || !isLen(l) {
		l, ok = ast.Unparen(be.Y).(*ast.CallExpr)
		if !ok || !isLen(l) {
			return false
		}
	}
	other := be.Y
	if ast.Unparen(be.X) != ast.Expr(l) {
		other = be.X
	}
	if lit, ok := other.(*ast.BasicLit); ok && lit.Kind == token.INT && lit.Value == "0" {
		return false
	}
	base := indexBase(l.Args[0])
	return base != "" && counterMapName.MatchString(base)
}

func bodyParks(pass *analysis.Pass, body *ast.BlockStmt, chanParams map[types.Object]bool) bool {
	parked := false
	ast.Inspect(body, func(n ast.Node) bool {
		if parked {
			return false
		}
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
				parked = true
				return false
			}
		case *ast.ForStmt:
			if forLoopParks(pass, st) {
				parked = true
				return false
			}
		}
		return true
	})
	return parked
}

func forLoopParks(pass *analysis.Pass, loop *ast.ForStmt) bool {
	blocks := false
	ast.Inspect(loop.Body, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SelectStmt:
			for _, cl := range e.Body.List {
				comm, ok := cl.(*ast.CommClause)
				if !ok || comm.Comm == nil {
					continue
				}
				if receiveShaped(comm.Comm) {
					blocks = true
					return false
				}
			}
		case *ast.AssignStmt:
			for _, rhs := range e.Rhs {
				if recv, ok := rhs.(*ast.UnaryExpr); ok && recv.Op == token.ARROW {
					blocks = true
					return false
				}
			}
		case *ast.ExprStmt:
			if recv, ok := e.X.(*ast.UnaryExpr); ok && recv.Op == token.ARROW {
				blocks = true
				return false
			}
		case *ast.CallExpr:
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok && readLoopName.MatchString(sel.Sel.Name) {
				blocks = true
				return false
			}
		}
		return true
	})
	return blocks
}

func forLoopBlocks(pass *analysis.Pass, loop *ast.ForStmt) bool {
	return bodyBlocks(pass, loop.Body)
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
			for _, cl := range e.Body.List {
				if comm, ok := cl.(*ast.CommClause); ok {
					for _, x := range commOperands(comm.Comm) {
						ast.Inspect(x, visit)
					}
					for _, st := range comm.Body {
						ast.Inspect(st, visit)
					}
				}
			}
			return false
		case *ast.SendStmt:
			blocks = true
		case *ast.UnaryExpr:
			if e.Op == token.ARROW {
				blocks = true
			}
		case *ast.RangeStmt:
			if _, ok := underlyingChan(typeOf(pass, e.X)); ok {
				blocks = true
			}
		case *ast.CallExpr:
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok && readLoopName.MatchString(sel.Sel.Name) {
				blocks = true
			}
		}
		return !blocks
	}
	ast.Inspect(body, visit)
	return blocks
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
		if recv, ok := c.X.(*ast.UnaryExpr); ok && recv.Op == token.ARROW {
			return true
		}
	case *ast.AssignStmt:
		for _, rhs := range c.Rhs {
			if recv, ok := rhs.(*ast.UnaryExpr); ok && recv.Op == token.ARROW {
				return true
			}
		}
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

func typeOf(pass *analysis.Pass, e ast.Expr) types.Type {
	if tv, ok := pass.TypesInfo.Types[e]; ok {
		return tv.Type
	}
	return nil
}

func underlyingChan(t types.Type) (*types.Chan, bool) {
	if t == nil {
		return nil, false
	}
	c, ok := t.Underlying().(*types.Chan)
	return c, ok
}

func isLen(call *ast.CallExpr) bool {
	id, ok := call.Fun.(*ast.Ident)
	return ok && id.Name == "len"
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
