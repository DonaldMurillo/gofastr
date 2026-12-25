package rawtext

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
)

type textParamDecl struct {
	fn     *types.Func
	body   *ast.BlockStmt
	params map[*types.Var]int
}

func textParams(pass *analysis.Pass) map[*types.Func]map[int]bool {
	decls := collectTextParamDecls(pass)
	out := map[*types.Func]map[int]bool{}
	facts.Fixpoint(64, func() bool {
		changed := false
		for _, d := range decls {
			if scanTextParamDecl(pass, d, out) {
				changed = true
			}
		}
		return changed
	})
	return out
}

func collectTextParamDecls(pass *analysis.Pass) []textParamDecl {
	var decls []textParamDecl
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			if params := stringParamIndexes(fn.Type().(*types.Signature)); len(params) > 0 {
				decls = append(decls, textParamDecl{fn, fd.Body, params})
			}
		}
	}
	return decls
}

func stringParamIndexes(sig *types.Signature) map[*types.Var]int {
	params := map[*types.Var]int{}
	for i := range sig.Params().Len() {
		p := sig.Params().At(i)
		if astx.IsString(p.Type()) && !(sig.Variadic() && i == sig.Params().Len()-1) {
			params[p] = i
		}
	}
	return params
}

func scanTextParamDecl(pass *analysis.Pass, d textParamDecl, out map[*types.Func]map[int]bool) bool {
	changed := false
	mark := func(e ast.Expr) {
		if markTextParam(pass, d, e, out) {
			changed = true
		}
	}
	ast.Inspect(d.body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			markCallTextArgs(pass, x, out, mark)
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				if i < len(x.Rhs) && labelIndex(pass, lhs) {
					mark(x.Rhs[i])
				}
			}
		case *ast.CompositeLit:
			for _, val := range textValues(pass, x) {
				mark(val)
			}
		}
		return true
	})
	return changed
}

func markCallTextArgs(pass *analysis.Pass, call *ast.CallExpr, out map[*types.Func]map[int]bool, mark func(ast.Expr)) {
	if pkg, name := pkgFunc(pass, call); pkg == module+"core/render" && name == "Text" && len(call.Args) == 1 {
		mark(call.Args[0])
	}
	fn := astx.Callee(pass, call.Fun)
	for i, arg := range call.Args {
		if out[fn][i] {
			mark(arg)
		}
	}
}

func markTextParam(pass *analysis.Pass, d textParamDecl, e ast.Expr, out map[*types.Func]map[int]bool) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return false
	}
	v, _ := pass.TypesInfo.Uses[id].(*types.Var)
	i, ok := d.params[v]
	if !ok || out[d.fn][i] {
		return false
	}
	if out[d.fn] == nil {
		out[d.fn] = map[int]bool{}
	}
	out[d.fn][i] = true
	return true
}

func labelIndex(pass *analysis.Pass, e ast.Expr) bool {
	_, ok := labelIndexKey(pass, e)
	return ok
}

func labelIndexKey(pass *analysis.Pass, e ast.Expr) (string, bool) {
	ix, ok := e.(*ast.IndexExpr)
	if !ok {
		return "", false
	}
	if _, ok := pass.TypesInfo.TypeOf(ix.X).Underlying().(*types.Map); !ok {
		return "", false
	}
	k, ok := astx.StringConstant(pass, ix.Index)
	return k, ok && labelAttrs[k]
}

func textValues(pass *analysis.Pass, lit *ast.CompositeLit) []ast.Expr {
	t := pass.TypesInfo.TypeOf(lit)
	if t == nil {
		return nil
	}
	var out []ast.Expr
	if named, ok := types.Unalias(t).(*types.Named); ok && named.Obj().Pkg() != nil && uiPackage(named.Obj().Pkg().Path()) {
		for fv, val := range astx.StructLitFields(pass, lit) {
			if uiField(fv.Name()) {
				out = append(out, val)
			}
		}
	}
	if _, ok := t.Underlying().(*types.Map); ok {
		out = append(out, mapLabelValues(pass, lit)...)
	}
	return out
}

func mapLabelValues(pass *analysis.Pass, lit *ast.CompositeLit) []ast.Expr {
	var out []ast.Expr
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if k, ok := astx.StringConstant(pass, kv.Key); ok && labelAttrs[k] {
				out = append(out, kv.Value)
			}
		}
	}
	return out
}

func checkTextArgs(pass *analysis.Pass, call *ast.CallExpr, ui uiReporter) {
	fn := astx.Callee(pass, call.Fun)
	sinks := ui.ctx.textParams[fn]
	for i, arg := range call.Args {
		if !sinks[i] {
			continue
		}
		if s, ok := ui.prose(arg); ok {
			ui.reportf(arg, "%s's %s parameter writes %q into the page in English: define it as an i18n.Phrase at package level and pass phrase.Text(ctx)", fn.Name(), fn.Type().(*types.Signature).Params().At(i).Name(), s)
		}
		reportNumberText(pass, arg, ui, "a number into "+fn.Name())
	}
}
