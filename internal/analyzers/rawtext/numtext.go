package rawtext

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

func (u uiReporter) numberText(e ast.Expr) (string, bool) {
	e = ast.Unparen(e)
	if bin, ok := e.(*ast.BinaryExpr); ok && bin.Op == token.ADD {
		if s, ok := u.numberText(bin.X); ok {
			return s, true
		}
		return u.numberText(bin.Y)
	}
	if id, ok := e.(*ast.Ident); ok {
		if v, ok := u.ctx.pass.TypesInfo.Uses[id].(*types.Var); ok {
			if s, ok := u.ctx.localNumber[v]; ok {
				return s, true
			}
		}
	}
	return numberCall(u.ctx.pass, e)
}

func numberCall(pass *analysis.Pass, e ast.Expr) (string, bool) {
	e = ast.Unparen(e)
	if bin, ok := e.(*ast.BinaryExpr); ok && bin.Op == token.ADD {
		if s, ok := numberCall(pass, bin.X); ok {
			return s, true
		}
		return numberCall(pass, bin.Y)
	}
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return "", false
	}
	pkg, name := pkgFunc(pass, call)
	switch {
	case pkg == "strconv" && (name == "Itoa" || name == "FormatInt" || name == "FormatUint" || name == "FormatFloat"):
		return "strconv." + name, true
	case pkg == "fmt" && (name == "Sprint" || name == "Sprintf"):
		if fmtNumericArgs(pass, call.Args, name == "Sprintf") {
			return "fmt." + name, true
		}
	}
	return "", false
}

func fmtNumericArgs(pass *analysis.Pass, args []ast.Expr, hasFormat bool) bool {
	if hasFormat && len(args) > 0 {
		args = args[1:]
	}
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		if !plainNumber(pass, a) {
			return false
		}
	}
	return true
}

func plainNumber(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	if t == nil || astx.IsErrorType(t) {
		return false
	}
	if obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "String"); obj != nil {
		if _, isFunc := obj.(*types.Func); isFunc {
			return false
		}
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&(types.IsInteger|types.IsFloat) != 0
}

func phraseSink(pass *analysis.Pass, call *ast.CallExpr) bool {
	if pkg, name := pkgFunc(pass, call); pkg == module+"core/i18n" {
		switch name {
		case "T", "Fill", "FillContext", "NewError", "Wrap":
			return true
		}
		return false
	}
	fn := astx.Callee(pass, call.Fun)
	if fn == nil {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return false
	}
	named, ok := types.Unalias(astx.Deref(sig.Recv().Type())).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != module+"core/i18n" {
		return false
	}
	key := named.Obj().Name() + "." + fn.Name()
	return key == "Phrase.Text" || key == "Translator.T"
}

func phraseForwarders(pass *analysis.Pass) map[*types.Func]bool {
	out := map[*types.Func]bool{}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok || !takesParams(fn.Type().(*types.Signature)) {
				continue
			}
			if bodyCallsPhraseSink(pass, fd.Body) {
				out[fn] = true
			}
		}
	}
	return out
}

func bodyCallsPhraseSink(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && phraseSink(pass, call) {
			found = true
		}
		return !found
	})
	return found
}

func takesParams(sig *types.Signature) bool {
	if sig.Variadic() {
		return true
	}
	ps := sig.Params()
	for i := range ps.Len() {
		if _, ok := ps.At(i).Type().Underlying().(*types.Map); ok {
			return true
		}
	}
	return false
}

const phraseNumMsg = "%s turns a number into Go's digits before the phrase sees it: pass the number itself, which phrase params write in the reader's locale and read to pick the plural form"

func checkPhraseParams(pass *analysis.Pass, call *ast.CallExpr, ui uiReporter) {
	forwarded := false
	if !phraseSink(pass, call) {
		fn := astx.Callee(pass, call.Fun)
		if forwarded = ui.ctx.forwarders[fn]; !forwarded {
			return
		}
	}
	for _, arg := range call.Args {
		if forwarded {
			if fn, ok := ui.numberText(arg); ok {
				ui.reportf(arg, phraseNumMsg, fn)
				continue
			}
		}
		checkParamsMapArg(arg, ui)
	}
}

