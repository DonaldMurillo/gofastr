package readsrc_test

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/readsrc"
)

func TestBindingsDropLocalsBoundTwice(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", `package p

import "strings"

func f() {
	once := strings.NewReader("a")
	twice := strings.NewReader("a")
	twice = strings.NewReader("b")
	var declared = strings.NewReader("c")
	declared = strings.NewReader("d")
	var only = strings.NewReader("e")
	_, _, _, _ = once, twice, declared, only
}
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Uses:  map[*ast.Ident]types.Object{},
		Defs:  map[*ast.Ident]types.Object{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("p", fset, []*ast.File{f}, info); err != nil {
		t.Fatal(err)
	}
	pass := &analysis.Pass{Fset: fset, TypesInfo: info}
	names := func(m map[types.Object]ast.Expr) map[string]bool {
		out := map[string]bool{}
		for obj := range m {
			out[obj.Name()] = true
		}
		return out
	}
	single := names(readsrc.SingleBindings(pass, f))
	if !single["once"] || single["twice"] || single["declared"] {
		t.Errorf("SingleBindings = %v, want once alone", single)
	}
	preferring := names(readsrc.BindingsPreferringAssignments(pass, f))
	if !preferring["once"] || preferring["twice"] || !preferring["declared"] || !preferring["only"] {
		t.Errorf("BindingsPreferringAssignments = %v, want once, declared and only", preferring)
	}
}
