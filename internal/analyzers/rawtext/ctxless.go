package rawtext

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

func checkCtxless(pass *analysis.Pass, ft *ast.FuncType, body *ast.BlockStmt, recv *ast.FieldList, ui uiReporter) {
	if body == nil {
		return
	}
	walkCtxless(pass, body, ctxExpr(pass, ft, body, recv), ui)
}

func walkCtxless(pass *analysis.Pass, body ast.Node, expr string, ui uiReporter) {
	setLater := ctxAssigned(pass, body)
	bound := boundLiterals(pass, body)
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			if x != body {
				inner := ctxExpr(pass, x.Type, x.Body, nil)
				if inner == "" {
					inner = expr
				}
				walkCtxless(pass, x.Body, inner, ui)
				return false
			}
		case *ast.CallExpr:
			checkCtxlessCall(pass, x, expr, ui)
		case *ast.CompositeLit:
			if expr != "" {
				reportCtxless(pass, x, expr, setLater, bound, ui)
			}
		}
		return true
	})
}

func checkCtxlessCall(pass *analysis.Pass, call *ast.CallExpr, expr string, ui uiReporter) {
	if expr == "" && uiPackage(pass.Pkg.Path()) {
		reportOrphan(pass, call, ui)
	}
	if expr != "" {
		reportSliceDefault(pass, call, expr, ui)
	}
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
	if len(keys) == 0 || litSetsAnyKey(lit, keys) {
		return
	}
	if obj := bound[lit]; obj != nil && setLater[obj] {
		return
	}
	ui.reportf(lit, "%s.%s leaves Ctx unset while a request context is in scope: the component says its words through Ctx, so they render in English in every other locale; set Ctx: %s", named.Obj().Pkg().Name(), named.Obj().Name(), expr)
}

func litSetsAnyKey(lit *ast.CompositeLit, keys []string) bool {
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if id, ok := kv.Key.(*ast.Ident); ok && slices.Contains(keys, id.Name) {
			return true
		}
	}
	return false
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
	named, ok := types.Unalias(astx.Deref(s.Recv())).(*types.Named)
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
	fn := astx.Callee(pass, call.Fun)
	if fn == nil || fn.Pkg() != pass.Pkg {
		return
	}
	param := singleCtxConfigParam(pass, ui.ctx.decls[fn])
	if param == nil || litSetsAnyKey(lit, []string{"Ctx"}) {
		return
	}
	ui.reportf(lit, "%s gets no Ctx and no context reaches this function: its words render from context.Background, in English in every other locale; give the enclosing component's config a Ctx field and forward it", fn.Name())
}

func singleCtxConfigParam(pass *analysis.Pass, decl *ast.FuncDecl) types.Object {
	if decl == nil || decl.Type.Params == nil || len(decl.Type.Params.List) != 1 || len(decl.Type.Params.List[0].Names) != 1 {
		return nil
	}
	param := pass.TypesInfo.Defs[decl.Type.Params.List[0].Names[0]]
	if param == nil || !carriesCtx(param.Type()) || !readsCtxAlways(pass, decl.Body, param) {
		return nil
	}
	return param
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
			if inner, ok := astx.Deref(f.Type()).Underlying().(*types.Struct); ok && len(ctxKeys(inner, depth+1)) > 0 {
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
	return astx.IsNamedDeref(t, "net/http", "Request")
}

func carriesCtx(t types.Type) bool {
	st, ok := astx.Deref(t).Underlying().(*types.Struct)
	return ok && len(ctxKeys(st, 0)) > 0
}

func ctxExpr(pass *analysis.Pass, ft *ast.FuncType, body *ast.BlockStmt, recv *ast.FieldList) string {
	if name := firstTypedParam(pass, ft, isContext); name != "" {
		return name
	}
	if local := localCtxVar(pass, body); local != "" {
		return local
	}
	if name := firstTypedParam(pass, ft, carriesCtx); name != "" {
		return name + ".Ctx"
	}
	if name := recvCtxExpr(pass, recv); name != "" {
		return name
	}
	if name := firstTypedParam(pass, ft, isRequest); name != "" {
		return name + ".Context()"
	}
	return ""
}

func firstTypedParam(pass *analysis.Pass, ft *ast.FuncType, pick func(types.Type) bool) string {
	if ft.Params == nil {
		return ""
	}
	for _, p := range ft.Params.List {
		t := pass.TypesInfo.TypeOf(p.Type)
		if t == nil || !pick(t) {
			continue
		}
		for _, n := range p.Names {
			if n.Name != "_" {
				return n.Name
			}
		}
	}
	return ""
}

func localCtxVar(pass *analysis.Pass, body *ast.BlockStmt) string {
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
	return local
}

func recvCtxExpr(pass *analysis.Pass, recv *ast.FieldList) string {
	if recv == nil || len(recv.List) == 0 || len(recv.List[0].Names) == 0 {
		return ""
	}
	if t := pass.TypesInfo.TypeOf(recv.List[0].Type); t != nil && carriesCtx(t) {
		return recv.List[0].Names[0].Name + ".Ctx"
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
			if obj := ctxSelectorBase(pass, l); obj != nil {
				out[obj] = true
			}
		}
		return true
	})
	return out
}

func ctxSelectorBase(pass *analysis.Pass, e ast.Expr) types.Object {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Ctx" {
		return nil
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil
	}
	return pass.TypesInfo.Uses[id]
}

func boundLiterals(pass *analysis.Pass, body ast.Node) map[*ast.CompositeLit]types.Object {
	out := map[*ast.CompositeLit]types.Object{}
	record := func(lhs, rhs ast.Expr) {
		c := compositeLitOf(rhs)
		if c == nil {
			return
		}
		if id, ok := lhs.(*ast.Ident); ok {
			out[c] = pass.TypesInfo.ObjectOf(id)
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		visitSimpleBindings(n, record)
		return true
	})
	return out
}

func compositeLitOf(e ast.Expr) *ast.CompositeLit {
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = u.X
	}
	c, _ := e.(*ast.CompositeLit)
	return c
}
