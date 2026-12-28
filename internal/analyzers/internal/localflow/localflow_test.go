package localflow_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/localflow"
)

func parseCheck(t *testing.T, src string) (*analysis.Pass, *ast.FuncDecl) {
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
	pass := &analysis.Pass{Fset: fset, Files: []*ast.File{f}, Pkg: pkg, TypesInfo: info}
	return pass, f.Decls[0].(*ast.FuncDecl)
}

func TestDefsAndBindings(t *testing.T) {
	pass, fd := parseCheck(t, `package p
func f(in int) int {
	a := in
	b := a
	c := 1
	c = 2
	p := &c
	_ = p
	return b + c
}
`)
	idx := localflow.Defs(pass, fd.Body)
	single := localflow.SingleBindings(pass, fd.Body)
	if len(single) != 3 { // a, b, p
		t.Fatalf("SingleBindings=%d want 3", len(single))
	}
	ret := fd.Body.List[len(fd.Body.List)-1].(*ast.ReturnStmt)
	bin := ret.Results[0].(*ast.BinaryExpr)
	if res := localflow.Resolve(pass, bin.X, single, 0); res == nil {
		t.Fatal("Resolve returned nil")
	} else if id, ok := res.(*ast.Ident); !ok || id.Name != "in" {
		t.Fatalf("Resolve(b) = %v, want in", res)
	}
	cObj := pass.TypesInfo.ObjectOf(bin.Y.(*ast.Ident))
	if idx.Count(cObj) != 2 || !idx.AddrTaken(cObj) {
		t.Fatalf("c count=%d addr=%v want 2,true", idx.Count(cObj), idx.AddrTaken(cObj))
	}
	if expr, ok := idx.LatestBefore(cObj, ret.Pos()); !ok {
		t.Fatal("LatestBefore(c) missing")
	} else if v, ok := astx.IntConst(pass, expr); !ok || v != 2 {
		t.Fatalf("LatestBefore(c) = %v, want 2", v)
	}
}

func TestTaintFixpoint(t *testing.T) {
	pass, fd := parseCheck(t, `package p
func f(seed int) int {
	x := seed
	y := x + 1
	z := 42
	return y + z
}
`)
	seeds := astx.ParamObjects(pass, fd.Type)
	tainted := localflow.TaintFixpoint(pass, fd.Body, seeds, func(_ types.Object, rhs ast.Expr, cur map[types.Object]bool) bool {
		return astx.MentionsAny(pass, rhs, cur)
	})
	if len(tainted) != 3 { // seed, x, y
		t.Fatalf("tainted=%d want 3", len(tainted))
	}
}
