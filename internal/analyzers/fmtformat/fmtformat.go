// Package fmtformat reports URL-encoder output (url.Values.Encode,
// url.QueryEscape, url.PathEscape) that reaches a fmt format string,
// where its %XX escapes are read as verbs. Pass the encoded value as a
// value argument, or double its percent signs before formatting with it.
package fmtformat

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

const Doc = "report URL-encoded values used as fmt format strings"

var Analyzer = &analysis.Analyzer{
	Name: "fmtformat",
	Doc:  Doc,
	Run:  run,
}

var fmtFormatArg = map[string]int{
	"Sprintf": 0,
	"Printf":  0,
	"Errorf":  0,
	"Fprintf": 1,
}

func run(pass *analysis.Pass) (any, error) {
	funcs := pathflow.FuncsWithBodies(pass)
	returnsTainted := collectTaintedReturns(pass, funcs)
	for _, fd := range funcs {
		diagnose(pass, fd.Body, returnsTainted)
	}
	return nil, nil
}

func collectTaintedReturns(pass *analysis.Pass, funcs []*ast.FuncDecl) map[*types.Func]bool {
	out := map[*types.Func]bool{}
	for collectTaintedPass(pass, funcs, out) {
	}
	return out
}

func collectTaintedPass(pass *analysis.Pass, funcs []*ast.FuncDecl, out map[*types.Func]bool) bool {
	changed := false
	for _, fd := range funcs {
		fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
		if !ok || out[fn] {
			continue
		}
		if fnReturnsTainted(pass, fd.Body, out) {
			out[fn] = true
			changed = true
		}
	}
	return changed
}

func fnReturnsTainted(pass *analysis.Pass, body *ast.BlockStmt, returnsTainted map[*types.Func]bool) bool {
	tainted := map[types.Object]bool{}
	ret := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			recordTaintedAssigns(pass, st, returnsTainted, tainted)
		case *ast.ValueSpec:
			recordTaintedValueSpec(pass, st, returnsTainted, tainted)
		case *ast.ExprStmt:
			markWriterReceiver(pass, st.X, returnsTainted, tainted)
		case *ast.ReturnStmt:
			if anyTainted(pass, st.Results, returnsTainted, tainted) {
				ret = true
			}
		}
		return true
	})
	return ret
}

func recordTaintedAssigns(pass *analysis.Pass, st *ast.AssignStmt, returnsTainted map[*types.Func]bool, tainted map[types.Object]bool) {
	for i, rhs := range st.Rhs {
		markWriterReceiver(pass, rhs, returnsTainted, tainted)
		if i >= len(st.Lhs) || taint(pass, rhs, returnsTainted, tainted) == nil {
			continue
		}
		if id, ok := st.Lhs[i].(*ast.Ident); ok {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				tainted[obj] = true
			}
		}
	}
}

func recordTaintedValueSpec(pass *analysis.Pass, spec *ast.ValueSpec, returnsTainted map[*types.Func]bool, tainted map[types.Object]bool) {
	for i, rhs := range spec.Values {
		markWriterReceiver(pass, rhs, returnsTainted, tainted)
		if i >= len(spec.Names) || taint(pass, rhs, returnsTainted, tainted) == nil {
			continue
		}
		if obj := pass.TypesInfo.ObjectOf(spec.Names[i]); obj != nil {
			tainted[obj] = true
		}
	}
}

func anyTainted(pass *analysis.Pass, exprs []ast.Expr, returnsTainted map[*types.Func]bool, tainted map[types.Object]bool) bool {
	for _, e := range exprs {
		if taint(pass, e, returnsTainted, tainted) != nil {
			return true
		}
	}
	return false
}

func diagnose(pass *analysis.Pass, body *ast.BlockStmt, returnsTainted map[*types.Func]bool) {
	tainted := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			recordTaintedAssigns(pass, st, returnsTainted, tainted)
		case *ast.ValueSpec:
			recordTaintedValueSpec(pass, st, returnsTainted, tainted)
		case *ast.ExprStmt:
			markWriterReceiver(pass, st.X, returnsTainted, tainted)
		case *ast.CallExpr:
			checkFmtCall(pass, st, returnsTainted, tainted)
		}
		return true
	})
}

