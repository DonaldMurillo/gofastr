// Package recovercallback reports a host-supplied callback (a func field,
// a map entry, a module-declared extension-point interface, a func the
// host returned) invoked with no recover on its frame, on a path a
// goroutine or a read loop reaches, where no per-request net catches its
// panic. Run the callback under a deferred recover.
package recovercallback

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/localflow"
)

var Analyzer = &analysis.Analyzer{
	Name:      "recovercallback",
	Doc:       "report registry callbacks invoked with no recover on a dispatch path that has none",
	Run:       run,
	FactTypes: []analysis.Fact{(*directRecoverFact)(nil)},
}

type directRecoverFact struct{}

func (*directRecoverFact) AFact()         {}
func (*directRecoverFact) String() string { return "direct recover guard" }

var moduleFlag *string

func init() {
	moduleFlag = Analyzer.Flags.String("module", "", "module path override when the driver reports no module (test fixtures)")
}

var (
	readMethodName    = regexp.MustCompile(`^(Read|Scan|Recv|Decode|Next|Accept)`)
	plumbingName      = regexp.MustCompile(`^(QueryContext|QueryRowContext|ExecContext|Wait|Kill|CloseStdin|Signal|Close)$`)
	cancelFieldName   = regexp.MustCompile(`(?i)^cancel`)
	clientSendMethods = map[string]bool{"Do": true, "Get": true, "Post": true, "Head": true, "PostForm": true}
)

func run(pass *analysis.Pass) (any, error) {
	g := buildGraph(pass)
	exportDirectRecovers(pass, g.decls)
	g.propagate()
	g.report()
	return nil, nil
}

func exportDirectRecovers(pass *analysis.Pass, decls map[types.Object]*ast.FuncDecl) {
	out := map[*types.Func]*directRecoverFact{}
	for obj, decl := range decls {
		if fn, ok := obj.(*types.Func); ok && fn.Exported() && astx.DirectRecover(pass, decl.Body) {
			out[fn] = &directRecoverFact{}
		}
	}
	facts.ExportSorted(pass, out)
}

type node struct {
	body         *ast.BlockStmt
	typ          types.Type
	owner        *node
	goLaunched   bool
	hasRecover   bool
	readLoop     bool
	handlerShpd  bool
	params       map[types.Object]bool
	derived      map[types.Object]bool
	derivedIface map[types.Object]bool
	calls        []callbackCall
	edges        []*node
}

type callbackCall struct {
	call      *ast.CallExpr
	desc      string
	asyncOnly bool
	launched  bool
}

type graph struct {
	pass        *analysis.Pass
	modPath     string
	nodes       []*node
	all         []*node
	byObj       map[types.Object]*node
	decls       map[types.Object]*ast.FuncDecl
	seeds       []*node
	hot         map[*node]bool
	async       map[*node]bool
	hostClients map[*types.Var]bool
	hostSlots   map[types.Object]bool
	slotLoaders map[types.Object]bool
}

func buildGraph(pass *analysis.Pass) *graph {
	g := &graph{
		pass:        pass,
		byObj:       map[types.Object]*node{},
		decls:       map[types.Object]*ast.FuncDecl{},
		modPath:     *moduleFlag,
		hostClients: hostClientFields(pass),
	}
	g.hostSlots = hostAtomicSlots(pass)
	g.slotLoaders = hostSlotLoaders(pass, g.hostSlots)
	if g.modPath == "" && pass.Module != nil {
		g.modPath = pass.Module.Path
	}
	var ordered []struct {
		fd *ast.FuncDecl
		fn *types.Func
	}
	astx.EachTopFunc(pass, func(fd *ast.FuncDecl, fn *types.Func) {
		g.decls[fn] = fd
		ordered = append(ordered, struct {
			fd *ast.FuncDecl
			fn *types.Func
		}{fd, fn})
	})
	for _, item := range ordered {
		n := g.makeNode(item.fd.Body, item.fn.Type(), nil)
		g.byObj[item.fn] = n
		g.nodes = append(g.nodes, n)
		g.collectAll(n)
	}
	for _, n := range g.all {
		g.link(pass, n)
	}
	return g
}

