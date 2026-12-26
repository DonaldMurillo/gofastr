package analyzers

import (
	"go/ast"
	"go/token"
	"slices"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// Route is one statically discovered registration.
type Route struct {
	// Method is the HTTP verb exactly as written, case included.
	Method string
	// Pattern is the full path with any resolvable group prefix applied.
	Pattern string
	// RawPattern is the literal passed at the call site, before prefixing.
	RawPattern string
	// Group is the receiver identifier, "" for a direct router call.
	Group string
	// Guarded is true when the route's group was given access or middleware,
	// or its handler is wrapped in a guard (wrappedInGuard).
	Guarded bool
	// Handler is the handler expression, for evidence.
	Handler string
	// Screen marks an app.NewScreen route, matched by core-ui's router, where :id is native.
	Screen bool
	// Package is the import path of the registering package.
	Package string

	File string
	Line int
	Col  int
	Pos  token.Pos
}

// EntityDecl is one `app.Entity(...)` / `GroupEntity(...)` call.
type EntityDecl struct {
	Name  string
	Group string
	File  string
	Line  int
	Pos   token.Pos
}

// RouteTable is everything the static pass could learn about the app's
// surface. It is memoized on the pass, so the routing, permissions,
// testing, and guidance analyzers all read one traversal.
type RouteTable struct {
	Routes   []Route
	Entities []EntityDecl
	// Registered is true when at least one registration was found.
	Registered bool
}

var routeVerbs = map[string]string{
	"Get": "GET", "Post": "POST", "Put": "PUT",
	"Patch": "PATCH", "Delete": "DELETE",
	"GetFunc": "GET", "PostFunc": "POST", "PutFunc": "PUT",
	"PatchFunc": "PATCH", "DeleteFunc": "DELETE",
}

var mutatingMethods = map[string]bool{
	"POST": true, "PUT": true, "PATCH": true, "DELETE": true,
}

const routeTableKey = "analyzers.routetable"

// Routes returns the pass's route table, computing it at most once.
func Routes(p *contracts.Pass) *RouteTable {
	return p.Memo(routeTableKey, func() any { return buildRouteTable(p) }).(*RouteTable)
}

type routerScope struct {
	prefix  map[string]string
	guarded map[string]bool
	known   map[string]bool
}

func newRouterScope() *routerScope {
	return &routerScope{
		prefix:  map[string]string{},
		guarded: map[string]bool{},
		known:   map[string]bool{},
	}
}

func buildRouteTable(p *contracts.Pass) *RouteTable {
	table := &RouteTable{}
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		if !importsAny(file, "core/router", "framework/routegroup", "framework", "core-ui/app", "net/http") {
			continue
		}
		scope := newRouterScope()
		collectRouterIdents(file, importAliases(file), scope)
		collectRegistrations(p, f, file, scope, table)
	}
	sort.Slice(table.Routes, func(i, j int) bool {
		a, b := table.Routes[i], table.Routes[j]
		if a.Pattern != b.Pattern {
			return a.Pattern < b.Pattern
		}
		if a.Method != b.Method {
			return a.Method < b.Method
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return table
}

func collectRouterIdents(file *ast.File, aliases map[string]string, scope *routerScope) {
	ast.Inspect(file, func(n ast.Node) bool {
		var params *ast.FieldList
		switch v := n.(type) {
		case *ast.FuncDecl:
			params = v.Type.Params
		case *ast.FuncLit:
			params = v.Type.Params
		default:
			return true
		}
		if params == nil {
			return true
		}
		for _, field := range params.List {
			if !isRouterType(field.Type) {
				continue
			}
			for _, name := range field.Names {
				if name.Name != "_" {
					scope.known[name.Name] = true
				}
			}
		}
		return true
	})

	ast.Inspect(file, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		name, ok := assign.Lhs[0].(*ast.Ident)
		if !ok || name.Name == "_" {
			return true
		}
		for _, ctor := range []string{"New", "NewRouter"} {
			if _, isCtor := qualifiedCall(assign.Rhs[0], aliases, "core/router", ctor); isCtor {
				scope.known[name.Name] = true
				return true
			}
		}
		recv, method, call, ok := selectorCall(assign.Rhs[0])
		if !ok {
			return true
		}
		switch method {
		case "Router":
			scope.known[name.Name] = true
			scope.prefix[name.Name] = inheritedPrefix(scope, recv)
			scope.guarded[name.Name] = inheritedGuard(scope, recv)
		case "Group":
			if len(call.Args) == 0 {
				return true
			}
			prefix, litOK := stringLit(call.Args[0])
			if !litOK {
				prefix = ""
			}
			scope.known[name.Name] = true
			scope.prefix[name.Name] = joinPath(inheritedPrefix(scope, recv), prefix)
			scope.guarded[name.Name] = inheritedGuard(scope, recv) || len(call.Args) > 1
		}
		return true
	})
}

var routerTypeNames = map[string]bool{"Router": true, "RouteGroup": true}

func isRouterType(e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.StarExpr:
		return isRouterType(v.X)
	case *ast.SelectorExpr:
		return routerTypeNames[v.Sel.Name]
	case *ast.Ident:
		return routerTypeNames[v.Name]
	}
	return false
}

func inheritedPrefix(scope *routerScope, recv ast.Expr) string {
	if id, ok := recv.(*ast.Ident); ok {
		return scope.prefix[id.Name]
	}
	return ""
}

func inheritedGuard(scope *routerScope, recv ast.Expr) bool {
	if id, ok := recv.(*ast.Ident); ok {
		return scope.guarded[id.Name]
	}
	return false
}

func routerish(scope *routerScope, recv ast.Expr) (name string, prefix string, guarded bool, ok bool) {
	switch v := recv.(type) {
	case *ast.Ident:
		if scope.known[v.Name] {
			return v.Name, scope.prefix[v.Name], scope.guarded[v.Name], true
		}
	case *ast.CallExpr:
		inner, method, call, isSel := selectorCall(v)
		if !isSel {
			return "", "", false, false
		}
		switch method {
		case "Router":
			return exprText(recv), inheritedPrefix(scope, inner), inheritedGuard(scope, inner), true
		case "Group":
			pre := ""
			if len(call.Args) > 0 {
				pre, _ = stringLit(call.Args[0])
			}
			return exprText(recv),
				joinPath(inheritedPrefix(scope, inner), pre),
				inheritedGuard(scope, inner) || len(call.Args) > 1, true
		}
	}
	return "", "", false, false
}

func collectRegistrations(p *contracts.Pass, src contracts.SourceFile, file *ast.File, scope *routerScope, table *RouteTable) {
	imports := importAliases(file)
	screenPolicies, screenRegistered := collectScreenPolicies(file)
	ast.Inspect(file, func(n ast.Node) bool {
		recv, method, call, ok := selectorCall(n)
		if !ok {
			return true
		}
		switch method {
		case "Entity":
			appendEntity(p, table, src.Rel, call, 0)
		case "GroupEntity":
			appendEntity(p, table, src.Rel, call, 1)
		case "NewScreen":
			appendScreen(p, table, src, call, screenPolicies[call] || !screenRegistered[call])
		default:
			collectRoute(p, table, src, imports, scope, recv, method, call)
		}
		return true
	})
}

// appendEntity records the entity the call names in argument nameIdx, in the
// group named by the argument before it.
func appendEntity(p *contracts.Pass, table *RouteTable, rel string, call *ast.CallExpr, nameIdx int) {
	if len(call.Args) <= nameIdx {
		return
	}
	name, litOK := stringLit(call.Args[nameIdx])
	if !litOK {
		return
	}
	group := ""
	if nameIdx > 0 {
		group = exprText(call.Args[nameIdx-1])
	}
	table.Entities = append(table.Entities, EntityDecl{
		Name: name, Group: group, File: rel, Line: p.Position(call.Pos()).Line, Pos: call.Pos(),
	})
	table.Registered = true
}

func appendScreen(p *contracts.Pass, table *RouteTable, src contracts.SourceFile, call *ast.CallExpr, hasPolicy bool) {
	if len(call.Args) == 0 {
		return
	}
	pattern, litOK := stringLit(call.Args[0])
	if !litOK || !strings.HasPrefix(pattern, "/") {
		return
	}
	pos := p.Position(call.Pos())
	table.Routes = append(table.Routes, Route{
		Method: "GET", Pattern: pattern, RawPattern: pattern,
		Handler: exprText(call.Args[len(call.Args)-1]),
		File:    src.Rel, Line: pos.Line, Col: pos.Column, Pos: call.Pos(),
		Package: src.Package,
		Screen:  true,
		Guarded: hasPolicy,
	})
	table.Registered = true
}

type screenGroupState struct {
	screens map[string]*ast.CallExpr
	policy  map[string]bool
	known   map[string]bool
	parent  map[string]string
}

func newScreenGroupState() *screenGroupState {
	return &screenGroupState{
		screens: map[string]*ast.CallExpr{},
		policy:  map[string]bool{},
		known:   map[string]bool{},
		parent:  map[string]string{},
	}
}

func (g *screenGroupState) cloneExcluding(shadowed map[string]bool) *screenGroupState {
	out := newScreenGroupState()
	for k, v := range g.screens {
		if !shadowed[k] {
			out.screens[k] = v
		}
	}
	for k, v := range g.policy {
		if !shadowed[k] {
			out.policy[k] = v
		}
	}
	for k, v := range g.known {
		if !shadowed[k] {
			out.known[k] = v
		}
	}
	for k, v := range g.parent {
		if !shadowed[k] && !shadowed[v] {
			out.parent[k] = v
		}
	}
	return out
}

func (g *screenGroupState) drop(name string) {
	delete(g.screens, name)
	delete(g.policy, name)
	delete(g.known, name)
	delete(g.parent, name)
	for child, parent := range g.parent {
		if parent == name {
			delete(g.parent, child)
		}
	}
}

func (g *screenGroupState) propagate() {
	for changed := true; changed; {
		changed = false
		for child, parent := range g.parent {
			if g.policy[parent] && !g.policy[child] {
				g.policy[child] = true
				changed = true
			}
			if g.known[parent] && !g.known[child] {
				g.known[child] = true
				changed = true
			}
		}
	}
}

type lexicalStmtVisitor interface {
	cloneVisitor(conditional bool) lexicalStmtVisitor
	onDecl(*ast.DeclStmt)
	onAssign(*ast.AssignStmt)
	onRange(*ast.RangeStmt)
	onNode(ast.Node)
}

func walkLexicalStmts(v lexicalStmtVisitor, stmts []ast.Stmt) {
	for _, stmt := range stmts {
		walkLexicalStmt(v, stmt)
	}
}

func walkLexicalStmt(v lexicalStmtVisitor, stmt ast.Stmt) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		walkLexicalStmts(v.cloneVisitor(false), s.List)
	case *ast.DeclStmt:
		v.onDecl(s)
	case *ast.AssignStmt:
		v.onAssign(s)
	case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		walkLexicalControlStmt(v.cloneVisitor(true), s)
	case *ast.CaseClause:
		walkLexicalExprs(v, s.List)
		walkLexicalStmts(v.cloneVisitor(true), s.Body)
	case *ast.CommClause:
		child := v.cloneVisitor(true)
		walkLexicalStmt(child, s.Comm)
		walkLexicalStmts(child, s.Body)
	default:
		v.onNode(s)
	}
}

