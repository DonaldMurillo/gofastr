package appguard

import (
	"go/ast"
	"go/types"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var GlobalStateAnalyzer = &analysis.Analyzer{
	Name: "globalstate",
	Doc:  "reports unlocked writes to package-level maps inside HTTP handlers",
	Run:  runGlobalState,
}

func runGlobalState(pass *analysis.Pass) (any, error) {
	globals := packageLevelMaps(pass)
	if len(globals) == 0 {
		return nil, nil
	}
	for _, f := range pass.Files {
		if !pathflow.IsTestFile(pass, f) {
			inspectGlobalFile(pass, f, globals)
		}
	}
	return nil, nil
}

func inspectGlobalFile(pass *analysis.Pass, f *ast.File, globals map[types.Object]bool) {
	ast.Inspect(f, func(n ast.Node) bool {
		ft, body := handlerParts(n)
		if body != nil && isHTTPHandlerSig(pass, ft) {
			checkHandlerBody(pass, body, globals)
		}
		return true
	})
}

func handlerParts(n ast.Node) (*ast.FuncType, *ast.BlockStmt) {
	switch fn := n.(type) {
	case *ast.FuncDecl:
		return fn.Type, fn.Body
	case *ast.FuncLit:
		return fn.Type, fn.Body
	default:
		return nil, nil
	}
}

func packageLevelMaps(pass *analysis.Pass) map[types.Object]bool {
	out := map[types.Object]bool{}
	scope := pass.Pkg.Scope()
	for _, name := range scope.Names() {
		v, ok := scope.Lookup(name).(*types.Var)
		if !ok {
			continue
		}
		if _, isMap := v.Type().Underlying().(*types.Map); isMap {
			out[v] = true
		}
	}
	return out
}

func isHTTPHandlerSig(pass *analysis.Pass, ft *ast.FuncType) bool {
	if ft == nil || ft.Params == nil {
		return false
	}
	var paramTypes []types.Type
	for _, field := range ft.Params.List {
		t := pass.TypesInfo.TypeOf(field.Type)
		count := max(len(field.Names), 1)
		for range count {
			paramTypes = append(paramTypes, t)
		}
	}
	if len(paramTypes) != 2 {
		return false
	}
	return isNamedType(paramTypes[0], "net/http", "ResponseWriter") &&
		isPtrToNamedType(paramTypes[1], "net/http", "Request")
}

func isNamedType(t types.Type, pkgPath, name string) bool {
	named, ok := t.(*types.Named)
	return ok && named.Obj() != nil && named.Obj().Pkg() != nil &&
		named.Obj().Pkg().Path() == pkgPath && named.Obj().Name() == name
}

func isPtrToNamedType(t types.Type, pkgPath, name string) bool {
	ptr, ok := t.(*types.Pointer)
	return ok && isNamedType(ptr.Elem(), pkgPath, name)
}

func checkHandlerBody(pass *analysis.Pass, body *ast.BlockStmt, globals map[types.Object]bool) {
	if bodyAcquiresLock(pass, body) {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		reportGlobalMutation(pass, n, globals)
		return true
	})
}

func reportGlobalMutation(pass *analysis.Pass, n ast.Node, globals map[types.Object]bool) {
	const msg = "unlocked %s on package-level map %s inside HTTP handler causes concurrent map write panics; guard with a mutex or store state in the database"
	switch st := n.(type) {
	case *ast.AssignStmt:
		for _, lhs := range st.Lhs {
			if id := indexedGlobalMap(pass, lhs, globals); id != nil {
				pass.Reportf(st.Pos(), msg, "write", id.Name)
			}
		}
	case *ast.IncDecStmt:
		if id := indexedGlobalMap(pass, st.X, globals); id != nil {
			pass.Reportf(st.Pos(), msg, "write", id.Name)
		}
	case *ast.CallExpr:
		if id := deletedGlobalMap(pass, st, globals); id != nil {
			pass.Reportf(st.Pos(), msg, "delete", id.Name)
		}
	}
}

func bodyAcquiresLock(pass *analysis.Pass, body *ast.BlockStmt) bool {
	locked := false
	ast.Inspect(body, func(n ast.Node) bool {
		if locked {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Lock" {
			return true
		}
		if isSyncLocker(pass.TypesInfo.TypeOf(sel.X)) {
			locked = true
			return false
		}
		return true
	})
	return locked
}

func isSyncLocker(t types.Type) bool {
	if t == nil {
		return false
	}
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "sync" && (named.Obj().Name() == "Mutex" || named.Obj().Name() == "RWMutex")
}

func indexedGlobalMap(pass *analysis.Pass, expr ast.Expr, globals map[types.Object]bool) *ast.Ident {
	idx, ok := expr.(*ast.IndexExpr)
	if !ok {
		return nil
	}
	id, ok := idx.X.(*ast.Ident)
	if !ok {
		return nil
	}
	if globals[pass.TypesInfo.Uses[id]] {
		return id
	}
	return nil
}

func deletedGlobalMap(pass *analysis.Pass, call *ast.CallExpr, globals map[types.Object]bool) *ast.Ident {
	fn, ok := call.Fun.(*ast.Ident)
	if !ok || fn.Name != "delete" || len(call.Args) != 2 {
		return nil
	}
	if _, isBuiltin := pass.TypesInfo.Uses[fn].(*types.Builtin); !isBuiltin {
		return nil
	}
	id, ok := call.Args[0].(*ast.Ident)
	if !ok {
		return nil
	}
	if globals[pass.TypesInfo.Uses[id]] {
		return id
	}
	return nil
}
