package appguard

import (
	"go/ast"
	"go/constant"
	"go/types"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var AtomicWriteAnalyzer = &analysis.Analyzer{
	Name: "atomicwrite",
	Doc:  "reports non-atomic os.WriteFile calls on durable state/config/JSON/YAML/TOML files",
	Run:  runAtomicWrite,
}

func runAtomicWrite(pass *analysis.Pass) (any, error) {
	if strings.HasSuffix(pass.Pkg.Path(), "/atomicfile") || strings.HasSuffix(pass.Pkg.Path(), "/fileperm") {
		return nil, nil
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		checkAtomicFile(pass, f)
	}
	return nil, nil
}

func checkAtomicFile(pass *analysis.Pass, f *ast.File) {
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || takesTestingParam(pass, fn.Type) {
			continue
		}
		checkAtomicFuncBody(pass, fn.Body)
	}
}

func checkAtomicFuncBody(pass *analysis.Pass, body *ast.BlockStmt) {
	tmpVars := findTempDirVars(pass, body)
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !isOSWriteFile(pass, call) || len(call.Args) < 1 {
			return true
		}
		if looksDurableStatePath(pass, call.Args[0]) && !looksTempPath(pass, call.Args[0], tmpVars) {
			pass.Reportf(call.Pos(), "non-atomic os.WriteFile on durable state/config path; write to a temp file in the same directory and rename (atomicfile.WriteFile)")
		}
		return true
	})
}

func takesTestingParam(pass *analysis.Pass, ft *ast.FuncType) bool {
	if ft == nil || ft.Params == nil {
		return false
	}
	for _, field := range ft.Params.List {
		t := pass.TypesInfo.TypeOf(field.Type)
		if ptr, ok := t.(*types.Pointer); ok {
			t = ptr.Elem()
		}
		if named, ok := t.(*types.Named); ok && named.Obj() != nil && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "testing" {
			return true
		}
	}
	return false
}

func findTempDirVars(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) == 0 || len(assign.Rhs) == 0 {
			return true
		}
		if !exprMentionsTempDir(pass, assign.Rhs[0], out) {
			return true
		}
		if id, ok := assign.Lhs[0].(*ast.Ident); ok {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				out[obj] = true
			}
		}
		return true
	})
	return out
}

func exprMentionsTempDir(pass *analysis.Pass, expr ast.Expr, known map[types.Object]bool) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		if isTempDirRef(pass, n, known) {
			found = true
			return false
		}
		return true
	})
	return found
}

func isTempDirRef(pass *analysis.Pass, n ast.Node, known map[types.Object]bool) bool {
	if id, ok := n.(*ast.Ident); ok {
		return known[pass.TypesInfo.Uses[id]]
	}
	sel, ok := n.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "MkdirTemp" && sel.Sel.Name != "TempDir") {
		return false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == "os"
}

func isOSWriteFile(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "WriteFile" {
		return false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "os" {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	return ok && sig.Recv() == nil
}

var durableExts = []string{".json", ".yaml", ".yml", ".toml", ".state", ".lock", ".db"}

var durableTokens = []string{
	"state", "manifest", "checkpoint", "ledger", "baseline",
	"settings", "config", "session", "credentials", "metadata",
}

func looksDurableStatePath(pass *analysis.Pass, expr ast.Expr) bool {
	for _, s := range collectPathTokens(pass, expr) {
		low := strings.ToLower(s)
		for _, ext := range durableExts {
			if strings.HasSuffix(low, ext) {
				return true
			}
		}
		base := strings.ToLower(filepath.Base(low))
		for _, tok := range durableTokens {
			if strings.Contains(base, tok) {
				return true
			}
		}
	}
	return false
}

func looksTempPath(pass *analysis.Pass, expr ast.Expr, tmpVars map[types.Object]bool) bool {
	if exprMentionsTempDir(pass, expr, tmpVars) {
		return true
	}
	for _, s := range collectPathTokens(pass, expr) {
		low := strings.ToLower(s)
		if strings.Contains(low, "tmp") || strings.Contains(low, "temp") || strings.HasPrefix(low, "/tmp/") {
			return true
		}
	}
	return false
}

func collectPathTokens(pass *analysis.Pass, expr ast.Expr) []string {
	var out []string
	ast.Inspect(expr, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Ident:
			out = append(out, v.Name)
		case *ast.SelectorExpr:
			out = append(out, v.Sel.Name)
		case *ast.BasicLit:
			if tv, ok := pass.TypesInfo.Types[v]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
				out = append(out, constant.StringVal(tv.Value))
			}
		}
		return true
	})
	return out
}
