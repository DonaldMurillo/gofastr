package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/piicheck"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "entities",
		Doc:  "Entity declarations: exposure surface and per-user scoping.",
		Rules: []string{
			contracts.RuleMCPWithoutCRUD,
			contracts.RulePublicEntity,
			contracts.RuleCrudWithoutAuth,
			contracts.RuleUnscopedPII,
		},
		Run: runEntities,
	})
	contracts.Register(&contracts.Analyzer{
		Name: "permissions",
		Doc:  "Access declarations on mutating routes, checked permission names against the registry, and whether configured auth is actually mounted.",
		Rules: []string{
			contracts.RuleUnguardedMutation,
			contracts.RuleAuthNotWired,
			contracts.RuleUnregisteredPermission,
		},
		Run: runPermissions,
	})
}

// EntityInfo is what the static pass can recover from an entity
// registration. It is a subset of framework/entity.EntityConfig, only
// the fields that decide exposure and scoping, read straight off the
// composite literal.
type EntityInfo struct {
	Name string
	// Table is the literal Table value, "" when the config sets none.
	Table  string
	Fields []string
	// FieldsResolved is false when Fields is not a literal slice.
	FieldsResolved bool

	CRUDDisabled bool
	// CRUDUnread is true when source does not settle whether CRUD is on: the
	// Exposure is not a literal, or its CRUD is neither a literal true or
	// false nor the address of a variable that only ever holds one of them.
	// CRUDDisabled is then false.
	CRUDUnread  bool
	MCP         bool
	Public      bool
	readGated   bool
	OwnerField  string
	MultiTenant bool
	ScopeUnread bool
	// AccessPermissions are the non-blank permission strings the Access block names.
	AccessPermissions []string

	Package string
	File    string
	Line    int
	Pos     token.Pos
}

// Exposed reports whether the entity has a generated surface at all.
// CRUD defaults to on, so only an explicit false turns it off.
func (e EntityInfo) Exposed() bool { return !e.CRUDDisabled || e.MCP }

// HookDecl is one statically discovered lifecycle-hook registration.
type HookDecl struct {
	// Entity is the entity name the hook is attached to.
	Entity string
	// Type is the lifecycle point, lower-cased as the manifest spells it ("beforecreate").
	Type string
	File string
	Line int
	Pos  token.Pos
}

var typedHookFuncs = map[string]string{
	"OnBeforeCreate": "beforecreate", "OnAfterCreate": "aftercreate",
	"OnBeforeUpdate": "beforeupdate", "OnAfterUpdate": "afterupdate",
	"OnBeforeDelete": "beforedelete", "OnAfterDelete": "afterdelete",
	"OnBeforeList": "beforelist", "OnAfterList": "afterlist",
	"OnBeforeGet": "beforeget", "OnAfterGet": "afterget",
}

const (
	hookKey       = "analyzers.hooks"
	eventSubKey   = "analyzers.eventsubs"
	roleKey       = "analyzers.roles"
	entityKey     = "analyzers.entities"
	authWiringKey = "analyzers.authwiring"
)

// Hooks returns every statically readable lifecycle-hook registration.
func Hooks(p *contracts.Pass) []HookDecl {
	return memoVal(p, hookKey, func() []HookDecl { return collectHooks(p) })
}

func collectHooks(p *contracts.Pass) []HookDecl {
	var out []HookDecl
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok || !importsAny(file, "framework", "framework/hook") {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if h, ok := hookDeclFromCall(p, f.Rel, n); ok {
				out = append(out, h)
			}
			return true
		})
	}
	return out
}

func hookDeclFromCall(p *contracts.Pass, rel string, n ast.Node) (HookDecl, bool) {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) < 2 {
		return HookDecl{}, false
	}
	hookType, known := typedHookFuncs[unindexedFuncName(call.Fun)]
	if !known {
		return HookDecl{}, false
	}
	entity, litOK := stringLit(call.Args[1])
	if !litOK || entity == "" {
		return HookDecl{}, false
	}
	return HookDecl{Entity: entity, Type: hookType, File: rel, Line: p.Position(call.Pos()).Line, Pos: call.Pos()}, true
}

func unindexedFuncName(fn ast.Expr) string {
	switch idx := fn.(type) {
	case *ast.IndexExpr:
		fn = idx.X
	case *ast.IndexListExpr:
		fn = idx.X
	}
	switch v := fn.(type) {
	case *ast.SelectorExpr:
		return v.Sel.Name
	case *ast.Ident:
		return v.Name
	}
	return ""
}

