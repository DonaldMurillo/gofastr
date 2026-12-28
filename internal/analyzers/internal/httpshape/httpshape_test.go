package httpshape_test

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
)

func TestHTTPShapeHelpers(t *testing.T) {
	src := `package p
import "net/http"
func Handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_ = r.Header.Get("X-Test")
	_ = r.URL.Path
	w.WriteHeader(200)
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Uses:       map[*ast.Ident]types.Object{},
		Defs:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	pkg, err := conf.Check("p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	pass := &analysis.Pass{Fset: fset, Files: []*ast.File{f}, Pkg: pkg, TypesInfo: info}
	if httpshape.ResponseWriterIface(pass) == nil {
		t.Fatal("ResponseWriterIface returned nil")
	}
	sig := pkg.Scope().Lookup("Handle").(*types.Func).Signature()
	if !httpshape.IsHandlerSig(sig) {
		t.Error("Handle should match IsHandlerSig")
	}
	hdrCalls, reqSrcs, sinks := countHTTPShapes(pass, f)
	if hdrCalls != 1 || reqSrcs != 2 || sinks != 1 {
		t.Fatalf("hdrCalls=%d reqSrcs=%d sinks=%d want 1,2,1", hdrCalls, reqSrcs, sinks)
	}
}

func countHTTPShapes(pass *analysis.Pass, f *ast.File) (hdrCalls, reqSrcs, sinks int) {
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if m, _, ok := httpshape.HeaderKeyCall(pass, call); ok && m == "Set" {
				hdrCalls++
			}
			if httpshape.IsWriterSink(pass, call) {
				sinks++
			}
		}
		if e, ok := n.(ast.Expr); ok && httpshape.RequestSource(pass, e) {
			reqSrcs++
		}
		return true
	})
	return hdrCalls, reqSrcs, sinks
}
