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
	for _, stmt := range stmts {
		if stmt.Pos() < reg.End() {
			continue
		}
		target, ok := s.tenantWrapperArg(statementValue(stmt)).(*ast.Ident)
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
	for _, w := range s.packageWrappers() {
		if w.lookup.literal && w.lookup.name != name {
			continue
		}
		if w.fn == s.decl {
			if !w.lookup.literal && w.lookup.sameApp(s.decl, app.Name, reg.End()) {
				return true
			}
			continue
		}
		if w.mayWrap(s.decl, reg.End(), app.Name, name) {
			return true
		}
	}
	return false
}

func (l tenantLookup) sameApp(decl ast.Decl, app string, after token.Pos) bool {
	return l.app == app && l.pos > after && !changesApp(decl, app, after, l.pos)
}

func (s configSite) packageWrappers() []indirectWrapper {
	type packageKey struct{ dir, name string }
	byPackage := s.pass.Memo("analyzers.tenantWrappers", func() any {
		out := map[packageKey][]indirectWrapper{}
		for _, f := range s.pass.AppFiles() {
			file, ok := s.pass.AST(f.Rel)
			if !ok || !importsAny(file, "framework", "framework/tenant") {
				continue
			}
			key := packageKey{path.Dir(f.Rel), file.Name.Name}
			out[key] = append(out[key], fileWrappers(file)...)
		}
		return out
	}).(map[packageKey][]indirectWrapper)
	return byPackage[packageKey{path.Dir(s.file), s.fileAST.Name.Name}]
}

func fileWrappers(file *ast.File) []indirectWrapper {
	var out []indirectWrapper
	site := configSite{aliases: importAliases(file)}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			site.decl = fn
			out = append(out, site.functionWrappers(fn)...)
		}
	}
	return out
}

func (s configSite) functionWrappers(fn *ast.FuncDecl) []indirectWrapper {
	var out []indirectWrapper
	for n := range ast.Preorder(fn) {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			continue
		}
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

func (w indirectWrapper) mayWrap(decl ast.Decl, after token.Pos, app, name string) bool {
	if w.lookup.app != "" && changesApp(w.fn, w.lookup.app, w.fn.Pos(), w.lookup.pos) {
		return false
	}
	if w.param < 0 || w.fn.Recv != nil {
		return w.lookup.app == app
	}
	called := false
	for n := range ast.Preorder(decl) {
		call, ok := n.(*ast.CallExpr)
		if !ok || !isIdentNamed(call.Fun, w.fn.Name.Name) || len(call.Args) <= w.param {
			continue
		}
		called = true
		if _, shadow := localEntityValue(decl, call.Fun.(*ast.Ident)); shadow || call.Pos() < after {
			continue
		}
		if w.matchesArgument(decl, unparen(call.Args[w.param]), after, app, name) {
			return true
		}
	}
	// Registration and wrapping may be separate setup functions invoked
	// by their caller. Only a registry lookup can link them in that case.
	return !called && w.lookup.app != ""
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
