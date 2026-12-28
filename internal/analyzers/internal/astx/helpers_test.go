package astx_test

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

func checkPkg(t *testing.T, pkgPath, filename, src string) (*analysis.Pass, *ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Uses:       map[*ast.Ident]types.Object{},
		Defs:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	pkg, err := conf.Check(pkgPath, fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	return &analysis.Pass{Fset: fset, Files: []*ast.File{f}, Pkg: pkg, TypesInfo: info}, f
}

func TestFilesAndStdlib(t *testing.T) {
	pass, f := checkPkg(t, "example.com/p", "p.go", "package p\nfunc Foo() {}\n")
	if astx.IsTestFile(pass, f) || astx.IsStdlib(pass) {
		t.Fatal("expected non-test non-stdlib")
	}
	if len(astx.ProdFiles(pass)) != 1 || len(astx.FuncsWithBodies(pass)) != 1 {
		t.Fatal("expected 1 prod file and 1 func")
	}
	seen := 0
	astx.EachTopFunc(pass, func(fd *ast.FuncDecl, fn *types.Func) {
		if fd.Name.Name == "Foo" && fn != nil {
			seen++
		}
	})
	if seen != 1 {
		t.Fatalf("EachTopFunc seen=%d want 1", seen)
	}
	testPass, tf := checkPkg(t, "example.com/p", "p_test.go", "package p\nfunc T() {}\n")
	if !astx.IsTestFile(testPass, tf) || len(astx.ProdFiles(testPass)) != 0 {
		t.Fatal("expected test file filtered out")
	}
}

func TestTypeHelpers(t *testing.T) {
	pass, f := checkPkg(t, "example.com/p", "p.go", `package p
import "errors"
type E struct{}
func (E) Error() string { return "" }
type Alias = E
func F(a int, b **Alias, c any, d error) { _ = errors.New("") }
`)
	fd := f.Decls[len(f.Decls)-1].(*ast.FuncDecl)
	objs := astx.ParamObjects(pass, fd.Type)
	idxs := astx.ParamIndexes(pass, fd.Type)
	if len(objs) != 4 || len(idxs) != 4 {
		t.Fatalf("params=%d/%d want 4", len(objs), len(idxs))
	}
	sig := pass.TypesInfo.Defs[fd.Name].(*types.Func).Signature()
	if !astx.IsIntType(sig.Params().At(0).Type()) {
		t.Error("param 0 should be int")
	}
	if !astx.IsNamedDeref(sig.Params().At(1).Type(), "example.com/p", "E") {
		t.Error("param 1 should deref alias to E")
	}
	if !astx.IsEmptyInterface(sig.Params().At(2).Type()) {
		t.Error("param 2 should be empty interface")
	}
	if !astx.IsErrorType(sig.Params().At(3).Type()) {
		t.Error("param 3 should be error")
	}
}

func TestExprAndLiteralHelpers(t *testing.T) {
	pass, f := checkPkg(t, "example.com/p", "p.go", `package p
import "strings"
type S struct { A int; B string }
func g[T any](x T) T { return x }
func f(x int) {
	_ = g[int](int(42))
	_ = len("hi")
	strings.HasPrefix("a"+"b"+"c", "a")
	_ = S{A: 1, B: "x"}
	_ = S{2, "y"}
}
`)
	fd := f.Decls[len(f.Decls)-1].(*ast.FuncDecl)
	var declared []string
	for fn := range astx.EachFuncDecl(pass) {
		declared = append(declared, fn.Name())
	}
	if want := []string{"g", "f"}; !slices.Equal(declared, want) {
		t.Errorf("functions=%q want file order %q", declared, want)
	}
	discarded := astx.DiscardedCalls(fd.Body)
	if len(discarded) != 3 {
		t.Fatalf("discarded=%d want 3", len(discarded))
	}
	var lits, builtins, callees int
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok && len(maps.Collect(astx.StructLitFields(pass, lit))) == 2 {
			lits++
		}
		if call, ok := n.(*ast.CallExpr); ok {
			checkTestCall(t, pass, call, &builtins, &callees)
		}
		return true
	})
	if lits != 2 || builtins != 1 || callees != 1 {
		t.Fatalf("lits=%d builtins=%d callees=%d", lits, builtins, callees)
	}
}

func checkTestCall(t *testing.T, pass *analysis.Pass, call *ast.CallExpr, builtins, callees *int) {
	t.Helper()
	if astx.IsBuiltin(pass, call, "len") {
		*builtins++
	}
	fn := astx.Callee(pass, call.Fun)
	if fn == nil || fn.Name() != "g" {
		return
	}
	*callees++
	inner := astx.UnwrapConversion(pass, astx.ArgAt(call, 0))
	if v, ok := astx.IntConst(pass, inner); !ok || v != 42 {
		t.Errorf("IntConst=%d,%v want 42,true", v, ok)
	}
}