// EventSub is one statically discovered event subscription.
type EventSub struct {
	// Type is the event type string the handler listens for.
	Type string
	File string
	Line int
	Pos  token.Pos
}

var subscribeMethods = map[string]bool{"On": true, "Subscribe": true}

// EventSubs returns every statically readable event subscription.
func EventSubs(p *contracts.Pass) []EventSub {
	return memoVal(p, eventSubKey, func() []EventSub { return collectEventSubs(p) })
}

func collectEventSubs(p *contracts.Pass) []EventSub {
	var out []EventSub
	seen := map[string]bool{}
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok || !importsAny(file, "framework/event") {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			_, method, call, isCall := selectorCall(n)
			if !isCall || !subscribeMethods[method] || len(call.Args) != 2 {
				return true
			}
			if eventType, ok := stringLit(call.Args[0]); ok && eventType != "" && !seen[eventType] {
				seen[eventType] = true
				out = append(out, EventSub{Type: eventType, File: f.Rel, Line: p.Position(call.Pos()).Line, Pos: call.Pos()})
			}
			return true
		})
	}
	return out
}

// RoleGrant is one statically discovered role definition.
type RoleGrant struct {
	// Role is the role name granted permissions.
	Role string
	File string
	Line int
	Pos  token.Pos
}

// Roles returns every role named in a `policy.Grant("role", …)` call.
func Roles(p *contracts.Pass) []RoleGrant {
	return memoVal(p, roleKey, func() []RoleGrant { return collectRoles(p) })
}

func collectRoles(p *contracts.Pass) []RoleGrant {
	var out []RoleGrant
	seen := map[string]bool{}
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok || !importsAny(file, "framework/access", "framework") {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if rg, ok := roleGrantFromCall(p, f.Rel, n, seen); ok {
				out = append(out, rg)
			}
			return true
		})
	}
	return out
}

func roleGrantFromCall(p *contracts.Pass, rel string, n ast.Node, seen map[string]bool) (RoleGrant, bool) {
	_, method, call, isCall := selectorCall(n)
	if !isCall || method != "Grant" || len(call.Args) < 2 {
		return RoleGrant{}, false
	}
	role, litOK := stringLit(call.Args[0])
	if !litOK || role == "" || seen[role] || !hasColonStringArg(call.Args[1:]) {
		return RoleGrant{}, false
	}
	seen[role] = true
	return RoleGrant{Role: role, File: rel, Line: p.Position(call.Pos()).Line, Pos: call.Pos()}, true
}

func hasColonStringArg(args []ast.Expr) bool {
	for _, arg := range args {
		if s, ok := stringLit(arg); ok && strings.Contains(s, ":") {
			return true
		}
	}
	return false
}

// Entities returns every statically readable entity registration.
func Entities(p *contracts.Pass) []EntityInfo {
	return memoVal(p, entityKey, func() []EntityInfo { return collectEntities(p) })
}

func collectEntities(p *contracts.Pass) []EntityInfo {
	var out []EntityInfo
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok || !importsAny(file, "framework", "framework/entity") {
			continue
		}
		pkg := f.Package
		if p.ModulePath == "" {
			pkg = ""
		}
		site := configSite{pass: p, file: f.Rel, pkg: pkg, fileAST: file, aliases: importAliases(file)}
		for _, decl := range file.Decls {
			site.decl = decl
			out = append(out, site.entities()...)
		}
	}
	return out
}

func (s configSite) entities() []EntityInfo {
	var out []EntityInfo
	ast.PreorderStack(s.decl, nil, func(n ast.Node, stack []ast.Node) bool {
		call, nameArg, configArg := entityCall(n)
		if call == nil {
			return true
		}
		name, litOK := stringLit(nameArg)
		lit, isLit := configArg.(*ast.CompositeLit)
		if !litOK || !isLit {
			return true
		}
		info := EntityInfo{Name: name, Package: s.pkg, File: s.file, Line: s.pass.Position(call.Pos()).Line, Pos: call.Pos()}
		readEntityConfig(lit, &info, s)
		info.MultiTenant = info.MultiTenant || s.tenantWrapped(call, name, stack)
		if !info.MultiTenant && !info.ScopeUnread {
			info.ScopeUnread = s.indirectTenantWrapper(call, name)
		}
		out = append(out, info)
		return true
	})
	return out
}

func entityCall(n ast.Node) (call *ast.CallExpr, name, config ast.Expr) {
	_, method, call, isCall := selectorCall(n)
	switch {
	case !isCall:
	case method == "Entity" && len(call.Args) == 2:
		return call, call.Args[0], call.Args[1]
	case method == "GroupEntity" && len(call.Args) == 3:
		return call, call.Args[1], call.Args[2]
	}
	return nil, nil, nil
}

