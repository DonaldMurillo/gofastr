// Package httpshape classifies net/http types, handler signatures,
// request-data expressions, response-writer sinks, and HTTP header key
// calls for the repo analyzers.
package httpshape

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/rwcall"
)

// IsRequest reports whether t is net/http.Request or a pointer to it.
func IsRequest(t types.Type) bool {
	return astx.IsNamedDeref(t, "net/http", "Request")
}

// IsResponseWriter reports whether t is net/http.ResponseWriter or an
// interface with Header, Write, and WriteHeader methods.
func IsResponseWriter(t types.Type) bool {
	if t == nil {
		return false
	}
	if astx.IsNamed(types.Unalias(t), "net/http", "ResponseWriter") {
		return true
	}
	iface, ok := t.Underlying().(*types.Interface)
	if !ok {
		return false
	}
	var header, write, writeHeader bool
	for i := range iface.NumMethods() {
		switch iface.Method(i).Name() {
		case "Header":
			header = true
		case "Write":
			write = true
		case "WriteHeader":
			writeHeader = true
		}
	}
	return header && write && writeHeader
}

// ResponseWriterIface returns net/http.ResponseWriter's underlying
// *types.Interface from pass's transitive imports, or nil when net/http
// is not imported.
func ResponseWriterIface(pass *analysis.Pass) *types.Interface {
	return findResponseWriter(pass.Pkg, map[*types.Package]bool{})
}

func findResponseWriter(p *types.Package, seen map[*types.Package]bool) *types.Interface {
	if p == nil || seen[p] {
		return nil
	}
	seen[p] = true
	if p.Path() == "net/http" {
		if obj, ok := p.Scope().Lookup("ResponseWriter").(*types.TypeName); ok {
			it, _ := obj.Type().Underlying().(*types.Interface)
			return it
		}
		return nil
	}
	for _, imp := range p.Imports() {
		if it := findResponseWriter(imp, seen); it != nil {
			return it
		}
	}
	return nil
}

// IsHandlerSig reports whether sig has at least two parameters whose
// first is an http.ResponseWriter and second is an *http.Request (or
// http.Request).
func IsHandlerSig(sig *types.Signature) bool {
	if sig == nil || sig.Params().Len() < 2 {
		return false
	}
	return IsResponseWriter(sig.Params().At(0).Type()) && IsRequest(sig.Params().At(1).Type())
}

// IsWriterSink reports whether call directly writes an HTTP response
// (WriteHeader, Write, http.Error/Redirect/NotFound/Serve*, fmt.Fprint*,
// io.WriteString/Copy, json.NewEncoder(w).Encode, template.Execute*).
func IsWriterSink(pass *analysis.Pass, call *ast.CallExpr) bool {
	return rwcall.Target(pass, call, nil) != nil
}

// HeaderKeyCall reports whether call invokes Get, Set, Add, Del, or
// Values on a net/http.Header (including w.Header().Set(...)), returning
// the method name and the header-name argument expression.
func HeaderKeyCall(pass *analysis.Pass, call *ast.CallExpr) (method string, keyExpr ast.Expr, ok bool) {
	if call == nil || len(call.Args) == 0 {
		return "", nil, false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return "", nil, false
	}
	switch sel.Sel.Name {
	case "Get", "Set", "Add", "Del", "Values":
	default:
		return "", nil, false
	}
	if !astx.IsNamedDeref(pass.TypesInfo.TypeOf(sel.X), "net/http", "Header") {
		return "", nil, false
	}
	return sel.Sel.Name, call.Args[0], true
}

var reqStringFields = map[string]bool{
	"Host": true, "Method": true, "RequestURI": true, "RemoteAddr": true, "Proto": true,
}

var urlStringFields = map[string]bool{
	"Path": true, "RawPath": true, "RawQuery": true, "Fragment": true,
	"RawFragment": true, "Host": true, "Scheme": true, "Opaque": true,
}

var reqValueMethods = map[string]bool{
	"FormValue": true, "PostFormValue": true, "PathValue": true,
	"UserAgent": true, "Referer": true, "Cookie": true,
}

// RequestSource reports whether e directly reads caller-controlled data
// from an *http.Request, its URL, or an http.Header/url.Values derived
// from it.
func RequestSource(pass *analysis.Pass, e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.SelectorExpr:
		t := pass.TypesInfo.TypeOf(x.X)
		if IsRequest(t) && reqStringFields[x.Sel.Name] {
			return true
		}
		return astx.IsNamedDeref(t, "net/url", "URL") && urlStringFields[x.Sel.Name]
	case *ast.CallExpr:
		return requestSourceCall(pass, x)
	}
	return false
}

func requestSourceCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	t := pass.TypesInfo.TypeOf(sel.X)
	if IsRequest(t) && reqValueMethods[sel.Sel.Name] {
		return true
	}
	if astx.IsNamedDeref(t, "net/http", "Header") && (sel.Sel.Name == "Get" || sel.Sel.Name == "Values") {
		return true
	}
	if astx.IsNamedDeref(t, "net/url", "Values") && sel.Sel.Name == "Get" {
		return true
	}
	return astx.IsNamedDeref(t, "net/url", "URL") && (sel.Sel.Name == "String" || sel.Sel.Name == "RequestURI")
}
