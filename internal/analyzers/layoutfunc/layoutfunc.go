// Package layoutfunc reports a route-state read lexically inside a layout build
// (an app.LayoutFunc body) and outside a RouteArea closure: app.MatchFromContext,
// Match.Param, Match.Path, route.From, app.RequestFromContext,
// app.QueryFromContext, and Key.Get of a key whose resolver in this package
// reads the query or the request. A build's markup is static chrome a partial
// never refreshes; take the state from l.RouteArea's fn or bind route.* signals.
package layoutfunc

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "layoutfunc",
	Doc:  "flags app.MatchFromContext / Match.Param / Match.Path / route.From / app.RequestFromContext / app.QueryFromContext, and Key.Get of a resolver that reads the query, inside a LayoutFunc body and outside a RouteArea closure: the build's markup is static chrome a partial never refreshes, so request-derived chrome goes stale after the first navigation",
	Run:  run,
}

var moduleFlag *string

func init() {
	moduleFlag = Analyzer.Flags.String("module", "", "module path override when the driver reports no module (test fixtures)")
}

const finding = "layout build reads route state outside a RouteArea: the build's markup is static chrome a partial never refreshes, so it goes stale after the first navigation — take the state from l.RouteArea's fn or bind route.* signals"

const queryFinding = "layout build reads a resolver that reads the URL query outside a RouteArea: the build's markup is static chrome a partial never refreshes, so a kept layer keeps the old query's content — read the key inside l.RouteArea's fn"

func run(pass *analysis.Pass) (any, error) {
	mod := *moduleFlag
	if mod == "" && pass.Module != nil {
		mod = pass.Module.Path
	}
	if mod == "" {
		return nil, nil
	}
	w := &walker{
		pass:        pass,
		appPath:     mod + "/core-ui/app",
		routePath:   mod + "/core-ui/route",
		decls:       map[token.Pos][]declEntry{},
		directBlock: map[ast.Node]*ast.BlockStmt{},
		areaBodies:  map[ast.Node]bool{},
		queryKeys:   map[types.Object]bool{},
		walked:      map[ast.Node]bool{},
	}
	w.indexDeclarations()
	w.collectAreaClosures()
	w.pruneChromeCalledAreas()
	w.collectQueryResolvers()
	w.walkFiles()
	return nil, nil
}

type declEntry struct {
	pos     token.Pos // position where this definition takes effect
	evalPos token.Pos // position where the RHS expression is evaluated
	node    ast.Node
	block   *ast.BlockStmt
}

type walker struct {
	pass        *analysis.Pass
	appPath     string
	routePath   string
	decls       map[token.Pos][]declEntry
	directBlock map[ast.Node]*ast.BlockStmt
	loops       []ast.Node
	funcs       []ast.Node
	areaBodies  map[ast.Node]bool
	queryKeys   map[types.Object]bool
	walked      map[ast.Node]bool
}

func (w *walker) addDecl(pos token.Pos, entry declEntry) {
	for _, existing := range w.decls[pos] {
		if existing.pos == entry.pos && existing.node == entry.node {
			return
		}
	}
	w.decls[pos] = append(w.decls[pos], entry)
}

func (w *walker) indexDeclarations() {
	for _, f := range w.pass.Files {
		if pathflow.IsTestFile(w.pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				w.addDecl(fd.Name.Pos(), declEntry{pos: fd.Pos(), evalPos: fd.Pos(), node: fd})
			}
		}
		ast.Inspect(f, w.indexNodeDecl)
	}
}

func (w *walker) indexNodeDecl(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.FuncDecl, *ast.FuncLit:
		w.funcs = append(w.funcs, n)
	case *ast.BlockStmt:
		w.recordBlockStmts(n)
	case *ast.ForStmt, *ast.RangeStmt:
		w.loops = append(w.loops, n)
	case *ast.ValueSpec:
		w.indexValueSpec(n)
	case *ast.AssignStmt:
		w.indexAssignStmt(n)
	}
	return true
}

