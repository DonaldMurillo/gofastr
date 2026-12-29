package analyzers

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/piicheck"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "recipes_hygiene",
		Doc:  "Multi-tenant wiring/scoping, unguarded sensitive GET routes, static missing-test hygiene, and hand-rolled HTML/auth/middleware/UI-pattern recipe nudges.",
		Rules: []string{
			contracts.RuleMissingTests,
			contracts.RuleTenantMisconfigured,
			contracts.RuleUnguardedSensitiveGet,
			contracts.RuleUnverifiedWebhook,
			contracts.RuleHandrolledHTMLPage,
			contracts.RuleHandrolledAuth,
			contracts.RuleHandrolledMiddleware,
			contracts.RuleHandrolledUIPattern,
			contracts.RuleHandrolledBackgroundJob,
			contracts.RuleHandrolledSSE,
			contracts.RuleHandrolledFileUpload,
		},
		Run: runRecipesAndHygiene,
	})
}

func runRecipesAndHygiene(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	var out []contracts.Diagnostic
	out = append(out, checkMissingTests(p)...)
	out = append(out, checkTenantMisconfigured(p)...)
	out = append(out, checkUnguardedSensitiveGet(p)...)
	out = append(out, checkUnverifiedWebhook(p)...)
	out = append(out, checkHandrolledRecipes(p)...)
	return out, nil
}

// --- GOFASTR1111: Static missing-test hygiene ---

var negativeAuthTestSignals = []string{
	"statusunauthorized", "statusforbidden", "401", "403",
	"unauth", "forbidden", "cross-tenant", "crosstenant", "otheruser", "othertenant", "denied",
}

type packageSurface struct {
	dir      string
	file     string
	pos      token.Pos
	hasGuard bool
	label    string
	count    int
}

func checkMissingTests(p *contracts.Pass) []contracts.Diagnostic {
	pkgTests := indexTestFilesByDir(p)
	order, byDir := collectPackageSurfaces(p)

	var out []contracts.Diagnostic
	for _, dir := range order {
		s := byDir[dir]
		tests := pkgTests[dir]
		if len(tests) == 0 {
			out = append(out, missingTestsDiag(p, dir, s))
			continue
		}
		if s.hasGuard && !testsHaveNegativeAuthSignal(p, tests) {
			out = append(out, missingNegativeAuthDiag(p, dir, s))
		}
	}
	return out
}

func indexTestFilesByDir(p *contracts.Pass) map[string][]string {
	pkgTests := map[string][]string{}
	for _, f := range p.TestFiles() {
		dir := filepath.ToSlash(filepath.Dir(f.Rel))
		pkgTests[dir] = append(pkgTests[dir], f.Rel)
	}
	return pkgTests
}

func collectPackageSurfaces(p *contracts.Pass) ([]string, map[string]*packageSurface) {
	byDir := map[string]*packageSurface{}
	var order []string
	record := func(rel string, pos token.Pos, guarded bool, label string) {
		if frameworkSource(p, rel) || strings.HasPrefix(rel, "examples/") {
			return
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		s, ok := byDir[dir]
		if !ok {
			s = &packageSurface{dir: dir, file: rel, pos: pos, label: label}
			byDir[dir] = s
			order = append(order, dir)
		}
		s.count++
		if guarded {
			s.hasGuard = true
		}
	}
	for _, r := range Routes(p).Routes {
		record(r.File, r.Pos, r.Guarded, fmt.Sprintf("%s %s", r.Method, r.Pattern))
	}
	for _, e := range Entities(p) {
		record(e.File, e.Pos, e.MultiTenant || e.OwnerField != "" || !e.Public, fmt.Sprintf("entity %q", e.Name))
	}
	return order, byDir
}

func testsHaveNegativeAuthSignal(p *contracts.Pass, testFiles []string) bool {
	for _, tf := range testFiles {
		body, ok := p.Source(tf)
		if !ok {
			continue
		}
		if containsAnySignal(strings.ToLower(string(body)), negativeAuthTestSignals) {
			return true
		}
	}
	return false
}

func containsAnySignal(lower string, signals []string) bool {
	for _, sig := range signals {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	return false
}

func missingTestsDiag(p *contracts.Pass, dir string, s *packageSurface) contracts.Diagnostic {
	d := diag(p, contracts.RuleMissingTests, s.file, s.pos, fmt.Sprintf(
		"package %q registers %d route/entity surface(s) (first: %s) with no *_test.go file",
		dir, s.count, s.label))
	d.Suggestion = "add a *_test.go file using framework.TestHarness (or httptest) exercising these routes and entities"
	d.Evidence = map[string]string{"package_dir": dir, "first_surface": s.label}
	return d
}

func missingNegativeAuthDiag(p *contracts.Pass, dir string, s *packageSurface) contracts.Diagnostic {
	d := diag(p, contracts.RuleMissingTests, s.file, s.pos, fmt.Sprintf(
		"package %q has guarded/scoped surfaces (%s) but its *_test.go files contain no 401/403 or cross-tenant denial assertions",
		dir, s.label))
	d.Suggestion = "add a negative test verifying anonymous (401) and unauthorized/cross-tenant (403) callers are rejected"
	d.Evidence = map[string]string{"package_dir": dir, "kind": "missing_negative_auth_test"}
	return d
}

// --- GOFASTR1905: Multi-tenant wiring & scoping ---

var tenantColumnNames = map[string]bool{
	"tenant_id": true, "tenantid": true,
	"org_id": true, "orgid": true,
	"organization_id": true, "organizationid": true,
	"workspace_id": true, "workspaceid": true,
}

func checkTenantMisconfigured(p *contracts.Pass) []contracts.Diagnostic {
	entities := Entities(p)
	if len(entities) == 0 {
		return nil
	}
	mountedPkgs, usesTenantPkg := detectTenantWiring(p)
	authW := AuthWiring(p)
	importers := reverseGraph(authW.Imports)

	var out []contracts.Diagnostic
	for _, e := range entities {
		if frameworkSource(p, e.File) {
			continue
		}
		mounted := pkgCovered(e.Package, mountedPkgs, authW.Imports, importers)
		if d, ok := checkEntityTenantConfig(p, e, mounted, usesTenantPkg); ok {
			out = append(out, d)
		}
	}
	return out
}

func pkgCovered(pkg string, mounted map[string]bool, imports, importers map[string]map[string]bool) bool {
	for linker := range closure(pkg, importers) {
		for linked := range closure(linker, imports) {
			if mounted[linked] {
				return true
			}
		}
	}
	return false
}

func detectTenantWiring(p *contracts.Pass) (mounted map[string]bool, usesPkg bool) {
	mounted = map[string]bool{}
	pkgFiles, pkgNames, pkgDecls, usesPkg := indexTenantPackages(p)
	pkgAssigned := map[string]map[string]bool{}
	pkgClobbered := map[string]map[string]bool{}
	for pkg, files := range pkgFiles {
		for _, file := range files {
			importTargets, _ := buildFileImportTargets(file, pkgNames, p.ModulePath)
			if inspectFileTenantMiddleware(file, pkgAssigned, pkgClobbered, pkg, importTargets) {
				mounted[pkg] = true
				usesPkg = true
			}
		}
	}
	trustedByPkg, exportedByPkg := buildTrustedTenantVars(pkgDecls, pkgAssigned, pkgClobbered)
	for propagateImportedTenantVarAliases(pkgFiles, pkgNames, p.ModulePath, pkgAssigned, exportedByPkg) {
		trustedByPkg, exportedByPkg = buildTrustedTenantVars(pkgDecls, pkgAssigned, pkgClobbered)
	}
	if markInstalledTenantVars(pkgFiles, pkgNames, p.ModulePath, trustedByPkg, exportedByPkg, mounted) {
		usesPkg = true
	}
	return mounted, usesPkg
}

func indexTenantPackages(p *contracts.Pass) (map[string][]*ast.File, map[string]string, map[string]map[string]bool, bool) {
	pkgFiles := map[string][]*ast.File{}
	pkgNames := map[string]string{}
	pkgDecls := map[string]map[string]bool{}
	usesPkg := false
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		pkg := f.Package
		if p.ModulePath == "" {
			pkg = ""
		}
		if importsAny(file, "framework/tenant") {
			usesPkg = true
		}
		pkgFiles[pkg] = append(pkgFiles[pkg], file)
		if file.Name != nil && pkgNames[pkg] == "" {
			pkgNames[pkg] = file.Name.Name
		}
		collectPackageVarDecls(file, pkgDecls, pkg)
	}
	return pkgFiles, pkgNames, pkgDecls, usesPkg
}

func buildFileImportTargets(file *ast.File, pkgNames map[string]string, modulePath string) (map[string]string, []string) {
	if modulePath == "" {
		return nil, nil
	}
	aliases := map[string]string{}
	var dotImports []string
	for _, imp := range file.Imports {
		impPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		target, internal := modulePackage(modulePath, impPath)
		if !internal {
			continue
		}
		if imp.Name != nil {
			addNamedImportTarget(imp.Name.Name, target, aliases, &dotImports)
			continue
		}
		name := pkgNames[target]
		if name == "" {
			name = path.Base(target)
		}
		aliases[name] = target
	}
	return aliases, dotImports
}

func addNamedImportTarget(name, target string, aliases map[string]string, dotImports *[]string) {
	switch name {
	case "_":
	case ".":
		*dotImports = append(*dotImports, target)
	default:
		aliases[name] = target
	}
}

func buildTrustedTenantVars(pkgDecls, pkgAssigned, pkgClobbered map[string]map[string]bool) (map[string]map[string]bool, map[string]map[string]bool) {
	trustedByPkg := map[string]map[string]bool{}
	exportedByPkg := map[string]map[string]bool{}
	for pkg, vars := range pkgAssigned {
		trusted := subtractMap(intersectMaps(vars, pkgDecls[pkg]), pkgClobbered[pkg])
		if len(trusted) == 0 {
			continue
		}
		trustedByPkg[pkg] = trusted
		if exp := exportedVarNames(trusted); len(exp) > 0 {
			exportedByPkg[pkg] = exp
		}
	}
	return trustedByPkg, exportedByPkg
}

func exportedVarNames(vars map[string]bool) map[string]bool {
	out := map[string]bool{}
	for name := range vars {
		if ast.IsExported(name) {
			out[name] = true
		}
	}
	return out
}

func propagateImportedTenantVarAliases(
	pkgFiles map[string][]*ast.File,
	pkgNames map[string]string,
	modulePath string,
	pkgAssigned, exportedByPkg map[string]map[string]bool,
) bool {
	if len(exportedByPkg) == 0 {
		return false
	}
	added := false
	for pkg, files := range pkgFiles {
		for _, file := range files {
			importedVars, dotVars := fileImportedTenantVars(file, pkgNames, modulePath, exportedByPkg)
			if len(importedVars) == 0 && len(dotVars) == 0 {
				continue
			}
			if collectTopLevelImportedTenantAliases(file, pkg, pkgAssigned, importedVars, dotVars) {
				added = true
			}
		}
	}
	return added
}

func collectTopLevelImportedTenantAliases(
	file *ast.File,
	pkg string,
	pkgAssigned, importedVars map[string]map[string]bool,
	dotVars map[string]bool,
) bool {
	sc := &tenantLexicalScope{
		shadows:      map[string]bool{},
		localTenant:  map[string]bool{},
		pkgVars:      dotVars,
		importedVars: importedVars,
	}
	active := sc.activeVars()
	added := false
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			if recordTopLevelAliasSpec(vs, pkg, pkgAssigned, sc, active) {
				added = true
			}
		}
	}
	return added
}