func walkLexicalControlStmt(child lexicalStmtVisitor, stmt ast.Stmt) {
	switch s := stmt.(type) {
	case *ast.IfStmt:
		walkLexicalStmt(child, s.Init)
		child.onNode(s.Cond)
		walkLexicalStmt(child, s.Body)
		walkLexicalStmt(child, s.Else)
	case *ast.ForStmt:
		walkLexicalStmt(child, s.Init)
		child.onNode(s.Cond)
		walkLexicalStmt(child, s.Post)
		walkLexicalStmt(child, s.Body)
	case *ast.RangeStmt:
		child.onNode(s.X)
		child.onRange(s)
		walkLexicalStmt(child, s.Body)
	case *ast.SwitchStmt:
		walkLexicalStmt(child, s.Init)
		child.onNode(s.Tag)
		walkLexicalStmt(child, s.Body)
	case *ast.TypeSwitchStmt:
		walkLexicalStmt(child, s.Init)
		walkLexicalStmt(child, s.Assign)
		walkLexicalStmt(child, s.Body)
	case *ast.SelectStmt:
		walkLexicalStmt(child, s.Body)
	}
}

func walkLexicalExprs(v lexicalStmtVisitor, exprs []ast.Expr) {
	for _, e := range exprs {
		v.onNode(e)
	}
}

