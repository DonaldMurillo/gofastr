package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"slices"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

type permUse struct {
	Name    string
	Package string
	File    string
	Pos     token.Pos
}

type permNames struct {
	Registered map[string]map[string]bool
	// Unknown marks a package with a registration the pass cannot read:
	// its registry is incomplete, so no binary linking it is judged.
	Unknown      map[string]bool
	Checks       []permUse
	CoverageOnly []permUse
}

var (
	permArg    = map[string]int{"RequirePermission": 0, "Can": 1, "CanResource": 1, "CanResourceExact": 1}
	permFields = map[string]map[string]bool{
		"AccessControl":   {"Read": true, "Create": true, "Update": true, "Delete": true},
		"ScopeConfig":     {"CrossOwnerRead": true},
		"ReadScopeConfig": {"Unrestricted": true},
		"Transition":      {"Permission": true},
		"Action":          {"Permission": true},
	}
	shapedPermTypes = map[string]bool{"Transition": true, "Action": true}
)

type permDecl struct {
	value   ast.Expr
	aliases map[string]string
}

const (
	permNamesKey = "analyzers.permnames"
	frameworkPkg = "github.com/DonaldMurillo/gofastr/framework"
	accessPkg    = frameworkPkg + "/access"
)

type recvKind int

const (
	recvUnknown recvKind = iota // a call result, or a name with no declared type
	recvPolicy                  // a RolePolicy
	recvOther                   // declared with another type, or a package
)

func (c *permCollector) kindOfType(e ast.Expr) recvKind {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	if _, ok := e.(*ast.InterfaceType); ok {
		return recvUnknown
	}
	if isPolicyType(e) {
		return recvPolicy
	}
	if k, declared := c.typeKinds[baseTypeName(e)]; declared {
		return k
	}
	return recvOther
}

func setKind(m map[string]recvKind, name string, k recvKind) {
	if m[name] != recvPolicy {
		m[name] = k
	}
}

func permissionNames(p *contracts.Pass) permNames {
	return memoVal(p, permNamesKey, func() permNames { return collectPermNames(p) })
}

type permCollector struct {
	p          *contracts.Pass
	decls      map[string]map[string]permDecl
	mutated    map[string]map[string]bool
	typeKinds  map[string]recvKind
	fieldKinds map[string]map[string]recvKind
	pkgIdents  map[string]map[string]recvKind
	out        permNames
}

func (c *permCollector) pkgKey(f contracts.SourceFile) string {
	if c.p.ModulePath == "" {
		return ""
	}
	return f.Package
}

func (c *permCollector) lookupDecl(pkg, name string) (permDecl, bool) {
	d, found := c.decls[pkg][name]
	return d, found && !c.mutated[pkg][name]
}

func (c *permCollector) str(pkg string, aliases map[string]string, e ast.Expr, locals map[string]bool, depth int) (string, bool) {
	if depth > 16 {
		return "", false
	}
	switch v := e.(type) {
	case *ast.BasicLit:
		return stringLit(v)
	case *ast.ParenExpr:
		return c.str(pkg, aliases, v.X, locals, depth)
	case *ast.BinaryExpr:
		return c.strConcat(pkg, aliases, v, locals, depth)
	case *ast.CallExpr:
		if len(v.Args) == 1 && typeNamed(v.Fun, "Permission") {
			return c.str(pkg, aliases, v.Args[0], locals, depth)
		}
	case *ast.Ident, *ast.SelectorExpr:
		return c.strRef(pkg, aliases, v, locals, depth)
	}
	return "", false
}

func (c *permCollector) strRef(pkg string, aliases map[string]string, e ast.Expr, locals map[string]bool, depth int) (string, bool) {
	switch v := e.(type) {
	case *ast.Ident:
		if !locals[v.Name] {
			if d, ok := c.lookupDecl(pkg, v.Name); ok {
				return c.str(pkg, d.aliases, d.value, nil, depth+1)
			}
		}
	case *ast.SelectorExpr:
		if target, ok := c.target(aliases, v); ok {
			if d, ok := c.lookupDecl(target, v.Sel.Name); ok {
				return c.str(target, d.aliases, d.value, nil, depth+1)
			}
		}
	}
	return "", false
}

func (c *permCollector) strConcat(pkg string, aliases map[string]string, v *ast.BinaryExpr, locals map[string]bool, depth int) (string, bool) {
	if v.Op != token.ADD {
		return "", false
	}
	l, okL := c.str(pkg, aliases, v.X, locals, depth)
	r, okR := c.str(pkg, aliases, v.Y, locals, depth)
	return l + r, okL && okR
}