func recordTopLevelAliasSpec(
	vs *ast.ValueSpec,
	pkg string,
	pkgAssigned map[string]map[string]bool,
	sc *tenantLexicalScope,
	active map[string]bool,
) bool {
	added := false
	for i, expr := range vs.Values {
		if i >= len(vs.Names) || vs.Names[i].Name == "_" {
			continue
		}
		if sc.isActiveTenantRef(expr, active) && !pkgAssigned[pkg][vs.Names[i].Name] {
			addPkgVar(pkgAssigned, pkg, vs.Names[i].Name)
			added = true
		}
	}
	return added
}

func markInstalledTenantVars(
	pkgFiles map[string][]*ast.File,
	pkgNames map[string]string,
	modulePath string,
	trustedByPkg, exportedByPkg map[string]map[string]bool,
	mounted map[string]bool,
) bool {
	anyMounted := false
	for pkg, files := range pkgFiles {
		if mounted[pkg] {
			continue
		}
		if pkgInstallsTenantVars(files, pkgNames, modulePath, trustedByPkg[pkg], exportedByPkg) {
			mounted[pkg] = true
			anyMounted = true
		}
	}
	return anyMounted
}

func fileImportedTenantVars(
	file *ast.File,
	pkgNames map[string]string,
	modulePath string,
	exportedByPkg map[string]map[string]bool,
) (map[string]map[string]bool, map[string]bool) {
	if len(exportedByPkg) == 0 {
		return nil, nil
	}
	aliases, dotImports := buildFileImportTargets(file, pkgNames, modulePath)
	imported := collectImportedAliasVars(aliases, exportedByPkg)
	dotVars := collectDotImportedVars(dotImports, exportedByPkg)
	return imported, dotVars
}

func collectImportedAliasVars(aliases map[string]string, exportedByPkg map[string]map[string]bool) map[string]map[string]bool {
	var imported map[string]map[string]bool
	for alias, target := range aliases {
		vars := exportedByPkg[target]
		if len(vars) == 0 {
			continue
		}
		if imported == nil {
			imported = map[string]map[string]bool{}
		}
		imported[alias] = vars
	}
	return imported
}

func collectDotImportedVars(dotImports []string, exportedByPkg map[string]map[string]bool) map[string]bool {
	var dotVars map[string]bool
	for _, target := range dotImports {
		for name := range exportedByPkg[target] {
			if dotVars == nil {
				dotVars = map[string]bool{}
			}
			dotVars[name] = true
		}
	}
	return dotVars
}

func unionBoolMaps(a, b map[string]bool) map[string]bool {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := cloneBoolMap(a)
	for k := range b {
		out[k] = true
	}
	return out
}

func collectPackageVarDecls(file *ast.File, dst map[string]map[string]bool, pkg string) {
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			collectVarSpecNames(spec, dst, pkg)
		}
	}
}

func collectVarSpecNames(spec ast.Spec, dst map[string]map[string]bool, pkg string) {
	vs, ok := spec.(*ast.ValueSpec)
	if !ok {
		return
	}
	for _, id := range vs.Names {
		if id.Name != "_" {
			addPkgVar(dst, pkg, id.Name)
		}
	}
}

func addPkgVar(dst map[string]map[string]bool, pkg, name string) {
	if dst[pkg] == nil {
		dst[pkg] = map[string]bool{}
	}
	dst[pkg][name] = true
}

