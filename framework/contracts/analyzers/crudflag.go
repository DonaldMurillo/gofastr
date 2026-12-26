package analyzers

import (
	"go/ast"
	"go/token"
	"path"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// configSite is where an entity config is written: the file's imports, and
// the top-level declaration whose variables it can name.
type configSite struct {
	pass    *contracts.Pass
	file    string
	pkg     string
	fileAST *ast.File
	decl    ast.Decl
	aliases map[string]string
}

func (s configSite) scopeLit(e ast.Expr) (*ast.CompositeLit, bool) {
	if lit := compositeOf(e); lit != nil {
		return lit, false
	}
	if isNil(e) {
		return nil, false
	}
	id, ok := unparen(e).(*ast.Ident)
	if !ok {
		return nil, true
	}
	if lit, resolved := findUniqueCompositeBinding(s.decl, id.Name); resolved {
		return lit, false
	}
	if s.fileAST != nil {
		if lit, resolved := findUniqueFileCompositeBinding(s.fileAST, id.Name); resolved {
			return lit, false
		}
	}
	return nil, true
}

func findUniqueCompositeBinding(root ast.Node, name string) (*ast.CompositeLit, bool) {
	var found *ast.CompositeLit
	count := 0
	unread := false
	ast.Inspect(root, func(n ast.Node) bool {
		if unread {
			return false
		}
		switch v := n.(type) {
		case *ast.AssignStmt:
			if lit, hit, bad := matchAssignComposite(v, name); hit {
				count++
				found = lit
				unread = bad
			}
		case *ast.ValueSpec:
			if lit, hit, bad := matchValueSpecComposite(v, name); hit {
				count++
				found = lit
				unread = bad
			}
		}
		return true
	})
	return found, !unread && count == 1 && found != nil
}

func findUniqueFileCompositeBinding(file *ast.File, name string) (*ast.CompositeLit, bool) {
	var found *ast.CompositeLit
	count := 0
	unread := false
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			if lit, hit, bad := matchValueSpecComposite(vs, name); hit {
				count++
				found = lit
				unread = bad
			}
		}
	}
	return found, !unread && count == 1 && found != nil && !ast.IsExported(name)
}

func matchAssignComposite(a *ast.AssignStmt, name string) (*ast.CompositeLit, bool, bool) {
	for i, lhs := range a.Lhs {
		if !isIdentNamed(lhs, name) {
			continue
		}
		if i >= len(a.Rhs) {
			return nil, true, true
		}
		lit := compositeOf(a.Rhs[i])
		return lit, true, lit == nil
	}
	return nil, false, false
}

func matchValueSpecComposite(vs *ast.ValueSpec, name string) (*ast.CompositeLit, bool, bool) {
	for i, id := range vs.Names {
		if id.Name != name {
			continue
		}
		if i >= len(vs.Values) {
			return nil, true, true
		}
		lit := compositeOf(vs.Values[i])
		return lit, true, lit == nil
	}
	return nil, false, false
}

// crud reads an Exposure's CRUD value. known is false when source does not
// settle it.
func (s configSite) crud(e ast.Expr) (on, known bool) {
	switch {
	case isNil(e), pointsTo(e, "true"):
		return true, true
	case pointsTo(e, "false"):
		return false, true
	}
	name, ok := addressedName(e)
	if !ok {
		return false, false
	}
	return s.flag(name)
}

// flag reads the bool a variable holds at every point of the program. It
// does not resolve scopes: every binding of the name the config could see,
// and every write to it, has to give the same literal.
func (s configSite) flag(name string) (on, known bool) {
	trace := flagTrace{name: name, aliases: s.aliases}
	ast.Inspect(s.decl, trace.visit)
	pkg := s.packageFlag(name)
	trace.on = trace.on || pkg.on
	trace.off = trace.off || pkg.off
	trace.unread = trace.unread || pkg.unread
	return trace.on, !trace.unread && trace.on != trace.off
}

// packageFlag traces name through its whole package when the package
// declares it at the top level. Another package can set an exported one.
func (s configSite) packageFlag(name string) flagTrace {
	dir := path.Dir(s.file)
	return s.pass.Memo("analyzers.crudflag:"+dir+":"+name, func() any {
		trace, declared := flagTrace{name: name}, false
		for _, f := range s.pass.Files() {
			if f.IsTest || path.Dir(f.Rel) != dir {
				continue
			}
			file, ok := s.pass.AST(f.Rel)
			if !ok {
				continue
			}
			declared = declared || declaresName(file, name)
			trace.aliases = importAliases(file)
			ast.Inspect(file, trace.visit)
		}
		if !declared {
			return flagTrace{}
		}
		trace.unread = trace.unread || ast.IsExported(name)
		return trace
	}).(flagTrace)
}

