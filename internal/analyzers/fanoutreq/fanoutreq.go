// Package fanoutreq reports a backend call made once per element of a
// collection the request sizes (r.Cookies(), header values, form values)
// with no cap: one request with a large Cookie header drives thousands
// of queries. Read only the named values, drop duplicates, and stop at a
// small maximum.
package fanoutreq

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "fanoutreq",
	Doc:  "report a backend call per element of a request-sized collection (cookies, header values, form values) with no cap",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	decls := pathflow.FuncsWithBodies(pass)
	collectors := map[*types.Func]bool{}
	for changed := true; changed; {
		changed = false
		for _, d := range decls {
			fn, _ := pass.TypesInfo.Defs[d.Name].(*types.Func)
			if fn == nil || collectors[fn] || !returnsSlice(fn) {
				continue
			}
			bound := pathflow.Bindings(pass, d.Body)
			ast.Inspect(d.Body, func(n ast.Node) bool {
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				rs, ok := n.(*ast.RangeStmt)
				if !ok || collectors[fn] {
					return !collectors[fn]
				}
				if src := requestSized(pass, rs.X, bound, collectors); src != "" && !capped(pass, rs) && appends(rs.Body) {
					collectors[fn] = true
					changed = true
				}
				return true
			})
		}
	}

	for _, body := range astx.AllBodies(pass.Files...) {
		if f := fileOf(pass, body); f != nil && pathflow.IsTestFile(pass, f) {
			continue
		}
		bound := pathflow.Bindings(pass, body)
		ast.Inspect(body, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			rs, ok := n.(*ast.RangeStmt)
			if !ok {
				return true
			}
			src := requestSized(pass, rs.X, bound, collectors)
			if src == "" || capped(pass, rs) {
				return true
			}
			if call := backendCall(pass, rs.Body); call != nil {
				pass.Reportf(rs.Pos(),
					"fanoutreq: %s runs once per element of %s, a collection the request sizes (net/http parses up to 3000 cookies); de-duplicate and cap it first (r.CookiesNamed, slices.Contains, break at a small max)",
					types.ExprString(call.Fun), src)
			}
			return true
		})
	}
	return nil, nil
}

func fileOf(pass *analysis.Pass, n ast.Node) *ast.File {
	for _, f := range pass.Files {
		if f.Pos() <= n.Pos() && n.End() <= f.End() {
			return f
		}
	}
	return nil
}

func returnsSlice(fn *types.Func) bool {
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Results().Len() == 0 {
		return false
	}
	_, ok = sig.Results().At(0).Type().Underlying().(*types.Slice)
	return ok
}

func requestSized(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, collectors map[*types.Func]bool) string {
	e = ast.Unparen(e)
	if id, ok := e.(*ast.Ident); ok {
		if b, ok := bound[pass.TypesInfo.ObjectOf(id)]; ok {
			if s := requestSized(pass, b, nil, collectors); s != "" {
				return s
			}
		}
		return ""
	}
	switch x := e.(type) {
	case *ast.SliceExpr:
		if x.High == nil {
			return requestSized(pass, x.X, bound, collectors)
		}
	case *ast.CallExpr:
		fn, ok := astx.CalleeFunc(pass, ast.Unparen(x.Fun))
		if !ok {
			return ""
		}
		if collectors[fn] {
			return types.ExprString(x)
		}
		if astx.ReceiverIs(fn, "net/http", "Request") && (fn.Name() == "Cookies" || fn.Name() == "CookiesNamed") {
			return types.ExprString(x)
		}
		if astx.ReceiverIs(fn, "net/http", "Header") && fn.Name() == "Values" {
			sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
			if ok && fromRequest(pass, sel.X) {
				return types.ExprString(x)
			}
		}
	case *ast.IndexExpr:
		t := pass.TypesInfo.TypeOf(x.X)
		if (astx.IsNamed(t, "net/url", "Values") || astx.IsNamed(t, "net/http", "Header") || isMultipartValues(pass, x.X)) && fromRequest(pass, x.X) {
			return types.ExprString(x)
		}
	}
	return ""
}