func checkParamsMapArg(arg ast.Expr, ui uiReporter) {
	lit, hoisted, ok := ui.paramsMapArg(arg)
	if !ok {
		return
	}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if fn, ok := ui.numberText(kv.Value); ok {
			at := kv.Value
			if hoisted {
				at = arg
			}
			ui.reportf(at, phraseNumMsg, fn)
		}
	}
}

func (u uiReporter) paramsMapArg(arg ast.Expr) (lit *ast.CompositeLit, hoisted, ok bool) {
	e := ast.Unparen(arg)
	if l, isLit := e.(*ast.CompositeLit); isLit {
		_, isMap := u.ctx.pass.TypesInfo.TypeOf(l).Underlying().(*types.Map)
		return l, false, isMap
	}
	id, isIdent := e.(*ast.Ident)
	if !isIdent {
		return nil, false, false
	}
	v, isVar := u.ctx.pass.TypesInfo.Uses[id].(*types.Var)
	if !isVar {
		return nil, false, false
	}
	if l := u.ctx.localParams[v]; l != nil {
		return l, true, true
	}
	return nil, false, false
}

func collectLocalParams(pass *analysis.Pass) map[*types.Var]*ast.CompositeLit {
	out := map[*types.Var]*ast.CompositeLit{}
	poisoned := map[*types.Var]bool{}
	for _, f := range astx.ProdFiles(pass) {
		ast.Inspect(f, func(n ast.Node) bool {
			scanParamBinding(pass, n, out, poisoned)
			return true
		})
	}
	for v := range poisoned {
		delete(out, v)
	}
	return out
}

func scanParamBinding(pass *analysis.Pass, n ast.Node, out map[*types.Var]*ast.CompositeLit, poisoned map[*types.Var]bool) {
	switch st := n.(type) {
	case *ast.AssignStmt:
		scanParamAssign(pass, st, out, poisoned)
	case *ast.ValueSpec:
		for i, name := range st.Names {
			if i < len(st.Values) {
				recordMapParam(pass, name, st.Values[i], out, poisoned)
			}
		}
	}
}

func scanParamAssign(pass *analysis.Pass, st *ast.AssignStmt, out map[*types.Var]*ast.CompositeLit, poisoned map[*types.Var]bool) {
	for _, l := range st.Lhs {
		if idx, ok := l.(*ast.IndexExpr); ok {
			poisonLocal(pass, idx.X, poisoned)
		}
	}
	if (st.Tok == token.ASSIGN || st.Tok == token.DEFINE) && len(st.Lhs) == len(st.Rhs) {
		for i, l := range st.Lhs {
			recordMapParam(pass, l, st.Rhs[i], out, poisoned)
		}
	}
}

func recordMapParam(pass *analysis.Pass, lhs, rhs ast.Expr, out map[*types.Var]*ast.CompositeLit, poisoned map[*types.Var]bool) {
	v := localVarOf(pass, lhs)
	if v == nil {
		return
	}
	lit, isMap := ast.Unparen(rhs).(*ast.CompositeLit)
	if isMap {
		_, isMap = pass.TypesInfo.TypeOf(lit).Underlying().(*types.Map)
	}
	if !isMap || out[v] != nil || poisoned[v] {
		poisoned[v] = true
		return
	}
	out[v] = lit
}

func reportNumberText(pass *analysis.Pass, e ast.Expr, ui uiReporter, where string) {
	if fn, ok := ui.numberText(e); ok {
		ui.reportf(e, "%s writes %s in Go's digits: write the number with i18n.Number(ctx, n) (or i18n.Percent, i18n.Currency), which follows the reader's locale", fn, where)
	}
}