func (g *graph) collectAll(n *node) {
	g.all = append(g.all, n)
	for _, e := range n.edges {
		if e.owner == n {
			g.collectAll(e)
		}
	}
}

func (g *graph) makeNode(body *ast.BlockStmt, typ types.Type, owner *node) *node {
	n := &node{
		body:       body,
		typ:        typ,
		owner:      owner,
		hasRecover: hasRecover(g.pass, body),
		readLoop:   containsReadLoop(g.pass, body),
		params:     paramObjects(typ),
	}
	n.derived = g.derivedVars(body, n)
	n.derivedIface = g.derivedIfaceVars(body, n)
	if sig, ok := typ.(*types.Signature); ok {
		n.handlerShpd = isPlainHandlerSig(sig)
	}
	ast.Inspect(body, func(x ast.Node) bool {
		if lit, ok := x.(*ast.FuncLit); ok {
			n.edges = append(n.edges, g.makeNode(lit.Body, g.pass.TypesInfo.TypeOf(lit), n))
			return false
		}
		if call, ok := x.(*ast.CallExpr); ok {
			g.recordCallbackCall(call, n)
		}
		return true
	})
	return n
}

func (g *graph) recordCallbackCall(call *ast.CallExpr, n *node) {
	desc, ok := g.callbackCallee(call, n)
	if !ok {
		return
	}
	sel, isSel := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	n.calls = append(n.calls, callbackCall{call: call, desc: desc, asyncOnly: isSel && g.hostClientCall(sel)})
}

func paramObjects(typ types.Type) map[types.Object]bool {
	out := map[types.Object]bool{}
	sig, ok := typ.(*types.Signature)
	if !ok {
		return out
	}
	for i := range sig.Params().Len() {
		out[sig.Params().At(i)] = true
	}
	if sig.Recv() != nil {
		out[sig.Recv()] = true
	}
	return out
}

func (g *graph) link(pass *analysis.Pass, n *node) {
	goCalls := g.linkGoStmts(n)
	g.linkDeferRecovers(pass, n)
	g.linkDirectCalls(pass, n, goCalls)
}

func (g *graph) linkGoStmts(n *node) map[*ast.CallExpr]bool {
	var goCalls map[*ast.CallExpr]bool
	ast.Inspect(n.body, func(x ast.Node) bool {
		if _, ok := x.(*ast.FuncLit); ok {
			return false
		}
		goStmt, ok := x.(*ast.GoStmt)
		if !ok {
			return true
		}
		if goCalls == nil {
			goCalls = map[*ast.CallExpr]bool{}
		}
		goCalls[goStmt.Call] = true
		markLaunched(n, goStmt.Call)
		g.markAsync(goStmt.Call.Fun)
		return true
	})
	return goCalls
}

func markLaunched(n *node, call *ast.CallExpr) {
	for i := range n.calls {
		if n.calls[i].call == call {
			n.calls[i].launched = true
		}
	}
}

func (g *graph) linkDeferRecovers(pass *analysis.Pass, n *node) {
	ast.Inspect(n.body, func(x ast.Node) bool {
		if _, ok := x.(*ast.FuncLit); ok {
			return false
		}
		def, ok := x.(*ast.DeferStmt)
		if !ok {
			return true
		}
		if g.targetDirectlyRecovers(pass, g.callTarget(def.Call.Fun)) {
			n.hasRecover = true
		}
		return true
	})
}

func (g *graph) targetDirectlyRecovers(pass *analysis.Pass, obj types.Object) bool {
	if target, ok := g.byObj[obj]; ok {
		return astx.DirectRecover(pass, target.body)
	}
	if obj == nil || obj.Pkg() == nil || obj.Pkg() == pass.Pkg {
		return false
	}
	_, ok := facts.HasFact[directRecoverFact](pass, obj)
	return ok
}