func readEntityConfig(lit *ast.CompositeLit, info *EntityInfo, site configSite) {
	eachKeyValue(lit, func(k string, kv *ast.KeyValueExpr) {
		switch k {
		case "Fields":
			info.Fields, info.FieldsResolved = readFieldNames(kv.Value)
		case "Table":
			info.Table, _ = stringLit(kv.Value)
		case "Scope":
			readScope(kv.Value, info, site)
		case "Exposure":
			readExposure(kv.Value, info, site)
		}
	})
}

func readScope(e ast.Expr, info *EntityInfo, site configSite) {
	lit, unread := site.scopeLit(e)
	if unread {
		info.ScopeUnread = true
		return
	}
	if lit == nil {
		return
	}
	eachKeyValue(lit, func(k string, kv *ast.KeyValueExpr) {
		switch k {
		case "OwnerField":
			if s, ok := stringLit(kv.Value); ok {
				info.OwnerField = s
			}
		case "MultiTenant":
			info.MultiTenant = isTrue(kv.Value)
		}
	})
}

func readExposure(e ast.Expr, info *EntityInfo, site configSite) {
	lit := compositeOf(e)
	if lit == nil {
		info.CRUDUnread = !isNil(e)
		return
	}
	eachKeyValue(lit, func(k string, kv *ast.KeyValueExpr) {
		switch k {
		case "MCP":
			info.MCP = isTrue(kv.Value)
		case "Public":
			info.Public = isTrue(kv.Value)
		case "CRUD":
			on, known := site.crud(kv.Value)
			info.CRUDDisabled, info.CRUDUnread = known && !on, !known
		case "Access":
			info.AccessPermissions, info.readGated = readAccess(kv.Value, site.aliases)
		}
	})
}

func readAccess(e ast.Expr, aliases map[string]string) (permissions []string, readGated bool) {
	lit := compositeOf(e)
	if lit == nil {
		return nil, true
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		value := unparen(kv.Value)
		gatesOperation := !isAnyoneConstant(value, aliases)
		if s, isString := stringLit(value); isString {
			if strings.TrimSpace(s) != "" {
				permissions = append(permissions, s)
			}
			gatesOperation = piicheck.GatesAccess(s)
		}
		if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Read" && gatesOperation {
			readGated = true
		}
	}
	return permissions, readGated
}

func isAnyoneConstant(e ast.Expr, aliases map[string]string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Anyone" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && (aliases[pkg.Name] == frameworkPkg || aliases[pkg.Name] == frameworkPkg+"/entity")
}

func compositeOf(e ast.Expr) *ast.CompositeLit {
	switch v := e.(type) {
	case *ast.CompositeLit:
		return v
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return compositeOf(v.X)
		}
	case *ast.ParenExpr:
		return compositeOf(v.X)
	}
	return nil
}

func isTrue(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "true"
}

func pointsTo(e ast.Expr, want string) bool {
	switch v := e.(type) {
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return pointsTo(v.X, want)
		}
	case *ast.Ident:
		return v.Name == want
	case *ast.CallExpr:
		if len(v.Args) == 1 {
			return pointsTo(v.Args[0], want)
		}
	case *ast.ParenExpr:
		return pointsTo(v.X, want)
	}
	return false
}

func isNil(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "nil"
}

func readFieldNames(e ast.Expr) ([]string, bool) {
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	var names []string
	for _, elt := range lit.Elts {
		fl := compositeOf(elt)
		if fl == nil {
			continue
		}
		var name, fieldType string
		eachKeyValue(fl, func(k string, kv *ast.KeyValueExpr) {
			if k == "Name" {
				name, _ = stringLit(kv.Value)
			} else if k == "Type" {
				fieldType = exprText(kv.Value)
			}
		})
		if name != "" && !strings.EqualFold(fieldType, "relation") && !strings.HasSuffix(fieldType, ".Relation") {
			names = append(names, name)
		}
	}
	return names, true
}

func runEntities(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	var out []contracts.Diagnostic
	auth := AuthWiring(p)
	noAuth := len(auth.Configured) == 0 && len(auth.Mounted) == 0
	for _, e := range Entities(p) {
		out = append(out, entityDiags(p, e, noAuth)...)
	}
	return out, nil
}