func (c *permCollector) target(aliases map[string]string, sel *ast.SelectorExpr) (string, bool) {
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", false
	}
	return modulePackage(c.p.ModulePath, aliases[x.Name])
}

func (c *permCollector) resolveListExpr(pkg string, aliases map[string]string, e ast.Expr, locals map[string]bool) (permDecl, string, map[string]bool, bool) {
	switch v := e.(type) {
	case *ast.Ident:
		d, ok := c.lookupDecl(pkg, v.Name)
		if locals[v.Name] || !ok {
			return permDecl{}, "", nil, false
		}
		return d, pkg, nil, true
	case *ast.SelectorExpr:
		target, found := c.target(aliases, v)
		if !found {
			return permDecl{}, "", nil, false
		}
		d, ok := c.lookupDecl(target, v.Sel.Name)
		return d, target, nil, ok
	}
	return permDecl{value: e, aliases: aliases}, pkg, locals, true
}

func (c *permCollector) list(pkg string, aliases map[string]string, e ast.Expr, locals map[string]bool) ([]string, bool) {
	d, where, scope, ok := c.resolveListExpr(pkg, aliases, e, locals)
	if !ok {
		return nil, false
	}
	cl, ok := d.value.(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(cl.Elts))
	for _, elt := range cl.Elts {
		s, ok := c.str(where, d.aliases, elt, scope, 0)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

type permParsedFile struct {
	src  contracts.SourceFile
	file *ast.File
}

func collectPermNames(p *contracts.Pass) permNames {
	c := &permCollector{
		p:          p,
		decls:      map[string]map[string]permDecl{},
		mutated:    map[string]map[string]bool{},
		typeKinds:  map[string]recvKind{},
		fieldKinds: map[string]map[string]recvKind{},
		pkgIdents:  map[string]map[string]recvKind{},
		out:        permNames{Registered: map[string]map[string]bool{}, Unknown: map[string]bool{}},
	}
	var files []permParsedFile
	for _, f := range p.AppFiles() {
		if file, ok := p.AST(f.Rel); ok {
			files = append(files, permParsedFile{f, file})
			c.indexTypeKinds(file)
		}
	}
	for _, pf := range files {
		c.indexPkgDecls(pf)
	}
	for _, pf := range files {
		c.scanFile(pf)
	}
	return c.out
}

func (c *permCollector) indexTypeKinds(file *ast.File) {
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			if ts, ok := spec.(*ast.TypeSpec); ok {
				c.indexTypeSpecKind(ts)
			}
		}
	}
}

func (c *permCollector) indexTypeSpecKind(ts *ast.TypeSpec) {
	switch t := ts.Type.(type) {
	case *ast.InterfaceType:
		c.typeKinds[ts.Name.Name] = recvUnknown
	case *ast.StructType:
		for _, field := range t.Fields.List {
			if len(field.Names) == 0 && isPolicyType(field.Type) {
				c.typeKinds[ts.Name.Name] = recvPolicy
			}
		}
	}
}

func (c *permCollector) indexPkgDecls(pf permParsedFile) {
	pkg := c.pkgKey(pf.src)
	aliases := importAliases(pf.file)
	if c.pkgIdents[pkg] == nil {
		c.pkgIdents[pkg] = map[string]recvKind{}
	}
	for _, decl := range pf.file.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok {
			c.markMutated(pkg, aliases, fd)
		} else if gd, ok := decl.(*ast.GenDecl); ok {
			c.indexGenSpecs(pkg, aliases, gd)
		}
	}
}

func (c *permCollector) indexGenSpecs(pkg string, aliases map[string]string, gd *ast.GenDecl) {
	for _, spec := range gd.Specs {
		switch s := spec.(type) {
		case *ast.ValueSpec:
			c.indexValueSpec(pkg, aliases, s)
		case *ast.TypeSpec:
			c.indexStructFieldKinds(pkg, s)
		}
	}
}

func (c *permCollector) indexValueSpec(pkg string, aliases map[string]string, s *ast.ValueSpec) {
	for i, name := range s.Names {
		if s.Type != nil {
			setKind(c.pkgIdents[pkg], name.Name, c.kindOfType(s.Type))
		} else if i < len(s.Values) {
			setKind(c.pkgIdents[pkg], name.Name, c.kindOfValue(s.Values[i]))
		}
		if i >= len(s.Values) {
			continue
		}
		if c.decls[pkg] == nil {
			c.decls[pkg] = map[string]permDecl{}
		}
		d := permDecl{value: s.Values[i], aliases: aliases}
		if _, twin := c.decls[pkg][name.Name]; twin {
			d.value = nil
		}
		c.decls[pkg][name.Name] = d
	}
}