func inspectFileTenantMiddleware(
	file *ast.File,
	pkgAssigned, pkgClobbered map[string]map[string]bool,
	pkg string,
	importTargets map[string]string,
) bool {
	discarded := map[*ast.CallExpr]bool{}
	diagnostics := tenantDiagnosticImports(file)
	markTenantMiddlewareDiscard(file, discarded)
	collectTopLevelTenantVarAssigns(file, pkgAssigned, pkg)
	for _, decl := range file.Decls {
		sc := &tenantLexicalScope{
			diagnostics:   diagnostics,
			discarded:     discarded,
			shadows:       map[string]bool{},
			localTenant:   map[string]bool{},
			pkgAssigned:   pkgAssigned,
			pkgClobbered:  pkgClobbered,
			pkg:           pkg,
			importTargets: importTargets,
		}
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				sc.shadows = funcSigShadows(d.Recv, d.Type)
				sc.walkStmts(d.Body.List)
			}
		case *ast.GenDecl:
			sc.walkNodeExprs(d)
		}
		if sc.installed {
			return true
		}
	}
	return hasDirectTenantMiddlewareInstall(file, discarded)
}

func collectTopLevelTenantVarAssigns(file *ast.File, pkgAssigned map[string]map[string]bool, pkg string) {
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, name := range tenantCtorValueSpecNames(vs) {
				addPkgVar(pkgAssigned, pkg, name)
			}
		}
	}
}

type tenantLexicalScope struct {
	discarded     map[*ast.CallExpr]bool
	diagnostics   map[string]bool
	loggers       map[string]bool
	indirect      map[string]ast.Expr
	shadows       map[string]bool
	localTenant   map[string]bool
	pkgVars       map[string]bool
	importedVars  map[string]map[string]bool
	importTargets map[string]string
	pkgAssigned   map[string]map[string]bool
	pkgClobbered  map[string]map[string]bool
	pkg           string
	installed     bool
}

func (s *tenantLexicalScope) clone() *tenantLexicalScope {
	return &tenantLexicalScope{
		diagnostics:   s.diagnostics,
		loggers:       maps.Clone(s.loggers),
		discarded:     s.discarded,
		indirect:      maps.Clone(s.indirect),
		shadows:       cloneBoolMap(s.shadows),
		localTenant:   cloneBoolMap(s.localTenant),
		pkgVars:       s.pkgVars,
		importedVars:  s.importedVars,
		importTargets: s.importTargets,
		pkgAssigned:   s.pkgAssigned,
		pkgClobbered:  s.pkgClobbered,
		pkg:           s.pkg,
	}
}

func (s *tenantLexicalScope) shadowName(name string, isTenantCtor bool) {
	if name == "" || name == "_" {
		return
	}
	delete(s.loggers, name)
	s.invalidateIndirect(name)
	s.shadows[name] = true
	if isTenantCtor {
		s.localTenant[name] = true
	} else {
		delete(s.localTenant, name)
	}
}

func (s *tenantLexicalScope) activeVars() map[string]bool {
	if len(s.pkgVars) == 0 {
		return s.localTenant
	}
	out := cloneBoolMap(s.localTenant)
	for k := range s.pkgVars {
		if !s.shadows[k] {
			out[k] = true
		}
	}
	return out
}

func (s *tenantLexicalScope) walkStmts(stmts []ast.Stmt) {
	for _, stmt := range stmts {
		if s.installed {
			return
		}
		s.walkStmt(stmt)
	}
}

func (s *tenantLexicalScope) walkStmt(stmt ast.Stmt) {
	if stmt == nil || s.installed {
		return
	}
	switch v := stmt.(type) {
	case *ast.BlockStmt:
		child := s.clone()
		child.walkStmts(v.List)
		s.installed = s.installed || child.installed
	case *ast.DeclStmt:
		s.walkDeclStmt(v)
	case *ast.AssignStmt:
		s.walkAssignStmt(v)
	case *ast.IncDecStmt:
		if id, ok := unparen(v.X).(*ast.Ident); ok {
			s.invalidateIndirect(id.Name)
		}
	case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		s.walkControlStmt(v)
	case *ast.CaseClause:
		s.walkExprSlice(v.List)
		child := s.clone()
		child.walkStmts(v.Body)
		s.installed = s.installed || child.installed
	case *ast.CommClause:
		child := s.clone()
		child.walkStmt(v.Comm)
		child.walkStmts(v.Body)
		s.installed = s.installed || child.installed
	default:
		s.walkNodeExprs(v)
	}
}

func (s *tenantLexicalScope) walkControlStmt(stmt ast.Stmt) {
	child := s.clone()
	switch v := stmt.(type) {
	case *ast.IfStmt:
		child.walkStmt(v.Init)
		child.walkNodeExprs(v.Cond)
		child.walkStmt(v.Body)
		child.walkStmt(v.Else)
	case *ast.ForStmt:
		child.walkStmt(v.Init)
		child.walkNodeExprs(v.Cond)
		child.walkStmt(v.Post)
		child.walkStmt(v.Body)
	case *ast.RangeStmt:
		child.walkNodeExprs(v.X)
		switch v.Tok {
		case token.DEFINE:
			child.shadowExpr(v.Key)
			child.shadowExpr(v.Value)
		case token.ASSIGN:
			child.recordAssignLHS(v.Key, token.ASSIGN, false)
			child.recordAssignLHS(v.Value, token.ASSIGN, false)
		}
		child.walkStmt(v.Body)
	case *ast.SwitchStmt:
		child.walkStmt(v.Init)
		child.walkNodeExprs(v.Tag)
		child.walkStmt(v.Body)
	case *ast.TypeSwitchStmt:
		child.walkStmt(v.Init)
		child.walkStmt(v.Assign)
		child.walkStmt(v.Body)
	case *ast.SelectStmt:
		child.walkStmt(v.Body)
	}
	s.installed = s.installed || child.installed
}

func (s *tenantLexicalScope) walkDeclStmt(ds *ast.DeclStmt) {
	gd, ok := ds.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		s.walkExprSlice(vs.Values)
		for i, id := range vs.Names {
			s.bindAssignment(id, token.DEFINE, vs.Values, i)
		}
	}
}

func (s *tenantLexicalScope) walkAssignStmt(as *ast.AssignStmt) {
	s.walkExprSlice(as.Rhs)
	for i, lhs := range as.Lhs {
		s.bindAssignment(lhs, as.Tok, as.Rhs, i)
	}
}

func (s *tenantLexicalScope) bindAssignment(lhs ast.Expr, tok token.Token, rhs []ast.Expr, i int) {
	isLogger := i < len(rhs) && s.loggerValue(rhs[i])
	s.recordAssignLHS(lhs, tok, i < len(rhs) && s.isTenantMiddlewareSource(rhs[i]))
	if id, ok := unparen(lhs).(*ast.Ident); ok && isLogger && id.Name != "_" {
		if s.loggers == nil {
			s.loggers = map[string]bool{}
		}
		s.loggers[id.Name] = true
	}
}

func (s *tenantLexicalScope) loggerValue(expr ast.Expr) bool {
	if id, ok := unparen(expr).(*ast.Ident); ok {
		return s.loggers[id.Name]
	}
	call, ok := unparen(expr).(*ast.CallExpr)
	if !ok || !s.diagnosticCall(call) {
		return false
	}
	name := unparen(call.Fun)
	if sel, ok := name.(*ast.SelectorExpr); ok {
		name = sel.Sel
	}
	switch exprText(name) {
	case "New", "Default", "With", "WithGroup":
		return true
	}
	return false
}

func (s *tenantLexicalScope) recordAssignLHS(lhs ast.Expr, tok token.Token, isCtor bool) {
	if id, ok := unparen(lhs).(*ast.Ident); ok {
		if id.Name == "_" {
			return
		}
		if tok == token.DEFINE {
			s.shadowName(id.Name, isCtor)
			return
		}
		s.recordReassign(id.Name, isCtor)
		return
	}
	if tok != token.DEFINE && lhs != nil {
		s.recordIndirectAssignment(lhs, isCtor)
	}
}

