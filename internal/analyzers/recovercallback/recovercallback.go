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

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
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

var readMethodName = regexp.MustCompile(`^(Read|Scan|Recv|Decode|Next|Accept)`)

var plumbingName = regexp.MustCompile(`^(QueryContext|QueryRowContext|ExecContext|Wait|Kill|CloseStdin|Signal|Close)$`)

func run(pass *analysis.Pass) (any, error) {
	g := buildGraph(pass)
	for object, declaration := range g.decls {
		if object.Exported() && astx.DirectRecover(pass, declaration.Body) {
			pass.ExportObjectFact(object, &directRecoverFact{})
		}
	}
	g.propagate()
	g.report()
	return nil, nil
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
	g := &graph{pass: pass, byObj: map[types.Object]*node{}, decls: map[types.Object]*ast.FuncDecl{}, modPath: *moduleFlag, hostClients: hostClientFields(pass)}
	g.hostSlots = hostAtomicSlots(pass)
	g.slotLoaders = hostSlotLoaders(pass, g.hostSlots)
	if g.modPath == "" && pass.Module != nil {
		g.modPath = pass.Module.Path
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				if obj := pass.TypesInfo.Defs[fn.Name]; obj != nil {
					g.decls[obj] = fn
				}
			}
		}
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			obj := pass.TypesInfo.Defs[fn.Name]
			n := g.makeNode(fn.Body, obj.Type(), nil)
			if obj != nil {
				g.byObj[obj] = n
			}
			g.nodes = append(g.nodes, n)
			g.collectAll(n)
		}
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
		n.handlerShpd = isHandlerShape(sig)
	}
	ast.Inspect(body, func(x ast.Node) bool {
		if lit, ok := x.(*ast.FuncLit); ok {
			child := g.makeNode(lit.Body, g.pass.TypesInfo.TypeOf(lit), n)
			n.edges = append(n.edges, child)
			return false
		}
		if call, ok := x.(*ast.CallExpr); ok {
			if desc, ok := g.callbackCallee(call, n); ok {
				sel, isSel := ast.Unparen(call.Fun).(*ast.SelectorExpr)
				n.calls = append(n.calls, callbackCall{call: call, desc: desc, asyncOnly: isSel && g.hostClientCall(sel)})
			}
		}
		return true
	})
	return n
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
		for i := range n.calls {
			if n.calls[i].call == goStmt.Call {
				n.calls[i].launched = true
			}
		}
		g.markAsync(goStmt.Call.Fun, n)
		return true
	})
	ast.Inspect(n.body, func(x ast.Node) bool {
		if _, ok := x.(*ast.FuncLit); ok {
			return false
		}
		def, ok := x.(*ast.DeferStmt)
		if !ok {
			return true
		}
		object := g.callTarget(def.Call.Fun)
		if target, ok := g.byObj[object]; ok {
			if astx.DirectRecover(pass, target.body) {
				n.hasRecover = true
			}
		} else if object != nil && object.Pkg() != nil && object.Pkg() != pass.Pkg {
			if pass.ImportObjectFact(object, &directRecoverFact{}) {
				n.hasRecover = true
			}
		}
		return true
	})
	ast.Inspect(n.body, func(x ast.Node) bool {
		if _, ok := x.(*ast.FuncLit); ok {
			return false
		}
		call, ok := x.(*ast.CallExpr)
		if !ok || goCalls[call] {
			return true
		}
		g.creditRunnerArgs(call, n)
		if isAfterFunc(pass, call) && len(call.Args) > 0 {
			g.markAsync(call.Args[len(call.Args)-1], n)
			return true
		}
		if obj := g.callTarget(call.Fun); obj != nil {
			if target, ok := g.byObj[obj]; ok {
				if target != n {
					n.edges = append(n.edges, target)
				}
			} else {
				for _, target := range g.interfaceImplementations(obj.(*types.Func)) {
					if target != n {
						n.edges = append(n.edges, target)
					}
				}
			}
		}
		return true
	})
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
	index := map[types.Object]int{}
	i := 0
	for _, field := range fd.Type.Params.List {
		for _, name := range field.Names {
			if obj := g.pass.TypesInfo.Defs[name]; obj != nil {
				index[obj] = i
			}
			i++
		}
		if len(field.Names) == 0 {
			i++
		}
	}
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
	if !ok || sig.Recv() == nil {
		return nil
	}
	recv := sig.Recv().Type()
	if ptr, ok := recv.(*types.Pointer); ok {
		recv = ptr.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok {
		return nil
	}
	if _, ok := named.Underlying().(*types.Interface); !ok {
		return nil
	}
	if p := named.Obj().Pkg(); p == nil || p.Path() != g.pass.Pkg.Path() {
		return nil
	}
	var out []*node
	for obj, target := range g.byObj {
		fn, ok := obj.(*types.Func)
		if !ok || fn.Name() != m.Name() {
			continue
		}
		s2, ok := fn.Type().(*types.Signature)
		if !ok || s2.Recv() == nil || s2.Params().Len() != sig.Params().Len() {
			continue
		}
		out = append(out, target)
	}
	return out
}

