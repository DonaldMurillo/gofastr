// Package unboundedresp reports an *http.Response body read to EOF (a
// ReadAll, a decoder, a copy into memory) with no size bound: the endpoint
// controls the byte count and can pin memory or drip-feed the reader
// forever. Read through io.LimitReader or http.MaxBytesReader, or rebind
// resp.Body to one before the read.
package unboundedresp

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/readsrc"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "unboundedresp",
	Doc:  "forbids reading an HTTP response body with no size bound (io.LimitReader / http.MaxBytesReader): the endpoint controls the byte count and can pin memory or drip-feed the reader forever",
	Run:  run,
}

const readMsg = "unbounded read of an *http.Response body: the endpoint controls the byte count — wrap it in io.LimitReader or http.MaxBytesReader before reading (battery/auth/oidc.go reads 1<<20)"

func run(pass *analysis.Pass) (any, error) {
	cappingHelpers := map[*types.Func]int{}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		aliases := readsrc.SingleBindings(pass, f)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Type == nil || fd.Type.Params == nil {
				continue
			}
			for _, field := range fd.Type.Params.List {
				for _, name := range field.Names {
					if rebindsBody(pass, fd.Body, pass.TypesInfo.ObjectOf(name), fd.Body.End(), aliases) {
						if _, ok := cappingHelpers[funcOf(pass, fd)]; !ok {
							cappingHelpers[funcOf(pass, fd)] = indexOfParam(pass, fd, name)
						}
					}
				}
			}
		}
	}

	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		literalResp := map[types.Object]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, lhs := range assign.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || i >= len(assign.Rhs) {
					continue
				}
				rhs := assign.Rhs[i]
				if u, ok := rhs.(*ast.UnaryExpr); ok && u.Op == token.AND {
					rhs = u.X
				}
				if lit, ok := rhs.(*ast.CompositeLit); ok && isResponseLit(pass, lit) {
					if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
						literalResp[obj] = true
					}
				}
			}
			return true
		})

		aliases := readsrc.SingleBindings(pass, f)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var src ast.Expr
			switch astx.PkgFuncName(pass, call.Fun) {
			case "io.ReadAll", "ioutil.ReadAll":
				if len(call.Args) == 1 {
					src = call.Args[0]
				}
			case "json.NewDecoder", "xml.NewDecoder", "yaml.NewDecoder":
				if len(call.Args) >= 1 {
					src = call.Args[0]
				}
			case "io.Copy", "io.CopyBuffer":
				if len(call.Args) >= 2 && buffersInMemory(pass, call.Args[0]) {
					src = call.Args[1]
				}
			default:
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ReadFrom" && len(call.Args) == 1 && buffersInMemory(pass, sel.X) {
					src = call.Args[0]
				}
			}
			if src == nil {
				return true
			}
			if obj, ok := bodyOwner(pass, readsrc.Source(pass, src, aliases)); ok {
				reportIfUnbounded(pass, f, call, obj, literalResp, cappingHelpers, aliases)
			}
			return true
		})
	}
	return nil, nil
}

func buffersInMemory(pass *analysis.Pass, dst ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[dst]
	if !ok || tv.Type == nil {
		return false
	}
	t := tv.Type
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok && n.Obj().Pkg() != nil {
		switch n.Obj().Pkg().Path() + "." + n.Obj().Name() {
		case "bytes.Buffer", "strings.Builder":
			return true
		}
	}
	if sl, ok := t.Underlying().(*types.Slice); ok {
		if b, ok := sl.Elem().Underlying().(*types.Basic); ok && b.Kind() == types.Byte {
			return true
		}
	}
	return false
}

func reportIfUnbounded(pass *analysis.Pass, f *ast.File, call *ast.CallExpr, resp types.Object, literalResp map[types.Object]bool, cappingHelpers map[*types.Func]int, aliases map[types.Object]ast.Expr) {
	if literalResp[resp] {
		return
	}
	fn := enclosingFunc(f, call.Pos())
	if fn == nil {
		return
	}
	if rebindsBody(pass, fn.Body, resp, call.Pos(), aliases) {
		return
	}
	if passesToCappingHelper(pass, fn, resp, cappingHelpers, call.Pos()) {
		return
	}
	pass.Reportf(call.Pos(), readMsg)
}

