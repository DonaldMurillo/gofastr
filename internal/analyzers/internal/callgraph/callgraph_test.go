package callgraph_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/callgraph"
)

func TestBuildAndReachability(t *testing.T) {
	src := `package p
type I interface{ M() }
type A struct{}
func (*A) M() {}
func a() { b() }
func b() { c() }
func c() {}
`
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
	pass := &analysis.Pass{Fset: fset, Files: []*ast.File{f}, Pkg: pkg, TypesInfo: info}
	g := callgraph.Build(pass)
	fa := pkg.Scope().Lookup("a").(*types.Func)
	fc := pkg.Scope().Lookup("c").(*types.Func)
	if !g.Reachable([]*types.Func{fa})[fc] {
		t.Error("c should be reachable from a")
	}
	if !g.ReverseReachable([]*types.Func{fc})[fa] {
		t.Error("a should reverse-reach c")
	}
	iface := pkg.Scope().Lookup("I").Type().Underlying().(*types.Interface)
	impls := callgraph.InterfaceImpls(pass, iface)
	if len(impls) != 1 || impls[0].Obj().Name() != "A" {
		t.Fatalf("InterfaceImpls=%v want [A]", impls)
	}
}