func (g *graph) linkDirectCalls(pass *analysis.Pass, n *node, goCalls map[*ast.CallExpr]bool) {
	ast.Inspect(n.body, func(x ast.Node) bool {
		if _, ok := x.(*ast.FuncLit); ok {
			return false
		}
		call, ok := x.(*ast.CallExpr)
		if !ok || goCalls[call] {
			return true
		}
		g.linkCall(pass, n, call)
		return true
	})
}

func (g *graph) linkCall(pass *analysis.Pass, n *node, call *ast.CallExpr) {
	g.creditRunnerArgs(call, n)
	if astx.QualifiedFunc(pass, call.Fun) == "time.AfterFunc" && len(call.Args) > 0 {
		g.markAsync(call.Args[len(call.Args)-1])
		return
	}
	obj := g.callTarget(call.Fun)
	if obj == nil {
		return
	}
	if target, ok := g.byObj[obj]; ok {
		if target != n {
			n.edges = append(n.edges, target)
		}
		return
	}
	for _, target := range g.interfaceImplementations(obj.(*types.Func)) {
		if target != n {
			n.edges = append(n.edges, target)
		}
	}
}

// creditRunnerArgs protects a function literal passed to a package-local runner that recovers on its own frame and calls that parameter directly.
func (g *graph) creditRunnerArgs(call *ast.CallExpr, n *node) {
	fd := g.decls[g.callTarget(call.Fun)]
	if fd == nil || !hasRecover(g.pass, fd.Body) {
		return
	}
	runs := g.directlyCalledParams(fd)
	for i, arg := range call.Args {
		lit, ok := ast.Unparen(arg).(*ast.FuncLit)
		if !ok || !runs[i] {
			continue
		}
		for _, child := range n.edges {
			if child.owner == n && child.body == lit.Body {
				child.hasRecover = true
			}
		}
	}
}

func (g *graph) directlyCalledParams(fd *ast.FuncDecl) map[int]bool {
	index := astx.ParamIndexes(g.pass, fd.Type)
	out := map[int]bool{}
	ast.Inspect(fd.Body, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.FuncLit, *ast.GoStmt, *ast.DeferStmt:
			return false
		case *ast.CallExpr:
			if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
				if at, ok := index[g.pass.TypesInfo.Uses[id]]; ok {
					out[at] = true
				}
			}
		}
		return true
	})
	return out
}

func (g *graph) interfaceImplementations(m *types.Func) []*node {
	sig, ok := m.Type().(*types.Signature)
	if !ok || !g.isLocalInterfaceRecv(sig) {
		return nil
	}
	var out []*node
	for obj, target := range g.byObj {
		fn, ok := obj.(*types.Func)
		if !ok || fn.Name() != m.Name() {
			continue
		}
		if s2, ok := fn.Type().(*types.Signature); ok && s2.Recv() != nil && s2.Params().Len() == sig.Params().Len() {
			out = append(out, target)
		}
	}
	return out
}

func (g *graph) isLocalInterfaceRecv(sig *types.Signature) bool {
	if sig.Recv() == nil {
		return false
	}
	named, ok := astx.Deref(sig.Recv().Type()).(*types.Named)
	if !ok {
		return false
	}
	if _, ok := named.Underlying().(*types.Interface); !ok {
		return false
	}
	p := named.Obj().Pkg()
	return p != nil && p.Path() == g.pass.Pkg.Path()
}

func (g *graph) markAsync(fun ast.Expr) {
	if lit, ok := ast.Unparen(fun).(*ast.FuncLit); ok {
		for _, n := range g.all {
			if n.owner != nil && n.body == lit.Body {
				n.goLaunched = true
				g.seeds = append(g.seeds, n)
				return
			}
		}
		return
	}
	if target, ok := g.byObj[g.callTarget(fun)]; ok {
		target.goLaunched = true
		g.seeds = append(g.seeds, target)
	}
}