func (s *tenantLexicalScope) recordIndirectAssignment(lhs ast.Expr, isCtor bool) {
	if pkg, name, ok := s.importedAssignment(lhs); ok && s.pkgAssigned != nil {
		target := s.pkgClobbered
		if isCtor {
			target = s.pkgAssigned
		}
		addPkgVar(target, pkg, name)
		return
	}
	if !isCtor && len(s.indirect) == 0 {
		return
	}
	key := tenantStorageKey(lhs)
	if !isCtor {
		delete(s.indirect, key)
		return
	}
	if s.indirect == nil {
		s.indirect = make(map[string]ast.Expr)
	}
	if key != "" {
		s.indirect[key] = lhs
	}
}

func tenantStorageKey(e ast.Expr) string {
	var key strings.Builder
	if format.Node(&key, token.NewFileSet(), unparen(e)) != nil {
		return ""
	}
	return key.String()
}

func (s *tenantLexicalScope) invalidateIndirect(name string) {
	for key, expr := range s.indirect {
		ast.Inspect(expr, func(node ast.Node) bool {
			if id, ok := node.(*ast.Ident); ok && id.Name == name {
				delete(s.indirect, key)
				return false
			}
			return true
		})
	}
}

func (s *tenantLexicalScope) importedAssignment(lhs ast.Expr) (string, string, bool) {
	sel, ok := unparen(lhs).(*ast.SelectorExpr)
	if !ok {
		return "", "", false
	}
	x, ok := unparen(sel.X).(*ast.Ident)
	if !ok || s.shadows[x.Name] {
		return "", "", false
	}
	pkg, ok := s.importTargets[x.Name]
	return pkg, sel.Sel.Name, ok
}

func (s *tenantLexicalScope) isTenantMiddlewareSource(e ast.Expr) bool {
	return isTenantMiddlewareCtorExpr(e) || s.isActiveTenantRef(e, s.activeVars())
}

func (s *tenantLexicalScope) recordReassign(name string, isCtor bool) {
	delete(s.loggers, name)
	s.invalidateIndirect(name)
	if !isCtor {
		delete(s.localTenant, name)
		if !s.shadows[name] && s.pkgClobbered != nil {
			addPkgVar(s.pkgClobbered, s.pkg, name)
		}
		return
	}
	if s.shadows[name] {
		s.localTenant[name] = true
		return
	}
	if s.pkgAssigned != nil {
		addPkgVar(s.pkgAssigned, s.pkg, name)
	}
}

func (s *tenantLexicalScope) shadowExpr(e ast.Expr) {
	if id, ok := e.(*ast.Ident); ok {
		s.shadowName(id.Name, false)
	}
}

func (s *tenantLexicalScope) walkExprSlice(exprs []ast.Expr) {
	for _, e := range exprs {
		s.walkNodeExprs(e)
	}
}

func (s *tenantLexicalScope) walkNodeExprs(root ast.Node) {
	if root == nil || s.installed {
		return
	}
	active := s.activeVars()
	hasRefs := len(active) > 0 || len(s.importedVars) > 0 || len(s.indirect) > 0 || len(s.diagnostics) > 0
	ast.Inspect(root, func(n ast.Node) bool {
		if s.installed {
			return false
		}
		if fl, ok := n.(*ast.FuncLit); ok {
			s.walkFuncLit(fl)
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && s.diagnosticCall(call) {
			s.walkDiagnosticArgs(call.Args)
			return false
		}
		if hasRefs && s.isInstalledVarUseNode(n, active) {
			s.installed = true
			return false
		}
		return true
	})
}

func (s *tenantLexicalScope) walkDiagnosticArgs(args []ast.Expr) {
	for _, arg := range args {
		ast.Inspect(arg, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CallExpr:
				if _, ok := isTenantMiddlewareCtor(v); ok {
					if s.discarded != nil {
						s.discarded[v] = true
					}
				} else {
					s.walkNodeExprs(v)
				}
				return false
			case *ast.FuncLit:
				return false
			}
			return true
		})
	}
}

func (s *tenantLexicalScope) walkFuncLit(fl *ast.FuncLit) {
	if fl.Body == nil {
		return
	}
	child := s.clone()
	for name := range funcSigShadows(nil, fl.Type) {
		child.shadowName(name, false)
	}
	child.walkStmts(fl.Body.List)
	s.installed = s.installed || child.installed
}

func isTenantMiddlewareCtorExpr(e ast.Expr) bool {
	_, ok := isTenantMiddlewareCtor(unparen(e))
	return ok
}

func funcSigShadows(recv *ast.FieldList, fnType *ast.FuncType) map[string]bool {
	out := map[string]bool{}
	addFieldListNames(out, recv)
	if fnType != nil {
		addFieldListNames(out, fnType.Params)
		addFieldListNames(out, fnType.Results)
	}
	return out
}

func addFieldListNames(out map[string]bool, fl *ast.FieldList) {
	if fl == nil {
		return
	}
	for _, field := range fl.List {
		for _, id := range field.Names {
			if id.Name != "_" {
				out[id.Name] = true
			}
		}
	}
}

func cloneBoolMap(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func intersectMaps(a, b map[string]bool) map[string]bool {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	out := map[string]bool{}
	for k := range a {
		if b[k] {
			out[k] = true
		}
	}
	return out
}

func subtractMap(a, drop map[string]bool) map[string]bool {
	if len(a) == 0 {
		return nil
	}
	out := map[string]bool{}
	for k := range a {
		if !drop[k] {
			out[k] = true
		}
	}
	return out
}

func pkgInstallsTenantVars(
	files []*ast.File,
	pkgNames map[string]string,
	modulePath string,
	pkgVars map[string]bool,
	exportedByPkg map[string]map[string]bool,
) bool {
	for _, file := range files {
		importedVars, dotVars := fileImportedTenantVars(file, pkgNames, modulePath, exportedByPkg)
		vars := unionBoolMaps(pkgVars, dotVars)
		if len(vars) == 0 && len(importedVars) == 0 {
			continue
		}
		if hasInstalledPkgVarUse(file, vars, importedVars) {
			return true
		}
	}
	return false
}

func hasInstalledPkgVarUse(file *ast.File, vars map[string]bool, importedVars map[string]map[string]bool) bool {
	diagnostics := tenantDiagnosticImports(file)
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			sc := &tenantLexicalScope{
				diagnostics:  diagnostics,
				shadows:      funcSigShadows(d.Recv, d.Type),
				localTenant:  map[string]bool{},
				pkgVars:      vars,
				importedVars: importedVars,
			}
			sc.walkStmts(d.Body.List)
			if sc.installed {
				return true
			}
		case *ast.GenDecl:
			sc := &tenantLexicalScope{
				diagnostics:  diagnostics,
				shadows:      map[string]bool{},
				localTenant:  map[string]bool{},
				pkgVars:      vars,
				importedVars: importedVars,
			}
			sc.walkNodeExprs(d)
			if sc.installed {
				return true
			}
		}
	}
	return false
}

func isTenantMiddlewareCtor(n ast.Node) (*ast.CallExpr, bool) {
	_, method, call, isCall := selectorCall(n)
	if isCall && (method == "TenantMiddleware" || method == "ResolveMiddleware") {
		return call, true
	}
	return nil, false
}

