// Package retainwrite reports Write methods that retain a caller's byte slice.
package retainwrite

import (
	"go/ast"
	"go/types"
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "retainwrite",
	Doc:  "report Write methods that store or queue the caller's byte slice",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, fn := range pathflow.FuncsWithBodies(pass) {
		if fn.Recv == nil || fn.Name.Name != "Write" {
			continue
		}
		sig := pass.TypesInfo.Defs[fn.Name].Type().(*types.Signature)
		if writerSignature(pass.Pkg.Path(), sig) {
			w := writer{pass, sig.Recv(), sig.Params().At(0), fn.Body, dominance.Parents(fn.Body)}
			w.check()
		}
	}
	return nil, nil
}

func writerSignature(pkg string, sig *types.Signature) bool {
	if sig.Variadic() || sig.Params().Len() != 1 || !types.Identical(sig.Params().At(0).Type(), types.NewSlice(types.Typ[types.Byte])) {
		return false
	}
	r := sig.Results()
	errType := types.Universe.Lookup("error").Type()
	switch r.Len() {
	case 1:
		return pkg == "github.com/DonaldMurillo/gofastr/battery/log" && types.Identical(r.At(0).Type(), errType)
	case 2:
		return types.Identical(r.At(0).Type(), types.Typ[types.Int]) && types.Identical(r.At(1).Type(), errType)
	}
	return false
}

type writer struct {
	pass        *analysis.Pass
	recv, param *types.Var
	body        *ast.BlockStmt
	parents     map[ast.Node]ast.Node
}

func (w writer) check() {
	for node := range ast.Preorder(w.body) {
		switch s := node.(type) {
		case *ast.SendStmt:
			if w.receiverStorage(s.Chan) {
				w.report(s.Value)
			}
		case *ast.AssignStmt:
			for i, src := range s.Rhs {
				w.store(ast.Unparen(s.Lhs[i]), src)
			}
		}
	}
}

func (w writer) store(dst, src ast.Expr) {
	if !w.receiverStorage(dst) {
		return
	}
	if _, pointer := w.recv.Type().(*types.Pointer); !pointer && !w.sharedIndex(dst) {
		return
	}
	if call, ok := ast.Unparen(src).(*ast.CallExpr); ok && !call.Ellipsis.IsValid() && typeutil.Callee(w.pass.TypesInfo, call) == types.Universe.Lookup("append") {
		for _, arg := range call.Args[1:] {
			w.report(arg)
		}
		return
	}
	w.report(src)
}

func (w writer) sharedIndex(dst ast.Expr) bool {
	index, ok := dst.(*ast.IndexExpr)
	if !ok {
		return false
	}
	_, array := w.pass.TypesInfo.TypeOf(index.X).Underlying().(*types.Array)
	return !array
}

func (w writer) receiverStorage(expr ast.Expr) bool {
	switch e := ast.Unparen(expr).(type) {
	case *ast.IndexExpr:
		return w.isReceiver(e.X) || w.receiverStorage(e.X)
	case *ast.SelectorExpr:
		return w.isReceiver(e.X)
	}
	return false
}

func (w writer) isReceiver(expr ast.Expr) bool {
	id, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && w.pass.TypesInfo.Uses[id] == w.recv
}

func (w writer) borrowed(expr ast.Expr) bool {
	switch e := ast.Unparen(expr).(type) {
	case *ast.SliceExpr:
		return w.borrowed(e.X)
	case *ast.Ident:
		return w.pass.TypesInfo.Uses[e] == w.param
	}
	return false
}

func (w writer) reassignsParam(stmt ast.Stmt) bool {
	s, ok := stmt.(*ast.AssignStmt)
	if !ok {
		return false
	}
	for i, dst := range s.Lhs {
		if id, ok := ast.Unparen(dst).(*ast.Ident); ok && w.pass.TypesInfo.Uses[id] == w.param {
			return i >= len(s.Rhs) || !w.borrowed(s.Rhs[i])
		}
	}
	return false
}

func (w writer) report(expr ast.Expr) {
	if !w.borrowed(expr) {
		return
	}
	for _, stmts := range dominance.Prefix(expr, w.parents, w.body) {
		if slices.ContainsFunc(stmts, w.reassignsParam) {
			return
		}
	}
	w.pass.Reportf(expr.Pos(), "retainwrite: Write retains the caller's buffer. Use bytes.Clone before storing or sending it")
}
