// Package rwcall decides whether a call writes an HTTP response, and to
// which writer, for the response-lifecycle analyzers (recoverwrite,
// doublewrite, statusrange).
package rwcall

import (
	"go/ast"
	"go/types"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
)

// IsWriter reports whether t is an http.ResponseWriter by its method
// set.
func IsWriter(t types.Type) bool {
	if t == nil {
		return false
	}
	ms := types.NewMethodSet(t)
	if _, isPtr := t.Underlying().(*types.Pointer); !isPtr {
		if _, isIface := t.Underlying().(*types.Interface); !isIface {
			ms = types.NewMethodSet(types.NewPointer(t))
		}
	}
	h := ms.Lookup(nil, "Header")
	wh := ms.Lookup(nil, "WriteHeader")
	if h == nil || wh == nil {
		return false
	}
	sig, ok := h.Obj().Type().(*types.Signature)
	if !ok || sig.Results().Len() != 1 || !astx.IsNamed(sig.Results().At(0).Type(), "net/http", "Header") {
		return false
	}
	sig, ok = wh.Obj().Type().(*types.Signature)
	return ok && sig.Params().Len() == 1
}

var writerFirst = map[string]bool{
	"net/http.Error":        true,
	"net/http.Redirect":     true,
	"net/http.NotFound":     true,
	"net/http.ServeContent": true,
	"net/http.ServeFile":    true,
	"net/http.ServeFileFS":  true,
	"fmt.Fprint":            true,
	"fmt.Fprintf":           true,
	"fmt.Fprintln":          true,
	"io.WriteString":        true,
	"io.Copy":               true,
	"io.CopyN":              true,
}

func isTemplate(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if pointer, ok := t.Underlying().(*types.Pointer); ok {
		t = types.Unalias(pointer.Elem())
	}
	n, ok := t.(*types.Named)
	if !ok || n.Obj().Pkg() == nil || n.Obj().Name() != "Template" {
		return false
	}
	return n.Obj().Pkg().Path() == "html/template" || n.Obj().Pkg().Path() == "text/template"
}

// HelperIndex returns, for a callee, the argument indexes it writes as a
// response writer (from the analyzer's fact or local computation).
type HelperIndex func(fn *types.Func) []int

// Target returns the writer expression a call writes a response to, nil
// when the call writes none.
func Target(pass *analysis.Pass, call *ast.CallExpr, helpers HelperIndex) ast.Expr {
	fun := ast.Unparen(call.Fun)
	if w := selectorTarget(pass, call, fun); w != nil {
		return w
	}
	if writerFirst[astx.QualifiedFunc(pass, fun)] && len(call.Args) > 0 && IsWriter(pass.TypesInfo.TypeOf(call.Args[0])) {
		return call.Args[0]
	}
	return helperTarget(pass, call, fun, helpers)
}

func selectorTarget(pass *analysis.Pass, call *ast.CallExpr, fun ast.Expr) ast.Expr {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	switch sel.Sel.Name {
	case "WriteHeader", "Write":
		if _, isMethod := pass.TypesInfo.Selections[sel]; isMethod && IsWriter(pass.TypesInfo.TypeOf(sel.X)) {
			return sel.X
		}
	case "Encode":
		return jsonEncodeTarget(pass, sel.X)
	case "Execute", "ExecuteTemplate":
		if isTemplate(pass.TypesInfo.TypeOf(sel.X)) && len(call.Args) > 0 && IsWriter(pass.TypesInfo.TypeOf(call.Args[0])) {
			return call.Args[0]
		}
	}
	return nil
}

func jsonEncodeTarget(pass *analysis.Pass, recv ast.Expr) ast.Expr {
	inner, ok := ast.Unparen(recv).(*ast.CallExpr)
	if !ok || len(inner.Args) != 1 {
		return nil
	}
	if astx.QualifiedFunc(pass, inner.Fun) == "encoding/json.NewEncoder" && IsWriter(pass.TypesInfo.TypeOf(inner.Args[0])) {
		return inner.Args[0]
	}
	return nil
}

func helperTarget(pass *analysis.Pass, call *ast.CallExpr, fun ast.Expr, helpers HelperIndex) ast.Expr {
	if helpers == nil {
		return nil
	}
	fn, ok := astx.CalleeFunc(pass, fun)
	if !ok {
		return nil
	}
	for _, i := range helpers(fn.Origin()) {
		if i < len(call.Args) {
			return call.Args[i]
		}
	}
	return nil
}

// Writers computes, to a fixed point over the package's function
// declarations, the writer-parameter indexes each function writes,
// seeded by imported facts through imported.
func Writers(pass *analysis.Pass, imported HelperIndex) map[*types.Func][]int {
	out := map[*types.Func][]int{}
	decls := astx.FuncDecls(pass)
	lookup := func(fn *types.Func) []int {
		if idx, ok := out[fn]; ok {
			return idx
		}
		if imported != nil {
			return imported(fn)
		}
		return nil
	}
	facts.Fixpoint(0, func() bool {
		changed := false
		for fn, fd := range decls {
			if scanWriterParams(pass, fn, fd, lookup, out) {
				changed = true
			}
		}
		return changed
	})
	return out
}

func writerParams(pass *analysis.Pass, ft *ast.FuncType) map[types.Object]int {
	params := map[types.Object]int{}
	for obj, idx := range astx.ParamIndexes(pass, ft) {
		if IsWriter(obj.Type()) {
			params[obj] = idx
		}
	}
	return params
}

func scanWriterParams(
	pass *analysis.Pass,
	fn *types.Func,
	fd *ast.FuncDecl,
	lookup HelperIndex,
	out map[*types.Func][]int,
) bool {
	params := writerParams(pass, fd.Type)
	if len(params) == 0 {
		return false
	}
	changed := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if idx, ok := writtenParamIdx(pass, call, lookup, params); ok && !slices.Contains(out[fn], idx) {
			out[fn] = append(out[fn], idx)
			slices.Sort(out[fn])
			changed = true
		}
		return true
	})
	return changed
}

func writtenParamIdx(pass *analysis.Pass, call *ast.CallExpr, lookup HelperIndex, params map[types.Object]int) (int, bool) {
	t := Target(pass, call, lookup)
	if t == nil {
		return 0, false
	}
	id, ok := ast.Unparen(t).(*ast.Ident)
	if !ok {
		return 0, false
	}
	idx, ok := params[pass.TypesInfo.Uses[id]]
	return idx, ok
}
