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
		pass:       pass,
		appPath:    mod + "/core-ui/app",
		routePath:  mod + "/core-ui/route",
		decls:      map[token.Pos]ast.Node{},
		areaBodies: map[ast.Node]bool{},
		queryKeys:  map[types.Object]bool{},
	}
	w.indexDeclarations()
	w.collectAreaClosures()
	w.collectQueryResolvers()
	w.walkFiles()
	return nil, nil
}

type walker struct {
	pass       *analysis.Pass
	appPath    string
	routePath  string
	decls      map[token.Pos]ast.Node
	areaBodies map[ast.Node]bool
	queryKeys  map[types.Object]bool
}

func (w *walker) indexDeclarations() {
	for _, f := range w.pass.Files {
		if pathflow.IsTestFile(w.pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				w.decls[fd.Name.Pos()] = fd
			}
		}
		ast.Inspect(f, w.indexNodeDecl)
	}
}

func (w *walker) indexNodeDecl(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.ValueSpec:
		w.indexValueSpec(n)
	case *ast.AssignStmt:
		w.indexAssignStmt(n)
	}
	return true
}

func (w *walker) indexValueSpec(vs *ast.ValueSpec) {
	for i, name := range vs.Names {
		if i >= len(vs.Values) {
			continue
		}
		switch rhs := ast.Unparen(vs.Values[i]).(type) {
		case *ast.FuncLit:
			w.decls[name.Pos()] = rhs
		case *ast.Ident, *ast.SelectorExpr:
			w.decls[name.Pos()] = rhs
		}
	}
}

func (w *walker) indexAssignStmt(assign *ast.AssignStmt) {
	for i, rhs := range assign.Rhs {
		if i >= len(assign.Lhs) {
			break
		}
		id, ok := assign.Lhs[i].(*ast.Ident)
		if !ok {
			continue
		}
		expr := ast.Unparen(rhs)
		if !isIndexableAssignRHS(assign.Tok, expr) {
			continue
		}
		if _, clash := w.decls[id.Pos()]; !clash {
			w.decls[id.Pos()] = expr
		}
	}
}

func isIndexableAssignRHS(tok token.Token, expr ast.Expr) bool {
	switch expr.(type) {
	case *ast.FuncLit:
		return true
	case *ast.Ident, *ast.SelectorExpr:
		return tok == token.DEFINE
	}
	return false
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
		if body := w.resolveFn(call.Args[len(call.Args)-1]); body != nil {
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
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			key, ok := w.keyMethod(call, "From")
			if !ok {
				return true
			}
			if body := w.resolveFn(call.Args[0]); body != nil && w.readsRequest(body) {
				w.queryKeys[key] = true
			}
			return true
		})
	}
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
		w.walkBuild(w.resolveFn(n.Args[2]))
		return
	}
	if !w.isLayoutFuncConversion(n) {
		return
	}
	for _, a := range n.Args {
		w.walkBuild(w.resolveFn(a))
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
			w.walkBuild(w.resolveFn(v))
		}
	}
}

func (w *walker) walkAssignStmt(n *ast.AssignStmt) {
	for i, rhs := range n.Rhs {
		if i >= len(n.Lhs) {
			break
		}
		if w.isLayoutFuncType(w.typeOf(n.Lhs[i])) {
			w.walkBuild(w.resolveFn(rhs))
		}
	}
}

func (w *walker) resolveFn(expr ast.Expr) ast.Node {
	return w.resolveFnVisited(expr, nil)
}

func (w *walker) resolveFnVisited(expr ast.Expr, seen map[token.Pos]bool) ast.Node {
	switch e := ast.Unparen(expr).(type) {
	case *ast.FuncLit:
		return e
	case *ast.Ident:
		obj := w.pass.TypesInfo.Uses[e]
		if obj == nil {
			return nil
		}
		return w.declBody(obj, seen)
	case *ast.SelectorExpr:
		obj := w.pass.TypesInfo.Uses[e.Sel]
		if obj == nil {
			return nil
		}
		return w.declBody(obj, seen)
	}
	return nil
}

func (w *walker) declBody(obj types.Object, seen map[token.Pos]bool) ast.Node {
	pos := obj.Pos()
	if seen[pos] {
		return nil
	}
	decl, ok := w.decls[pos]
	if !ok {
		return nil
	}
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Body == nil {
			return nil
		}
		return d
	case *ast.FuncLit:
		return d
	case ast.Expr:
		if seen == nil {
			seen = map[token.Pos]bool{}
		}
		seen[pos] = true
		return w.resolveFnVisited(d, seen)
	}
	return nil
}

func (w *walker) walkBuild(root ast.Node) {
	if root == nil {
		return
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return !w.areaBodies[n]
		case *ast.CallExpr:
			if fn, ok := w.appFn(n.Fun); ok {
				switch fn.Name() {
				case "MatchFromContext", "RequestFromContext", "QueryFromContext":
					w.pass.Reportf(n.Pos(), "%s", finding)
				case "Get":
					if key, ok := w.keyMethod(n, "Get"); ok && w.queryKeys[key] {
						w.pass.Reportf(n.Pos(), "%s", queryFinding)
					}
				}
				return true
			}
			if fn, ok := w.routeFn(n.Fun); ok && fn.Name() == "From" {
				w.pass.Reportf(n.Pos(), "%s", finding)
			}
			return true
		case *ast.SelectorExpr:
			if n.Sel.Name == "Param" || n.Sel.Name == "Path" {
				if named, ok := w.typeOf(n.X).(*types.Named); ok && named.Obj() != nil {
					if p := named.Obj().Pkg(); p != nil && p.Path() == w.appPath && named.Obj().Name() == "Match" {
						w.pass.Reportf(n.Pos(), "%s", finding)
					}
				}
			}
			return true
		}
		return true
	})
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