func (c *permCollector) indexStructFieldKinds(pkg string, s *ast.TypeSpec) {
	st, ok := s.Type.(*ast.StructType)
	if !ok {
		return
	}
	if c.fieldKinds[pkg] == nil {
		c.fieldKinds[pkg] = map[string]recvKind{}
	}
	eachParam(st.Fields, func(_ int, name string, typ ast.Expr) {
		setKind(c.fieldKinds[pkg], name, c.kindOfType(typ))
	})
}

type permFileScanner struct {
	c             *permCollector
	pf            permParsedFile
	pkg           string
	aliases       map[string]string
	idents        map[string]recvKind
	readsLiterals bool
	importsPolicy bool
}

func (c *permCollector) scanFile(pf permParsedFile) {
	aliases := importAliases(pf.file)
	importsPolicy := false
	for _, p := range aliases {
		importsPolicy = importsPolicy || p == frameworkPkg || p == accessPkg
	}
	s := &permFileScanner{
		c: c, pf: pf, pkg: c.pkgKey(pf.src), aliases: aliases,
		idents:        c.identKinds(pf.file),
		readsLiterals: importsAny(pf.file, "framework/access", "framework", "framework/entity", "framework/entityui"),
		importsPolicy: importsPolicy,
	}
	for _, decl := range pf.file.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok {
			s.visit(fd, localNames(fd))
		} else {
			s.visit(decl, nil)
		}
	}
}

func (s *permFileScanner) kindOf(recv ast.Expr) recvKind {
	switch v := recv.(type) {
	case *ast.Ident:
		if _, imported := s.aliases[v.Name]; imported {
			return recvOther
		}
		if k := s.idents[v.Name]; k != recvUnknown {
			return k
		}
		return s.c.pkgIdents[s.pkg][v.Name]
	case *ast.SelectorExpr:
		if target, found := s.c.target(s.aliases, v); found {
			return s.c.pkgIdents[target][v.Sel.Name]
		}
		return s.c.fieldKinds[s.pkg][v.Sel.Name]
	case *ast.CallExpr:
		if callsNewRolePolicy(v) {
			return recvPolicy
		}
	}
	return recvUnknown
}

func (s *permFileScanner) isAccess(recv ast.Expr) bool {
	if id, ok := recv.(*ast.Ident); ok {
		if ip, imported := s.aliases[id.Name]; imported {
			return ip == frameworkPkg || ip == accessPkg
		}
	}
	return s.kindOf(recv) == recvPolicy
}

func (s *permFileScanner) record(uses *[]permUse, e ast.Expr, locals map[string]bool, shaped bool) {
	name, ok := s.c.str(s.pkg, s.aliases, e, locals, 0)
	if !ok || name == "" || (shaped && !looksLikePermission(name)) {
		return
	}
	*uses = append(*uses, permUse{Name: name, Package: s.pkg, File: s.pf.src.Rel, Pos: e.Pos()})
}

func (s *permFileScanner) readRegisterArgs(call *ast.CallExpr, locals map[string]bool) ([]string, bool) {
	var names []string
	readable := true
	for i, arg := range call.Args {
		if call.Ellipsis.IsValid() && i == len(call.Args)-1 {
			got, ok := s.c.list(s.pkg, s.aliases, arg, locals)
			readable = readable && ok
			names = append(names, got...)
		} else if name, ok := s.c.str(s.pkg, s.aliases, arg, locals, 0); ok {
			names = append(names, name)
		} else {
			readable = false
		}
	}
	return names, readable
}

func (s *permFileScanner) register(call *ast.CallExpr, recv ast.Expr, locals map[string]bool) {
	names, readable := s.readRegisterArgs(call, locals)
	switch s.kindOf(recv) {
	case recvOther:
		return
	case recvUnknown:
		if s.importsPolicy && (call.Ellipsis.IsValid() || slices.ContainsFunc(names, looksLikePermission)) {
			s.c.out.Unknown[s.pkg] = true
		}
		return
	}
	if !readable {
		s.c.out.Unknown[s.pkg] = true
		return
	}
	if s.c.out.Registered[s.pkg] == nil {
		s.c.out.Registered[s.pkg] = map[string]bool{}
	}
	for _, n := range names {
		s.c.out.Registered[s.pkg][n] = true
	}
}

