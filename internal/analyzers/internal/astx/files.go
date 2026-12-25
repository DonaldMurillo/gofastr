package astx

import (
	"go/ast"
	"go/build"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// IsTestFile reports whether f is a _test.go file.
func IsTestFile(pass *analysis.Pass, f *ast.File) bool {
	return InTestFile(pass, f)
}

// InTestFile reports whether n's position sits in a _test.go file.
func InTestFile(pass *analysis.Pass, n ast.Node) bool {
	return n != nil && strings.HasSuffix(pass.Fset.Position(n.Pos()).Filename, "_test.go")
}

// InGOROOT reports whether f lives under GOROOT/src.
func InGOROOT(pass *analysis.Pass, f *ast.File) bool {
	root := build.Default.GOROOT
	if root == "" {
		return false
	}
	name := pass.Fset.Position(f.Pos()).Filename
	return strings.HasPrefix(name, filepath.Join(root, "src")+string(filepath.Separator))
}

// IsStdlib reports whether pass analyzes a Go standard library package
// (excluding analysistest fixture packages under testdata/).
func IsStdlib(pass *analysis.Pass) bool {
	first, _, _ := strings.Cut(pass.Pkg.Path(), "/")
	if strings.Contains(first, ".") {
		return false
	}
	for _, f := range pass.Files {
		return !strings.Contains(filepath.ToSlash(pass.Fset.Position(f.Pos()).Filename), "/testdata/")
	}
	return false
}

// ProdFiles returns all non-_test.go files in pass.
func ProdFiles(pass *analysis.Pass) []*ast.File {
	out := make([]*ast.File, 0, len(pass.Files))
	for _, f := range pass.Files {
		if !IsTestFile(pass, f) {
			out = append(out, f)
		}
	}
	return out
}

// FuncsWithBodies returns every top-level FuncDecl with a non-nil body
// in pass's production files.
func FuncsWithBodies(pass *analysis.Pass) []*ast.FuncDecl {
	var out []*ast.FuncDecl
	for _, f := range ProdFiles(pass) {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				out = append(out, fd)
			}
		}
	}
	return out
}

// EachTopFunc calls fn for every top-level function or method declaration
// with a body in pass's production files.
func EachTopFunc(pass *analysis.Pass, fn func(*ast.FuncDecl, *types.Func)) {
	for _, fd := range FuncsWithBodies(pass) {
		obj, _ := pass.TypesInfo.Defs[fd.Name].(*types.Func)
		fn(fd, obj)
	}
}

// CollectFuncs indexes pass's non-test function and method declarations
// with bodies by name.
func CollectFuncs(pass *analysis.Pass) map[string][]*ast.FuncDecl {
	out := map[string][]*ast.FuncDecl{}
	for _, fd := range FuncsWithBodies(pass) {
		out[fd.Name.Name] = append(out[fd.Name.Name], fd)
	}
	return out
}
