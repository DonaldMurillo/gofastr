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

func collectTaintedReturns(pass *analysis.Pass, funcs []*ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	for _, fd := range funcs {
		if fnReturnsTainted(pass, fd.Body) {
			out[fd.Name.Name] = true
		}
	}
	return out
}

func fnReturnsTainted(pass *analysis.Pass, body *ast.BlockStmt) bool {
	tainted := map[string]bool{}
	ret := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			recordTaintedAssigns(pass, st, nil, tainted)
		case *ast.ReturnStmt:
			if anyTainted(pass, st.Results, nil, tainted) {
				ret = true
			}
		}
		return true
	})
	return ret
}

func recordTaintedAssigns(pass *analysis.Pass, st *ast.AssignStmt, returnsTainted, tainted map[string]bool) {
	for i, rhs := range st.Rhs {
		if i >= len(st.Lhs) || taint(pass, rhs, returnsTainted, tainted) == nil {
			continue
		}
		if id, ok := st.Lhs[i].(*ast.Ident); ok {
			tainted[id.Name] = true
		}
	}
}

func anyTainted(pass *analysis.Pass, exprs []ast.Expr, returnsTainted, tainted map[string]bool) bool {
	for _, e := range exprs {
		if taint(pass, e, returnsTainted, tainted) != nil {
			return true
		}
	}
	return false
}

func diagnose(pass *analysis.Pass, body *ast.BlockStmt, returnsTainted map[string]bool) {
	tainted := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			for _, rhs := range st.Rhs {
				markWriterReceiver(pass, rhs, returnsTainted, tainted)
			}
			recordTaintedAssigns(pass, st, returnsTainted, tainted)
		case *ast.ExprStmt:
			markWriterReceiver(pass, st.X, returnsTainted, tainted)
		case *ast.CallExpr:
			checkFmtCall(pass, st, returnsTainted, tainted)
		}
		return true
	})
}

func checkFmtCall(pass *analysis.Pass, call *ast.CallExpr, returnsTainted, tainted map[string]bool) {
	key, argIdx := fmtCall(pass, call)
	if key == "" || argIdx >= len(call.Args) {
		return
	}
	if taint(pass, call.Args[argIdx], returnsTainted, tainted) != nil {
		pass.Reportf(call.Pos(), "fmtformat: URL-encoded value in the %s format string; %%XX escapes act as verbs — pass it as a value argument or %%-double it", key)
	}
}

func markWriterReceiver(pass *analysis.Pass, e ast.Expr, rt, tainted map[string]bool) {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "WriteString" {
		return
	}
	if id, ok := sel.X.(*ast.Ident); ok && taint(pass, call.Args[0], rt, tainted) != nil {
		tainted[id.Name] = true
	}
}

func taint(pass *analysis.Pass, e ast.Expr, returnsTainted, tainted map[string]bool) ast.Expr {
	switch v := e.(type) {
	case *ast.ParenExpr:
		return taint(pass, v.X, returnsTainted, tainted)
	case *ast.CallExpr:
		return callTaint(pass, v, returnsTainted, tainted)
	case *ast.Ident:
		if tainted[v.Name] {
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

func callTaint(pass *analysis.Pass, v *ast.CallExpr, returnsTainted, tainted map[string]bool) ast.Expr {
	if isEncoder(pass, v) {
		return v
	}
	if isTaintedBuilderString(v, tainted) {
		return v
	}
	if id, ok := v.Fun.(*ast.Ident); ok && returnsTainted != nil && returnsTainted[id.Name] {
		return v
	}
	if key, argIdx := fmtCall(pass, v); key != "" && anyTainted(pass, v.Args[min(1, argIdx):], returnsTainted, tainted) {
		return v
	}
	return nil
}

func isTaintedBuilderString(v *ast.CallExpr, tainted map[string]bool) bool {
	if len(v.Args) != 0 {
		return false
	}
	sel, ok := v.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "String" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && tainted[id.Name]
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
