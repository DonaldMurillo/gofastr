// Package recoverwrite reports a response write in a deferred recover that
// no check of the response's started state precedes. Once the status has
// gone out, an error response is spliced onto the partial body. Track
// whether the response started, and once it has, log and
// panic(http.ErrAbortHandler) instead of writing.
package recoverwrite

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/rwcall"
)

var Analyzer = &analysis.Analyzer{
	Name:      "recoverwrite",
	Doc:       "report a deferred recover that writes a response with no check that the response had not already started",
	Run:       run,
	FactTypes: []analysis.Fact{(*writesResponse)(nil)},
}

type writesResponse struct{ Index []int }

func (*writesResponse) AFact() {}

func (f *writesResponse) String() string { return fmt.Sprintf("writesResponse%v", f.Index) }

func run(pass *analysis.Pass) (any, error) {
	imported := func(fn *types.Func) []int {
		var f writesResponse
		if fn.Pkg() != pass.Pkg && pass.ImportObjectFact(fn, &f) {
			return f.Index
		}
		return nil
	}
	local := rwcall.Writers(pass, imported)
	for _, fn := range slices.SortedFunc(maps.Keys(local), func(a, b *types.Func) int { return int(a.Pos() - b.Pos()) }) {
		pass.ExportObjectFact(fn, &writesResponse{Index: local[fn]})
	}
	helpers := func(fn *types.Func) []int {
		if idx, ok := local[fn]; ok {
			return idx
		}
		return imported(fn)
	}
	reported := map[token.Pos]bool{}
	for body := range astx.DeferredBodies(pass, func(f *ast.File) bool { return !pathflow.IsTestFile(pass, f) }) {
		check(pass, body, helpers, reported)
	}
	return nil, nil
}

func check(pass *analysis.Pass, body *ast.BlockStmt, helpers rwcall.HelperIndex, reported map[token.Pos]bool) {
	recoverAt := token.NoPos
	var guards []token.Pos
	var writes []*ast.CallExpr
	written := map[*ast.Ident]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, l := range n.Lhs {
				markWritten(l, written)
			}
		case *ast.IncDecStmt:
			markWritten(n.X, written)
		}
		return true
	})
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if astx.IsRecover(pass, n) {
				if !recoverAt.IsValid() {
					recoverAt = n.Pos()
				}
				return true
			}
			if rwcall.Target(pass, n, helpers) != nil {
				writes = append(writes, n)
			}
		case *ast.Ident:
			if stateName(n.Name) && !written[n] {
				if _, isVar := pass.TypesInfo.Uses[n].(*types.Var); isVar {
					guards = append(guards, n.Pos())
				} else if _, isFunc := pass.TypesInfo.Uses[n].(*types.Func); isFunc {
					guards = append(guards, n.Pos())
				}
			}
		}
		return true
	})
	if !recoverAt.IsValid() {
		return
	}
	for _, w := range writes {
		if w.Pos() < recoverAt || reported[w.Pos()] {
			continue
		}
		guarded := false
		for _, g := range guards {
			if g < w.Pos() {
				guarded = true
			}
		}
		if guarded {
			continue
		}
		reported[w.Pos()] = true
		pass.Reportf(w.Pos(),
			"recoverwrite: a deferred recover writes a response with no check that the response had not started; a panic after the status went out splices this onto the partial body (track started in the writer, and once it is set log and panic(http.ErrAbortHandler) instead)")
	}
}

func markWritten(e ast.Expr, written map[*ast.Ident]bool) {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			written[x] = true
			return
		case *ast.SelectorExpr:
			written[x.Sel] = true
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		default:
			return
		}
	}
}

var stateWords = map[string]bool{
	"started": true, "wrote": true, "written": true, "committed": true,
	"sent": true, "flushed": true, "hijacked": true, "streamed": true,
}

func stateName(name string) bool {
	for _, w := range astx.SplitWords(name) {
		if stateWords[strings.ToLower(w)] {
			return true
		}
	}
	return false
}