func (w *walker) recordBlockStmts(blk *ast.BlockStmt) {
	for _, stmt := range blk.List {
		switch s := stmt.(type) {
		case *ast.AssignStmt:
			w.directBlock[s] = blk
		case *ast.DeclStmt:
			if gd, ok := s.Decl.(*ast.GenDecl); ok {
				for _, spec := range gd.Specs {
					w.directBlock[spec] = blk
				}
			}
		}
	}
}

func (w *walker) indexValueSpec(vs *ast.ValueSpec) {
	blk := w.directBlock[vs]
	for i, name := range vs.Names {
		if i >= len(vs.Values) {
			continue
		}
		if expr := indexableRHS(vs.Values[i]); expr != nil {
			w.addDecl(name.Pos(), declEntry{pos: vs.End(), evalPos: vs.Pos(), node: expr, block: blk})
		}
	}
}

func (w *walker) indexAssignStmt(assign *ast.AssignStmt) {
	if assign.Tok != token.DEFINE && assign.Tok != token.ASSIGN {
		return
	}
	blk := w.directBlock[assign]
	for i, rhs := range assign.Rhs {
		if i >= len(assign.Lhs) {
			break
		}
		id, ok := assign.Lhs[i].(*ast.Ident)
		if !ok {
			continue
		}
		expr := indexableRHS(rhs)
		if expr == nil {
			continue
		}
		if obj := w.pass.TypesInfo.ObjectOf(id); obj != nil {
			w.addDecl(obj.Pos(), declEntry{pos: assign.End(), evalPos: assign.Pos(), node: expr, block: blk})
		}
	}
}

func (w *walker) pruneChromeCalledAreas() {
	for w.pruneChromeCalledAreasPass() {
	}
}

func (w *walker) pruneChromeCalledAreasPass() bool {
	removed := false
	for _, f := range w.pass.Files {
		if pathflow.IsTestFile(w.pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if w.areaBodies[n] {
				return false
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if w.unexemptBodies(w.resolveFnsAt(call.Fun, call.Pos())) {
				removed = true
			}
			return true
		})
	}
	return removed
}

func (w *walker) unexemptBodies(bodies []ast.Node) bool {
	removed := false
	for _, body := range bodies {
		if w.areaBodies[body] {
			delete(w.areaBodies, body)
			removed = true
		}
	}
	return removed
}

func indexableRHS(rhs ast.Expr) ast.Expr {
	expr := ast.Unparen(rhs)
	switch expr.(type) {
	case *ast.FuncLit, *ast.Ident, *ast.SelectorExpr:
		return expr
	}
	return nil
}

func (w *walker) collectAreaClosures() {
	for _, f := range w.pass.Files {
		if pathflow.IsTestFile(w.pass, f) {
			continue
		}
		ast.Inspect(f, w.recordAreaClosure)
	}
}

func (w *walker) recordAreaClosure(n ast.Node) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) < 2 {
		return true
	}
	if fn, ok := w.appFn(call.Fun); ok && isRouteAreaMethodName(fn.Name()) {
		for _, body := range w.resolveFnsAt(call.Args[len(call.Args)-1], call.Pos()) {
			w.areaBodies[body] = true
		}
	}
	return true
}

func isRouteAreaMethodName(name string) bool {
	return name == "RouteArea" || name == "RouteAreaNode"
}

func (w *walker) collectQueryResolvers() {
	for _, f := range w.pass.Files {
		if pathflow.IsTestFile(w.pass, f) {
			continue
		}
		ast.Inspect(f, w.recordQueryResolver)
	}
}

func (w *walker) recordQueryResolver(n ast.Node) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return true
	}
	key, ok := w.keyMethod(call, "From")
	if !ok {
		return true
	}
	for _, body := range w.resolveFnsAt(call.Args[0], call.Pos()) {
		if w.readsRequest(body) {
			w.queryKeys[key] = true
			break
		}
	}
	return true
}