func passesToCappingHelper(pass *analysis.Pass, fn *ast.FuncDecl, resp types.Object, cappingHelpers map[*types.Func]int, pos token.Pos) bool {
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || call.Pos() >= pos {
			return true
		}
		callee, ok := astx.CalleeFunc(pass, call.Fun)
		if !ok {
			return true
		}
		argIdx, ok := cappingHelpers[callee]
		if !ok || argIdx >= len(call.Args) {
			return true
		}
		if respObject(pass, call.Args[argIdx]) == resp {
			found = true
			return false
		}
		return true
	})
	return found
}

func rebindsBody(pass *analysis.Pass, body *ast.BlockStmt, resp types.Object, pos token.Pos, aliases map[types.Object]ast.Expr) bool {
	if resp == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		assign, ok := n.(*ast.AssignStmt)
		if !ok || assign.Pos() >= pos || len(assign.Lhs) != len(assign.Rhs) {
			return true
		}
		for i, lhs := range assign.Lhs {
			if obj, ok := bodyOwner(pass, lhs); !ok || obj != resp {
				continue
			}
			if limitsBodyOf(pass, assign.Rhs[i], resp, aliases, 0) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func limitsBodyOf(pass *analysis.Pass, e ast.Expr, resp types.Object, aliases map[types.Object]ast.Expr, depth int) bool {
	if depth > 4 {
		return false
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		limiter := false
		switch astx.PkgFuncName(pass, call.Fun) {
		case "io.LimitReader", "http.MaxBytesReader":
			limiter = true
		default:
		}
		if limiter {
			for _, arg := range call.Args {
				if mentionsObject(arg, resp, pass) {
					found = true
					return false
				}
			}
			return true
		}
		for _, arg := range call.Args {
			if id, ok := ast.Unparen(arg).(*ast.Ident); ok {
				if b := aliases[pass.TypesInfo.ObjectOf(id)]; b != nil {
					if limitsBodyOf(pass, b, resp, aliases, depth+1) {
						found = true
						return false
					}
				}
			}
		}
		return true
	})
	return found
}

func respObject(pass *analysis.Pass, e ast.Expr) types.Object {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = u.X
	}
	switch x := e.(type) {
	case *ast.Ident:
		return pass.TypesInfo.ObjectOf(x)
	case *ast.SelectorExpr:
		return pass.TypesInfo.ObjectOf(x.Sel)
	}
	return nil
}

func bodyOwner(pass *analysis.Pass, arg ast.Expr) (types.Object, bool) {
	sel, ok := arg.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Body" {
		return nil, false
	}
	base := pass.TypesInfo.TypeOf(sel.X)
	if base == nil {
		return nil, false
	}
	if p, ok := base.(*types.Pointer); ok {
		base = p.Elem()
	}
	named, ok := types.Unalias(base).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil ||
		named.Obj().Pkg().Path() != "net/http" || named.Obj().Name() != "Response" {
		return nil, false
	}
	switch x := sel.X.(type) {
	case *ast.Ident:
		if obj := pass.TypesInfo.ObjectOf(x); obj != nil {
			return obj, true
		}
	case *ast.SelectorExpr:
		if obj := pass.TypesInfo.ObjectOf(x.Sel); obj != nil {
			return obj, true
		}
	case *ast.StarExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				return obj, true
			}
		}
	}
	return nil, false
}

func isResponseLit(pass *analysis.Pass, lit *ast.CompositeLit) bool {
	t := pass.TypesInfo.TypeOf(lit)
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj() != nil && named.Obj().Pkg() != nil &&
		named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == "Response"
}

func mentionsObject(e ast.Expr, obj types.Object, pass *analysis.Pass) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		if id, ok := n.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
			found = true
			return false
		}
		return true
	})
	return found
}

func funcOf(pass *analysis.Pass, fd *ast.FuncDecl) *types.Func {
	if fd.Name == nil {
		return nil
	}
	if obj := pass.TypesInfo.ObjectOf(fd.Name); obj != nil {
		if fn, ok := obj.(*types.Func); ok {
			return fn
		}
	}
	return nil
}

func indexOfParam(pass *analysis.Pass, fd *ast.FuncDecl, name *ast.Ident) int {
	idx := 0
	for _, field := range fd.Type.Params.List {
		for _, n := range field.Names {
			if pass.TypesInfo.ObjectOf(n) == pass.TypesInfo.ObjectOf(name) {
				return idx
			}
			idx++
		}
	}
	return idx
}

func enclosingFunc(f *ast.File, pos token.Pos) *ast.FuncDecl {
	var match *ast.FuncDecl
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		if fd.Pos() <= pos && pos <= fd.End() {
			match = fd
		}
	}
	return match
}