func collectScreenPolicies(file *ast.File) (policies, registered map[*ast.CallExpr]bool) {
	policies = map[*ast.CallExpr]bool{}
	registered = map[*ast.CallExpr]bool{}
	pkgGroups := collectPkgScreenGroups(file)
	markChainedScreenPolicies(file, policies)
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				w := &screenScopeWalker{
					state:      pkgGroups.cloneExcluding(funcSigShadows(d.Recv, d.Type)),
					policies:   policies,
					registered: registered,
				}
				walkLexicalStmts(w, d.Body.List)
			}
		case *ast.GenDecl:
			inspectGenDeclScreenLits(d, pkgGroups, policies, registered)
		}
	}
	return policies, registered
}

func inspectGenDeclScreenLits(
	gd *ast.GenDecl,
	pkgGroups *screenGroupState,
	policies, registered map[*ast.CallExpr]bool,
) {
	ast.Inspect(gd, func(n ast.Node) bool {
		fl, ok := n.(*ast.FuncLit)
		if !ok {
			return true
		}
		if fl.Body != nil {
			w := &screenScopeWalker{
				state:      pkgGroups.cloneExcluding(funcSigShadows(nil, fl.Type)),
				policies:   policies,
				registered: registered,
			}
			walkLexicalStmts(w, fl.Body.List)
		}
		return false
	})
}