func (g *graph) callTarget(fun ast.Expr) types.Object {
	fn := astx.Callee(g.pass, fun)
	if fn == nil {
		return nil
	}
	return fn.Origin()
}

func (g *graph) callbackCallee(call *ast.CallExpr, n *node) (string, bool) {
	pass := g.pass
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		return g.selectorCallbackCallee(fun, n)
	case *ast.IndexExpr:
		if _, isMap := underlyingMap(pass.TypesInfo.TypeOf(fun.X)); isMap && isCallbackType(pass.TypesInfo.TypeOf(fun)) {
			return types.ExprString(fun), true
		}
	case *ast.Ident:
		if obj := pass.TypesInfo.ObjectOf(fun); obj != nil && g.derivedIn(obj, n, derivedSet) {
			return fun.Name, true
		}
	case *ast.StarExpr:
		if id, ok := ast.Unparen(fun.X).(*ast.Ident); ok && g.derivedIn(pass.TypesInfo.ObjectOf(id), n, derivedSet) {
			return types.ExprString(call.Fun), true
		}
	}
	return "", false
}

func (g *graph) selectorCallbackCallee(fun *ast.SelectorExpr, n *node) (string, bool) {
	if fv := astx.FieldOf(g.pass, fun); fv != nil {
		if isCallbackType(fv.Type()) && !isCancelNamed(fv.Name()) {
			return types.ExprString(fun), true
		}
		return "", false
	}
	if g.hostClientCall(fun) {
		return types.ExprString(fun), true
	}
	if g.extensionPointMethod(fun) && g.hostSuppliedIface(fun.X, n) {
		return types.ExprString(fun), true
	}
	return "", false
}

func derivedSet(m *node) map[types.Object]bool      { return m.derived }
func derivedIfaceSet(m *node) map[types.Object]bool { return m.derivedIface }

func (g *graph) extensionPointMethod(sel *ast.SelectorExpr) bool {
	s, ok := g.pass.TypesInfo.Selections[sel]
	if !ok {
		return false
	}
	fn, ok := s.Obj().(*types.Func)
	if !ok || !fn.Exported() || readMethodName.MatchString(fn.Name()) || plumbingName.MatchString(fn.Name()) {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil || (sig.Params().Len() == 0 && sig.Results().Len() == 1) {
		return false
	}
	named, ok := astx.Deref(sig.Recv().Type()).(*types.Named)
	if !ok {
		return false
	}
	_, isIface := named.Underlying().(*types.Interface)
	return isIface && g.isModulePkg(named.Obj().Pkg()) && named.Obj().Pkg().Name() != "main"
}

func (g *graph) hostSuppliedIface(x ast.Expr, n *node) bool {
	switch v := ast.Unparen(x).(type) {
	case *ast.SelectorExpr:
		return astx.FieldOf(g.pass, v) != nil
	case *ast.Ident:
		obj := g.pass.TypesInfo.ObjectOf(v)
		return obj != nil && (inParamChain(obj, n) || g.derivedIn(obj, n, derivedIfaceSet))
	case *ast.IndexExpr:
		_, isMap := underlyingMap(g.pass.TypesInfo.TypeOf(v.X))
		return isMap
	}
	return false
}

func inParamChain(obj types.Object, n *node) bool {
	for m := n; m != nil; m = m.owner {
		if m.params[obj] {
			return true
		}
	}
	return false
}

func (g *graph) derivedIn(obj types.Object, n *node, set func(*node) map[types.Object]bool) bool {
	for m := n; m != nil; m = m.owner {
		if set(m)[obj] {
			return true
		}
	}
	return false
}

func (g *graph) isModulePkg(pkg *types.Package) bool {
	if pkg == nil {
		return false
	}
	if pkg.Path() == g.pass.Pkg.Path() {
		return true
	}
	return g.modPath != "" && (pkg.Path() == g.modPath || strings.HasPrefix(pkg.Path(), g.modPath+"/"))
}

func isCancelNamed(name string) bool {
	return cancelFieldName.MatchString(name)
}

func (g *graph) derivedVars(body *ast.BlockStmt, n *node) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(body, func(x ast.Node) bool {
		if _, isLit := x.(*ast.FuncLit); isLit {
			return false
		}
		g.scanDerivedNode(x, n, out)
		return true
	})
	return out
}

