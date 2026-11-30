// Package embedskip reports a reflect struct-field walk that maps fields
// to keys by their tags and never descends into an embedded struct,
// whose fields encoding/json promotes, and three tag-binder shapes: a
// struct gate one pointer level down, a text setter with no
// TextUnmarshaler path, and a pointer recursion with no visited set.
// Descend when f.Anonymous, follow every pointer level, try
// UnmarshalText first, and track visited pointers.
package embedskip

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "embedskip",
	Doc:  "forbids a tag-keyed struct field walk that skips fields promoted from an embedded struct; descend on f.Anonymous",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			bound, body := loopBound(pass, n)
			if body == nil || !isNumFieldCall(pass, bound) {
				return true
			}
			if keyedByTag(pass, body) && !descends(pass, body) {
				pass.Reportf(n.Pos(),
					"struct field walk keyed by tag skips fields promoted from an embedded struct: descend when f.Anonymous, as encoding/json does")
			}
			return true
		})
	}
	runArms(pass)
	return nil, nil
}

func isNumFieldCall(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "NumField" && sel.Sel.Name != "Fields") {
		return false
	}
	return isReflect(pass.TypesInfo.TypeOf(sel.X), "Type", "Value")
}

func keyedByTag(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if x.Sel.Name == "Tag" && isReflect(pass.TypesInfo.TypeOf(x.X), "StructField") {
				found = true
			}
		case *ast.CallExpr:
			id := calleeIdent(x.Fun)
			if id == nil {
				return true
			}
			fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
			if !ok || fn.Pkg() != pass.Pkg {
				return true
			}
			for _, a := range x.Args {
				if isReflect(pass.TypesInfo.TypeOf(a), "StructField") {
					found = true
				}
			}
		}
		return true
	})
	return found
}

func descends(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if found || !ok {
			return !found
		}
		switch sel.Sel.Name {
		case "Anonymous":
			if isReflect(pass.TypesInfo.TypeOf(sel.X), "StructField") {
				found = true
			}
		case "Struct":
			if c, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Const); ok && c.Pkg() != nil && c.Pkg().Path() == "reflect" {
				found = true
			}
		}
		return true
	})
	return found
}

func calleeIdent(fun ast.Expr) *ast.Ident {
	switch f := fun.(type) {
	case *ast.Ident:
		return f
	case *ast.SelectorExpr:
		return f.Sel
	}
	return nil
}

func isReflect(t types.Type, names ...string) bool {
	if t == nil {
		return false
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != "reflect" {
		return false
	}
	for _, n := range names {
		if obj.Name() == n {
			return true
		}
	}
	return false
}
