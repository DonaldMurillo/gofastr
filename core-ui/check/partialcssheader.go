package check

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/sourcewalk"
)

const partialCSSHeaderOwnerMsg = "[partial-css-header] X-Gofastr-CSS may only be written by UIHost.writePartialCSSHeader in framework/uihost/partial.go, which frames strictly frozen, layered, relative-URL-free registry CSS before HTML"

// LintPartialCSSHeaderWriter checks uihost.navigation/partial-css-header-is-single-writer.
func LintPartialCSSHeaderWriter(root string) (*Result, error) {
	root = filepath.Clean(root)
	res := &Result{}
	fset := token.NewFileSet()
	err := sourcewalk.Walk(root, func(p string, d fs.DirEntry, err error) error {
		return walkPartialCSSHeaderEntry(root, p, d, err, fset, res)
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func walkPartialCSSHeaderEntry(root, p string, d fs.DirEntry, walkErr error, fset *token.FileSet, res *Result) error {
	if walkErr != nil {
		return walkErr
	}
	name := d.Name()
	if d.IsDir() {
		if shouldSkipPartialCSSDir(root, p, name) {
			return filepath.SkipDir
		}
		return nil
	}
	if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
		return nil
	}
	return parseAndInspectPartialCSSFile(fset, p, res)
}

func shouldSkipPartialCSSDir(root, p, name string) bool {
	if p == root {
		return false
	}
	return name == "vendor" || name == "node_modules" || name == "testdata" ||
		strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

func parseAndInspectPartialCSSFile(fset *token.FileSet, p string, res *Result) error {
	raw, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if !strings.Contains(strings.ToLower(string(raw)), "x-gofastr-css") {
		return nil
	}
	f, err := parser.ParseFile(fset, p, raw, 0)
	if err != nil {
		return err
	}
	norm := filepath.ToSlash(filepath.Clean(p))
	isOwnerFile := norm == "framework/uihost/partial.go" || strings.HasSuffix(norm, "/framework/uihost/partial.go")
	inspectPartialCSSHeaderFile(fset, f, p, isOwnerFile, res)
	return nil
}

func inspectPartialCSSHeaderFile(fset *token.FileSet, f *ast.File, filePath string, isOwnerFile bool, res *Result) {
	for _, decl := range f.Decls {
		inspectPartialCSSHeaderDecl(fset, decl, filePath, isOwnerFile, res)
	}
}

func inspectPartialCSSHeaderDecl(fset *token.FileSet, decl ast.Decl, filePath string, isOwnerFile bool, res *Result) {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok || fn.Body == nil {
		reportPartialCSSWrites(fset, decl, filePath, res)
		return
	}
	if isOwnerFile && fn.Name != nil && fn.Name.Name == "writePartialCSSHeader" {
		inspectPartialCSSOwnerFn(fset, fn, filePath, res)
		return
	}
	reportPartialCSSWrites(fset, fn.Body, filePath, res)
}

func reportPartialCSSWrites(fset *token.FileSet, root ast.Node, filePath string, res *Result) {
	ast.Inspect(root, func(n ast.Node) bool {
		if pos, hit := partialCSSHeaderWritePos(n); hit {
			res.add(filePath, fset.Position(pos).Line, partialCSSHeaderOwnerMsg)
		}
		return true
	})
}

func inspectPartialCSSOwnerFn(fset *token.FileSet, fn *ast.FuncDecl, filePath string, res *Result) {
	var sawUnlayered, sawRelativeRef, sawWrite bool
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if _, hit := partialCSSHeaderWritePos(n); hit {
			sawWrite = true
		}
		switch partialCSSGuardCall(n) {
		case "IsUnlayered":
			sawUnlayered = true
		case "cssHasRelativeRef":
			sawRelativeRef = true
		}
		return true
	})
	if !sawWrite {
		return
	}
	line := fset.Position(fn.Pos()).Line
	if !sawUnlayered {
		res.add(filePath, line, "[partial-css-header] writePartialCSSHeader must skip IsUnlayered() sheets so unlayered ownstyle rules stay on <link> ahead of #cui-app-css")
	}
	if !sawRelativeRef {
		res.add(filePath, line, "[partial-css-header] writePartialCSSHeader must skip cssHasRelativeRef() sheets so relative url() values do not resolve against the route URL")
	}
}

func partialCSSGuardCall(n ast.Node) string {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return ""
	}
	switch callee := call.Fun.(type) {
	case *ast.SelectorExpr:
		return callee.Sel.Name
	case *ast.Ident:
		return callee.Name
	}
	return ""
}

func partialCSSHeaderWritePos(n ast.Node) (token.Pos, bool) {
	switch node := n.(type) {
	case *ast.CallExpr:
		return partialCSSCallWritePos(node)
	case *ast.AssignStmt:
		return partialCSSAssignWritePos(node)
	case *ast.KeyValueExpr:
		return partialCSSLitPos(node.Key)
	}
	return token.NoPos, false
}

func partialCSSCallWritePos(call *ast.CallExpr) (token.Pos, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) < 1 {
		return token.NoPos, false
	}
	if sel.Sel.Name != "Set" && sel.Sel.Name != "Add" {
		return token.NoPos, false
	}
	return partialCSSLitPos(call.Args[0])
}

func partialCSSAssignWritePos(assign *ast.AssignStmt) (token.Pos, bool) {
	for _, lhs := range assign.Lhs {
		idx, ok := lhs.(*ast.IndexExpr)
		if !ok {
			continue
		}
		if pos, hit := partialCSSLitPos(idx.Index); hit {
			return pos, true
		}
	}
	return token.NoPos, false
}

func partialCSSLitPos(expr ast.Expr) (token.Pos, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING || !isPartialCSSHeaderLit(lit.Value) {
		return token.NoPos, false
	}
	return lit.Pos(), true
}

func isPartialCSSHeaderLit(raw string) bool {
	s, err := strconv.Unquote(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(s), "X-Gofastr-CSS")
}
