// Package fmtformat reports URL-encoder output (url.Values.Encode,
// url.QueryEscape, url.PathEscape) that becomes part of a fmt format
// string, where its %XX escapes are read as verbs. Pass the encoded
// value as an argument, or double its percent signs before joining it
// with verbs.
package fmtformat

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const Doc = "report URL-encoded values concatenated with fmt verbs or used as fmt formats"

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
	returnsTainted := map[string]bool{}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				if fnReturnsTainted(pass, fd.Body) {
					returnsTainted[fd.Name.Name] = true
				}
			}
		}
	}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				diagnose(pass, fd.Body, returnsTainted)
			}
		}
	}
	return nil, nil
}

func fnReturnsTainted(pass *analysis.Pass, body *ast.BlockStmt) bool {
	tainted := map[string]bool{}
	ret := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			for i, rhs := range st.Rhs {
				if taint(pass, rhs, nil, tainted) != nil && i < len(st.Lhs) {
					if id, ok := st.Lhs[i].(*ast.Ident); ok {
						tainted[id.Name] = true
					}
				}
			}
		case *ast.ReturnStmt:
			for _, r := range st.Results {
				if taint(pass, r, nil, tainted) != nil {
					ret = true
				}
			}
		}
		return true
	})
	return ret
}

func diagnose(pass *analysis.Pass, body *ast.BlockStmt, returnsTainted map[string]bool) {
	tainted := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			for i, rhs := range st.Rhs {
				markWriterReceiver(pass, rhs, returnsTainted, tainted)
				if taint(pass, rhs, returnsTainted, tainted) != nil && i < len(st.Lhs) {
					if id, ok := st.Lhs[i].(*ast.Ident); ok {
						tainted[id.Name] = true
					}
					if _, ok := st.Lhs[i].(*ast.SelectorExpr); ok && taintedVerbConcat(pass, rhs, returnsTainted, tainted) {
						pass.Reportf(rhs.Pos(), "fmtformat: URL-encoded value concatenated with fmt verbs into a handed-onward pattern; %%XX escapes act as verbs wherever this is formatted — %%-double the encoded segment or consume the verb without fmt")
					}
				}
			}
		case *ast.ExprStmt:
			markWriterReceiver(pass, st.X, returnsTainted, tainted)
		case *ast.KeyValueExpr:
			if taintedVerbConcat(pass, st.Value, returnsTainted, tainted) {
				pass.Reportf(st.Value.Pos(), "fmtformat: URL-encoded value concatenated with fmt verbs into a handed-onward pattern; %%XX escapes act as verbs wherever this is formatted — %%-double the encoded segment or consume the verb without fmt")
			}
		case *ast.ReturnStmt:
			for _, r := range st.Results {
				if taintedVerbConcat(pass, r, returnsTainted, tainted) {
					pass.Reportf(r.Pos(), "fmtformat: URL-encoded value concatenated with fmt verbs into a handed-onward pattern; %%XX escapes act as verbs wherever this is formatted — %%-double the encoded segment or consume the verb without fmt")
				}
			}
		case *ast.CallExpr:
			if key, argIdx := fmtCall(pass, st); key != "" && argIdx < len(st.Args) {
				if taint(pass, st.Args[argIdx], returnsTainted, tainted) != nil {
					pass.Reportf(st.Pos(), "fmtformat: URL-encoded value in the %s format string; %%XX escapes act as verbs — pass it as a value argument or %%-double it", key)
				}
			}
			if id, ok := st.Fun.(*ast.Ident); ok && returnsTainted[id.Name] {
				for _, a := range st.Args {
					if lit, ok := ast.Unparen(a).(*ast.BasicLit); ok && literalHasVerb(lit) {
						pass.Reportf(st.Pos(), "fmtformat: %s returns URL-encoded output and this call joins it with fmt verbs; %%XX escapes will act as verbs if the result becomes a format — %%-double inside the helper or at the join", id.Name)
						break
					}
				}
			}
		}
		return true
	})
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
	if id, ok := sel.X.(*ast.Ident); ok {
		if taint(pass, call.Args[0], rt, tainted) != nil {
			tainted[id.Name] = true
		}
	}
}

func taintedVerbConcat(pass *analysis.Pass, e ast.Expr, rt, tainted map[string]bool) bool {
	b, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok || b.Op != token.ADD {
		return false
	}
	if taint(pass, b, rt, tainted) == nil {
		return false
	}
	found := false
	var walkLit func(x ast.Expr)
	walkLit = func(x ast.Expr) {
		if found {
			return
		}
		switch v := ast.Unparen(x).(type) {
		case *ast.BasicLit:
			if literalHasVerb(v) {
				found = true
			}
		case *ast.BinaryExpr:
			if v.Op == token.ADD {
				walkLit(v.X)
				walkLit(v.Y)
			}
		}
	}
	walkLit(b)
	return found
}

func taint(pass *analysis.Pass, e ast.Expr, returnsTainted, tainted map[string]bool) ast.Expr {
	switch v := e.(type) {
	case *ast.ParenExpr:
		return taint(pass, v.X, returnsTainted, tainted)
	case *ast.CallExpr:
		if isEncoder(pass, v) {
			return v
		}
		if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "String" && len(v.Args) == 0 {
			if id, ok := sel.X.(*ast.Ident); ok && tainted[id.Name] {
				return v
			}
		}
		if id, ok := v.Fun.(*ast.Ident); ok && returnsTainted != nil && returnsTainted[id.Name] {
			return v
		}
		if key, argIdx := fmtCall(pass, v); key != "" {
			for _, a := range v.Args[min(1, argIdx):] {
				if taint(pass, a, returnsTainted, tainted) != nil {
					return v
				}
			}
		}
	case *ast.Ident:
		if tainted[v.Name] {
			return v
		}
	case *ast.BinaryExpr:
		if v.Op == token.ADD {
			if s := taint(pass, v.X, returnsTainted, tainted); s != nil {
				return s
			}
			return taint(pass, v.Y, returnsTainted, tainted)
		}
	}
	return nil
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
		if id, ok := sel.X.(*ast.Ident); ok {
			if pn, ok := pass.TypesInfo.Uses[id].(*types.PkgName); ok && pn.Imported().Path() == "net/url" {
				return true
			}
		}
	case "Encode":
		if tv, ok := pass.TypesInfo.Types[sel.X]; ok {
			if named, ok := tv.Type.(*types.Named); ok {
				if pkg := named.Obj().Pkg(); pkg != nil && pkg.Path() == "net/url" && named.Obj().Name() == "Values" {
					return true
				}
			}
		}
	}
	return false
}

func literalHasVerb(lit *ast.BasicLit) bool {
	if lit.Kind != token.STRING {
		return false
	}
	v := strings.Trim(lit.Value, "\"`")
	for i := 0; i+1 < len(v); i++ {
		if v[i] != '%' {
			continue
		}
		if v[i+1] == '%' {
			i++
			continue
		}
		if strings.IndexByte("vTbcdoqxXUeEfgGsp+", v[i+1]) >= 0 {
			return true
		}
	}
	return false
}