func (g *graph) scanDerivedNode(x ast.Node, n *node, out map[types.Object]bool) {
	pass := g.pass
	switch x := x.(type) {
	case *ast.RangeStmt:
		if id, ok := x.Value.(*ast.Ident); ok {
			if obj := pass.TypesInfo.Defs[id]; obj != nil {
				out[obj] = true
			}
		}
	case *ast.ValueSpec:
		g.scanDerivedSpec(x, out)
	case *ast.AssignStmt:
		g.scanDerivedAssign(x, n, out)
	}
}

func (g *graph) scanDerivedSpec(x *ast.ValueSpec, out map[types.Object]bool) {
	for i, rhs := range x.Values {
		if i >= len(x.Names) {
			continue
		}
		if call, ok := ast.Unparen(rhs).(*ast.CallExpr); ok && g.atomicSlotLoad(call) {
			if obj := g.pass.TypesInfo.Defs[x.Names[i]]; obj != nil {
				out[obj] = true
			}
		}
	}
}

func (g *graph) scanDerivedAssign(x *ast.AssignStmt, n *node, out map[types.Object]bool) {
	for i, rhs := range x.Rhs {
		if i >= len(x.Lhs) {
			continue
		}
		g.scanDerivedAssignPair(x, x.Lhs[i], ast.Unparen(rhs), n, out)
	}
}

func (g *graph) scanDerivedAssignPair(x *ast.AssignStmt, lhs, rhs ast.Expr, n *node, out map[types.Object]bool) {
	switch r := rhs.(type) {
	case *ast.IndexExpr:
		if _, isMap := underlyingMap(g.pass.TypesInfo.TypeOf(r.X)); isMap {
			markDefIdent(g.pass, lhs, out)
		}
	case *ast.SelectorExpr:
		if g.isDerivedSelector(r, n) {
			markDefIdent(g.pass, lhs, out)
		}
	case *ast.CallExpr:
		g.scanDerivedCallAssign(x, lhs, r, n, out)
	}
}

func (g *graph) isDerivedSelector(sel *ast.SelectorExpr, n *node) bool {
	s, ok := g.pass.TypesInfo.Selections[sel]
	if !ok || !isCallbackType(s.Type()) {
		return false
	}
	if s.Kind() == types.FieldVal {
		return !isCancelNamed(s.Obj().Name())
	}
	return s.Kind() == types.MethodVal && g.extensionPointMethod(sel) && g.hostSuppliedIface(sel.X, n)
}

func (g *graph) scanDerivedCallAssign(x *ast.AssignStmt, lhs ast.Expr, call *ast.CallExpr, n *node, out map[types.Object]bool) {
	if g.atomicSlotLoad(call) {
		markObjIdent(g.pass, lhs, out)
	}
	if _, ok := g.callbackCallee(call, n); !ok && !g.slotAccessor(call) {
		return
	}
	for _, l := range x.Lhs {
		if id, ok := l.(*ast.Ident); ok {
			if obj := g.pass.TypesInfo.Defs[id]; obj != nil && isCallbackType(obj.Type()) {
				out[obj] = true
			}
		}
	}
}

func markObjIdent(pass *analysis.Pass, lhs ast.Expr, out map[types.Object]bool) {
	if id, ok := lhs.(*ast.Ident); ok {
		if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
			out[obj] = true
		}
	}
}

