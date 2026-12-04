package astx_test

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

// check parses and type-checks src, returning a pass-shaped handle on
// the result.
func check(t *testing.T, src string) (*analysis.Pass, *types.Scope, *ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Uses:  map[*ast.Ident]types.Object{},
		Defs:  map[*ast.Ident]types.Object{},
	}
	pkg, err := (&types.Config{}).Check("p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	return &analysis.Pass{Fset: fset, TypesInfo: info}, pkg.Scope(), f
}

func TestNamedTypeRequiresExplicitAliasUnwrap(t *testing.T) {
	_, scope, _ := check(t, `package p

type Logger struct{}

type L = Logger

var v *L
`)
	alias := scope.Lookup("L").Type()
	if astx.IsNamed(alias, "p", "Logger") || !astx.IsNamed(types.Unalias(alias), "p", "Logger") {
		t.Error("IsNamed must recognize Logger only after unwrapping the alias")
	}
	ptr := scope.Lookup("v").Type()
	if n := astx.NamedOf(ptr); n != nil {
		t.Errorf("NamedOf(*alias) = %v, want nil", n)
	}
}

func TestCalleeFuncRequiresExplicitUnparen(t *testing.T) {
	pass, _, f := check(t, `package p

func f() {}

func main() { (f)() }
`)
	var call *ast.CallExpr
	ast.Inspect(f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			call = c
		}
		return true
	})
	if call == nil {
		t.Fatal("no call in fixture")
	}
	if fn, ok := astx.CalleeFunc(pass, call.Fun); ok || fn != nil {
		t.Errorf("CalleeFunc((f)) = %v, %v; want nil, false", fn, ok)
	}
	fn, ok := astx.CalleeFunc(pass, ast.Unparen(call.Fun))
	if !ok || fn == nil || fn.Name() != "f" {
		t.Errorf("CalleeFunc(f) = %v, %v; want f, true", fn, ok)
	}
}

func TestFieldOfNamesOnlyStructFields(t *testing.T) {
	src := `package p

import "errors"

type S struct{ f int }

func (S) m() {}

var s S

var (
	plain  = s.f
	paren  = (s.f)
	pkgVar = errors.ErrUnsupported
	method = s.m
	bare   = s
)
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	if _, err := conf.Check("p", fset, []*ast.File{f}, info); err != nil {
		t.Fatal(err)
	}
	pass := &analysis.Pass{Fset: fset, TypesInfo: info}
	values := map[string]ast.Expr{}
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.VAR {
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				if len(vs.Values) == 1 {
					values[vs.Names[0].Name] = vs.Values[0]
				}
			}
		}
	}
	for name, wantField := range map[string]bool{"plain": true, "paren": true, "pkgVar": false, "method": false, "bare": false} {
		got := astx.FieldOf(pass, values[name])
		if wantField && (got == nil || got.Name() != "f") || !wantField && got != nil {
			t.Errorf("FieldOf(%s) = %v, want a field: %v", name, got, wantField)
		}
	}
}
