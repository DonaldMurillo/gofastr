// Package readsrc finds the reader a whole-body read consumes, for
// unboundedbody and unboundedresp.
package readsrc

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

// SingleBindings maps each local bound exactly once in f, by a
// single-value assignment or declaration, to its value: the alias a read
// may name in place of a Body.
func SingleBindings(pass *analysis.Pass, f *ast.File) map[types.Object]ast.Expr {
	return singleBindings(pass, f, false)
}

// BindingsPreferringAssignments uses a declaration initializer only when
// there is no explicit assignment.
func BindingsPreferringAssignments(pass *analysis.Pass, f *ast.File) map[types.Object]ast.Expr {
	return singleBindings(pass, f, true)
}

func singleBindings(pass *analysis.Pass, f *ast.File, preferAssignments bool) map[types.Object]ast.Expr {
	out := map[types.Object]ast.Expr{}
	count := map[types.Object]int{}
	initializers := map[types.Object]ast.Expr{}
	bind := func(id *ast.Ident, v ast.Expr, declaration bool) {
		obj := pass.TypesInfo.ObjectOf(id)
		if obj == nil || id.Name == "_" {
			return
		}
		if declaration && preferAssignments {
			initializers[obj] = v
			return
		}
		count[obj]++
		out[obj] = v
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			if len(st.Lhs) == len(st.Rhs) {
				for i, lhs := range st.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						bind(id, st.Rhs[i], false)
					}
				}
			}
		case *ast.ValueSpec:
			if len(st.Names) == len(st.Values) {
				for i, id := range st.Names {
					bind(id, st.Values[i], true)
				}
			}
		}
		return true
	})
	for obj, initializer := range initializers {
		if count[obj] == 0 {
			out[obj] = initializer
		}
	}
	for obj, n := range count {
		if n > 1 {
			delete(out, obj)
		}
	}
	return out
}

// Source sees through what does not bound a read: parentheses, a local
// in aliases (SingleBindings), and the pass-through wrappers
// bufio.NewReader / NewReaderSize and io.TeeReader, each of which reads
// its source to EOF on demand.
func Source(pass *analysis.Pass, e ast.Expr, aliases map[types.Object]ast.Expr) ast.Expr {
	for range 8 {
		e = ast.Unparen(e)
		switch x := e.(type) {
		case *ast.Ident:
			b, ok := aliases[pass.TypesInfo.ObjectOf(x)]
			if !ok {
				return e
			}
			e = b
		case *ast.CallExpr:
			switch astx.PkgFuncName(pass, x.Fun) {
			case "bufio.NewReader", "bufio.NewReaderSize", "io.TeeReader":
				if len(x.Args) == 0 {
					return e
				}
				e = x.Args[0]
			default:
				return e
			}
		default:
			return e
		}
	}
	return e
}