func markDefIdent(pass *analysis.Pass, lhs ast.Expr, out map[types.Object]bool) {
	if id, ok := lhs.(*ast.Ident); ok {
		if obj := pass.TypesInfo.Defs[id]; obj != nil {
			out[obj] = true
		}
	}
}

func (g *graph) slotAccessor(call *ast.CallExpr) bool {
	fn := g.decls[g.callTarget(call.Fun)]
	if fn == nil {
		return false
	}
	found := false
	ast.Inspect(fn.Body, func(x ast.Node) bool {
		if _, ok := x.(*ast.FuncLit); ok || found {
			return false
		}
		if ret, ok := x.(*ast.ReturnStmt); ok && g.returnLoadsSlot(ret) {
			found = true
		}
		return !found
	})
	return found
}

func (g *graph) returnLoadsSlot(ret *ast.ReturnStmt) bool {
	for _, res := range ret.Results {
		switch r := ast.Unparen(res).(type) {
		case *ast.SelectorExpr:
			if fv := astx.FieldOf(g.pass, r); fv != nil && !isCancelNamed(fv.Name()) {
				return true
			}
		case *ast.StarExpr:
			return true
		}
	}
	return false
}

func (g *graph) derivedIfaceVars(body *ast.BlockStmt, n *node) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(body, func(x ast.Node) bool {
		if as, ok := x.(*ast.AssignStmt); ok {
			g.scanDerivedIfaceAssign(as, n, out)
		}
		return true
	})
	return out
}

func (g *graph) scanDerivedIfaceAssign(as *ast.AssignStmt, n *node, out map[types.Object]bool) {
	for i, rhs := range as.Rhs {
		if i >= len(as.Lhs) {
			continue
		}
		id, ok := as.Lhs[i].(*ast.Ident)
		if !ok {
			continue
		}
		obj := g.pass.TypesInfo.Defs[id]
		if obj != nil && g.isDerivedIfaceRHS(ast.Unparen(rhs), n) {
			out[obj] = true
		}
	}
}

func (g *graph) isDerivedIfaceRHS(rhs ast.Expr, n *node) bool {
	switch r := rhs.(type) {
	case *ast.SelectorExpr:
		return astx.FieldOf(g.pass, r) != nil
	case *ast.Ident:
		other := g.pass.TypesInfo.ObjectOf(r)
		return other != nil && inParamChain(other, n)
	case *ast.IndexExpr:
		_, isMap := underlyingMap(g.pass.TypesInfo.TypeOf(r.X))
		return isMap
	}
	return false
}

func (g *graph) propagate() {
	var loops []*node
	for _, n := range g.all {
		if n.readLoop && !n.handlerShpd {
			loops = append(loops, n)
		}
	}
	g.hot = g.flood(append(loops, g.seeds...))
	g.async = g.flood(g.seeds)
}

func (g *graph) flood(seeds []*node) map[*node]bool {
	hot := map[*node]bool{}
	var queue []*node
	add := func(n *node) {
		if !hot[n] {
			hot[n] = true
			queue = append(queue, n)
		}
	}
	for _, s := range seeds {
		add(s)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if g.protected(n) {
			continue
		}
		for _, e := range n.edges {
			add(e)
		}
	}
	return hot
}

func (g *graph) report() {
	for _, n := range g.all {
		for _, c := range n.calls {
			if c.launched {
				g.pass.Reportf(c.call.Pos(),
					"recovercallback: %s is invoked with no recover in scope; it is launched on its own goroutine, where a panicking callback kills the process",
					c.desc)
				continue
			}
			if !g.hot[n] || g.protected(n) || (c.asyncOnly && !g.async[n]) {
				continue
			}
			g.pass.Reportf(c.call.Pos(),
				"recovercallback: %s is invoked with no recover in scope; it sits on a dispatch path with no per-request net (goroutine/read loop), so a panicking callback kills the process",
				c.desc)
		}
	}
}

func (g *graph) protected(n *node) bool {
	if n.hasRecover {
		return true
	}
	return !n.goLaunched && n.owner != nil && g.protected(n.owner)
}

