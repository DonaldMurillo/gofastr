package analyzers

import (
	"go/ast"
	"go/token"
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
		if method == "Entity" && app != nil && registryLookup(value, app.Name, name, reg.End()) &&
			!changesApp(stmts, app.Name, reg.End(), value.Pos()) {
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
func registryLookup(value ast.Expr, app, name string, after token.Pos) bool {
	recv, method, call, ok := selectorCall(unparen(value))
	if !ok || method != "Get" || len(call.Args) != 1 || call.Pos() < after {
		return false
	}
	registry, ok := recv.(*ast.SelectorExpr)
	got, literal := stringLit(call.Args[0])
	return ok && registry.Sel.Name == "Registry" && isIdentNamed(registry.X, app) && literal && got == name
}

func changesApp(stmts []ast.Stmt, name string, start, end token.Pos) bool {
	writesApp := func(e ast.Expr) bool {
		sel, ok := unparen(e).(*ast.SelectorExpr)
		return isIdentNamed(unparen(e), name) || ok && sel.Sel.Name == "Registry" && isIdentNamed(sel.X, name)
	}
	for _, stmt := range stmts {
		if stmt.Pos() >= start && stmt.End() < end && writesEntityReceiver(stmt, name, writesApp) {
			return true
		}
	}
	return false
}

func writesEntityReceiver(stmt ast.Stmt, name string, writesApp func(ast.Expr) bool) bool {
	for n := range ast.Preorder(stmt) {
		switch v := n.(type) {
		case *ast.AssignStmt:
			if slices.ContainsFunc(v.Lhs, writesApp) {
				return true
			}
		case *ast.ValueSpec:
			if indexOfName(v.Names, name) >= 0 {
				return true
			}
		case *ast.RangeStmt:
			if v.Tok == token.ASSIGN && (writesApp(v.Key) || writesApp(v.Value)) {
				return true
			}
		}
	}
	return false
}
