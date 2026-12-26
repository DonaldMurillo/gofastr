package analyzers

import (
	"go/ast"
	"go/token"
	"path"
	"slices"
)

// A nil value with bound=true is a local we cannot read. In particular it
// hides a same-named package variable or import just as a literal would.
func localEntityValue(root ast.Decl, use *ast.Ident) (value ast.Expr, bound bool) {
	ast.PreorderStack(root, nil, func(n ast.Node, stack []ast.Node) bool {
		if n.Pos() >= use.Pos() {
			return false
		}
		if entityNameHidden(n, use) {
			value, bound = nil, true
		} else if rhs, hit := entityBinding(n, stack, use); hit {
			value, bound = rhs, true
		}
		return true
	})
	return value, bound
}

func entityNameHidden(n ast.Node, use *ast.Ident) bool {
	switch v := n.(type) {
	case *ast.FuncDecl:
		return funcSigShadows(v.Recv, v.Type)[use.Name]
	case *ast.FuncLit:
		return v.End() > use.Pos() && funcSigShadows(nil, v.Type)[use.Name]
	case *ast.RangeStmt:
		return v.Body.Pos() < use.Pos() && (v.Tok == token.ASSIGN || v.End() > use.Pos()) &&
			(isIdentNamed(v.Key, use.Name) || isIdentNamed(v.Value, use.Name))
	}
	return false
}

func entityBinding(n ast.Node, stack []ast.Node, use *ast.Ident) (ast.Expr, bool) {
	if n.End() > use.Pos() {
		return nil, false
	}
	switch v := n.(type) {
	case *ast.AssignStmt:
		i := slices.IndexFunc(v.Lhs, func(e ast.Expr) bool { return isIdentNamed(unparen(e), use.Name) })
		if i < 0 {
			return nil, false
		}
		// A write, even a conditional one, invalidates the original value.
		if v.Tok != token.DEFINE {
			return nil, true
		}
		return entityInitializer(stack, use, i, v.Rhs)
	case *ast.ValueSpec:
		return entityInitializer(stack, use, indexOfName(v.Names, use.Name), v.Values)
	}
	return nil, false
}

func entityInitializer(stack []ast.Node, use *ast.Ident, i int, values []ast.Expr) (ast.Expr, bool) {
	if i < 0 {
		return nil, false
	}
	for _, parent := range slices.Backward(stack) {
		switch parent.(type) {
		case *ast.BlockStmt, *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.CaseClause, *ast.CommClause:
			if parent.End() <= use.Pos() {
				return nil, false
			}
			if i >= len(values) {
				return nil, true
			}
			return values[i], true
		}
	}
	return nil, false
}

// Match a direct wrapper in the registration block. A conditional call or a
// call in another function doesn't establish isolation on every path.
func (s configSite) tenantWrapped(reg *ast.CallExpr, name string, stack []ast.Node) bool {
	for _, parent := range slices.Backward(stack) {
		switch v := parent.(type) {
		case *ast.BlockStmt:
			return s.blockWrapsEntity(v.List, reg, name)
		case *ast.CallExpr:
			return s.tenantWrapperArg(v) == reg
		case *ast.ExprStmt, *ast.AssignStmt, *ast.DeclStmt, *ast.GenDecl, *ast.ValueSpec, *ast.ParenExpr:
			continue
		default:
			return false
		}
	}
	return false
}

func (s configSite) blockWrapsEntity(stmts []ast.Stmt, reg *ast.CallExpr, name string) bool {
	receiver, method, _, _ := selectorCall(reg)
	app, _ := unparen(receiver).(*ast.Ident)
	start := slices.IndexFunc(stmts, func(stmt ast.Stmt) bool { return stmt.Pos() >= reg.End() })
	if start < 0 {
		return false
	}
	for _, call := range blockSetupCalls(stmts[start:], false) {
		target, ok := s.tenantWrapperArg(call).(*ast.Ident)
		if !ok {
			continue
		}
		value, _ := localEntityValue(s.decl, target)
		if unparen(value) == reg {
			return true
		}
		lookup := registryLookup(value)
		if method == "Entity" && app != nil && lookup.literal && lookup.name == name && lookup.sameApp(s.decl, app.Name, reg.End()) {
			return true
		}
	}
	return false
}

func statementValue(stmt ast.Stmt) ast.Expr {
	switch v := stmt.(type) {
	case *ast.IfStmt:
		return statementValue(v.Init)
	case *ast.SwitchStmt:
		return statementValue(v.Init)
	case *ast.TypeSwitchStmt:
		return statementValue(v.Init)
	case *ast.ForStmt:
		return statementValue(v.Init)
	case *ast.ExprStmt:
		return v.X
	case *ast.AssignStmt:
		if len(v.Rhs) == 1 {
			return v.Rhs[0]
		}
	}
	return nil
}