type screenScopeWalker struct {
	outer       *screenScopeWalker
	declared    map[string]bool
	conditional bool
	state       *screenGroupState
	policies    map[*ast.CallExpr]bool
	registered  map[*ast.CallExpr]bool
}

func (w *screenScopeWalker) cloneVisitor(conditional bool) lexicalStmtVisitor {
	child := w.cloneExcluding(nil)
	child.outer = w
	child.declared = map[string]bool{}
	child.conditional = conditional
	return child
}

func (w *screenScopeWalker) cloneExcluding(shadowed map[string]bool) *screenScopeWalker {
	return &screenScopeWalker{
		state:      w.state.cloneExcluding(shadowed),
		policies:   w.policies,
		registered: w.registered,
	}
}

func (w *screenScopeWalker) onRange(rs *ast.RangeStmt) {
	w.bindExprs(rs.Tok, []ast.Expr{rs.Key, rs.Value}, nil)
}

func (w *screenScopeWalker) onDecl(ds *ast.DeclStmt) {
	gd, ok := ds.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		walkLexicalExprs(w, vs.Values)
		w.bindValueSpec(vs)
	}
}

func (w *screenScopeWalker) bindValueSpec(vs *ast.ValueSpec) {
	for i, id := range vs.Names {
		if id.Name == "_" {
			continue
		}
		w.bind(id.Name, token.DEFINE, vs.Values, i)
	}
}

func (w *screenScopeWalker) onAssign(as *ast.AssignStmt) {
	walkLexicalExprs(w, as.Rhs)
	w.bindExprs(as.Tok, as.Lhs, as.Rhs)
}

func (w *screenScopeWalker) bindExprs(tok token.Token, lhs, rhs []ast.Expr) {
	for i, e := range lhs {
		if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
			w.bind(id.Name, tok, rhs, i)
		}
	}
}

func (w *screenScopeWalker) bind(name string, tok token.Token, rhs []ast.Expr, i int) {
	w.state.drop(name)
	if i < len(rhs) {
		recordScreenBinding(name, rhs[i], w.state)
		w.state.propagate()
	}
	if tok == token.DEFINE && w.outer != nil {
		w.declared[name] = true
	}
	for scope := w; scope.outer != nil && !scope.declared[name]; scope = scope.outer {
		dst := scope.outer.state
		if scope.conditional && dst.known[name] && !dst.policy[name] {
			break
		}
		dst.drop(name)
		dst.known[name] = w.state.known[name]
		dst.policy[name] = w.state.policy[name]
		dst.screens[name] = w.state.screens[name]
	}
}

