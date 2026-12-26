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

func collectScreenPolicies(file *ast.File) (policies, registered map[*ast.CallExpr]bool) {
	policies = map[*ast.CallExpr]bool{}
	registered = map[*ast.CallExpr]bool{}
	policyGroups := collectPolicyScreenGroups(file)
	screenVars, screenCalls := collectScreenVarBindings(file)
	markChainedScreenPolicies(file, policies)
	markVarScreenPolicies(file, screenVars, policyGroups, policies)
	markGroupRegisteredScreens(file, policyGroups, screenCalls, policies)
	markFileRegisteredScreens(file, screenVars, registered)
	return policies, registered
}

func markFileRegisteredScreens(file *ast.File, screenVars map[string]*ast.CallExpr, registered map[*ast.CallExpr]bool) {
	ast.Inspect(file, func(n ast.Node) bool {
		_, method, call, ok := selectorCall(n)
		if !ok || (method != "Screen" && method != "RegisterScreen") || len(call.Args) < 1 {
			return true
		}
		if root := rootNewScreenCall(call.Args[0]); root != nil {
			registered[root] = true
		} else if root := lookupScreenVar(call.Args[0], screenVars); root != nil {
			registered[root] = true
		}
		return true
	})
}

func collectPolicyScreenGroups(file *ast.File) map[string]bool {
	groups := map[string]bool{}
	subParents := map[string]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			recordScreenGroupAssign(v, groups, subParents)
		case *ast.CallExpr:
			if recv, method, call, ok := selectorCall(v); ok && method == "WithPolicy" && hasNonNilPolicyArg(call.Args) {
				if id, ok := unparen(recv).(*ast.Ident); ok {
					groups[id.Name] = true
				}
			}
		}
		return true
	})
	propagateSubGroupPolicies(groups, subParents)
	return groups
}

func recordScreenGroupAssign(a *ast.AssignStmt, groups map[string]bool, subParents map[string]string) {
	if len(a.Lhs) != 1 || len(a.Rhs) != 1 {
		return
	}
	id, ok := a.Lhs[0].(*ast.Ident)
	if !ok || id.Name == "_" {
		return
	}
	if chainHasMethodPolicy(a.Rhs[0]) {
		groups[id.Name] = true
		return
	}
	recv, method, call, ok := rootScreenGroupCall(a.Rhs[0])
	if !ok {
		return
	}
	if method == "NewScreenGroup" && hasNonNilPolicyArg(call.Args[min(2, len(call.Args)):]) {
		groups[id.Name] = true
	}
	if method == "SubGroup" {
		if exprHasGroupPolicy(recv, groups) || hasNonNilPolicyArg(call.Args[min(2, len(call.Args)):]) {
			groups[id.Name] = true
		} else if parent := rootGroupIdent(recv); parent != "" {
			subParents[id.Name] = parent
		}
	}
}

func propagateSubGroupPolicies(groups map[string]bool, subParents map[string]string) {
	for changed := true; changed; {
		changed = false
		for child, parent := range subParents {
			if groups[parent] && !groups[child] {
				groups[child] = true
				changed = true
			}
		}
	}
}

func collectScreenVarBindings(file *ast.File) (map[string]*ast.CallExpr, map[*ast.CallExpr]string) {
	byVar := map[string]*ast.CallExpr{}
	byCall := map[*ast.CallExpr]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
			return true
		}
		id, ok := a.Lhs[0].(*ast.Ident)
		if !ok || id.Name == "_" {
			return true
		}
		if root := rootNewScreenCall(a.Rhs[0]); root != nil {
			byVar[id.Name] = root
			byCall[root] = id.Name
		}
		return true
	})
	return byVar, byCall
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

func markVarScreenPolicies(file *ast.File, screenVars map[string]*ast.CallExpr, policyGroups map[string]bool, out map[*ast.CallExpr]bool) {
	ast.Inspect(file, func(n ast.Node) bool {
		recv, method, call, ok := selectorCall(n)
		if !ok {
			return true
		}
		if root := screenVarFromPolicyCall(recv, method, call, screenVars, policyGroups); root != nil {
			out[root] = true
		}
		return true
	})
}

func screenVarFromPolicyCall(recv ast.Expr, method string, call *ast.CallExpr, screenVars map[string]*ast.CallExpr, policyGroups map[string]bool) *ast.CallExpr {
	if method == "WithPolicy" && hasNonNilPolicyArg(call.Args) {
		return lookupScreenVar(recv, screenVars)
	}
	if method == "Screen" && len(call.Args) >= 1 && exprHasGroupPolicy(recv, policyGroups) {
		return lookupScreenVar(call.Args[0], screenVars)
	}
	return nil
}

func lookupScreenVar(e ast.Expr, screenVars map[string]*ast.CallExpr) *ast.CallExpr {
	id, ok := unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	return screenVars[id.Name]
}

func markGroupRegisteredScreens(file *ast.File, policyGroups map[string]bool, _ map[*ast.CallExpr]string, out map[*ast.CallExpr]bool) {
	ast.Inspect(file, func(n ast.Node) bool {
		recv, method, call, ok := selectorCall(n)
		if !ok || method != "Screen" || len(call.Args) < 1 || !exprHasGroupPolicy(recv, policyGroups) {
			return true
		}
		if root := rootNewScreenCall(call.Args[0]); root != nil {
			out[root] = true
		}
		return true
	})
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