func (s *permFileScanner) visit(root ast.Node, locals map[string]bool) {
	elided := map[*ast.CompositeLit]string{}
	called := map[ast.Expr]bool{}
	ast.Inspect(root, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			if v.Sel.Name == "Register" && !called[v] && s.kindOf(v.X) == recvPolicy {
				s.c.out.Unknown[s.pkg] = true
			}
		case *ast.CallExpr:
			called[v.Fun] = true
			s.visitCall(v, locals)
		case *ast.CompositeLit:
			if s.readsLiterals {
				s.visitComposite(v, locals, elided)
			}
		}
		return true
	})
}

func (s *permFileScanner) visitCall(v *ast.CallExpr, locals map[string]bool) {
	recv, method, call, ok := selectorCall(v)
	if !ok {
		return
	}
	if method == "Register" {
		s.register(call, recv, locals)
		return
	}
	if i, isCheck := permArg[method]; isCheck && i < len(call.Args) && s.isAccess(recv) {
		s.record(&s.c.out.Checks, call.Args[i], locals, false)
	}
	if method == "Require" || method == "HasScope" || method == "RequireAPIScopes" {
		for _, arg := range call.Args {
			s.record(&s.c.out.CoverageOnly, arg, locals, true)
		}
	}
}

func (s *permFileScanner) visitComposite(v *ast.CompositeLit, locals map[string]bool, elided map[*ast.CompositeLit]string) {
	if elem := elementType(v.Type); elem != "" {
		markElidedComposites(v, elem, elided)
	}
	typeName := elided[v]
	if typeName == "" {
		typeName = baseTypeName(v.Type)
	}
	fields := permFields[typeName]
	eachKeyValue(v, func(k string, kv *ast.KeyValueExpr) {
		if fields[k] {
			s.record(&s.c.out.Checks, kv.Value, locals, shapedPermTypes[typeName])
		}
	})
}

func markElidedComposites(v *ast.CompositeLit, elem string, elided map[*ast.CompositeLit]string) {
	for _, elt := range v.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			elt = kv.Value
		}
		if inner, ok := elt.(*ast.CompositeLit); ok && inner.Type == nil {
			elided[inner] = elem
		}
	}
}

func isPolicyType(e ast.Expr) bool {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	return typeNamed(e, "RolePolicy")
}

func callsNewRolePolicy(call *ast.CallExpr) bool {
	for {
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			if fn.Sel.Name == "NewRolePolicy" {
				return true
			}
			inner, ok := fn.X.(*ast.CallExpr)
			if !ok {
				return false
			}
			call = inner
		case *ast.Ident:
			return fn.Name == "NewRolePolicy"
		default:
			return false
		}
	}
}

func (c *permCollector) kindOfValue(e ast.Expr) recvKind {
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = u.X
	}
	switch v := e.(type) {
	case *ast.CallExpr:
		if callsNewRolePolicy(v) {
			return recvPolicy
		}
		if fn, ok := v.Fun.(*ast.Ident); ok && fn.Name == "new" && len(v.Args) == 1 {
			return c.kindOfType(v.Args[0])
		}
	case *ast.CompositeLit:
		return c.kindOfType(v.Type)
	}
	return recvUnknown
}

func (c *permCollector) identKinds(file *ast.File) map[string]recvKind {
	out := map[string]recvKind{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Field:
			if v.Type != nil {
				k := c.kindOfType(v.Type)
				for _, name := range v.Names {
					setKind(out, name.Name, k)
				}
			}
		case *ast.ValueSpec:
			c.recordSpecKinds(out, v)
		case *ast.AssignStmt:
			c.recordAssignKinds(out, v)
		}
		return true
	})
	return out
}

func (c *permCollector) recordSpecKinds(out map[string]recvKind, v *ast.ValueSpec) {
	for i, name := range v.Names {
		if v.Type != nil {
			setKind(out, name.Name, c.kindOfType(v.Type))
		} else if i < len(v.Values) {
			setKind(out, name.Name, c.kindOfValue(v.Values[i]))
		}
	}
}

func (c *permCollector) recordAssignKinds(out map[string]recvKind, v *ast.AssignStmt) {
	if len(v.Lhs) != len(v.Rhs) {
		return
	}
	for i, rhs := range v.Rhs {
		if id, ok := v.Lhs[i].(*ast.Ident); ok {
			if k := c.kindOfValue(rhs); v.Tok == token.DEFINE || k == recvPolicy {
				setKind(out, id.Name, k)
			}
		}
	}
}