func (w *screenScopeWalker) onNode(root ast.Node) {
	if root == nil {
		return
	}
	ast.Inspect(root, func(n ast.Node) bool {
		if fl, ok := n.(*ast.FuncLit); ok {
			if fl.Body != nil {
				walkLexicalStmts(w.cloneExcluding(funcSigShadows(nil, fl.Type)), fl.Body.List)
			}
			return false
		}
		recv, method, call, ok := selectorCall(n)
		if !ok {
			return true
		}
		recordScreenCallInScope(recv, method, call, w.state, w.policies, w.registered)
		return true
	})
}

func recordScreenCallInScope(
	recv ast.Expr,
	method string,
	call *ast.CallExpr,
	state *screenGroupState,
	policies, registered map[*ast.CallExpr]bool,
) {
	if method == "WithPolicy" && hasNonNilPolicyArg(call.Args) {
		recordWithPolicyInScope(recv, state, policies)
		return
	}
	if len(call.Args) < 1 {
		return
	}
	root := resolveScreenExpr(call.Args[0], state.screens)
	if root == nil {
		return
	}
	switch method {
	case "RegisterScreen":
		registered[root] = true
	case "Screen":
		if exprHasGroupPolicy(recv, state.policy) {
			policies[root] = true
			registered[root] = true
		} else if exprHasKnownGroupOrigin(recv, state.known) {
			registered[root] = true
		}
	}
}

func recordWithPolicyInScope(
	recv ast.Expr,
	state *screenGroupState,
	policies map[*ast.CallExpr]bool,
) {
	if root := lookupScreenVar(recv, state.screens); root != nil {
		policies[root] = true
	}
	if id, ok := unparen(recv).(*ast.Ident); ok {
		state.policy[id.Name] = true
		state.known[id.Name] = true
		state.propagate()
	}
}

func resolveScreenExpr(e ast.Expr, screenVars map[string]*ast.CallExpr) *ast.CallExpr {
	if root := rootNewScreenCall(e); root != nil {
		return root
	}
	return lookupScreenVar(e, screenVars)
}

func collectPkgScreenGroups(file *ast.File) *screenGroupState {
	state := newScreenGroupState()
	pkgVars := map[string]bool{}
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		recordPkgGroupVarDecl(gd, pkgVars, state)
	}
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		w := &pkgGroupWriteWalker{
			shadows: funcSigShadows(fd.Recv, fd.Type),
			pkgVars: pkgVars,
			state:   state,
		}
		walkLexicalStmts(w, fd.Body.List)
	}
	state.propagate()
	return state
}

type pkgGroupWriteWalker struct {
	shadows map[string]bool
	pkgVars map[string]bool
	state   *screenGroupState
}

func (w *pkgGroupWriteWalker) cloneVisitor(_ bool) lexicalStmtVisitor {
	return &pkgGroupWriteWalker{
		shadows: cloneBoolMap(w.shadows),
		pkgVars: w.pkgVars,
		state:   w.state,
	}
}

func (w *pkgGroupWriteWalker) onRange(rs *ast.RangeStmt) {
	if rs.Tok == token.DEFINE {
		addAssignedIdents([]ast.Expr{rs.Key, rs.Value}, w.shadows)
	}
}

func (w *pkgGroupWriteWalker) onDecl(ds *ast.DeclStmt) {
	gd, ok := ds.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		walkLexicalExprs(w, vs.Values)
		addIdentSlice(vs.Names, w.shadows)
	}
}

func (w *pkgGroupWriteWalker) onAssign(as *ast.AssignStmt) {
	walkLexicalExprs(w, as.Rhs)
	if as.Tok == token.DEFINE {
		addAssignedIdents(as.Lhs, w.shadows)
		return
	}
	if name, rhs, ok := singleIdentAssign(as); ok && w.pkgVars[name] && !w.shadows[name] {
		w.state.drop(name)
		recordScreenBinding(name, rhs, w.state)
	}
}