func isMultipartValues(pass *analysis.Pass, e ast.Expr) bool {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Value" && astx.IsNamed(astx.Deref(pass.TypesInfo.TypeOf(sel.X)), "mime/multipart", "Form")
}

func fromRequest(pass *analysis.Pass, e ast.Expr) bool {
	for i := 0; i < 4; i++ {
		e = ast.Unparen(e)
		switch x := e.(type) {
		case *ast.SelectorExpr:
			if astx.IsNamed(astx.Deref(pass.TypesInfo.TypeOf(x.X)), "net/http", "Request") {
				return true
			}
			e = x.X
		case *ast.CallExpr:
			sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
			if !ok {
				return false
			}
			e = sel.X
		default:
			return false
		}
	}
	return false
}

func capped(pass *analysis.Pass, rs *ast.RangeStmt) bool {
	found := false
	var walk func(n ast.Node, nested bool)
	walk = func(n ast.Node, nested bool) {
		ast.Inspect(n, func(n ast.Node) bool {
			if found {
				return false
			}
			switch x := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
				if x != ast.Node(rs) && !nested {
					walk(x, true)
					return false
				}
			case *ast.IfStmt:
				if integerComparison(pass, x.Cond) && leavesLoop(x.Body, nested) {
					found = true
					return false
				}
			}
			return true
		})
	}
	walk(rs.Body, false)
	return found
}

func leavesLoop(body *ast.BlockStmt, nested bool) bool {
	if len(body.List) == 0 {
		return false
	}
	switch s := body.List[len(body.List)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return s.Tok == token.BREAK && (!nested || s.Label != nil)
	}
	return false
}

func integerComparison(pass *analysis.Pass, cond ast.Expr) bool {
	found := false
	ast.Inspect(cond, func(n ast.Node) bool {
		b, ok := n.(*ast.BinaryExpr)
		if !ok || found {
			return !found
		}
		switch b.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			if isInteger(pass.TypesInfo.TypeOf(b.X)) && isInteger(pass.TypesInfo.TypeOf(b.Y)) {
				found = true
			}
		}
		return !found
	})
	return found
}

func isInteger(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0
}

func appends(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && id.Name == "append" {
				found = true
			}
		}
		return !found
	})
	return found
}

var quietPkgs = []string{"context", "log/slog", "runtime/trace", "go.opentelemetry.io/"}

func backendCall(pass *analysis.Pass, body *ast.BlockStmt) *ast.CallExpr {
	var found *ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		if found != nil {
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fn, ok := astx.CalleeFunc(pass, ast.Unparen(call.Fun))
		if !ok {
			if sig, ok := pass.TypesInfo.TypeOf(call.Fun).(*types.Signature); ok && takesContext(sig) {
				found = call
			}
			return true
		}
		if fn.Pkg() != nil && quiet(fn.Pkg().Path()) {
			return true
		}
		sig, _ := fn.Type().(*types.Signature)
		switch {
		case sig != nil && takesContext(sig):
			found = call
		case astx.ReceiverIs(fn, "database/sql", "DB") || astx.ReceiverIs(fn, "database/sql", "Tx") || astx.ReceiverIs(fn, "database/sql", "Conn") || astx.ReceiverIs(fn, "database/sql", "Stmt"):
			if strings.HasPrefix(fn.Name(), "Query") || strings.HasPrefix(fn.Name(), "Exec") {
				found = call
			}
		case astx.ReceiverIs(fn, "net/http", "Client"):
			found = call
		case fn.Pkg() != nil && fn.Pkg().Path() == "net/http" && sig != nil && sig.Recv() == nil:
			switch fn.Name() {
			case "Get", "Post", "Head", "PostForm":
				found = call
			}
		}
		return true
	})
	return found
}

func quiet(path string) bool {
	for _, p := range quietPkgs {
		root := strings.TrimSuffix(p, "/")
		if path == root || strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	return false
}

func takesContext(sig *types.Signature) bool {
	return sig.Params().Len() > 0 && astx.IsNamed(sig.Params().At(0).Type(), "context", "Context")
}