func markTenantMiddlewareDiscard(file *ast.File, discarded map[*ast.CallExpr]bool) {
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.ExprStmt:
			if call, ok := isTenantMiddlewareCtor(unparen(v.X)); ok {
				discarded[call] = true
			}
		case *ast.AssignStmt:
			markTenantCtorExprsDiscarded(v.Rhs, discarded)
		case *ast.ValueSpec:
			markTenantCtorExprsDiscarded(v.Values, discarded)
		}
		return true
	})
}

func markTenantCtorExprsDiscarded(exprs []ast.Expr, discarded map[*ast.CallExpr]bool) {
	for _, expr := range exprs {
		if call, ok := isTenantMiddlewareCtor(unparen(expr)); ok {
			discarded[call] = true
		}
	}
}

func tenantCtorValueSpecNames(vs *ast.ValueSpec) []string {
	var names []string
	for i, expr := range vs.Values {
		if _, ok := isTenantMiddlewareCtor(unparen(expr)); !ok || i >= len(vs.Names) {
			continue
		}
		if vs.Names[i].Name != "_" {
			names = append(names, vs.Names[i].Name)
		}
	}
	return names
}

func hasDirectTenantMiddlewareInstall(file *ast.File, discarded map[*ast.CallExpr]bool) bool {
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if found {
			return false
		}
		if call, ok := isTenantMiddlewareCtor(n); ok && !discarded[call] {
			found = true
			return false
		}
		return true
	})
	return found
}

func (s *tenantLexicalScope) isInstalledVarUseNode(n ast.Node, active map[string]bool) bool {
	switch v := n.(type) {
	case *ast.CallExpr:
		return s.isActiveTenantRef(v.Fun, active) || s.anyTenantRef(v.Args, active)
	case *ast.ReturnStmt:
		return s.anyTenantRef(v.Results, active)
	case *ast.CompositeLit:
		return s.anyCompositeTenantRef(v.Elts, active)
	}
	return false
}

func tenantDiagnosticImports(file *ast.File) map[string]bool {
	out := map[string]bool{}
	for _, imp := range file.Imports {
		pkg, _ := strconv.Unquote(imp.Path.Value)
		var names string
		switch pkg {
		case "fmt":
			names = "Print Printf Println Sprint Sprintf Sprintln Fprint Fprintf Fprintln Append Appendf Appendln Errorf"
		case "log":
			names = "New Default Print Printf Println Fatal Fatalf Fatalln Panic Panicf Panicln"
		case "log/slog":
			names = "New Default With Debug Info Warn Error Log LogAttrs DebugContext InfoContext WarnContext ErrorContext"
		default:
			continue
		}
		alias := path.Base(pkg)
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if alias == "." {
			for _, name := range strings.Fields(names) {
				out[name] = true
			}
		} else if alias != "_" {
			out[alias+"."] = true
		}
	}
	return out
}

func (s *tenantLexicalScope) diagnosticCall(call *ast.CallExpr) bool {
	switch fn := unparen(call.Fun).(type) {
	case *ast.Ident:
		return !s.shadows[fn.Name] && s.diagnostics[fn.Name]
	case *ast.SelectorExpr:
		id, ok := unparen(fn.X).(*ast.Ident)
		return ok && (s.loggers[id.Name] || (!s.shadows[id.Name] && s.diagnostics[id.Name+"."]))
	}
	return false
}

func (s *tenantLexicalScope) isActiveTenantRef(e ast.Expr, active map[string]bool) bool {
	if len(s.indirect) > 0 && s.indirect[tenantStorageKey(e)] != nil {
		return true
	}
	switch v := unparen(e).(type) {
	case *ast.Ident:
		return active[v.Name]
	case *ast.SelectorExpr:
		x, ok := unparen(v.X).(*ast.Ident)
		if !ok || s.shadows[x.Name] {
			return false
		}
		return s.importedVars[x.Name][v.Sel.Name]
	}
	return false
}

func (s *tenantLexicalScope) anyTenantRef(exprs []ast.Expr, active map[string]bool) bool {
	for _, e := range exprs {
		if s.isActiveTenantRef(e, active) {
			return true
		}
	}
	return false
}

func (s *tenantLexicalScope) anyCompositeTenantRef(elts []ast.Expr, active map[string]bool) bool {
	for _, e := range elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if s.isActiveTenantRef(kv.Value, active) {
				return true
			}
		} else if s.isActiveTenantRef(e, active) {
			return true
		}
	}
	return false
}

func checkEntityTenantConfig(p *contracts.Pass, e EntityInfo, mounted, usesPkg bool) (contracts.Diagnostic, bool) {
	if e.MultiTenant && !mounted {
		d := diag(p, contracts.RuleTenantMisconfigured, e.File, e.Pos, fmt.Sprintf(
			"entity %q enables Scope.MultiTenant, but no tenant.ResolveMiddleware or tenant.TenantMiddleware is mounted",
			e.Name))
		d.Suggestion = "mount app.Use(tenant.ResolveMiddleware(resolveTenant)) so every request carries a verified tenant ID"
		d.Evidence = map[string]string{"entity": e.Name, "issue": "tenant_middleware_missing"}
		return d, true
	}
	if e.MultiTenant || e.ScopeUnread || !e.Exposed() || e.Public || !e.FieldsResolved || piicheck.Scoped(e.OwnerField, e.MultiTenant, e.readGated) {
		return contracts.Diagnostic{}, false
	}
	tenantCol := findTenantColumn(e.Fields)
	if tenantCol == "" {
		return contracts.Diagnostic{}, false
	}
	why := "declares a tenant column without Scope.MultiTenant: true"
	if usesPkg {
		why = "declares a tenant column in a multi-tenant app without Scope.MultiTenant: true"
	}
	d := diag(p, contracts.RuleTenantMisconfigured, e.File, e.Pos, fmt.Sprintf(
		"entity %q has field %q and %s: auto-CRUD/MCP will not isolate rows by tenant",
		e.Name, tenantCol, why))
	d.Suggestion = "set Scope: &entity.ScopeConfig{MultiTenant: true} (or wrap with tenant.WithMultiTenant)"
	d.Evidence = map[string]string{"entity": e.Name, "field": tenantCol, "issue": "missing_multitenant_scope"}
	return d, true
}

func findTenantColumn(fields []string) string {
	for _, fld := range fields {
		if tenantColumnNames[strings.ToLower(strings.TrimSpace(fld))] {
			return fld
		}
	}
	return ""
}

// --- GOFASTR1906: Unguarded sensitive GET routes/screens ---

var sensitiveGetSegments = map[string]bool{
	"admin": true, "settings": true, "billing": true, "account": true,
	"users": true, "invoices": true, "audit-log": true, "audit_log": true,
	"api-keys": true, "apikeys": true, "secrets": true, "tenants": true,
}

// publicGetBypassSegments make a path public when they come before the
// sensitive segment: /docs/admin is a page about admins, /admin/docs is not.
var publicGetBypassSegments = map[string]bool{
	"signup": true, "register": true, "health": true, "metrics": true, "public": true, "docs": true,
}

// signInSegments make a path public anywhere: /admin/login has to be open.
var signInSegments = map[string]bool{"login": true, "signin": true, "logout": true}