func (w *pkgGroupWriteWalker) onNode(root ast.Node) {
	if root == nil {
		return
	}
	ast.Inspect(root, func(n ast.Node) bool {
		if fl, ok := n.(*ast.FuncLit); ok {
			if fl.Body != nil {
				child := w.cloneVisitor(false).(*pkgGroupWriteWalker)
				for name := range funcSigShadows(nil, fl.Type) {
					child.shadows[name] = true
				}
				walkLexicalStmts(child, fl.Body.List)
			}
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			recordGroupWithPolicyCall(call, w.pkgVars, w.shadows, w.state)
		}
		return true
	})
}

func recordPkgGroupVarDecl(gd *ast.GenDecl, pkgVars map[string]bool, state *screenGroupState) {
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, id := range vs.Names {
			if id.Name == "_" {
				continue
			}
			pkgVars[id.Name] = true
			if i < len(vs.Values) {
				recordScreenBinding(id.Name, vs.Values[i], state)
			}
		}
	}
}

func recordGroupWithPolicyCall(call *ast.CallExpr, allow, shadowed map[string]bool, state *screenGroupState) {
	recv, method, _, ok := selectorCall(call)
	if !ok || method != "WithPolicy" || !hasNonNilPolicyArg(call.Args) {
		return
	}
	id, ok := unparen(recv).(*ast.Ident)
	if !ok || shadowed[id.Name] || (allow != nil && !allow[id.Name]) {
		return
	}
	state.policy[id.Name] = true
	state.known[id.Name] = true
}

func addIdentSlice(ids []*ast.Ident, dst map[string]bool) {
	for _, id := range ids {
		if id.Name != "_" {
			dst[id.Name] = true
		}
	}
}

func addAssignedIdents(exprs []ast.Expr, dst map[string]bool) {
	for _, e := range exprs {
		if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
			dst[id.Name] = true
		}
	}
}

func singleIdentAssign(a *ast.AssignStmt) (string, ast.Expr, bool) {
	if len(a.Lhs) != 1 || len(a.Rhs) != 1 {
		return "", nil, false
	}
	id, ok := a.Lhs[0].(*ast.Ident)
	if !ok || id.Name == "_" {
		return "", nil, false
	}
	return id.Name, a.Rhs[0], true
}

func recordScreenBinding(name string, rhs ast.Expr, state *screenGroupState) {
	if screen := resolveScreenExpr(rhs, state.screens); screen != nil {
		state.screens[name] = screen
		return
	}
	if chainHasMethodPolicy(rhs) {
		state.policy[name] = true
		state.known[name] = true
		return
	}
	recv, method, call, ok := rootScreenGroupCall(rhs)
	if !ok {
		if parent := rootGroupIdent(rhs); parent != "" && parent != name {
			state.parent[name] = parent
		}
		return
	}
	if method == "NewScreenGroup" {
		state.known[name] = true
		if hasNonNilPolicyArg(call.Args[min(2, len(call.Args)):]) {
			state.policy[name] = true
		}
		return
	}
	if method == "SubGroup" {
		recordSubGroupBinding(name, recv, call, state)
	}
}

func recordSubGroupBinding(name string, recv ast.Expr, call *ast.CallExpr, state *screenGroupState) {
	if exprHasGroupPolicy(recv, state.policy) || hasNonNilPolicyArg(call.Args[min(2, len(call.Args)):]) {
		state.policy[name] = true
		state.known[name] = true
		return
	}
	if parent := rootGroupIdent(recv); parent != "" {
		state.parent[name] = parent
		return
	}
	if exprHasKnownGroupOrigin(recv, state.known) {
		state.known[name] = true
	}
}

func markChainedScreenPolicies(file *ast.File, out map[*ast.CallExpr]bool) {
	ast.Inspect(file, func(n ast.Node) bool {
		_, method, call, ok := selectorCall(n)
		if !ok || method != "WithPolicy" || !hasNonNilPolicyArg(call.Args) {
			return true
		}
		if root := rootNewScreenCall(call); root != nil {
			out[root] = true
		}
		return true
	})
}

