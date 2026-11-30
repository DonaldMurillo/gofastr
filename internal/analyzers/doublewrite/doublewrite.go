// Package doublewrite reports a response write that runs after a
// deferred response write was armed: both reach the client in one
// response. Answer before arming the defer, or have the deferred write
// skip on a flag the early path sets.
package doublewrite

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/rwcall"
)

var Analyzer = &analysis.Analyzer{
	Name:      "doublewrite",
	Doc:       "report a deferred response write that also runs after an earlier path already wrote the response",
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
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, fn := range astx.AllFuncs(f) {
			check(pass, astx.BodyOf(fn), helpers)
		}
	}
	return nil, nil
}

func check(pass *analysis.Pass, body *ast.BlockStmt, helpers rwcall.HelperIndex) {
	if body == nil {
		return
	}
	type armed struct {
		at     token.Pos
		writer types.Object
	}
	var defers []armed
	var writes []*ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			if lit, ok := ast.Unparen(n.Call.Fun).(*ast.FuncLit); ok {
				for _, obj := range topLevelWriters(pass, lit.Body, helpers) {
					defers = append(defers, armed{n.End(), obj})
				}
			}
			return false
		case *ast.CallExpr:
			if rwcall.Target(pass, n, helpers) != nil {
				writes = append(writes, n)
			}
		}
		return true
	})
	reported := map[token.Pos]bool{}
	for _, d := range defers {
		for _, w := range writes {
			if w.Pos() < d.at || reported[w.Pos()] || writerObj(pass, rwcall.Target(pass, w, helpers)) != d.writer {
				continue
			}
			reported[w.Pos()] = true
			pass.Reportf(w.Pos(),
				"doublewrite: this response write runs after a deferred write was armed, and the deferred write still runs on this path; the client gets both bodies in one response (answer before arming the defer, or have the defer skip on a flag this path sets)")
		}
	}
}

func topLevelWriters(pass *analysis.Pass, body *ast.BlockStmt, helpers rwcall.HelperIndex) []types.Object {
	var out []types.Object
	for _, st := range body.List {
		switch st.(type) {
		case *ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SelectStmt, *ast.ReturnStmt, *ast.BlockStmt, *ast.LabeledStmt, *ast.BranchStmt:
			return out
		}
		ast.Inspect(st, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				if obj := writerObj(pass, rwcall.Target(pass, n, helpers)); obj != nil && !slices.Contains(out, obj) {
					out = append(out, obj)
				}
			}
			return true
		})
	}
	return out
}

func writerObj(pass *analysis.Pass, e ast.Expr) types.Object {
	if e == nil {
		return nil
	}
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	return pass.TypesInfo.Uses[id]
}
