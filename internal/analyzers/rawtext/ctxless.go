package rawtext

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"golang.org/x/tools/go/analysis"
)

func checkCtxless(pass *analysis.Pass, ft *ast.FuncType, body *ast.BlockStmt, recv *ast.FieldList, ui uiReporter) {
	if body == nil {
		return
	}
	var walk func(body ast.Node, expr string)
	walk = func(body ast.Node, expr string) {
		setLater := ctxAssigned(pass, body)
		bound := boundLiterals(pass, body)
		ast.Inspect(body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				if n != body {
					inner := ctxExpr(pass, n.Type, n.Body, nil)
					if inner == "" {
						inner = expr
					}
					walk(n.Body, inner)
					return false
				}
			case *ast.CallExpr:
				if expr == "" && uiPackage(pass.Pkg.Path()) {
					reportOrphan(pass, n, ui)
				}
				if expr != "" {
					reportSliceDefault(pass, n, expr, ui)
				}
			case *ast.CompositeLit:
				if expr != "" {
					reportCtxless(pass, n, expr, setLater, bound, ui)
				}
			}
			return true
		})
	}
	walk(body, ctxExpr(pass, ft, body, recv))
}

func reportCtxless(pass *analysis.Pass, lit *ast.CompositeLit, expr string, setLater map[types.Object]bool, bound map[*ast.CompositeLit]types.Object, ui uiReporter) {
	named, ok := types.Unalias(pass.TypesInfo.TypeOf(lit)).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || !uiPackage(named.Obj().Pkg().Path()) {
		return
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return
	}
	keys := ctxKeys(st, 0)
	if len(keys) == 0 {
		return
	}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return
		}
		if id, ok := kv.Key.(*ast.Ident); ok && slices.Contains(keys, id.Name) {
			return
		}
	}
	if obj := bound[lit]; obj != nil && setLater[obj] {
		return
	}
	ui.reportf(lit, "%s.%s leaves Ctx unset while a request context is in scope: the component says its words through Ctx, so they render in English in every other locale; set Ctx: %s", named.Obj().Pkg().Name(), named.Obj().Name(), expr)
}

func reportSliceDefault(pass *analysis.Pass, call *ast.CallExpr, expr string, ui uiReporter) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Default" || len(call.Args) != 0 {
		return
	}
	s, ok := pass.TypesInfo.Selections[sel]
	if !ok || s.Kind() != types.MethodVal {
		return
	}
	recv := s.Recv()
	if p, ok := recv.(*types.Pointer); ok {
		recv = p.Elem()
	}
	named, ok := types.Unalias(recv).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Name() != "Slice" || !strings.HasSuffix(named.Obj().Pkg().Path(), "core-ui/store") {
		return
	}
	ui.reportf(call, "store.Slice.Default() is the declaration, not this request's value: a producer's Seed on the request context is ignored, so the server paints the default while the page seed hands the client the seeded value; read %s.Value(%s)", types.ExprString(sel.X), expr)
}

func reportOrphan(pass *analysis.Pass, call *ast.CallExpr, ui uiReporter) {
	if len(call.Args) != 1 {
		return
	}
	lit, ok := ast.Unparen(call.Args[0]).(*ast.CompositeLit)
	if !ok {
		return
	}
	fn, ok := typeutilCallee(pass, call)
	if !ok || fn.Pkg() != pass.Pkg {
		return
	}
	decl := funcDecl(pass, fn)
	if decl == nil || decl.Type.Params == nil || len(decl.Type.Params.List) != 1 || len(decl.Type.Params.List[0].Names) != 1 {
		return
	}
	param := pass.TypesInfo.Defs[decl.Type.Params.List[0].Names[0]]
	if param == nil || !carriesCtx(param.Type()) || !readsCtxAlways(pass, decl.Body, param) {
		return
	}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Ctx" {
			return
		}
	}
	ui.reportf(lit, "%s gets no Ctx and no context reaches this function: its words render from context.Background, in English in every other locale; give the enclosing component's config a Ctx field and forward it", fn.Name())
}

func typeutilCallee(pass *analysis.Pass, call *ast.CallExpr) (*types.Func, bool) {
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return nil, false
	}
	fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
	return fn, ok
}

func funcDecl(pass *analysis.Pass, fn *types.Func) *ast.FuncDecl {
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil && pass.TypesInfo.Defs[fd.Name] == fn {
				return fd
			}
		}
	}
	return nil
}