func entityDiags(p *contracts.Pass, e EntityInfo, noAuth bool) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	add := func(ruleID, msg string, ev map[string]string) {
		d := diag(p, ruleID, e.File, e.Pos, msg)
		d.Evidence = ev
		out = append(out, d)
	}
	if e.MCP && e.CRUDDisabled {
		add(contracts.RuleMCPWithoutCRUD,
			fmt.Sprintf("entity %q sets MCP with CRUD disabled: its tools dispatch to routes that do not exist", e.Name),
			map[string]string{"entity": e.Name})
	}
	if e.Public {
		add(contracts.RulePublicEntity,
			fmt.Sprintf("entity %q is Public: anonymous callers can create, update, and delete rows, not only read them", e.Name),
			map[string]string{"entity": e.Name})
	}
	if noAuth && !e.CRUDDisabled && !e.CRUDUnread && !e.Public {
		add(contracts.RuleCrudWithoutAuth,
			fmt.Sprintf("entity %q mounts auto-CRUD routes but the app wires no auth: every operation 401s for every caller; wire battery/auth or mark the entity Public", e.Name),
			map[string]string{"entity": e.Name})
	}
	if pii := unscopedPII(e); len(pii) > 0 {
		add(contracts.RuleUnscopedPII, unscopedPIIMessage(e, pii),
			map[string]string{"entity": e.Name, "fields": strings.Join(pii, ",")})
	}
	return out
}

func unscopedPII(e EntityInfo) []string {
	if !e.Exposed() || e.Public || !e.FieldsResolved || piicheck.Scoped(e.OwnerField, e.MultiTenant, e.readGated) {
		return nil
	}
	var pii []string
	for _, f := range e.Fields {
		if piicheck.Field(f) {
			pii = append(pii, f)
		}
	}
	return pii
}

func unscopedPIIMessage(e EntityInfo, pii []string) string {
	verb, doubt := "exposes", ""
	if e.CRUDUnread && !e.MCP {
		verb, doubt = "may expose", "; verify cannot read whether its CRUD is on"
	}
	return fmt.Sprintf("entity %q %s %s through auto-CRUD/MCP with no owner field, tenant scope, or read permission%s",
		e.Name, verb, strings.Join(pii, ", "), doubt)
}

func runPermissions(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	out, err := runAuthWiring(p)
	if err != nil {
		return out, err
	}
	out = append(out, runUnregisteredPermissions(p)...)
	table := Routes(p)
	if !table.Registered {
		return out, nil
	}
	for _, r := range table.Routes {
		if !mutatingMethods[strings.ToUpper(r.Method)] || r.Guarded {
			continue
		}
		d := diag(p, contracts.RuleUnguardedMutation, r.File, r.Pos, fmt.Sprintf(
			"%s %s: verify found no guard on its group or directly around its handler", r.Method, r.Pattern))
		d.Evidence = map[string]string{"method": r.Method, "pattern": r.Pattern, "handler": r.Handler}
		out = append(out, d)
	}
	return out, nil
}

type authWiring struct {
	// Configured is one `auth.New(...)` site per package that calls it.
	Configured []authConfigureSite
	// Mounted is the set of packages installing SessionMiddleware, RequireAuth or WithBFFPosture.
	Mounted map[string]bool
	// Imports is the module-internal import graph over every app package.
	Imports map[string]map[string]bool
}

type authConfigureSite struct {
	Package string
	File    string
	Line    int
	Pos     token.Pos
}

var authReaders = map[string]bool{
	"SessionMiddleware": true,
	"RequireAuth":       true,
	"WithBFFPosture":    true,
}

// AuthWiring reports whether the module configures auth and whether
// anything reads it.
func AuthWiring(p *contracts.Pass) authWiring {
	return memoVal(p, authWiringKey, func() authWiring { return collectAuthWiring(p) })
}

func collectAuthWiring(p *contracts.Pass) authWiring {
	out := authWiring{Mounted: map[string]bool{}, Imports: map[string]map[string]bool{}}
	configured := map[string]bool{}
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		pkg := f.Package
		if p.ModulePath == "" {
			pkg = ""
		}
		recordModuleImports(p.ModulePath, pkg, file, out.Imports)
		if !importsAny(file, "battery/auth") {
			continue
		}
		if dotImportsAuth(file) && usesDotAuthReader(file) {
			out.Mounted[pkg] = true
		}
		scanAuthSelectors(p, f.Rel, pkg, file, &out, configured)
	}
	return out
}

func recordModuleImports(modulePath, pkg string, file *ast.File, graph map[string]map[string]bool) {
	for _, imp := range file.Imports {
		if target, internal := modulePackage(modulePath, strings.Trim(imp.Path.Value, `"`)); internal {
			if graph[pkg] == nil {
				graph[pkg] = map[string]bool{}
			}
			graph[pkg][target] = true
		}
	}
}