func checkUnguardedSensitiveGet(p *contracts.Pass) []contracts.Diagnostic {
	table := Routes(p)
	if !table.Registered {
		return nil
	}
	var out []contracts.Diagnostic
	for _, r := range table.Routes {
		if frameworkSource(p, r.File) || strings.HasPrefix(r.File, "examples/") {
			continue
		}
		if strings.ToUpper(r.Method) != "GET" || r.Guarded {
			continue
		}
		seg := matchedSensitiveSegment(r.Pattern)
		if seg == "" {
			continue
		}
		d := diag(p, contracts.RuleUnguardedSensitiveGet, r.File, r.Pos, fmt.Sprintf(
			"GET %s exposes sensitive segment %q with no access guard on its group or handler",
			r.Pattern, seg))
		d.Suggestion = "mount inside an access-guarded group (routegroup.WithAccess / auth.RequireAuth) or document with //gofastr:allow(GOFASTR1906) <why>"
		d.Evidence = map[string]string{"method": "GET", "pattern": r.Pattern, "segment": seg}
		out = append(out, d)
	}
	return out
}

func matchedSensitiveSegment(pattern string) string {
	clean := path.Clean("/" + strings.TrimSpace(strings.ToLower(pattern)))
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	if slices.ContainsFunc(parts, func(seg string) bool { return signInSegments[seg] }) {
		return ""
	}
	for _, seg := range parts {
		if publicGetBypassSegments[seg] {
			return ""
		}
		if sensitiveGetSegments[seg] {
			return seg
		}
	}
	return ""
}

// --- GOFASTR2007–2010: Hand-rolled HTML page, auth, middleware, and UI patterns ---

var (
	reFullHTMLDoc         = regexp.MustCompile(`(?i)(?:<!doctype\s+html|<html[\s>]|<head[\s>]|<body[\s>])`)
	handrolledAuthImports = []string{
		"github.com/golang-jwt/jwt",
		"github.com/dgrijalva/jwt-go",
		"github.com/lestrrat-go/jwx",
		"github.com/gorilla/sessions",
		"github.com/alexedwards/scs",
	}
	// sessionCookieWords are compared with whole words of a cookie's name.
	sessionCookieWords = map[string]bool{
		"session": true, "sessionid": true, "sessid": true, "sid": true, "phpsessid": true, "jsessionid": true,
		"auth": true, "jwt": true, "token": true, "sessiontoken": true, "authtoken": true, "accesstoken": true, "refreshtoken": true,
	}
	crossCuttingHeaders = map[string]string{
		"access-control-allow-origin": "CORS middleware via app.Use",
		"x-frame-options":             "GoFastr default security-headers middleware",
		"content-security-policy":     "GoFastr default CSP middleware",
		"strict-transport-security":   "GoFastr default security-headers middleware",
		"x-content-type-options":      "GoFastr default security-headers middleware",
	}
	handrolledUIClassRecipes = []struct {
		needle string
		recipe string
	}{
		{"modal-backdrop", "preset.Modal or ui.ConfirmAction"},
		{"modal-overlay", "preset.Modal or ui.ConfirmAction"},
		{"modal-dialog", "preset.Modal or ui.ConfirmAction"},
		{"filter-sidebar", "ui.FilterToolbar"},
		{"filter-bar", "ui.FilterToolbar"},
		{"tab-strip", "ui.Tabs"},
		{"tab-bar", "ui.Tabs"},
		{"toast-container", "preset.ToastStack"},
		{"toast-notification", "ui.Notification"},
		{"pagination-bar", "ui.Pagination"},
		{"dropdown-menu", "ui.Dropdown or ui.Menu"},
	}
)

func checkHandrolledRecipes(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	appUsesBatteryAuth := false
	for _, f := range p.AppFiles() {
		if file, ok := p.AST(f.Rel); ok && importsAny(file, "battery/auth") {
			appUsesBatteryAuth = true
			break
		}
	}

	for _, f := range p.AppFiles() {
		if frameworkSource(p, f.Rel) || hasPrefixAny(f.Rel, designSystemPrefixes) || strings.HasPrefix(f.Rel, "examples/") {
			continue
		}
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		if !importsAny(file, "battery/email") {
			out = append(out, checkHandrolledHTMLPage(p, f.Rel, file)...)
		}
		out = append(out, checkHandrolledAuth(p, f.Rel, file, appUsesBatteryAuth)...)
		out = append(out, checkHandrolledMiddleware(p, f.Rel, file)...)
		out = append(out, checkHandrolledUIPattern(p, f.Rel, file)...)
		out = append(out, checkHandrolledBackgroundJob(p, f.Rel, file)...)
		out = append(out, checkHandrolledSSE(p, f.Rel, file)...)
		out = append(out, checkHandrolledFileUpload(p, f.Rel, file)...)
	}
	return out
}

func checkHandrolledHTMLPage(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if pos, ok := findDirectHTMLTemplateImport(file); ok {
		d := diag(p, contracts.RuleHandrolledHTMLPage, rel, pos,
			"imports html/template directly instead of rendering through GoFastr Screens + ui.Stack")
		d.Suggestion = "register a GoFastr screen (app.NewScreen) with ui.Stack and framework/ui components"
		d.Evidence = map[string]string{"pattern": "html/template"}
		return []contracts.Diagnostic{d}
	}
	if pos, ok := findRawHTMLDocLiteral(file); ok {
		d := diag(p, contracts.RuleHandrolledHTMLPage, rel, pos,
			"writes a raw HTML document string instead of using GoFastr Screens + ui.Stack")
		d.Suggestion = "render pages as an app.NewScreen with ui.Stack so theme tokens, CSP nonces, dark mode, and client routing apply automatically"
		d.Evidence = map[string]string{"pattern": "raw_html_document"}
		return []contracts.Diagnostic{d}
	}
	return nil
}

func findDirectHTMLTemplateImport(file *ast.File) (token.Pos, bool) {
	if !importsAny(file, "html/template") || importsAny(file, "core-ui/app", "framework/uihost") {
		return token.NoPos, false
	}
	for _, imp := range file.Imports {
		if target, err := strconv.Unquote(imp.Path.Value); err == nil && target == "html/template" {
			return imp.Pos(), true
		}
	}
	return token.NoPos, false
}

func findRawHTMLDocLiteral(file *ast.File) (token.Pos, bool) {
	var pos token.Pos
	ast.Inspect(file, func(n ast.Node) bool {
		if pos.IsValid() {
			return false
		}
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		if val, err := strconv.Unquote(lit.Value); err == nil && reFullHTMLDoc.MatchString(val) {
			pos = lit.Pos()
			return false
		}
		return true
	})
	return pos, pos.IsValid()
}

func checkHandrolledAuth(p *contracts.Pass, rel string, file *ast.File, appUsesBatteryAuth bool) []contracts.Diagnostic {
	if importsAny(file, "battery/auth") {
		return nil
	}
	if d, ok := checkHandrolledAuthImport(p, rel, file); ok {
		return []contracts.Diagnostic{d}
	}
	if d, ok := checkManualSessionCookie(p, rel, file); ok {
		return []contracts.Diagnostic{d}
	}
	if appUsesBatteryAuth {
		return nil
	}
	if d, ok := checkHandrolledLoginRoute(p, rel); ok {
		return []contracts.Diagnostic{d}
	}
	return nil
}

func checkHandrolledAuthImport(p *contracts.Pass, rel string, file *ast.File) (contracts.Diagnostic, bool) {
	for _, imp := range file.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if bad := matchHandrolledAuthImport(target); bad != "" {
			d := diag(p, contracts.RuleHandrolledAuth, rel, imp.Pos(), fmt.Sprintf(
				"imports %s directly for auth/sessions instead of battery/auth", bad))
			d.Suggestion = "use battery/auth (auth.New + auth.SessionMiddleware or auth.WithBFFPosture) for sessions, tokens, CSRF binding, and dev_session support"
			d.Evidence = map[string]string{"import": target}
			return d, true
		}
	}
	return contracts.Diagnostic{}, false
}

func matchHandrolledAuthImport(target string) string {
	for _, bad := range handrolledAuthImports {
		if inModule(target, bad) {
			return bad
		}
	}
	return ""
}