func readsCtxAlways(pass *analysis.Pass, body *ast.BlockStmt, param types.Object) bool {
	found := false
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.IfStmt:
			if x.Init != nil {
				ast.Inspect(x.Init, visit)
			}
			ast.Inspect(x.Cond, visit)
			return false
		case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.FuncLit:
			return false
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && x.Sel.Name == "Ctx" && pass.TypesInfo.Uses[id] == param {
				found = true
				return false
			}
		}
		return true
	}
	ast.Inspect(body, visit)
	return found
}

func hasCtxField(st *types.Struct) bool {
	return len(ctxKeys(st, 0)) > 0
}

func ctxKeys(st *types.Struct, depth int) []string {
	if depth > 4 {
		return nil
	}
	var out []string
	for i := range st.NumFields() {
		f := st.Field(i)
		switch {
		case f.Name() == "Ctx" && isContext(f.Type()):
			out = append(out, "Ctx")
		case f.Embedded():
			t := f.Type()
			if p, ok := t.(*types.Pointer); ok {
				t = p.Elem()
			}
			if inner, ok := t.Underlying().(*types.Struct); ok && len(ctxKeys(inner, depth+1)) > 0 {
				out = append(out, f.Name())
			}
		}
	}
	return out
}

func isContext(t types.Type) bool {
	return astx.IsNamed(types.Unalias(t), "context", "Context")
}

func isRequest(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == "Request"
}

func carriesCtx(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	return ok && hasCtxField(st)
}

func ctxExpr(pass *analysis.Pass, ft *ast.FuncType, body *ast.BlockStmt, recv *ast.FieldList) string {
	params := func(pick func(types.Type) bool) string {
		if ft.Params == nil {
			return ""
		}
		for _, p := range ft.Params.List {
			if t := pass.TypesInfo.TypeOf(p.Type); t != nil && pick(t) {
				for _, n := range p.Names {
					if n.Name != "_" {
						return n.Name
					}
				}
			}
		}
		return ""
	}
	if name := params(isContext); name != "" {
		return name
	}
	local := ""
	ast.Inspect(body, func(n ast.Node) bool {
		if local != "" {
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if id, ok := n.(*ast.Ident); ok && id.Name != "_" {
			if v, ok := pass.TypesInfo.Defs[id].(*types.Var); ok && isContext(v.Type()) {
				local = id.Name
			}
		}
		return true
	})
	if local != "" {
		return local
	}
	if name := params(carriesCtx); name != "" {
		return name + ".Ctx"
	}
	if recv != nil && len(recv.List) > 0 && len(recv.List[0].Names) > 0 {
		if t := pass.TypesInfo.TypeOf(recv.List[0].Type); t != nil && carriesCtx(t) {
			return recv.List[0].Names[0].Name + ".Ctx"
		}
	}
	if name := params(isRequest); name != "" {
		return name + ".Context()"
	}
	return ""
}

func ctxAssigned(pass *analysis.Pass, body ast.Node) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, l := range as.Lhs {
			sel, ok := l.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Ctx" {
				continue
			}
			if id, ok := sel.X.(*ast.Ident); ok {
				if obj := pass.TypesInfo.Uses[id]; obj != nil {
					out[obj] = true
				}
			}
		}
		return true
	})
	return out
}

func boundLiterals(pass *analysis.Pass, body ast.Node) map[*ast.CompositeLit]types.Object {
	out := map[*ast.CompositeLit]types.Object{}
	lit := func(e ast.Expr) *ast.CompositeLit {
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			e = u.X
		}
		c, _ := e.(*ast.CompositeLit)
		return c
	}
	obj := func(id *ast.Ident) types.Object {
		if o := pass.TypesInfo.Defs[id]; o != nil {
			return o
		}
		return pass.TypesInfo.Uses[id]
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) != len(n.Rhs) {
				return true
			}
			for i, r := range n.Rhs {
				if c := lit(r); c != nil {
					if id, ok := n.Lhs[i].(*ast.Ident); ok {
						out[c] = obj(id)
					}
				}
			}
		case *ast.ValueSpec:
			if len(n.Names) != len(n.Values) {
				return true
			}
			for i, v := range n.Values {
				if c := lit(v); c != nil {
					out[c] = obj(n.Names[i])
				}
			}
		}
		return true
	})
	return out
}
