package astbase

import (
	"go/parser"
	"go/token"
	"slices"
	"testing"
)

func TestPackageNames(t *testing.T) {
	src := `package p

import "fmt"

type T struct{ Field int }

func (T) Method() {}

func Fn() { var local int; _ = local }

var (
	A, B = 1, 2
	_    = fmt.Sprint
)

const C = 3

type (
	U int
	V = string
)
`
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"T", "Fn", "A", "B", "_", "C", "U", "V"}
	if got := PackageNames(f); !slices.Equal(got, want) {
		t.Fatalf("PackageNames = %q, want %q", got, want)
	}
}