func checkManualSessionCookie(p *contracts.Pass, rel string, file *ast.File) (contracts.Diagnostic, bool) {
	aliases := importAliases(file)
	var found contracts.Diagnostic
	matched := false
	ast.Inspect(file, func(n ast.Node) bool {
		if matched {
			return false
		}
		call, ok := qualifiedCall(n, aliases, "net/http", "SetCookie")
		if !ok || len(call.Args) < 2 {
			return true
		}
		if name, isSession := sessionCookieName(call.Args[1]); isSession {
			d := diag(p, contracts.RuleHandrolledAuth, rel, call.Pos(), fmt.Sprintf(
				"sets auth/session cookie %q manually via http.SetCookie instead of battery/auth", name))
			d.Suggestion = "let battery/auth manage session cookies (rotation, signing, HttpOnly/Secure/SameSite, CSRF)"
			d.Evidence = map[string]string{"cookie": name}
			found = d
			matched = true
			return false
		}
		return true
	})
	return found, matched
}

func sessionCookieName(arg ast.Expr) (string, bool) {
	cookieLit := compositeOf(arg)
	if cookieLit == nil {
		return "", false
	}
	for _, elt := range cookieLit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok || !isIdentNamed(kv.Key, "Name") {
			continue
		}
		if name, ok := stringLit(kv.Value); ok && namesASession(name) {
			return name, true
		}
	}
	return "", false
}

func namesASession(cookie string) bool {
	words := strings.FieldsFunc(spaceCamelWords(cookie), func(r rune) bool { return strings.ContainsRune("_-. ", r) })
	return slices.ContainsFunc(words, func(w string) bool { return sessionCookieWords[strings.ToLower(w)] })
}

// spaceCamelWords puts a space where a camel-case name starts a word:
// userSession, JWTToken. A name in one case, such as PHPSESSID, is one word.
func spaceCamelWords(name string) string {
	rs := []rune(name)
	var b strings.Builder
	for i, r := range rs {
		if i > 0 && unicode.IsUpper(r) {
			afterLower := unicode.IsLower(rs[i-1]) || unicode.IsDigit(rs[i-1])
			startsWord := unicode.IsUpper(rs[i-1]) && i+1 < len(rs) && unicode.IsLower(rs[i+1])
			if afterLower || startsWord {
				b.WriteByte(' ')
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}

func checkHandrolledLoginRoute(p *contracts.Pass, rel string) (contracts.Diagnostic, bool) {
	for _, r := range Routes(p).Routes {
		if r.File != rel || strings.ToUpper(r.Method) != "POST" {
			continue
		}
		low := strings.ToLower(strings.TrimRight(r.Pattern, "/"))
		if low == "/login" || low == "/signin" || strings.HasSuffix(low, "/login") {
			d := diag(p, contracts.RuleHandrolledAuth, r.File, r.Pos, fmt.Sprintf(
				"hand-written POST %s route with no battery/auth configured", r.Pattern))
			d.Suggestion = "mount battery/auth instead of hand-rolling login endpoints and password/session handling"
			d.Evidence = map[string]string{"route": r.Pattern}
			return d, true
		}
	}
	return contracts.Diagnostic{}, false
}

func checkHandrolledMiddleware(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	reported := false
	ast.Inspect(file, func(n ast.Node) bool {
		if reported {
			return false
		}
		_, method, call, ok := selectorCall(n)
		if !ok || (method != "Set" && method != "Add") || len(call.Args) < 1 {
			return true
		}
		hdr, ok := stringLit(call.Args[0])
		if !ok {
			return true
		}
		if recipe, hit := crossCuttingHeaders[strings.ToLower(strings.TrimSpace(hdr))]; hit {
			d := diag(p, contracts.RuleHandrolledMiddleware, rel, call.Pos(), fmt.Sprintf(
				"sets cross-cutting header %q directly instead of using %s", hdr, recipe))
			d.Suggestion = fmt.Sprintf("remove per-handler %s writes and configure %s once via app.Use(...)", hdr, recipe)
			d.Evidence = map[string]string{"header": hdr, "recipe": recipe}
			out = append(out, d)
			reported = true
			return false
		}
		return true
	})
	return out
}

func checkHandrolledUIPattern(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	seen := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		val, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		low := strings.ToLower(val)
		for _, pat := range handrolledUIClassRecipes {
			if strings.Contains(low, pat.needle) && !strings.Contains(low, "fui-") && !strings.Contains(low, "cui-") {
				if seen[pat.recipe] {
					continue
				}
				seen[pat.recipe] = true
				d := diag(p, contracts.RuleHandrolledUIPattern, rel, lit.Pos(), fmt.Sprintf(
					"hand-rolled UI widget class %q where GoFastr ships %s", pat.needle, pat.recipe))
				d.Suggestion = fmt.Sprintf("compose %s (or framework/headless) instead of hand-rolling %q", pat.recipe, pat.needle)
				d.Evidence = map[string]string{"pattern": pat.needle, "recipe": pat.recipe}
				out = append(out, d)
			}
		}
		return true
	})
	return out
}

// --- GOFASTR1907: Unverified inbound webhook endpoint ---

var webhookPathSegments = map[string]bool{
	"webhook": true, "webhooks": true, "hooks": true,
}

var webhookVerifyIdents = []string{
	"verifysignature", "validatesignature", "verifywebhook", "constructevent", "checksignature", "verifymac", "hmac",
}

func checkUnverifiedWebhook(p *contracts.Pass) []contracts.Diagnostic {
	table := Routes(p)
	if !table.Registered {
		return nil
	}
	var out []contracts.Diagnostic
	for _, r := range table.Routes {
		if !isCandidateWebhookRoute(p, r) || routeHasWebhookVerification(p, r) {
			continue
		}
		d := diag(p, contracts.RuleUnverifiedWebhook, r.File, r.Pos, fmt.Sprintf(
			"POST %s receives inbound webhooks with no battery/webhook or HMAC signature verification detected in %s",
			r.Pattern, r.File))
		d.Suggestion = "verify the raw payload signature via battery/webhook or crypto/hmac before handling the webhook"
		d.Evidence = map[string]string{"method": "POST", "pattern": r.Pattern}
		out = append(out, d)
	}
	return out
}

func isCandidateWebhookRoute(p *contracts.Pass, r Route) bool {
	if frameworkSource(p, r.File) || strings.HasPrefix(r.File, "examples/") {
		return false
	}
	if strings.ToUpper(r.Method) != "POST" {
		return false
	}
	clean := path.Clean("/" + strings.TrimSpace(r.Pattern))
	for _, seg := range strings.Split(strings.Trim(clean, "/"), "/") {
		if webhookPathSegments[strings.ToLower(seg)] {
			return true
		}
	}
	return false
}

func routeHasWebhookVerification(p *contracts.Pass, r Route) bool {
	regFile, ok := p.AST(r.File)
	if !ok {
		return false
	}
	if fileVerifiesWebhook(regFile) {
		return true
	}
	return handlerHasWebhookVerification(p, r, regFile)
}

func fileVerifiesWebhook(file *ast.File) bool {
	return importsAny(file, "battery/webhook", "crypto/hmac") || fileHasWebhookVerification(file)
}

type handlerRef struct {
	pkgAlias string
	name     string
	method   bool
}

func handlerHasWebhookVerification(p *contracts.Pass, r Route, regFile *ast.File) bool {
	refs := parseHandlerRefs(r.Handler)
	if len(refs) == 0 {
		return false
	}
	aliases := importAliases(regFile)
	regDir := filepath.ToSlash(filepath.Dir(r.File))
	for _, ref := range refs {
		if resolvedHandlerVerifiesWebhook(p, regDir, aliases, ref) {
			return true
		}
	}
	return false
}

func parseHandlerRefs(handler string) []handlerRef {
	expr, err := parser.ParseExpr(strings.TrimSpace(handler))
	if err != nil {
		return nil
	}
	var refs []handlerRef
	collectHandlerRefs(expr, &refs)
	return refs
}

func collectHandlerRefs(e ast.Expr, refs *[]handlerRef) {
	switch v := unparen(e).(type) {
	case *ast.Ident:
		*refs = append(*refs, handlerRef{name: v.Name})
	case *ast.SelectorExpr:
		if id, ok := unparen(v.X).(*ast.Ident); ok {
			*refs = append(*refs, handlerRef{pkgAlias: id.Name, name: v.Sel.Name, method: true})
		}
	case *ast.CallExpr:
		collectHandlerRefs(v.Fun, refs)
		for _, arg := range v.Args {
			collectHandlerRefs(arg, refs)
		}
	}
}

func resolvedHandlerVerifiesWebhook(p *contracts.Pass, regDir string, aliases map[string]string, ref handlerRef) bool {
	targetPkg, ok := resolveHandlerTargetPkg(p.ModulePath, aliases, ref.pkgAlias)
	if !ok {
		return false
	}
	wantMethod := ref.method && targetPkg == ""
	for _, f := range p.AppFiles() {
		if !matchesHandlerScope(f, regDir, targetPkg) {
			continue
		}
		file, loaded := p.AST(f.Rel)
		if loaded && fileDeclaresFunc(file, ref.name, wantMethod) && fileVerifiesWebhook(file) {
			return true
		}
	}
	return false
}

func resolveHandlerTargetPkg(modulePath string, aliases map[string]string, pkgAlias string) (string, bool) {
	if pkgAlias == "" {
		return "", true
	}
	impPath, ok := aliases[pkgAlias]
	if !ok {
		return "", true
	}
	modPkg, internal := modulePackage(modulePath, impPath)
	return modPkg, internal
}

func matchesHandlerScope(f contracts.SourceFile, regDir, targetPkg string) bool {
	if targetPkg != "" {
		return f.Package == targetPkg
	}
	return filepath.ToSlash(filepath.Dir(f.Rel)) == regDir
}

func fileDeclaresFunc(file *ast.File, name string, wantMethod bool) bool {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != name {
			continue
		}
		if !wantMethod || fn.Recv != nil {
			return true
		}
	}
	return false
}