func (c *permCollector) markMutatedKey(pkg, name string) {
	if c.mutated[pkg] == nil {
		c.mutated[pkg] = map[string]bool{}
	}
	c.mutated[pkg][name] = true
}

func (c *permCollector) markMutated(pkg string, aliases map[string]string, fd *ast.FuncDecl) {
	locals := localNames(fd)
	ast.Inspect(fd, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || as.Tok == token.DEFINE {
			return true
		}
		for _, lhs := range as.Lhs {
			c.markMutatedLHS(pkg, aliases, locals, lhs)
		}
		return true
	})
}

func (c *permCollector) markMutatedLHS(pkg string, aliases map[string]string, locals map[string]bool, lhs ast.Expr) {
	if ix, ok := lhs.(*ast.IndexExpr); ok {
		lhs = ix.X
	}
	if sel, ok := lhs.(*ast.SelectorExpr); ok {
		if target, found := c.target(aliases, sel); found {
			c.markMutatedKey(target, sel.Sel.Name)
		}
		return
	}
	if id, ok := lhs.(*ast.Ident); ok && !locals[id.Name] {
		c.markMutatedKey(pkg, id.Name)
	}
}

func localNames(fd *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(fd, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Field:
			markIdents(out, v.Names)
		case *ast.AssignStmt:
			markDefineLHS(out, v)
		case *ast.ValueSpec:
			markIdents(out, v.Names)
		case *ast.RangeStmt:
			markExprIdent(out, v.Key)
			markExprIdent(out, v.Value)
		}
		return true
	})
	return out
}

func markExprIdent(dst map[string]bool, e ast.Expr) {
	if id, ok := e.(*ast.Ident); ok {
		dst[id.Name] = true
	}
}

func typeNamed(e ast.Expr, name string) bool {
	return e != nil && baseTypeName(e) == name
}

func baseTypeName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return v.Sel.Name
	}
	return ""
}

func elementType(e ast.Expr) string {
	var elem ast.Expr
	switch v := e.(type) {
	case *ast.ArrayType:
		elem = v.Elt
	case *ast.MapType:
		elem = v.Value
	default:
		return ""
	}
	if star, ok := elem.(*ast.StarExpr); ok {
		elem = star.X
	}
	return baseTypeName(elem)
}

type permRegistry struct {
	names   map[string]bool
	sorted  []string
	unknown bool
}

func buildPermRegistry(root string, imports map[string]map[string]bool, names permNames, cache map[string]*permRegistry) *permRegistry {
	if r, done := cache[root]; done {
		return r
	}
	r := &permRegistry{names: map[string]bool{}}
	for linked := range closure(root, imports) {
		r.unknown = r.unknown || names.Unknown[linked]
		for name := range names.Registered[linked] {
			r.names[name] = true
		}
	}
	r.sorted = slices.Sorted(maps.Keys(r.names))
	cache[root] = r
	return r
}

func binaryRootsFor(pkg string, importers map[string]map[string]bool) []string {
	var roots []string
	for linker := range closure(pkg, importers) {
		if len(importers[linker]) == 0 {
			roots = append(roots, linker)
		}
	}
	slices.Sort(roots)
	return roots
}

func runUnregisteredPermissions(p *contracts.Pass) []contracts.Diagnostic {
	names := permissionNames(p)
	if len(names.Registered) == 0 {
		return nil
	}
	imports := AuthWiring(p).Imports
	importers := reverseGraph(imports)
	regs := map[string]*permRegistry{}
	var out []contracts.Diagnostic
	for _, use := range names.Checks {
		if d, ok := unregisteredPermDiag(p, use, imports, importers, names, regs); ok {
			out = append(out, d)
		}
	}
	return out
}

func unregisteredPermDiag(p *contracts.Pass, use permUse, imports, importers map[string]map[string]bool, names permNames, regs map[string]*permRegistry) (contracts.Diagnostic, bool) {
	for _, root := range binaryRootsFor(use.Package, importers) {
		r := buildPermRegistry(root, imports, names, regs)
		if r.unknown || len(r.names) == 0 || r.names[use.Name] {
			continue
		}
		msg := fmt.Sprintf("permission %q is checked here but never registered, so a role granted the intended capability is denied", use.Name)
		if near, ok := closestToken(use.Name, r.sorted); ok {
			msg += fmt.Sprintf("; nearest registered capability is %q", near)
		}
		d := diag(p, contracts.RuleUnregisteredPermission, use.File, use.Pos, msg)
		d.Evidence = map[string]string{"permission": use.Name, "binary": root}
		return d, true
	}
	return contracts.Diagnostic{}, false
}