func (s configSite) tenantWrapperArg(expr ast.Expr) ast.Expr {
	recv, method, call, ok := selectorCall(unparen(expr))
	if !ok || method != "WithMultiTenant" || len(call.Args) != 2 {
		return nil
	}
	pkg, ok := recv.(*ast.Ident)
	if !ok || s.aliases[pkg.Name] != frameworkPkg && s.aliases[pkg.Name] != frameworkPkg+"/tenant" {
		return nil
	}
	if _, shadowed := localEntityValue(s.decl, pkg); shadowed {
		return nil
	}
	return unparen(call.Args[0])
}

// App.Entity returns the app. Registry.Get returns the registered pointer.
// A standalone Define with the same name creates a different entity.
type tenantLookup struct {
	app, name string
	literal   bool
	pos       token.Pos
}

func registryLookup(value ast.Expr) tenantLookup {
	recv, method, call, ok := selectorCall(unparen(value))
	if !ok || method != "Get" || len(call.Args) != 1 {
		return tenantLookup{}
	}
	registry, ok := recv.(*ast.SelectorExpr)
	if !ok || registry.Sel.Name != "Registry" {
		return tenantLookup{}
	}
	app, ok := unparen(registry.X).(*ast.Ident)
	if !ok {
		return tenantLookup{}
	}
	name, literal := stringLit(call.Args[0])
	return tenantLookup{app.Name, name, literal, call.Pos()}
}

// An indirect wrapper leaves isolation unknown. Keep it distinct from a
// proven wrapper so it cannot establish PII isolation or tenant middleware.
type indirectWrapper struct {
	fn     *ast.FuncDecl
	lookup tenantLookup
	param  int
}

func (s configSite) indirectTenantWrapper(reg *ast.CallExpr, name string) bool {
	recv, method, _, _ := selectorCall(reg)
	app, ok := unparen(recv).(*ast.Ident)
	if !ok || method != "Entity" {
		return false
	}
	pkg := s.wrapperPackage()
	if len(pkg.wrappers) == 0 || !slices.Contains(setupCalls(s.decl, false), reg) {
		return false
	}
	for _, w := range pkg.wrappers {
		if w.fn == s.decl {
			if !w.lookup.literal && w.lookup.sameApp(s.decl, app.Name, reg.End()) {
				return true
			}
		} else if w.helperMatches(pkg, s.decl, reg.End(), app.Name, name) {
			return true
		}
	}
	return false
}

func (w indirectWrapper) helperMatches(pkg *tenantPackage, decl ast.Decl, after token.Pos, app, name string) bool {
	if w.lookup.literal && w.lookup.name != name {
		return false
	}
	return w.mayWrap(decl, after, app, name) || w.sharedCaller(pkg, decl, app, name)
}

func (l tenantLookup) sameApp(decl ast.Decl, app string, after token.Pos) bool {
	return l.app == app && l.pos > after && !changesApp(decl, app, after, l.pos)
}

type tenantPackage struct {
	wrappers  []indirectWrapper
	functions []*ast.FuncDecl
}

func (s configSite) wrapperPackage() *tenantPackage {
	type packageKey struct{ dir, name string }
	byPackage := s.pass.Memo("analyzers.tenantWrappers", func() any {
		out := map[packageKey]*tenantPackage{}
		for _, f := range s.pass.AppFiles() {
			file, ok := s.pass.AST(f.Rel)
			if !ok {
				continue
			}
			key := packageKey{path.Dir(f.Rel), file.Name.Name}
			if out[key] == nil {
				out[key] = &tenantPackage{}
			}
			out[key].indexFile(file)
		}
		return out
	}).(map[packageKey]*tenantPackage)
	return byPackage[packageKey{path.Dir(s.file), s.fileAST.Name.Name}]
}

func (pkg *tenantPackage) indexFile(file *ast.File) {
	site := configSite{aliases: importAliases(file)}
	canWrap := importsAny(file, "framework", "framework/tenant")
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		pkg.functions = append(pkg.functions, fn)
		if canWrap {
			site.decl = fn
			pkg.wrappers = append(pkg.wrappers, site.functionWrappers(fn)...)
		}
	}
}

// Follow direct setup statements only. A nested callback, branch or
// deferred call need not run. A batch wrapper may iterate registry names.
func setupCalls(decl ast.Decl, includeRanges bool) []*ast.CallExpr {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok || fn.Body == nil {
		return nil
	}
	return blockSetupCalls(fn.Body.List, includeRanges)
}

func blockSetupCalls(stmts []ast.Stmt, includeRanges bool) []*ast.CallExpr {
	var calls []*ast.CallExpr
	for _, stmt := range stmts {
		if loop, ok := stmt.(*ast.RangeStmt); ok && includeRanges {
			calls = append(calls, blockSetupCalls(loop.Body.List, false)...)
		}
		if call, ok := statementValue(stmt).(*ast.CallExpr); ok {
			calls = append(calls, call)
		}
		if setupMayExit(stmt) {
			break
		}
	}
	return calls
}

// A guard can skip the rest of setup. A return inside a callback only
// leaves that callback.
func setupMayExit(stmt ast.Stmt) bool {
	exits := false
	ast.PreorderStack(stmt, nil, func(n ast.Node, stack []ast.Node) bool {
		switch v := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			exits = true
		case *ast.BranchStmt:
			exits = exits || branchLeavesSetup(v, stack)
		}
		return !exits
	})
	return exits
}