func (w *walker) keyMethod(call *ast.CallExpr, name string) (types.Object, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return nil, false
	}
	fn, ok := w.appFn(sel)
	if !ok {
		return nil, false
	}
	recv := fn.Type().(*types.Signature).Recv()
	if recv == nil {
		return nil, false
	}
	t := recv.Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if named, ok := t.(*types.Named); !ok || named.Obj().Name() != "Key" {
		return nil, false
	}
	var obj types.Object
	switch x := sel.X.(type) {
	case *ast.Ident:
		obj = w.pass.TypesInfo.Uses[x]
	case *ast.SelectorExpr:
		obj = w.pass.TypesInfo.Uses[x.Sel]
	}
	return obj, obj != nil
}

func (w *walker) readsRequest(body ast.Node) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if fn, ok := w.appFn(call.Fun); ok && (fn.Name() == "QueryFromContext" || fn.Name() == "RequestFromContext") {
				found = true
			}
		}
		return !found
	})
	return found
}

func (w *walker) walkFiles() {
	for _, f := range w.pass.Files {
		if pathflow.IsTestFile(w.pass, f) {
			continue
		}
		ast.Inspect(f, w.walkFileNode)
	}
}

func (w *walker) walkFileNode(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.CallExpr:
		w.walkCallExpr(n)
	case *ast.GenDecl:
		w.walkGenDecl(n)
	case *ast.AssignStmt:
		w.walkAssignStmt(n)
	}
	return true
}

func (w *walker) walkCallExpr(n *ast.CallExpr) {
	if fn, ok := w.appFn(n.Fun); ok && isLayoutConstructorName(fn.Name()) && len(n.Args) >= 3 {
		w.walkBuilds(w.resolveFnsAt(n.Args[2], n.Pos()))
		return
	}
	if !w.isLayoutFuncConversion(n) {
		return
	}
	for _, a := range n.Args {
		w.walkBuilds(w.resolveFnsAt(a, n.Pos()))
	}
}

func isLayoutConstructorName(name string) bool {
	return name == "NewLayout" || name == "NewNodeLayout"
}

func (w *walker) walkGenDecl(n *ast.GenDecl) {
	for _, s := range n.Specs {
		vs, ok := s.(*ast.ValueSpec)
		if !ok || len(vs.Values) == 0 || !w.isLayoutFuncNamed(vs.Type) {
			continue
		}
		for _, v := range vs.Values {
			w.walkBuilds(w.resolveFnsAt(v, vs.Pos()))
		}
	}
}

func (w *walker) walkAssignStmt(n *ast.AssignStmt) {
	for i, rhs := range n.Rhs {
		if i >= len(n.Lhs) {
			break
		}
		if w.isLayoutFuncType(w.typeOf(n.Lhs[i])) {
			w.walkBuilds(w.resolveFnsAt(rhs, n.Pos()))
		}
	}
}

func (w *walker) walkBuilds(roots []ast.Node) {
	for _, root := range roots {
		w.walkBuild(root)
	}
}

type declVisitKey struct {
	obj      token.Pos
	entryPos token.Pos
}

func (w *walker) resolveFnsAt(expr ast.Expr, usePos token.Pos) []ast.Node {
	return w.resolveFnsVisited(expr, usePos, nil)
}

func (w *walker) resolveFnsVisited(expr ast.Expr, usePos token.Pos, seen map[declVisitKey]bool) []ast.Node {
	switch e := ast.Unparen(expr).(type) {
	case *ast.FuncLit:
		return []ast.Node{e}
	case *ast.Ident:
		obj := w.pass.TypesInfo.ObjectOf(e)
		if obj == nil {
			return nil
		}
		return w.declBodies(obj, usePos, seen)
	case *ast.SelectorExpr:
		obj := w.pass.TypesInfo.Uses[e.Sel]
		if obj == nil {
			return nil
		}
		return w.declBodies(obj, usePos, seen)
	}
	return nil
}