func hasRecover(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			if lit, ok := ast.Unparen(x.Call.Fun).(*ast.FuncLit); ok {
				found = astx.DirectRecover(pass, lit.Body)
			}
		}
		return !found
	})
	return found
}

func containsReadLoop(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.FuncLit:
			return false
		case *ast.RangeStmt:
			if _, isChan := underlyingChan(pass.TypesInfo.TypeOf(x.X)); isChan {
				found = true
			}
		case *ast.ForStmt:
			if forLoopReads(pass, x) {
				found = true
			}
		}
		return !found
	})
	return found
}

func forLoopReads(pass *analysis.Pass, loop *ast.ForStmt) bool {
	if loop.Cond != nil && isReadMethodCall(loop.Cond) {
		return true
	}
	reads := false
	ast.Inspect(loop.Body, func(y ast.Node) bool {
		if _, isLit := y.(*ast.FuncLit); isLit {
			return false
		}
		if stmtReads(pass, y) {
			reads = true
		}
		return !reads
	})
	return reads
}

func stmtReads(pass *analysis.Pass, n ast.Node) bool {
	switch y := n.(type) {
	case *ast.ExprStmt:
		u, ok := ast.Unparen(y.X).(*ast.UnaryExpr)
		return ok && u.Op == token.ARROW && isTimerChan(pass, u.X)
	case *ast.AssignStmt:
		for _, rhs := range y.Rhs {
			if isArrowExpr(rhs) || isReadMethodCall(rhs) {
				return true
			}
		}
	case *ast.SelectStmt:
		return true
	}
	return false
}

func isArrowExpr(e ast.Expr) bool {
	u, ok := ast.Unparen(e).(*ast.UnaryExpr)
	return ok && u.Op == token.ARROW
}

func isReadMethodCall(e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && readMethodName.MatchString(sel.Sel.Name)
}

func isTimerChan(pass *analysis.Pass, e ast.Expr) bool {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "C" {
		return false
	}
	t := astx.Deref(pass.TypesInfo.TypeOf(sel.X))
	return astx.IsNamed(t, "time", "Ticker") || astx.IsNamed(t, "time", "Timer")
}

func underlyingMap(t types.Type) (*types.Map, bool) {
	if t == nil {
		return nil, false
	}
	m, ok := t.Underlying().(*types.Map)
	return m, ok
}

func underlyingChan(t types.Type) (*types.Chan, bool) {
	if t == nil {
		return nil, false
	}
	c, ok := t.Underlying().(*types.Chan)
	return c, ok
}