func (g *graph) markAsync(fun ast.Expr, from *node) {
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
	if obj := g.callTarget(fun); obj != nil {
		if target, ok := g.byObj[obj]; ok {
			target.goLaunched = true
			g.seeds = append(g.seeds, target)
		}
	}
}

func (g *graph) callTarget(fun ast.Expr) types.Object {
	var obj types.Object
	switch fun := ast.Unparen(fun).(type) {
	case *ast.Ident:
		obj = g.pass.TypesInfo.ObjectOf(fun)
	case *ast.SelectorExpr:
		if s, ok := g.pass.TypesInfo.Selections[fun]; ok {
			obj = s.Obj()
		} else {
			obj = g.pass.TypesInfo.Uses[fun.Sel]
		}
	}
	if fn, ok := obj.(*types.Func); ok {
		return originFunc(fn)
	}
	return nil
}

func originFunc(fn *types.Func) *types.Func {
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return fn
	}
	recv := sig.Recv().Type()
	if ptr, ok := recv.(*types.Pointer); ok {
		recv = ptr.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok {
		return fn
	}
	orig := named.Origin()
	if orig == named {
		return fn
	}
	for i := range orig.NumMethods() {
		if m := orig.Method(i); m.Name() == fn.Name() {
			return m
		}
	}
	return fn
}

func (g *graph) callbackCallee(call *ast.CallExpr, n *node) (string, bool) {
	pass := g.pass
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		if s, ok := pass.TypesInfo.Selections[fun]; ok && s.Kind() == types.FieldVal {
			if isCallbackType(s.Type()) && !isCancelNamed(s.Obj().Name()) {
				return types.ExprString(fun), true
			}
			return "", false
		}
		if g.hostClientCall(fun) {
			return types.ExprString(fun), true
		}
		return g.ifaceMethodCallee(fun, n)
	case *ast.IndexExpr:
		if _, isMap := underlyingMap(pass.TypesInfo.TypeOf(fun.X)); !isMap {
			return "", false
		}

		if isCallbackType(pass.TypesInfo.TypeOf(fun)) {
			return types.ExprString(fun), true
		}
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(fun)
		if obj != nil && g.derivedIn(obj, n, func(m *node) map[types.Object]bool { return m.derived }) {
			return fun.Name, true
		}
	case *ast.StarExpr:
		if identifier, ok := ast.Unparen(fun.X).(*ast.Ident); ok {
			if g.derivedIn(pass.TypesInfo.ObjectOf(identifier), n, func(owner *node) map[types.Object]bool { return owner.derived }) {
				return types.ExprString(call.Fun), true
			}
		}
	}
	return "", false
}

func (g *graph) ifaceMethodCallee(sel *ast.SelectorExpr, n *node) (string, bool) {
	if !g.extensionPointMethod(sel) {
		return "", false
	}
	if !g.hostSuppliedIface(sel.X, n) {
		return "", false
	}
	return types.ExprString(sel), true
}