func (w *walker) declBodies(obj types.Object, usePos token.Pos, seen map[declVisitKey]bool) []ast.Node {
	entries := w.reachingEntries(obj, usePos)
	if len(entries) == 0 {
		return nil
	}
	if seen == nil {
		seen = map[declVisitKey]bool{}
	}
	objPos := obj.Pos()
	var out []ast.Node
	for _, entry := range entries {
		key := declVisitKey{obj: objPos, entryPos: entry.pos}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = w.appendDeclBody(out, entry, seen)
		delete(seen, key)
	}
	return out
}

func (w *walker) reachingEntries(obj types.Object, usePos token.Pos) []declEntry {
	entries := w.decls[obj.Pos()]
	v, isVar := obj.(*types.Var)
	if len(entries) == 0 || !usePos.IsValid() || !isVar || v.Parent() == w.pass.Pkg.Scope() {
		return entries
	}
	declFn := w.enclosingFunc(obj.Pos())
	useFn := w.enclosingFunc(usePos)
	if declFn != useFn {
		return w.capturedReachingEntries(entries, declFn, usePos)
	}
	killPos := w.latestEnclosingAssign(entries, declFn, usePos)
	var out []declEntry
	for _, e := range entries {
		if w.enclosingFunc(e.evalPos) != declFn {
			out = append(out, e)
			continue
		}
		if e.pos < killPos {
			continue
		}
		if e.pos > usePos && !w.sameLoop(e.evalPos, usePos) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (w *walker) capturedReachingEntries(entries []declEntry, declFn ast.Node, usePos token.Pos) []declEntry {
	capPos := w.outerClosureInFunc(declFn, usePos)
	if !capPos.IsValid() {
		return entries
	}
	killPos := w.latestEnclosingAssign(entries, declFn, capPos)
	var out []declEntry
	for _, e := range entries {
		if w.enclosingFunc(e.evalPos) == declFn && e.pos < killPos {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (w *walker) outerClosureInFunc(declFn ast.Node, usePos token.Pos) token.Pos {
	if declFn == nil {
		return token.NoPos
	}
	var outer ast.Node
	for _, fn := range w.funcs {
		if fn == declFn || fn.Pos() <= declFn.Pos() || fn.End() > declFn.End() {
			continue
		}
		if fn.Pos() <= usePos && usePos <= fn.End() && (outer == nil || fn.Pos() < outer.Pos()) {
			outer = fn
		}
	}
	if outer == nil {
		return token.NoPos
	}
	return outer.Pos()
}

func (w *walker) enclosingFunc(pos token.Pos) ast.Node {
	var best ast.Node
	for _, fn := range w.funcs {
		if fn.Pos() <= pos && pos <= fn.End() {
			if best == nil || (fn.End()-fn.Pos()) < (best.End()-best.Pos()) {
				best = fn
			}
		}
	}
	return best
}

func (w *walker) latestEnclosingAssign(entries []declEntry, targetFn ast.Node, limitPos token.Pos) token.Pos {
	var killPos token.Pos
	for _, e := range entries {
		if e.block == nil || e.pos > limitPos || w.enclosingFunc(e.evalPos) != targetFn {
			continue
		}
		if e.block.Pos() <= limitPos && limitPos <= e.block.End() && e.pos > killPos {
			killPos = e.pos
		}
	}
	return killPos
}

func (w *walker) sameLoop(a, b token.Pos) bool {
	for _, lp := range w.loops {
		if lp.Pos() <= a && a <= lp.End() && lp.Pos() <= b && b <= lp.End() {
			return true
		}
	}
	return false
}

func (w *walker) appendDeclBody(out []ast.Node, entry declEntry, seen map[declVisitKey]bool) []ast.Node {
	switch d := entry.node.(type) {
	case *ast.FuncDecl:
		if d.Body != nil {
			return append(out, d)
		}
	case *ast.FuncLit:
		return append(out, d)
	case ast.Expr:
		return append(out, w.resolveFnsVisited(d, entry.evalPos, seen)...)
	}
	return out
}

func (w *walker) walkBuild(root ast.Node) {
	if root == nil || w.walked[root] {
		return
	}
	w.walked[root] = true
	ast.Inspect(root, w.inspectBuildNode)
}

func (w *walker) inspectBuildNode(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.FuncLit:
		return !w.areaBodies[n]
	case *ast.CallExpr:
		w.checkBuildCall(n)
	case *ast.SelectorExpr:
		w.checkBuildSelector(n)
	}
	return true
}

func (w *walker) checkBuildCall(n *ast.CallExpr) {
	if fn, ok := w.appFn(n.Fun); ok {
		switch fn.Name() {
		case "MatchFromContext", "RequestFromContext", "QueryFromContext":
			w.pass.Reportf(n.Pos(), "%s", finding)
		case "Get":
			if key, ok := w.keyMethod(n, "Get"); ok && w.queryKeys[key] {
				w.pass.Reportf(n.Pos(), "%s", queryFinding)
			}
		}
		return
	}
	if fn, ok := w.routeFn(n.Fun); ok && fn.Name() == "From" {
		w.pass.Reportf(n.Pos(), "%s", finding)
	}
}

func (w *walker) checkBuildSelector(n *ast.SelectorExpr) {
	if n.Sel.Name != "Param" && n.Sel.Name != "Path" {
		return
	}
	named, ok := w.typeOf(n.X).(*types.Named)
	if !ok || named.Obj() == nil {
		return
	}
	p := named.Obj().Pkg()
	if p != nil && p.Path() == w.appPath && named.Obj().Name() == "Match" {
		w.pass.Reportf(n.Pos(), "%s", finding)
	}
}

func (w *walker) appFn(expr ast.Expr) (*types.Func, bool) {
	fn, path, ok := w.fnIn(expr)
	return fn, ok && path == w.appPath
}

func (w *walker) routeFn(expr ast.Expr) (*types.Func, bool) {
	fn, path, ok := w.fnIn(expr)
	return fn, ok && path == w.routePath
}

func (w *walker) fnIn(expr ast.Expr) (*types.Func, string, bool) {
	var obj types.Object
	switch e := expr.(type) {
	case *ast.Ident:
		obj = w.pass.TypesInfo.Uses[e]
	case *ast.SelectorExpr:
		obj = w.pass.TypesInfo.Uses[e.Sel]
	default:
		return nil, "", false
	}
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return nil, "", false
	}
	return fn, fn.Pkg().Path(), true
}

func (w *walker) isLayoutFuncConversion(call *ast.CallExpr) bool {
	var obj types.Object
	switch e := call.Fun.(type) {
	case *ast.Ident:
		obj = w.pass.TypesInfo.Uses[e]
	case *ast.SelectorExpr:
		obj = w.pass.TypesInfo.Uses[e.Sel]
	default:
		return false
	}
	if obj == nil {
		return false
	}
	p := obj.Pkg()
	return p != nil && p.Path() == w.appPath && isLayoutFuncName(obj.Name())
}

func isLayoutFuncName(name string) bool {
	return name == "LayoutFunc" || name == "NodeLayoutFunc"
}

func (w *walker) isLayoutFuncNamed(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	return w.isLayoutFuncType(w.typeOf(expr))
}

func (w *walker) isLayoutFuncType(t types.Type) bool {
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil {
		return false
	}
	p := named.Obj().Pkg()
	return p != nil && p.Path() == w.appPath && isLayoutFuncName(named.Obj().Name())
}

func (w *walker) typeOf(expr ast.Expr) types.Type {
	if tv, ok := w.pass.TypesInfo.Types[expr]; ok {
		return tv.Type
	}
	return nil
}