func isCallbackType(t types.Type) bool {
	if t == nil {
		return false
	}
	if isHandlerType(t) || astx.IsCancelFunc(t) || astx.IsClockFunc(t) || astx.IsPrintfFunc(t) || isLoggerAccessor(t) {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

func isLoggerAccessor(t types.Type) bool {
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || sig.Params().Len() != 0 || sig.Results().Len() != 1 {
		return false
	}
	ptr, ok := sig.Results().At(0).Type().(*types.Pointer)
	return ok && astx.IsNamed(ptr.Elem(), "log/slog", "Logger")
}

func isHandlerType(t types.Type) bool {
	if astx.IsNamed(t, "net/http", "HandlerFunc") {
		return true
	}
	sig, ok := t.Underlying().(*types.Signature)
	return ok && isPlainHandlerSig(sig)
}

// isPlainHandlerSig reports func(w, r) with nothing more, the only shape net/http itself calls and recovers.
func isPlainHandlerSig(sig *types.Signature) bool {
	return httpshape.IsHandlerSig(sig) && sig.Params().Len() == 2 && sig.Results().Len() == 0
}

func (g *graph) hostClientCall(sel *ast.SelectorExpr) bool {
	if !clientSendMethods[sel.Sel.Name] {
		return false
	}
	s, ok := g.pass.TypesInfo.Selections[sel]
	if !ok || s.Kind() != types.MethodVal || !isHTTPClient(s.Recv()) {
		return false
	}
	recv, ok := ast.Unparen(sel.X).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	v := astx.FieldOf(g.pass, recv)
	return v != nil && g.hostClients[v]
}

func isHTTPClient(t types.Type) bool {
	return astx.IsNamed(astx.Deref(t), "net/http", "Client")
}

func hostClientFields(pass *analysis.Pass) map[*types.Var]bool {
	out := map[*types.Var]bool{}
	for _, f := range astx.ProdFiles(pass) {
		for _, d := range f.Decls {
			scanHostClientDecl(pass, d, out)
		}
	}
	return out
}

func scanHostClientDecl(pass *analysis.Pass, d ast.Decl, out map[*types.Var]bool) {
	switch decl := d.(type) {
	case *ast.GenDecl:
		scanExportedClientFields(pass, decl, out)
	case *ast.FuncDecl:
		if decl.Body != nil {
			scanClientFieldWrites(pass, decl.Body, out)
		}
	}
}

func scanExportedClientFields(pass *analysis.Pass, gd *ast.GenDecl, out map[*types.Var]bool) {
	ast.Inspect(gd, func(x ast.Node) bool {
		fld, ok := x.(*ast.Field)
		if !ok {
			return true
		}
		for _, name := range fld.Names {
			if v, ok := pass.TypesInfo.Defs[name].(*types.Var); ok && v.IsField() && v.Exported() && isHTTPClient(v.Type()) {
				out[v] = true
			}
		}
		return true
	})
}

func scanClientFieldWrites(pass *analysis.Pass, body *ast.BlockStmt, out map[*types.Var]bool) {
	defs := localflow.Defs(pass, body)
	ast.Inspect(body, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.CompositeLit:
			for v, val := range astx.StructLitFields(pass, x) {
				if isHTTPClient(v.Type()) && !builtClient(pass, defs, val, 0) {
					out[v] = true
				}
			}
		case *ast.AssignStmt:
			scanClientAssign(pass, defs, x, out)
		}
		return true
	})
}

func scanClientAssign(pass *analysis.Pass, defs *localflow.DefIndex, x *ast.AssignStmt, out map[*types.Var]bool) {
	if len(x.Lhs) != len(x.Rhs) {
		return
	}
	for i, lhs := range x.Lhs {
		sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
		if !ok {
			continue
		}
		if v := astx.FieldOf(pass, sel); v != nil && isHTTPClient(v.Type()) && !builtClient(pass, defs, x.Rhs[i], 0) {
			out[v] = true
		}
	}
}

func builtClient(pass *analysis.Pass, defs *localflow.DefIndex, e ast.Expr, depth int) bool {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = ast.Unparen(u.X)
	}
	switch x := e.(type) {
	case *ast.CompositeLit:
		return isHTTPClient(pass.TypesInfo.TypeOf(x))
	case *ast.SelectorExpr:
		obj, ok := pass.TypesInfo.ObjectOf(x.Sel).(*types.Var)
		return ok && obj.Pkg() != nil && obj.Pkg().Path() == "net/http" && obj.Name() == "DefaultClient"
	case *ast.Ident:
		return builtClientIdent(pass, defs, x, depth)
	}
	return false
}

func builtClientIdent(pass *analysis.Pass, defs *localflow.DefIndex, id *ast.Ident, depth int) bool {
	if id.Name == "nil" {
		return true
	}
	v, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok || v.IsField() || depth > 2 || v.Pkg() == nil || v.Parent() == v.Pkg().Scope() {
		return false
	}
	set := false
	for _, d := range defs.All(v) {
		if d.Tok == token.VAR && d.Expr == nil {
			continue
		}
		set = true
		if d.Tuple || !builtClient(pass, defs, d.Expr, depth+1) {
			return false
		}
	}
	return set
}