func fileHasWebhookVerification(file *ast.File) bool {
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if found {
			return false
		}
		if name := webhookIdentName(n); name != "" && containsAnySignal(strings.ToLower(name), webhookVerifyIdents) {
			found = true
			return false
		}
		return true
	})
	return found
}

func webhookIdentName(n ast.Node) string {
	switch x := n.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	default:
		return ""
	}
}

// --- GOFASTR2011: Unmanaged background goroutine or ticker ---

func checkHandrolledBackgroundJob(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if importsAny(file, "battery/queue", "framework/cron") {
		return nil
	}
	var out []contracts.Diagnostic
	reported := false
	ast.Inspect(file, func(n ast.Node) bool {
		if reported {
			return false
		}
		switch x := n.(type) {
		case *ast.GoStmt:
			if _, isLit := x.Call.Fun.(*ast.FuncLit); isLit {
				d := diag(p, contracts.RuleHandrolledBackgroundJob, rel, x.Pos(),
					"spawns an unmanaged `go func()` without battery/queue or framework/cron")
				d.Suggestion = "enqueue durable async work with battery/queue or schedule recurring tasks with framework/cron"
				d.Evidence = map[string]string{"pattern": "go func()"}
				out = append(out, d)
				reported = true
				return false
			}
		case *ast.CallExpr:
			recv, method, call, ok := selectorCall(x)
			if ok && exprText(recv) == "time" && (method == "NewTicker" || method == "Tick") {
				d := diag(p, contracts.RuleHandrolledBackgroundJob, rel, call.Pos(),
					fmt.Sprintf("creates an unmanaged `time.%s` loop instead of using framework/cron or battery/queue", method))
				d.Suggestion = "register recurring jobs with framework/cron so lifecycle shutdown, observability, and retries are managed"
				d.Evidence = map[string]string{"pattern": "time." + method}
				out = append(out, d)
				reported = true
				return false
			}
		}
		return true
	})
	return out
}

// --- GOFASTR2012: Hand-rolled SSE text/event-stream endpoint ---

func checkHandrolledSSE(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if importsAny(file, "framework/live") {
		return nil
	}
	var out []contracts.Diagnostic
	reported := false
	ast.Inspect(file, func(n ast.Node) bool {
		if reported {
			return false
		}
		_, method, call, ok := selectorCall(n)
		if !ok || (method != "Set" && method != "Add") || len(call.Args) < 2 {
			return true
		}
		hdr, ok1 := stringLit(call.Args[0])
		val, ok2 := stringLit(call.Args[1])
		if ok1 && ok2 && strings.EqualFold(strings.TrimSpace(hdr), "content-type") &&
			strings.Contains(strings.ToLower(val), "text/event-stream") {
			d := diag(p, contracts.RuleHandrolledSSE, rel, call.Pos(),
				"sets Content-Type: text/event-stream directly instead of using data-cui-poll or GoFastr's /__gofastr/sse bus")
			d.Suggestion = "prefer passive polling (data-cui-poll) for freshness, or push onto /__gofastr/sse via framework/live"
			d.Evidence = map[string]string{"content_type": val}
			out = append(out, d)
			reported = true
			return false
		}
		return true
	})
	return out
}

// --- GOFASTR2013: Hand-rolled raw multipart file upload to disk ---

func checkHandrolledFileUpload(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if importsAny(file, "battery/storage", "framework/file", "framework/imagefield") {
		return nil
	}
	uploadPos, diskWritePos := findMultipartDiskWritePositions(file)
	if !uploadPos.IsValid() || !diskWritePos.IsValid() {
		return nil
	}
	d := diag(p, contracts.RuleHandrolledFileUpload, rel, diskWritePos,
		"reads multipart file uploads and writes directly to local disk instead of using battery/storage")
	d.Suggestion = "store uploaded files through battery/storage (or framework/file / framework/imagefield) for MIME/size validation and signed URLs"
	d.Evidence = map[string]string{"pattern": "multipart_to_local_disk"}
	return []contracts.Diagnostic{d}
}

func findMultipartDiskWritePositions(file *ast.File) (uploadPos, diskWritePos token.Pos) {
	ast.Inspect(file, func(n ast.Node) bool {
		if !uploadPos.IsValid() {
			if pos, ok := multipartUploadPos(n); ok {
				uploadPos = pos
			}
		}
		if !diskWritePos.IsValid() {
			if pos, ok := directDiskWritePos(n); ok {
				diskWritePos = pos
			}
		}
		return true
	})
	return uploadPos, diskWritePos
}

func multipartUploadPos(n ast.Node) (token.Pos, bool) {
	if _, method, call, ok := selectorCall(n); ok && (method == "FormFile" || method == "ParseMultipartForm") {
		return call.Pos(), true
	}
	if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "MultipartForm" {
		return sel.Pos(), true
	}
	return token.NoPos, false
}

func directDiskWritePos(n ast.Node) (token.Pos, bool) {
	recv, method, call, ok := selectorCall(n)
	if ok && exprText(recv) == "os" && (method == "Create" || method == "WriteFile") {
		return call.Pos(), true
	}
	return token.NoPos, false
}