func declaresName(file *ast.File, name string) bool {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			if vs, ok := spec.(*ast.ValueSpec); ok && indexOfName(vs.Names, name) >= 0 {
				return true
			}
		}
	}
	return false
}

func indexOfName(names []*ast.Ident, name string) int {
	for i, id := range names {
		if id.Name == name {
			return i
		}
	}
	return -1
}

// flagTrace collects what one name is given across the syntax it visits.
type flagTrace struct {
	name string
	// aliases are the imports of the file being visited.
	aliases         map[string]string
	on, off, unread bool
}

func (t *flagTrace) visit(n ast.Node) bool {
	switch v := n.(type) {
	case *ast.StructType, *ast.InterfaceType:
		return false
	case *ast.Field:
		t.unread = t.unread || indexOfName(v.Names, t.name) >= 0
	case *ast.RangeStmt:
		t.unread = t.unread || t.names(v.Key) || t.names(v.Value)
	case *ast.ValueSpec:
		t.declare(v)
	case *ast.AssignStmt:
		t.assign(v)
	case *ast.CallExpr:
		if _, _, config := entityCall(v); t.isEntityConfig(config) {
			t.registration(v, config)
			return false
		}
	case *ast.UnaryExpr:
		if name, ok := addressedName(v); ok && name == t.name {
			t.unread = true
		}
	}
	return true
}

// isEntityConfig reports a literal of the framework's config types, which
// only reads through the addresses its fields hold.
func (t *flagTrace) isEntityConfig(e ast.Expr) bool {
	lit := compositeOf(e)
	if lit == nil {
		return false
	}
	sel, ok := lit.Type.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "EntityConfig" && sel.Sel.Name != "ExposureConfig" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && (t.aliases[pkg.Name] == frameworkPkg || t.aliases[pkg.Name] == frameworkPkg+"/entity")
}

// registration visits an Entity call. A config literal written there has no
// other name, so nothing can write through the addresses it holds; one kept
// in a variable or passed elsewhere can be written through.
func (t *flagTrace) registration(call *ast.CallExpr, config ast.Expr) {
	ast.Inspect(call.Fun, t.visit)
	for _, arg := range call.Args {
		if arg == config {
			t.config(compositeOf(config))
			continue
		}
		ast.Inspect(arg, t.visit)
	}
}

func (t *flagTrace) config(lit *ast.CompositeLit) {
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			elt = kv.Value
		}
		name, addressed := addressedName(elt)
		switch {
		case addressed && name == t.name:
		case t.isEntityConfig(elt):
			t.config(compositeOf(elt))
		default:
			ast.Inspect(elt, t.visit)
		}
	}
}

func (t *flagTrace) declare(spec *ast.ValueSpec) {
	i := indexOfName(spec.Names, t.name)
	switch {
	case i < 0:
	case len(spec.Values) == len(spec.Names):
		t.give(spec.Values[i])
	case len(spec.Values) == 0 && typeNamed(spec.Type, "bool"):
		t.off = true
	default:
		t.unread = true
	}
}

func (t *flagTrace) assign(stmt *ast.AssignStmt) {
	for i, lhs := range stmt.Lhs {
		if !t.names(lhs) {
			continue
		}
		if len(stmt.Lhs) != len(stmt.Rhs) {
			t.unread = true
			continue
		}
		t.give(stmt.Rhs[i])
	}
}

func (t *flagTrace) give(value ast.Expr) {
	id, ok := unparen(value).(*ast.Ident)
	switch {
	case ok && id.Name == "true":
		t.on = true
	case ok && id.Name == "false":
		t.off = true
	default:
		t.unread = true
	}
}

func (t *flagTrace) names(e ast.Expr) bool {
	id, ok := unparen(e).(*ast.Ident)
	return ok && id.Name == t.name
}

func addressedName(e ast.Expr) (string, bool) {
	addr, ok := unparen(e).(*ast.UnaryExpr)
	if !ok || addr.Op != token.AND {
		return "", false
	}
	id, ok := unparen(addr.X).(*ast.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}