func (g *graph) extensionPointMethod(sel *ast.SelectorExpr) bool {
	s, ok := g.pass.TypesInfo.Selections[sel]
	if !ok {
		return false
	}
	fn, ok := s.Obj().(*types.Func)
	if !ok {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return false
	}
	recv := sig.Recv().Type()
	if ptr, ok := recv.(*types.Pointer); ok {
		recv = ptr.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok {
		return false
	}
	if _, ok := named.Underlying().(*types.Interface); !ok {
		return false
	}
	if !g.isModulePkg(named.Obj().Pkg()) {
		return false
	}
	if named.Obj().Pkg().Name() == "main" {
		return false
	}
	if !fn.Exported() {
		return false
	}
	if readMethodName.MatchString(fn.Name()) {
		return false
	}
	if plumbingName.MatchString(fn.Name()) {
		return false
	}
	if sig.Params().Len() == 0 && sig.Results().Len() == 1 {
		return false
	}
	return true
}

func (g *graph) hostSuppliedIface(x ast.Expr, n *node) bool {
	switch v := ast.Unparen(x).(type) {
	case *ast.SelectorExpr:
		if s, ok := g.pass.TypesInfo.Selections[v]; ok && s.Kind() == types.FieldVal {
			_, isField := s.Obj().(*types.Var)
			return isField
		}
	case *ast.Ident:
		obj := g.pass.TypesInfo.ObjectOf(v)
		if obj == nil {
			return false
		}
		for m := n; m != nil; m = m.owner {
			if m.params[obj] {
				return true
			}
		}
		return g.derivedIn(obj, n, func(m *node) map[types.Object]bool { return m.derivedIface })
	case *ast.IndexExpr:
		_, isMap := underlyingMap(g.pass.TypesInfo.TypeOf(v.X))
		return isMap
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
	if g.modPath == "" {
		return false
	}
	return pkg.Path() == g.modPath || strings.HasPrefix(pkg.Path(), g.modPath+"/")
}

var cancelFieldName = regexp.MustCompile(`(?i)^cancel`)

func isCancelNamed(name string) bool {
	return cancelFieldName.MatchString(name)
}

func (g *graph) derivedVars(body *ast.BlockStmt, n *node) map[types.Object]bool {
	pass := g.pass
	out := map[types.Object]bool{}
	ast.Inspect(body, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.FuncLit:
			return false
		case *ast.RangeStmt:
			if id, ok := x.Value.(*ast.Ident); ok {
				if obj := pass.TypesInfo.Defs[id]; obj != nil {
					out[obj] = true
				}
			}
		case *ast.ValueSpec:
			for i, rhs := range x.Values {
				if i >= len(x.Names) {
					continue
				}
				if call, ok := ast.Unparen(rhs).(*ast.CallExpr); ok && g.atomicSlotLoad(call) {
					if object := pass.TypesInfo.Defs[x.Names[i]]; object != nil {
						out[object] = true
					}
				}
			}
		case *ast.AssignStmt:
			for i, rhs := range x.Rhs {
				if i >= len(x.Lhs) {
					continue
				}
				if idx, ok := ast.Unparen(rhs).(*ast.IndexExpr); ok {
					if _, isMap := underlyingMap(pass.TypesInfo.TypeOf(idx.X)); !isMap {
						continue
					}
					if id, ok := x.Lhs[i].(*ast.Ident); ok {
						if obj := pass.TypesInfo.Defs[id]; obj != nil {
							out[obj] = true
						}
					}
					continue
				}
				if sel, ok := ast.Unparen(rhs).(*ast.SelectorExpr); ok {
					if s, ok := pass.TypesInfo.Selections[sel]; ok {
						if s.Kind() == types.FieldVal && isCallbackType(s.Type()) && !isCancelNamed(s.Obj().Name()) ||
							s.Kind() == types.MethodVal && isCallbackType(s.Type()) && g.extensionPointMethod(sel) && g.hostSuppliedIface(sel.X, n) {
							if id, ok := x.Lhs[i].(*ast.Ident); ok {
								if obj := pass.TypesInfo.Defs[id]; obj != nil {
									out[obj] = true
								}
							}
						}
					}
					continue
				}
				if call, ok := ast.Unparen(rhs).(*ast.CallExpr); ok {
					if g.atomicSlotLoad(call) {
						if identifier, ok := x.Lhs[i].(*ast.Ident); ok {
							if object := pass.TypesInfo.ObjectOf(identifier); object != nil {
								out[object] = true
							}
						}
					}
					if _, ok := g.callbackCallee(call, n); ok || g.slotAccessor(call) {
						for _, lhs := range x.Lhs {
							if id, ok := lhs.(*ast.Ident); ok {
								if obj := pass.TypesInfo.Defs[id]; obj != nil && isCallbackType(obj.Type()) {
									out[obj] = true
								}
							}
						}
					}
				}
			}
		}
		return true
	})
	return out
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
		ret, ok := x.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		for _, res := range ret.Results {
			switch r := ast.Unparen(res).(type) {
			case *ast.SelectorExpr:
				s, ok := g.pass.TypesInfo.Selections[r]
				found = found || ok && s.Kind() == types.FieldVal && !isCancelNamed(s.Obj().Name())
			case *ast.StarExpr:
				found = true
			}
		}
		return true
	})
	return found
}

