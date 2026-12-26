package analyzers

import (
	"go/ast"
	"go/token"
	"slices"
)

// Names narrow the search only. A call must also match the declaration's
// package and receiver before it can affect a tenant finding.
type tenantSetupIndex struct {
	wrappers []indirectWrapper
	files    map[*ast.FuncDecl]*tenantSource
	calls    map[string][]tenantCall
}

type tenantSource struct {
	file    *ast.File
	pkg     string
	imports map[string]string
	dots    []string
}

type tenantCall struct {
	caller *ast.FuncDecl
	call   *ast.CallExpr
}

func (s configSite) tenantSetups() *tenantSetupIndex {
	return s.pass.Memo("analyzers.tenantWrappers", func() any {
		idx := &tenantSetupIndex{files: make(map[*ast.FuncDecl]*tenantSource), calls: make(map[string][]tenantCall)}
		var sources []*tenantSource
		names := map[string]string{}
		for _, f := range s.pass.AppFiles() {
			file, ok := s.pass.AST(f.Rel)
			if !ok {
				continue
			}
			names[f.Package] = file.Name.Name
			src := &tenantSource{file: file, pkg: f.Package}
			sources = append(sources, src)
			idx.indexFile(src)
		}
		if len(idx.wrappers) != 0 {
			for _, src := range sources {
				src.imports, src.dots = buildFileImportTargets(src.file, names, s.pass.ModulePath)
			}
			idx.indexCalls()
		}
		return idx
	}).(*tenantSetupIndex)
}

func (idx *tenantSetupIndex) indexFile(src *tenantSource) {
	site := configSite{aliases: importAliases(src.file)}
	canWrap := importsAny(src.file, "framework", "framework/tenant")
	for _, decl := range src.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		idx.files[fn] = src
		if canWrap {
			site.decl = fn
			idx.wrappers = append(idx.wrappers, site.functionWrappers(fn)...)
		}
	}
}

func (idx *tenantSetupIndex) indexCalls() {
	for fn := range idx.files {
		for _, call := range setupCalls(fn, false) {
			name, ok := callFunName(&ast.CallExpr{Fun: unparen(call.Fun)})
			if ok && len(call.Args) > 0 {
				idx.calls[name] = append(idx.calls[name], tenantCall{fn, call})
			}
		}
	}
}

// Return only the arguments corresponding to declared parameters. In a
// method expression like (*Module).Register(m, app), m is the receiver.
func (idx *tenantSetupIndex) arguments(c tenantCall, target *ast.FuncDecl) []ast.Expr {
	src, dst := idx.files[c.caller], idx.files[target]
	same := src.pkg == dst.pkg && src.file.Name.Name == dst.file.Name.Name
	if !same && !target.Name.IsExported() {
		return nil
	}
	if target.Recv == nil {
		if src.callsFunction(c, dst.pkg, same) {
			return c.call.Args
		}
		return nil
	}
	fn, ok := unparen(c.call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	name := recvBaseName(target)
	if src.matchesType(tenantReceiverType(c.caller, fn.X), dst.pkg, name, same) {
		return c.call.Args
	}
	if src.matchesType(fn.X, dst.pkg, name, same) && visibleTypeName(c.caller, fn.X) {
		return c.call.Args[1:]
	}
	return nil
}

func (src *tenantSource) callsFunction(c tenantCall, pkg string, same bool) bool {
	switch fn := unparen(c.call.Fun).(type) {
	case *ast.Ident:
		_, shadowed := localEntityValue(c.caller, fn)
		return !shadowed && (same || slices.Contains(src.dots, pkg))
	case *ast.SelectorExpr:
		id, ok := unparen(fn.X).(*ast.Ident)
		if !ok || src.imports[id.Name] != pkg || pkg == "" {
			return false
		}
		_, shadowed := localEntityValue(c.caller, id)
		return !shadowed
	}
	return false
}

func visibleTypeName(fn *ast.FuncDecl, typ ast.Expr) bool {
	if ptr, ok := unparen(typ).(*ast.StarExpr); ok {
		typ = ptr.X
	}
	if sel, ok := unparen(typ).(*ast.SelectorExpr); ok {
		typ = sel.X
	}
	id, ok := unparen(typ).(*ast.Ident)
	if !ok {
		return false
	}
	_, shadowed := localEntityValue(fn, id)
	return !shadowed
}

func (src *tenantSource) matchesType(typ ast.Expr, pkg, name string, same bool) bool {
	if ptr, ok := unparen(typ).(*ast.StarExpr); ok {
		typ = ptr.X
	}
	switch v := unparen(typ).(type) {
	case *ast.Ident:
		return v.Name == name && (same || v.IsExported() && slices.Contains(src.dots, pkg))
	case *ast.SelectorExpr:
		id, ok := v.X.(*ast.Ident)
		return ok && pkg != "" && src.imports[id.Name] == pkg && v.Sel.Name == name
	}
	return false
}

func tenantReceiverType(fn *ast.FuncDecl, expr ast.Expr) ast.Expr {
	if id, ok := unparen(expr).(*ast.Ident); ok {
		decl, value := tenantLocal(fn, id)
		if decl == nil {
			return declaredReceiverType(fn, id)
		}
		if v, ok := decl.(*ast.ValueSpec); ok && v.Type != nil {
			return v.Type
		}
		expr = value
	}
	if lit := compositeOf(expr); lit != nil {
		return lit.Type
	}
	call, ok := unparen(expr).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	id, ok := unparen(call.Fun).(*ast.Ident)
	if !ok || id.Name != "new" {
		return nil
	}
	if _, shadowed := localEntityValue(fn, id); shadowed {
		return nil
	}
	return call.Args[0]
}

func declaredReceiverType(fn *ast.FuncDecl, id *ast.Ident) ast.Expr {
	for _, list := range []*ast.FieldList{fn.Recv, fn.Type.Params, fn.Type.Results} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			if indexOfName(field.Names, id.Name) >= 0 {
				return field.Type
			}
		}
	}
	return nil
}

// Find the declaration visible at the use. Ordinary assignments can
// change a value but cannot change the declared receiver type.
func tenantLocal(fn ast.Decl, id *ast.Ident) (decl ast.Node, value ast.Expr) {
	ast.PreorderStack(fn, nil, func(n ast.Node, stack []ast.Node) bool {
		if n.Pos() >= id.Pos() {
			return false
		}
		if a, ok := n.(*ast.AssignStmt); ok && a.Tok != token.DEFINE {
			return false
		}
		if init, hit := entityBinding(n, stack, id); hit {
			decl, value = n, init
		}
		return true
	})
	return decl, value
}