func usesDotAuthReader(file *ast.File) bool {
	shadowed, skip := collectDotAuthShadows(file)
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && authReaders[id.Name] && !skip[id] && !shadowed[id.Name] {
			found = true
		}
		return !found
	})
	return found
}

func collectDotAuthShadows(file *ast.File) (map[string]bool, map[*ast.Ident]bool) {
	shadowed, skip := map[string]bool{}, map[*ast.Ident]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.FuncDecl:
			shadowed[v.Name.Name] = true
		case *ast.TypeSpec:
			shadowed[v.Name.Name] = true
		case *ast.Field:
			markIdents(shadowed, v.Names)
		case *ast.ValueSpec:
			markIdents(shadowed, v.Names)
		case *ast.AssignStmt:
			markDefineLHS(shadowed, v)
		case *ast.KeyValueExpr:
			if id, ok := v.Key.(*ast.Ident); ok {
				skip[id] = true
			}
		case *ast.SelectorExpr:
			skip[v.Sel] = true
		}
		return true
	})
	return shadowed, skip
}

func markIdents(dst map[string]bool, ids []*ast.Ident) {
	for _, id := range ids {
		dst[id.Name] = true
	}
}

func markDefineLHS(dst map[string]bool, v *ast.AssignStmt) {
	if v.Tok != token.DEFINE {
		return
	}
	for _, lhs := range v.Lhs {
		if id, ok := lhs.(*ast.Ident); ok {
			dst[id.Name] = true
		}
	}
}

func scanAuthSelectors(p *contracts.Pass, rel, pkg string, file *ast.File, out *authWiring, configured map[string]bool) {
	aliases := importAliases(file)
	calledSelectors := collectCalledSelectors(file)
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := sel.X.(*ast.Ident)
		if !ok || !strings.HasSuffix(aliases[ident.Name], "battery/auth") {
			return true
		}
		if authReaders[sel.Sel.Name] {
			out.Mounted[pkg] = true
		} else if sel.Sel.Name == "New" && !configured[pkg] && calledSelectors[sel] {
			configured[pkg] = true
			out.Configured = append(out.Configured, authConfigureSite{
				Package: pkg, File: rel, Line: p.Position(sel.Pos()).Line, Pos: sel.Pos(),
			})
		}
		return true
	})
}

func collectCalledSelectors(file *ast.File) map[*ast.SelectorExpr]bool {
	called := map[*ast.SelectorExpr]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				called[sel] = true
			}
		}
		return true
	})
	return called
}

func dotImportsAuth(f *ast.File) bool {
	for _, imp := range f.Imports {
		if imp.Name == nil || imp.Name.Name != "." {
			continue
		}
		if p, err := strconv.Unquote(imp.Path.Value); err == nil &&
			(p == "battery/auth" || strings.HasSuffix(p, "/battery/auth")) {
			return true
		}
	}
	return false
}

func modulePackage(module, imp string) (string, bool) {
	if module != "" && (imp == module || strings.HasPrefix(imp, module+"/")) {
		return imp, true
	}
	return "", false
}

func runAuthWiring(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	w := AuthWiring(p)
	if len(w.Configured) == 0 {
		return nil, nil
	}
	importers := reverseGraph(w.Imports)
	var out []contracts.Diagnostic
	for _, site := range w.Configured {
		if authCovered(site.Package, w, importers) {
			continue
		}
		d := diag(p, contracts.RuleAuthNotWired, site.File, site.Pos,
			"auth.New builds a manager here, but nothing linked with this package installs a middleware that reads the credential")
		d.Evidence = map[string]string{"configured": fmt.Sprintf("%s:%d", site.File, site.Line)}
		out = append(out, d)
	}
	return out, nil
}

func authCovered(pkg string, w authWiring, importers map[string]map[string]bool) bool {
	for linker := range closure(pkg, importers) {
		for linked := range closure(linker, w.Imports) {
			if w.Mounted[linked] {
				return true
			}
		}
	}
	return false
}

func reverseGraph(edges map[string]map[string]bool) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for from, tos := range edges {
		for to := range tos {
			if out[to] == nil {
				out[to] = map[string]bool{}
			}
			out[to][from] = true
		}
	}
	return out
}

func closure(start string, edges map[string]map[string]bool) map[string]bool {
	seen := map[string]bool{start: true}
	for queue := []string{start}; len(queue) > 0; {
		q := queue[0]
		queue = queue[1:]
		for next := range edges[q] {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	return seen
}