func (g *graph) derivedIfaceVars(body *ast.BlockStmt, n *node) map[types.Object]bool {
	pass := g.pass
	out := map[types.Object]bool{}
	ast.Inspect(body, func(x ast.Node) bool {
		if x, ok := x.(*ast.AssignStmt); ok {
			for i, rhs := range x.Rhs {
				if i >= len(x.Lhs) {
					continue
				}
				id, ok := x.Lhs[i].(*ast.Ident)
				if !ok {
					continue
				}
				obj := pass.TypesInfo.Defs[id]
				if obj == nil {
					continue
				}
				switch ast.Unparen(rhs).(type) {
				case *ast.SelectorExpr:
					sel := ast.Unparen(rhs).(*ast.SelectorExpr)
					if s, ok := pass.TypesInfo.Selections[sel]; ok && s.Kind() == types.FieldVal {
						out[obj] = true
					}
				case *ast.Ident:
					other := pass.TypesInfo.ObjectOf(ast.Unparen(rhs).(*ast.Ident))
					if other != nil {
						for m := n; m != nil; m = m.owner {
							if m.params[other] {
								out[obj] = true
							}
						}
					}
				case *ast.IndexExpr:
					idx := ast.Unparen(rhs).(*ast.IndexExpr)
					if _, isMap := underlyingMap(pass.TypesInfo.TypeOf(idx.X)); isMap {
						out[obj] = true
					}
				}
			}
		}
		return true
	})
	return out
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
			if !g.hot[n] || g.protected(n) {
				continue
			}
			if c.asyncOnly && !g.async[n] {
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
	if call, ok := ast.Unparen(loop.Cond).(*ast.CallExpr); ok && loop.Cond != nil {
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && readMethodName.MatchString(sel.Sel.Name) {
			return true
		}
	}
	reads := false
	ast.Inspect(loop.Body, func(y ast.Node) bool {
		switch y := y.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ExprStmt:
			if u, ok := ast.Unparen(y.X).(*ast.UnaryExpr); ok && isReceive(u) && isTimerChan(pass, u.X) {
				reads = true
			}
		case *ast.AssignStmt:
			for _, rhs := range y.Rhs {
				if u, ok := ast.Unparen(rhs).(*ast.UnaryExpr); ok && isReceive(u) {
					reads = true
				}
				if call, ok := ast.Unparen(rhs).(*ast.CallExpr); ok {
					if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && readMethodName.MatchString(sel.Sel.Name) {
						reads = true
					}
				}
			}
		case *ast.SelectStmt:
			reads = true
		}
		return !reads
	})
	return reads
}

func isTimerChan(pass *analysis.Pass, e ast.Expr) bool {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "C" {
		return false
	}
	t := pass.TypesInfo.TypeOf(sel.X)
	if t == nil {
		return false
	}
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	return astx.IsNamed(t, "time", "Ticker") || astx.IsNamed(t, "time", "Timer")
}

func isReceive(u *ast.UnaryExpr) bool { return u.Op.String() == "<-" }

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
	if isHandlerType(t) || isCancelFunc(t) || isClockType(t) || isPrintfType(t) || isLoggerAccessor(t) {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

func isPrintfType(t types.Type) bool {
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || !sig.Variadic() || sig.Params().Len() != 2 || sig.Results().Len() != 0 {
		return false
	}
	if !astx.IsString(sig.Params().At(0).Type()) {
		return false
	}
	sl, ok := sig.Params().At(1).Type().Underlying().(*types.Slice)
	if !ok {
		return false
	}
	e, ok := sl.Elem().Underlying().(*types.Interface)
	return ok && e.Empty()
}

func isLoggerAccessor(t types.Type) bool {
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || sig.Params().Len() != 0 || sig.Results().Len() != 1 {
		return false
	}
	ptr, ok := sig.Results().At(0).Type().(*types.Pointer)
	return ok && astx.IsNamed(ptr.Elem(), "log/slog", "Logger")
}

func isClockType(t types.Type) bool {
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || sig.Params().Len() != 0 || sig.Results().Len() != 1 {
		return false
	}
	return astx.IsNamed(sig.Results().At(0).Type(), "time", "Time")
}

func isHandlerType(t types.Type) bool {
	if n, ok := t.(*types.Named); ok {
		obj := n.Obj()
		if obj.Pkg() != nil && obj.Pkg().Path() == "net/http" && obj.Name() == "HandlerFunc" {
			return true
		}
	}
	sig, ok := t.Underlying().(*types.Signature)
	if !ok {
		return false
	}
	return isHandlerShape(sig)
}

func isHandlerShape(sig *types.Signature) bool {
	if sig.Params().Len() != 2 || sig.Results().Len() != 0 {
		return false
	}
	p0, p1 := sig.Params().At(0), sig.Params().At(1)
	if !astx.IsNamed(p0.Type(), "net/http", "ResponseWriter") {
		return false
	}
	ptr, ok := p1.Type().(*types.Pointer)
	if !ok {
		return false
	}
	return astx.IsNamed(ptr.Elem(), "net/http", "Request")
}

func isCancelFunc(t types.Type) bool {
	return astx.IsNamed(t, "context", "CancelFunc")
}

func isAfterFunc(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	pkg, ok := pass.TypesInfo.Uses[id].(*types.PkgName)
	return ok && pkg.Imported().Path() == "time" && sel.Sel.Name == "AfterFunc"
}

var clientSendMethods = map[string]bool{"Do": true, "Get": true, "Post": true, "Head": true, "PostForm": true}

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
	rs, ok := g.pass.TypesInfo.Selections[recv]
	if !ok || rs.Kind() != types.FieldVal {
		return false
	}
	v, ok := rs.Obj().(*types.Var)
	return ok && g.hostClients[v]
}