func checkFmtCall(pass *analysis.Pass, call *ast.CallExpr, returnsTainted map[*types.Func]bool, tainted map[types.Object]bool) {
	key, argIdx := fmtCall(pass, call)
	if key == "" || argIdx >= len(call.Args) {
		return
	}
	if taint(pass, call.Args[argIdx], returnsTainted, tainted) != nil {
		pass.Reportf(call.Pos(), "fmtformat: URL-encoded value in the %s format string; %%XX escapes act as verbs — pass it as a value argument or %%-double it", key)
	}
}

func markWriterReceiver(pass *analysis.Pass, e ast.Expr, rt map[*types.Func]bool, tainted map[types.Object]bool) {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "WriteString" {
		return
	}
	if id, ok := sel.X.(*ast.Ident); ok && taint(pass, call.Args[0], rt, tainted) != nil {
		if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
			tainted[obj] = true
		}
	}
}

func taint(pass *analysis.Pass, e ast.Expr, returnsTainted map[*types.Func]bool, tainted map[types.Object]bool) ast.Expr {
	switch v := e.(type) {
	case *ast.ParenExpr:
		return taint(pass, v.X, returnsTainted, tainted)
	case *ast.CallExpr:
		return callTaint(pass, v, returnsTainted, tainted)
	case *ast.Ident:
		if obj := pass.TypesInfo.ObjectOf(v); obj != nil && tainted[obj] {
			return v
		}
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return nil
		}
		if s := taint(pass, v.X, returnsTainted, tainted); s != nil {
			return s
		}
		return taint(pass, v.Y, returnsTainted, tainted)
	}
	return nil
}

func callTaint(pass *analysis.Pass, v *ast.CallExpr, returnsTainted map[*types.Func]bool, tainted map[types.Object]bool) ast.Expr {
	if isEncoder(pass, v) {
		return v
	}
	if isTaintedBuilderString(pass, v, tainted) {
		return v
	}
	if fn := calledFunc(pass, v); fn != nil && returnsTainted[fn] {
		return v
	}
	if key, argIdx := fmtCall(pass, v); key != "" && anyTainted(pass, v.Args[min(1, argIdx):], returnsTainted, tainted) {
		return v
	}
	return nil
}

func calledFunc(pass *analysis.Pass, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch idx := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(idx.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(idx.X)
	}
	var fn *types.Func
	switch fun := fun.(type) {
	case *ast.Ident:
		fn, _ = pass.TypesInfo.Uses[fun].(*types.Func)
	case *ast.SelectorExpr:
		if sel := pass.TypesInfo.Selections[fun]; sel != nil {
			fn, _ = sel.Obj().(*types.Func)
		} else {
			fn, _ = pass.TypesInfo.Uses[fun.Sel].(*types.Func)
		}
	}
	if fn == nil {
		return nil
	}
	return fn.Origin()
}

func isTaintedBuilderString(pass *analysis.Pass, v *ast.CallExpr, tainted map[types.Object]bool) bool {
	if len(v.Args) != 0 {
		return false
	}
	sel, ok := v.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "String" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	obj := pass.TypesInfo.ObjectOf(id)
	return obj != nil && tainted[obj]
}

func fmtCall(pass *analysis.Pass, call *ast.CallExpr) (string, int) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", 0
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", 0
	}
	pn, ok := pass.TypesInfo.Uses[id].(*types.PkgName)
	if !ok || pn.Imported().Path() != "fmt" {
		return "", 0
	}
	if i, ok := fmtFormatArg[sel.Sel.Name]; ok {
		return "fmt." + sel.Sel.Name, i
	}
	return "", 0
}

func isEncoder(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "QueryEscape", "PathEscape":
		return isNetURLPkg(pass, sel.X)
	case "Encode":
		return isURLValues(pass, sel.X)
	}
	return false
}

func isNetURLPkg(pass *analysis.Pass, x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	pn, ok := pass.TypesInfo.Uses[id].(*types.PkgName)
	return ok && pn.Imported().Path() == "net/url"
}

func isURLValues(pass *analysis.Pass, x ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[x]
	if !ok {
		return false
	}
	named, ok := tv.Type.(*types.Named)
	if !ok {
		return false
	}
	pkg := named.Obj().Pkg()
	return pkg != nil && pkg.Path() == "net/url" && named.Obj().Name() == "Values"
}