func lookupScreenVar(e ast.Expr, screenVars map[string]*ast.CallExpr) *ast.CallExpr {
	id, ok := unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	return screenVars[id.Name]
}

func exprHasKnownGroupOrigin(e ast.Expr, knownGroups map[string]bool) bool {
	if id := rootGroupIdent(e); id != "" {
		return knownGroups[id]
	}
	recv, method, _, ok := rootScreenGroupCall(e)
	if !ok {
		return false
	}
	if method == "NewScreenGroup" {
		return true
	}
	if method == "SubGroup" {
		return exprHasKnownGroupOrigin(recv, knownGroups)
	}
	return false
}

func exprHasGroupPolicy(e ast.Expr, policyGroups map[string]bool) bool {
	if id := rootGroupIdent(e); id != "" && policyGroups[id] {
		return true
	}
	if chainHasMethodPolicy(e) {
		return true
	}
	recv, method, call, ok := rootScreenGroupCall(e)
	if !ok {
		return false
	}
	if hasNonNilPolicyArg(call.Args[min(2, len(call.Args)):]) {
		return true
	}
	if method == "SubGroup" {
		return exprHasGroupPolicy(recv, policyGroups)
	}
	return false
}

func rootGroupIdent(e ast.Expr) string {
	for cur := unparen(e); cur != nil; {
		if id, ok := cur.(*ast.Ident); ok {
			return id.Name
		}
		recv, method, _, ok := selectorCall(cur)
		if !ok || method == "NewScreenGroup" {
			return ""
		}
		cur = unparen(recv)
	}
	return ""
}

func rootScreenGroupCall(e ast.Expr) (ast.Expr, string, *ast.CallExpr, bool) {
	for cur := unparen(e); cur != nil; {
		recv, method, call, ok := selectorCall(cur)
		if !ok {
			return nil, "", nil, false
		}
		if method == "NewScreenGroup" || method == "SubGroup" {
			return recv, method, call, true
		}
		cur = unparen(recv)
	}
	return nil, "", nil, false
}

func chainHasMethodPolicy(e ast.Expr) bool {
	for cur := unparen(e); cur != nil; {
		recv, method, call, ok := selectorCall(cur)
		if !ok {
			return false
		}
		if method == "WithPolicy" && hasNonNilPolicyArg(call.Args) {
			return true
		}
		cur = unparen(recv)
	}
	return false
}

func rootNewScreenCall(e ast.Expr) *ast.CallExpr {
	for cur := unparen(e); cur != nil; {
		recv, method, call, ok := selectorCall(cur)
		if !ok {
			return nil
		}
		if method == "NewScreen" {
			return call
		}
		cur = unparen(recv)
	}
	return nil
}

func hasNonNilPolicyArg(args []ast.Expr) bool {
	for _, a := range args {
		if !isNil(unparen(a)) {
			return true
		}
	}
	return false
}

// collectRoute records a route a router or a group registers under a
// literal verb and pattern.
func collectRoute(p *contracts.Pass, table *RouteTable, src contracts.SourceFile, imports map[string]string, scope *routerScope, recv ast.Expr, method string, call *ast.CallExpr) {
	name, prefix, guarded, isRouter := routerish(scope, recv)
	if !isRouter {
		return
	}
	verb, verbOK := routeVerbs[method], true
	args := call.Args
	if (method == "Handle" || method == "HandleFunc") && len(args) >= 2 {
		verb, verbOK = stringLit(args[0])
		args = args[1:]
	} else if verb == "" {
		return
	}
	if !verbOK || len(args) == 0 {
		return
	}
	pattern, patOK := stringLit(args[0])
	if !patOK {
		return
	}
	appendRoute(p, table, src.Rel, src.Package, call, name, verb, pattern, prefix, guarded || wrappedInGuard(imports, args[1:]), handlerText(args[1:]))
}