// Only branches targeting a construct outside this statement can skip
// the next setup call. A goto has no enclosing target we can check.
func branchLeavesSetup(branch *ast.BranchStmt, stack []ast.Node) bool {
	switch branch.Tok {
	case token.GOTO:
		return true
	case token.FALLTHROUGH:
		return false
	}
	for _, parent := range stack {
		if branch.Label != nil {
			if l, ok := parent.(*ast.LabeledStmt); ok && l.Label.Name == branch.Label.Name {
				return false
			}
			continue
		}
		switch parent.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return false
		case *ast.SelectStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt:
			if branch.Tok == token.BREAK {
				return false
			}
		}
	}
	return true
}

func (s configSite) functionWrappers(fn *ast.FuncDecl) []indirectWrapper {
	var out []indirectWrapper
	for _, call := range setupCalls(fn, true) {
		id, ok := s.tenantWrapperArg(call).(*ast.Ident)
		if !ok {
			continue
		}
		value, _ := localEntityValue(fn, id)
		lookup := registryLookup(value)
		param := ecParamIndex(fn, id.Name)
		if lookup.app != "" {
			param = ecParamIndex(fn, lookup.app)
		} else if value != nil || param < 0 {
			continue
		}
		out = append(out, indirectWrapper{fn, lookup, param})
	}
	return out
}

// A wrapper in a second setup function only affects a registration if a
// caller passes the same app through both functions in that order.
func (w indirectWrapper) sharedCaller(pkg *tenantPackage, decl ast.Decl, app, name string) bool {
	reg, ok := decl.(*ast.FuncDecl)
	if !ok || reg.Recv != nil || w.fn.Recv != nil || w.param < 0 {
		return false
	}
	param := ecParamIndex(reg, app)
	if param < 0 {
		return false
	}
	for _, caller := range pkg.functions {
		if w.calledAfterRegistration(caller, reg, param, name) {
			return true
		}
	}
	return false
}

func (w indirectWrapper) calledAfterRegistration(caller, reg *ast.FuncDecl, param int, name string) bool {
	for _, call := range setupCalls(caller, false) {
		if !unshadowedCall(caller, call, reg.Name.Name) || len(call.Args) <= param {
			continue
		}
		app, ok := unparen(call.Args[param]).(*ast.Ident)
		if ok && w.mayWrap(caller, call.End(), app.Name, name) {
			return true
		}
	}
	return false
}

func unshadowedCall(decl ast.Decl, call *ast.CallExpr, name string) bool {
	id, ok := unparen(call.Fun).(*ast.Ident)
	if !ok || id.Name != name {
		return false
	}
	_, shadow := localEntityValue(decl, id)
	return !shadow
}

func (w indirectWrapper) mayWrap(decl ast.Decl, after token.Pos, app, name string) bool {
	if w.fn.Recv != nil || w.param < 0 || w.lookup.app != "" && changesApp(w.fn, w.lookup.app, w.fn.Pos(), w.lookup.pos) {
		return false
	}
	for _, call := range setupCalls(decl, false) {
		if call.Pos() < after || len(call.Args) <= w.param || !unshadowedCall(decl, call, w.fn.Name.Name) {
			continue
		}
		if w.matchesArgument(decl, unparen(call.Args[w.param]), after, app, name) {
			return true
		}
	}
	return false
}

func (w indirectWrapper) matchesArgument(decl ast.Decl, arg ast.Expr, after token.Pos, app, name string) bool {
	if w.lookup.app != "" {
		return isIdentNamed(arg, app) && !changesApp(decl, app, after, arg.Pos())
	}
	id, ok := arg.(*ast.Ident)
	if !ok {
		return false
	}
	value, _ := localEntityValue(decl, id)
	l := registryLookup(value)
	return (!l.literal || l.name == name) && l.sameApp(decl, app, after)
}

func changesApp(decl ast.Decl, name string, start, end token.Pos) bool {
	for n := range ast.Preorder(decl) {
		if n.Pos() >= start && n.Pos() < end && writesEntityReceiver(n, name, end) {
			return true
		}
	}
	return false
}

func writesEntityReceiver(n ast.Node, name string, before token.Pos) bool {
	writesApp := func(e ast.Expr) bool {
		sel, ok := unparen(e).(*ast.SelectorExpr)
		return isIdentNamed(unparen(e), name) || ok && sel.Sel.Name == "Registry" && isIdentNamed(sel.X, name)
	}
	switch v := n.(type) {
	case *ast.AssignStmt:
		return v.End() <= before && slices.ContainsFunc(v.Lhs, writesApp)
	case *ast.ValueSpec:
		return v.End() <= before && indexOfName(v.Names, name) >= 0
	case *ast.RangeStmt:
		return v.Body.Pos() < before && (writesApp(v.Key) || writesApp(v.Value))
	case *ast.FuncLit:
		return v.End() > before && funcSigShadows(nil, v.Type)[name]
	}
	return false
}