func isHTTPClient(t types.Type) bool {
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	return astx.IsNamed(t, "net/http", "Client")
}

func hostClientFields(pass *analysis.Pass) map[*types.Var]bool {
	out := map[*types.Var]bool{}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if gd, ok := d.(*ast.GenDecl); ok {
				ast.Inspect(gd, func(x ast.Node) bool {
					if fld, ok := x.(*ast.Field); ok {
						for _, name := range fld.Names {
							if v, ok := pass.TypesInfo.Defs[name].(*types.Var); ok && v.IsField() && v.Exported() && isHTTPClient(v.Type()) {
								out[v] = true
							}
						}
					}
					return true
				})
				continue
			}
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(x ast.Node) bool {
				switch x := x.(type) {
				case *ast.CompositeLit:
					for _, el := range x.Elts {
						kv, ok := el.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						id, ok := kv.Key.(*ast.Ident)
						if !ok {
							continue
						}
						if v, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok && v.IsField() && isHTTPClient(v.Type()) && !builtClient(pass, fd.Body, kv.Value, 0) {
							out[v] = true
						}
					}
				case *ast.AssignStmt:
					if len(x.Lhs) != len(x.Rhs) {
						return true
					}
					for i, lhs := range x.Lhs {
						sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
						if !ok {
							continue
						}
						rs, ok := pass.TypesInfo.Selections[sel]
						if !ok || rs.Kind() != types.FieldVal {
							continue
						}
						if v, ok := rs.Obj().(*types.Var); ok && isHTTPClient(v.Type()) && !builtClient(pass, fd.Body, x.Rhs[i], 0) {
							out[v] = true
						}
					}
				}
				return true
			})
		}
	}
	return out
}

func builtClient(pass *analysis.Pass, body *ast.BlockStmt, e ast.Expr, depth int) bool {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = ast.Unparen(u.X)
	}
	switch e := e.(type) {
	case *ast.CompositeLit:
		return isHTTPClient(pass.TypesInfo.TypeOf(e))
	case *ast.SelectorExpr:
		obj, ok := pass.TypesInfo.ObjectOf(e.Sel).(*types.Var)
		return ok && obj.Pkg() != nil && obj.Pkg().Path() == "net/http" && obj.Name() == "DefaultClient"
	case *ast.Ident:
		if e.Name == "nil" {
			return true
		}
		v, ok := pass.TypesInfo.ObjectOf(e).(*types.Var)
		if !ok || v.IsField() || depth > 2 || v.Pkg() == nil || v.Parent() == v.Pkg().Scope() {
			return false
		}
		srcs := 0
		allBuilt := true
		ast.Inspect(body, func(x ast.Node) bool {
			switch x := x.(type) {
			case *ast.AssignStmt:
				for i, lhs := range x.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok || pass.TypesInfo.ObjectOf(id) != v {
						continue
					}
					srcs++
					if len(x.Lhs) != len(x.Rhs) {
						allBuilt = false
						continue
					}
					allBuilt = allBuilt && builtClient(pass, body, x.Rhs[i], depth+1)
				}
			case *ast.ValueSpec:
				for i, name := range x.Names {
					if pass.TypesInfo.ObjectOf(name) == v && i < len(x.Values) {
						srcs++
						allBuilt = allBuilt && builtClient(pass, body, x.Values[i], depth+1)
					}
				}
			}
			return true
		})
		return srcs > 0 && allBuilt
	}
	return false
}