// guardConstructors return middleware that refuses a caller who is not
// signed in or not permitted. RequireScope and RequireAPIScopes are left
// out: they refuse a token's missing scope and pass an anonymous caller.
var guardConstructors = map[string]map[string]bool{
	frameworkPkg:                      {"RequirePermission": true},
	frameworkPkg + "/access":          {"RequirePermission": true},
	frameworkModule + "/battery/auth": {"RequireAuth": true, "RequireRole": true, "RequireSession": true},
}

// wrappedInGuard reports whether every request to the handler argument
// passes a guardConstructors middleware: the argument is that middleware
// applied to a handler, alone or in a middleware.Chain, or such a handler
// inside http.HandlerFunc or a framework middleware. Any other function
// around it, the app's own included, may drop the handler it is given.
func wrappedInGuard(imports map[string]string, afterPattern []ast.Expr) bool {
	return len(afterPattern) > 0 && guardedHandler(imports, afterPattern[0])
}

func guardedHandler(imports map[string]string, e ast.Expr) bool {
	switch e := ast.Unparen(e).(type) {
	case *ast.SelectorExpr:
		return e.Sel.Name == "ServeHTTP" && guardedHandler(imports, e.X)
	case *ast.CallExpr:
		return len(e.Args) == 1 && (isGuard(imports, e.Fun) || runsItsHandler(imports, e.Fun) && guardedHandler(imports, e.Args[0]))
	}
	return false
}

// runsItsHandler reports whether wrap serves the one handler passed to it:
// http.HandlerFunc and the like, or a middleware that a framework
// package's constructor returned, a Chain when all of its parts do.
func runsItsHandler(imports map[string]string, wrap ast.Expr) bool {
	wrap = ast.Unparen(wrap)
	if sel, ok := wrap.(*ast.SelectorExpr); ok {
		return importedAs(imports, sel.X) == "net/http"
	}
	recv, _, _, ok := selectorCall(wrap)
	return ok && strings.HasPrefix(importedAs(imports, recv)+"/", frameworkModule+"/") &&
		!slices.ContainsFunc(chained(imports, wrap), func(part ast.Expr) bool { return !runsItsHandler(imports, part) })
}

// chained is the parts of a middleware.Chain call, outermost first.
func chained(imports map[string]string, mw ast.Expr) []ast.Expr {
	recv, name, call, ok := selectorCall(ast.Unparen(mw))
	if !ok || name != "Chain" || importedAs(imports, recv) != frameworkModule+"/core/middleware" {
		return nil
	}
	return call.Args
}

// importedAs is the path of the import e names, or "".
func importedAs(imports map[string]string, e ast.Expr) string {
	if pkg, ok := e.(*ast.Ident); ok {
		return imports[pkg.Name]
	}
	return ""
}

// isGuard reports whether mw is a call that returns a guard, or a Chain
// whose requests reach one.
func isGuard(imports map[string]string, mw ast.Expr) bool {
	for _, part := range chained(imports, mw) {
		if isGuard(imports, part) {
			return true
		}
		if !runsItsHandler(imports, part) {
			return false
		}
	}
	recv, name, _, ok := selectorCall(ast.Unparen(mw))
	return ok && guardConstructors[importedAs(imports, recv)][name]
}

func handlerText(afterPattern []ast.Expr) string {
	if len(afterPattern) == 0 {
		return ""
	}
	return exprText(afterPattern[0])
}

func appendRoute(p *contracts.Pass, table *RouteTable, rel, pkg string, call *ast.CallExpr, group, verb, pattern, prefix string, guarded bool, handler string) {
	pos := p.Position(call.Pos())
	table.Routes = append(table.Routes, Route{
		Method:     verb,
		Pattern:    joinPath(prefix, pattern),
		RawPattern: pattern,
		Group:      group,
		Guarded:    guarded,
		Handler:    handler,
		Package:    pkg,
		File:       rel,
		Line:       pos.Line,
		Col:        pos.Column,
		Pos:        call.Pos(),
	})
	table.Registered = true
}

func joinPath(prefix, pattern string) string {
	joined := prefix + pattern
	for strings.Contains(joined, "//") {
		joined = strings.ReplaceAll(joined, "//", "/")
	}
	if joined == "" {
		return "/"
	}
	return joined
}
