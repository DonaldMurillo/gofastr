// Package rawtext keeps every message the framework answers a request
// with, and every word it writes into a page, inside the i18n catalog, in
// core, framework, battery, core-ui and examples/meridian. It reports
// http.Error, i18n.Define off package level or with computed text,
// handler.Errorf and handler.Error.Message, response helpers taking a msg
// string, prose or err.Error() in error envelopes and raw JSON bodies,
// English written into markup or handed to the OS, numbers stringified
// into phrase params or markup, and UI components left without Ctx while a
// request context is in scope. Answer with an i18n.Phrase, render
// phrase.Text(ctx), pass numbers as phrase params, and set Ctx.
package rawtext

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
)

var Analyzer = &analysis.Analyzer{
	Name: "rawtext",
	Doc:  "forbids framework responses written outside the i18n catalog: http.Error, i18n.Define off package level or with non-constant text, handler.Errorf/Message, response helpers taking a msg string, prose or err.Error() in error envelopes and raw JSON bodies, English written into markup (render.Text, label attributes, reader-facing component fields), numbers stringified into phrase params or markup, and UI components left without Ctx while a request context is in scope",
	Run:  run,
}

const module = "github.com/DonaldMurillo/gofastr/"

func inScope(path string) bool {
	rest, ok := strings.CutPrefix(path, module)
	if !ok {
		return false
	}
	root, _, _ := strings.Cut(rest, "/")
	switch root {
	case "core", "framework", "battery", "core-ui":
		return true
	}
	return rest == "examples/meridian" || strings.HasPrefix(rest, "examples/meridian/")
}

var msgParams = map[string]bool{
	"msg": true, "message": true, "errMsg": true, "errMessage": true, "errorMessage": true,
}

type passCtx struct {
	pass         *analysis.Pass
	decls        map[*types.Func]*ast.FuncDecl
	localProse   map[*types.Var]string
	packageProse map[*types.Var]string
	localNumber  map[*types.Var]string
	localParams  map[*types.Var]*ast.CompositeLit
	forwarders   map[*types.Func]bool
	textParams   map[*types.Func]map[int]bool
}

func newPassCtx(pass *analysis.Pass) *passCtx {
	decls := map[*types.Func]*ast.FuncDecl{}
	astx.EachTopFunc(pass, func(fd *ast.FuncDecl, fn *types.Func) {
		decls[fn] = fd
	})
	return &passCtx{
		pass:         pass,
		decls:        decls,
		localProse:   collectLocalProse(pass),
		packageProse: collectPackageProse(pass),
		localNumber:  collectLocalNumber(pass),
		localParams:  collectLocalParams(pass),
		forwarders:   phraseForwarders(pass),
		textParams:   textParams(pass),
	}
}

func run(pass *analysis.Pass) (any, error) {
	if !inScope(pass.Pkg.Path()) {
		return nil, nil
	}
	ctx := newPassCtx(pass)
	for _, f := range astx.ProdFiles(pass) {
		inspectFile(ctx, f)
	}
	return nil, nil
}

func inspectFile(ctx *passCtx, f *ast.File) {
	pass := ctx.pass
	bodies := astx.AllBodies(f)
	ui := uiReporter{ctx: ctx, specs: specLiterals(pass, f)}
	ast.Inspect(f, func(n ast.Node) bool {
		inspectNode(pass, n, bodies, ui)
		return true
	})
}

func inspectNode(pass *analysis.Pass, n ast.Node, bodies []*ast.BlockStmt, ui uiReporter) {
	switch n := n.(type) {
	case *ast.CallExpr:
		checkCall(pass, n, bodies, ui)
	case *ast.CompositeLit:
		checkLiteral(pass, n, ui)
	case *ast.FuncDecl:
		checkParams(pass, n.Type, n.Name.Name)
		checkScreenText(pass, n, ui)
		checkCtxless(pass, n.Type, n.Body, n.Recv, ui)
	case *ast.GenDecl:
		inspectGenDeclLits(pass, n, ui)
	case *ast.FuncLit:
		checkParams(pass, n.Type, "func literal")
	case *ast.AssignStmt:
		checkLabelIndex(pass, n, ui)
		checkUIAssign(pass, n, ui)
	}
}

func inspectGenDeclLits(pass *analysis.Pass, gd *ast.GenDecl, ui uiReporter) {
	ast.Inspect(gd, func(m ast.Node) bool {
		if fl, ok := m.(*ast.FuncLit); ok {
			checkCtxless(pass, fl.Type, fl.Body, nil, ui)
			return false
		}
		return true
	})
}

func inBody(bodies []*ast.BlockStmt, n ast.Node) bool {
	for _, b := range bodies {
		if b.Pos() <= n.Pos() && n.End() <= b.End() {
			return true
		}
	}
	return false
}

func pkgFunc(pass *analysis.Pass, call *ast.CallExpr) (pkg, name string) {
	fn := astx.Callee(pass, call.Fun)
	if fn == nil || fn.Pkg() == nil {
		return "", ""
	}
	if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
		return "", ""
	}
	return fn.Pkg().Path(), fn.Name()
}

func checkCall(pass *analysis.Pass, call *ast.CallExpr, bodies []*ast.BlockStmt, ui uiReporter) {
	pkg, name := pkgFunc(pass, call)
	checkKnownCall(pass, call, pkg, name, bodies, ui)
	checkNativeSink(pass, call, pkg, name, ui)
	checkPhraseParams(pass, call, ui)
	checkTextArgs(pass, call, ui)
}

func checkKnownCall(pass *analysis.Pass, call *ast.CallExpr, pkg, name string, bodies []*ast.BlockStmt, ui uiReporter) {
	switch {
	case pkg == "net/http" && name == "Error":
		pass.Reportf(call.Pos(), "http.Error writes untranslated text with no code: answer through i18n.HTTPError with a Phrase, or i18n.HTTPErrorFor with an error")
	case pkg == module+"core/i18n" && name == "Define":
		checkI18nDefine(pass, call, bodies)
	case pkg == module+"core/handler" && name == "Errorf":
		pass.Reportf(call.Pos(), "handler.Errorf sends text as written, with no code: framework code answers with handler.Fail and a Phrase")
	case (pkg == "fmt" && (name == "Fprint" || name == "Fprintf" || name == "Fprintln")) || (pkg == "io" && name == "WriteString"):
		if len(call.Args) > 1 && httpshape.IsResponseWriter(pass.TypesInfo.TypeOf(call.Args[0])) {
			checkBody(pass, call.Args[1:])
		}
	case pkg == "" && isWriterWrite(pass, call):
		checkBody(pass, call.Args)
	case pkg == module+"core/render" && name == "Text" && len(call.Args) == 1:
		if s, ok := ui.prose(call.Args[0]); ok {
			ui.reportf(call.Args[0], "render.Text(%q) writes English into the page: define it as an i18n.Phrase at package level and render phrase.Text(ctx), or take it from the component's Strings", s)
		}
		reportNumberText(pass, call.Args[0], ui, "a number into the page")
	}
}

func checkI18nDefine(pass *analysis.Pass, call *ast.CallExpr, bodies []*ast.BlockStmt) {
	if inBody(bodies, call) {
		pass.Reportf(call.Pos(), "i18n.Define inside a function, not a package-level var: the catalog is the set of package-level definitions, so a phrase minted here cannot be translated ahead of time")
		return
	}
	for _, arg := range call.Args {
		if _, ok := astx.StringConstant(pass, arg); !ok {
			pass.Reportf(arg.Pos(), "i18n.Define takes a constant key and constant English: a computed one cannot be listed in the catalog")
		}
	}
}

func checkNativeSink(pass *analysis.Pass, call *ast.CallExpr, pkg, name string, ui uiReporter) {
	for _, i := range nativeSinks[pkg][name] {
		if arg := astx.ArgAt(call, i); arg != nil {
			if s, ok := ui.prose(arg); ok {
				ui.reportf(arg, "%s(%q) hands English to the OS: define it as an i18n.Phrase at package level and pass phrase.Text of the shell's context (desktop.ShellContext)", name, s)
			}
		}
	}
}

var nativeSinks = map[string]map[string][]int{
	module + "battery/desktop/internal/objc": {
		"NSString": {0}, "NSStringErr": {0},
	},
	module + "battery/desktop/internal/win32": {
		"SetWindowText": {1}, "AppendMenu": {3}, "MessageBox": {1, 2},
		"CreateWindow": {1}, "CreateWindowEx": {2},
	},
	module + "battery/desktop/linux": {
		"withString": {0}, "capsSetString": {2},
	},
}

func uiPackage(path string) bool {
	rest, ok := strings.CutPrefix(path, module)
	if !ok {
		return false
	}
	return rest == "framework/ui" || strings.HasPrefix(rest, "framework/ui/") ||
		rest == "framework/headless" || rest == "framework/entityui" ||
		strings.HasPrefix(rest, "core-ui/")
}

var docPackages = map[string]bool{
	"framework/gallery": true,
	"framework/sdkdocs": true,
}

type uiReporter struct {
	ctx   *passCtx
	specs []*ast.CompositeLit
}

func (u uiReporter) reportf(n ast.Node, format string, args ...any) {
	if docPackages[strings.TrimPrefix(u.ctx.pass.Pkg.Path(), module)] {
		return
	}
	for _, s := range u.specs {
		if s.Pos() <= n.Pos() && n.End() <= s.End() {
			return
		}
	}
	u.ctx.pass.Reportf(n.Pos(), format, args...)
}

func (u uiReporter) prose(e ast.Expr) (string, bool) {
	if id, ok := ast.Unparen(e).(*ast.Ident); ok {
		if v, ok := u.ctx.pass.TypesInfo.Uses[id].(*types.Var); ok {
			if s, ok := u.ctx.localProse[v]; ok {
				return s, true
			}
			if s, ok := u.ctx.packageProse[v]; ok {
				return s, true
			}
		}
	}
	return constProse(u.ctx.pass, e)
}

func specLiterals(pass *analysis.Pass, f *ast.File) []*ast.CompositeLit {
	var out []*ast.CompositeLit
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		t := types.Unalias(pass.TypesInfo.TypeOf(lit))
		if astx.IsNamed(t, module+"framework/headless", "Spec") || astx.IsNamed(t, module+"framework/headless", "Strings") {
			out = append(out, lit)
			return false
		}
		return true
	})
	return out
}

var labelAttrs = map[string]bool{
	"aria-label": true, "aria-description": true, "aria-roledescription": true,
	"title": true, "placeholder": true, "alt": true,
}

var uiFields = map[string]bool{
	"Label": true, "Title": true, "Placeholder": true, "AriaLabel": true, "Alt": true,
	"Heading": true, "Description": true, "Text": true, "Hint": true, "Caption": true,
	"Subtitle": true, "Empty": true, "EmptyText": true, "EmptyTitle": true,
	"Help": true,
}

func uiField(name string) bool {
	if uiFields[name] {
		return true
	}
	for _, suffix := range []string{"Label", "Title", "Text", "Placeholder"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

var (
	reWords   = regexp.MustCompile(`\pL{2,}[,.:;!?)]*(?:\s+\S+)*?\s+\S*\pL{2,}`)
	reCapWord = regexp.MustCompile(`^\p{Lu}\p{Ll}{2,}[.!?…]?$`)
	reVerb    = regexp.MustCompile(`%[-+# 0-9.*\[\]]*[a-zA-Z%]`)
)

func constProse(pass *analysis.Pass, e ast.Expr) (string, bool) {
	if call, ok := ast.Unparen(e).(*ast.CallExpr); ok && len(call.Args) > 0 {
		if pkg, name := pkgFunc(pass, call); pkg == "fmt" && name == "Sprintf" {
			s, ok := astx.StringConstant(pass, call.Args[0])
			if !ok {
				return "", false
			}
			return proseText(reVerb.ReplaceAllString(s, ""))
		}
	}
	tv, ok := pass.TypesInfo.Types[e]
	if !ok {
		return "", false
	}
	if bin, isBin := ast.Unparen(e).(*ast.BinaryExpr); isBin && tv.Value == nil && bin.Op == token.ADD {
		if s, ok := constProse(pass, bin.X); ok {
			return s, true
		}
		return constProse(pass, bin.Y)
	}
	s, ok := astx.StringConstant(pass, e)
	if !ok {
		return "", false
	}
	return proseText(s)
}

func proseText(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, "<>{}=") || strings.ToUpper(s) == s {
		return "", false
	}
	return s, reWords.MatchString(s) || reCapWord.MatchString(s)
}

var screenTextMethods = map[string]bool{"ScreenTitle": true, "ScreenDescription": true}

func checkScreenText(pass *analysis.Pass, fn *ast.FuncDecl, ui uiReporter) {
	if fn.Recv == nil || fn.Body == nil || !screenTextMethods[fn.Name.Name] {
		return
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(n.Results) == 1 {
				if s, ok := ui.prose(n.Results[0]); ok {
					ui.reportf(n.Results[0], "%s returns %q, English on every locale: define it as an i18n.Phrase at package level and return phrase.Text(ctx)", fn.Name.Name, s)
				}
			}
		}
		return true
	})
}

func checkLabelIndex(pass *analysis.Pass, as *ast.AssignStmt, ui uiReporter) {
	if as.Tok != token.ASSIGN || len(as.Lhs) != len(as.Rhs) {
		return
	}
	for i, lhs := range as.Lhs {
		if key, ok := labelIndexKey(pass, lhs); ok {
			checkLabelValue(pass, key, as.Rhs[i], ui)
		}
	}
}

func checkLabelValue(pass *analysis.Pass, key string, value ast.Expr, ui uiReporter) {
	if s, ok := ui.prose(value); ok {
		ui.reportf(value, "%s %q is English written into the page: define it as an i18n.Phrase at package level and set phrase.Text(ctx), or take it from the component's Strings", key, s)
	}
	reportNumberText(pass, value, ui, "a number into "+key)
}

func checkUIAssign(pass *analysis.Pass, as *ast.AssignStmt, ui uiReporter) {
	if (as.Tok != token.ASSIGN && as.Tok != token.DEFINE) || len(as.Lhs) != len(as.Rhs) {
		return
	}
	for i, lhs := range as.Lhs {
		if field := uiAssignedField(pass, lhs); field != nil {
			reportUIFieldText(pass, as.Rhs[i], field, ui)
		}
	}
}

func uiAssignedField(pass *analysis.Pass, lhs ast.Expr) *types.Var {
	sel, ok := lhs.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selInfo, ok := pass.TypesInfo.Selections[sel]
	if !ok || selInfo.Kind() != types.FieldVal {
		return nil
	}
	field, ok := selInfo.Obj().(*types.Var)
	if !ok || !uiField(field.Name()) {
		return nil
	}
	named, ok := types.Unalias(astx.Deref(selInfo.Recv())).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil || !uiPackage(named.Obj().Pkg().Path()) {
		return nil
	}
	return field
}

func reportUIFieldText(pass *analysis.Pass, val ast.Expr, field *types.Var, ui uiReporter) {
	if !uiField(field.Name()) || !astx.IsString(field.Type()) {
		return
	}
	if s, ok := ui.prose(val); ok {
		ui.reportf(val, "%s: %q is English written into the page: define it as an i18n.Phrase at package level and set phrase.Text(ctx), or take it from the component's Strings", field.Name(), s)
	}
	reportNumberText(pass, val, ui, "a number into "+field.Name())
}

func collectPackageProse(pass *analysis.Pass) map[*types.Var]string {
	out := map[*types.Var]string{}
	for _, f := range astx.ProdFiles(pass) {
		for _, d := range f.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.VAR {
				recordPackageProse(pass, gd, out)
			}
		}
	}
	return out
}

func recordPackageProse(pass *analysis.Pass, gd *ast.GenDecl, out map[*types.Var]string) {
	for _, spec := range gd.Specs {
		vs := spec.(*ast.ValueSpec)
		if len(vs.Names) != len(vs.Values) {
			continue
		}
		for i, name := range vs.Names {
			v, _ := pass.TypesInfo.Defs[name].(*types.Var)
			if v == nil {
				continue
			}
			if s, ok := constProse(pass, vs.Values[i]); ok {
				out[v] = s
			}
		}
	}
}

func localVarOf(pass *analysis.Pass, e ast.Expr) *types.Var {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	v, _ := pass.TypesInfo.ObjectOf(id).(*types.Var)
	if v == nil || v.IsField() || v.Parent() == nil || v.Parent() == pass.Pkg.Scope() {
		return nil
	}
	return v
}

func collectLocalProse(pass *analysis.Pass) map[*types.Var]string {
	out := map[*types.Var]string{}
	record := func(lhs, rhs ast.Expr) {
		v := localVarOf(pass, lhs)
		if v == nil {
			return
		}
		if _, seen := out[v]; !seen {
			if s, ok := constProse(pass, rhs); ok {
				out[v] = s
			}
		}
	}
	for _, f := range astx.ProdFiles(pass) {
		ast.Inspect(f, func(n ast.Node) bool {
			visitSimpleBindings(n, record)
			return true
		})
	}
	return out
}

func visitSimpleBindings(n ast.Node, fn func(lhs, rhs ast.Expr)) {
	switch x := n.(type) {
	case *ast.AssignStmt:
		if (x.Tok == token.ASSIGN || x.Tok == token.DEFINE) && len(x.Lhs) == len(x.Rhs) {
			for i := range x.Lhs {
				fn(x.Lhs[i], x.Rhs[i])
			}
		}
	case *ast.ValueSpec:
		if len(x.Names) == len(x.Values) {
			for i := range x.Names {
				fn(x.Names[i], x.Values[i])
			}
		}
	}
}

func collectLocalNumber(pass *analysis.Pass) map[*types.Var]string {
	out := map[*types.Var]string{}
	declared := map[*types.Var]bool{}
	poisoned := map[*types.Var]bool{}
	for _, f := range astx.ProdFiles(pass) {
		ast.Inspect(f, func(n ast.Node) bool {
			scanNumberBinding(pass, n, out, declared, poisoned)
			return true
		})
	}
	for v := range out {
		if !declared[v] || poisoned[v] {
			delete(out, v)
		}
	}
	return out
}

func scanNumberBinding(pass *analysis.Pass, n ast.Node, out map[*types.Var]string, declared, poisoned map[*types.Var]bool) {
	switch x := n.(type) {
	case *ast.AssignStmt:
		scanNumberAssign(pass, x, out, declared, poisoned)
	case *ast.ValueSpec:
		scanNumberSpec(pass, x, out, declared, poisoned)
	case *ast.RangeStmt:
		poisonLocal(pass, x.Key, poisoned)
		poisonLocal(pass, x.Value, poisoned)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			poisonLocal(pass, x.X, poisoned)
		}
	}
}

func scanNumberAssign(pass *analysis.Pass, x *ast.AssignStmt, out map[*types.Var]string, declared, poisoned map[*types.Var]bool) {
	if x.Tok != token.ASSIGN && x.Tok != token.DEFINE {
		return
	}
	if len(x.Lhs) != len(x.Rhs) {
		for _, l := range x.Lhs {
			poisonLocal(pass, l, poisoned)
		}
		return
	}
	for i := range x.Lhs {
		recordNumberBinding(pass, x.Lhs[i], x.Rhs[i], x.Tok == token.DEFINE, out, declared, poisoned)
	}
}

func scanNumberSpec(pass *analysis.Pass, x *ast.ValueSpec, out map[*types.Var]string, declared, poisoned map[*types.Var]bool) {
	if len(x.Names) != len(x.Values) {
		for _, name := range x.Names {
			poisonLocal(pass, name, poisoned)
		}
		return
	}
	for i := range x.Names {
		recordNumberBinding(pass, x.Names[i], x.Values[i], true, out, declared, poisoned)
	}
}

func recordNumberBinding(pass *analysis.Pass, lhs, rhs ast.Expr, declares bool, out map[*types.Var]string, declared, poisoned map[*types.Var]bool) {
	v := localVarOf(pass, lhs)
	if v == nil {
		return
	}
	s, ok := numberCall(pass, rhs)
	if !ok {
		poisoned[v] = true
		return
	}
	if declares {
		declared[v] = true
		if _, seen := out[v]; !seen {
			out[v] = s
		}
	}
}

func poisonLocal(pass *analysis.Pass, e ast.Expr, poisoned map[*types.Var]bool) {
	if e == nil {
		return
	}
	if v := localVarOf(pass, e); v != nil {
		poisoned[v] = true
	}
}

var proseField = regexp.MustCompile(`"(error|message|title|detail)"\s*:\s*"[^"]*\s[^"]*"`)

func checkBody(pass *analysis.Pass, args []ast.Expr) {
	for _, arg := range args {
		arg = astx.UnwrapConversion(pass, arg)
		s, ok := astx.StringConstant(pass, arg)
		if !ok {
			continue
		}
		if m := proseField.FindStringSubmatch(s); m != nil {
			pass.Reportf(arg.Pos(), "a raw JSON body's %s is English prose with no code: write the body from a Phrase (reason.Text(ctx) beside reason.Code())", m[1])
		}
	}
}

func isWriterWrite(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Write" && len(call.Args) == 1 && httpshape.IsResponseWriter(pass.TypesInfo.TypeOf(sel.X))
}

func checkLiteral(pass *analysis.Pass, lit *ast.CompositeLit, ui uiReporter) {
	t := pass.TypesInfo.TypeOf(lit)
	if t == nil {
		return
	}
	checkNamedLiteral(pass, lit, t, ui)
	if st, ok := t.Underlying().(*types.Struct); ok {
		checkEnvelopeFields(pass, lit, st)
	}
	if m, ok := t.Underlying().(*types.Map); ok && astx.IsString(m.Key()) {
		checkStringMapLiteral(pass, lit, ui)
	}
}

func checkNamedLiteral(pass *analysis.Pass, lit *ast.CompositeLit, t types.Type, ui uiReporter) {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return
	}
	pkgPath := named.Obj().Pkg().Path()
	if _, ok := named.Underlying().(*types.Struct); ok && uiPackage(pkgPath) {
		for fv, val := range astx.StructLitFields(pass, lit) {
			reportUIFieldText(pass, val, fv, ui)
		}
	}
	if pkgPath == module+"core/handler" && named.Obj().Name() == "Error" {
		checkHandlerErrorMessage(pass, lit)
	}
}

func checkHandlerErrorMessage(pass *analysis.Pass, lit *ast.CompositeLit) {
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Message" {
				pass.Reportf(kv.Pos(), "handler.Error.Message sends text as written, with no code: framework code sets Reason to a Phrase")
			}
		}
	}
}

func checkStringMapLiteral(pass *analysis.Pass, lit *ast.CompositeLit, ui uiReporter) {
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		k, ok := astx.StringConstant(pass, kv.Key)
		if !ok {
			continue
		}
		checkMapEntry(pass, k, kv.Value, ui)
	}
}

func checkMapEntry(pass *analysis.Pass, k string, val ast.Expr, ui uiReporter) {
	if labelAttrs[k] {
		checkLabelValue(pass, k, val, ui)
		return
	}
	if k != "error" && k != "message" {
		return
	}
	if s, ok := astx.StringConstant(pass, val); ok {
		if strings.Contains(s, " ") {
			pass.Reportf(val.Pos(), "an envelope's %s is English prose with no code: write it from a Phrase (reason.Text(ctx) beside reason.Code())", k)
		}
		return
	}
	if isErrorText(pass, val) {
		pass.Reportf(val.Pos(), "an envelope's %s is an error's raw text: answer with the error's Phrase (i18n.ErrorText), never err.Error()", k)
	}
}

func checkEnvelopeFields(pass *analysis.Pass, lit *ast.CompositeLit, st *types.Struct) {
	if !hasJSONField(st, "status") {
		return
	}
	fields := maps.Collect(astx.StructLitFields(pass, lit))
	for i := range st.NumFields() {
		val := fields[st.Field(i)]
		if val == nil {
			continue
		}
		name, _, _ := strings.Cut(reflect.StructTag(st.Tag(i)).Get("json"), ",")
		if name != "error" && name != "message" && name != "title" && name != "detail" {
			continue
		}
		if s, ok := astx.StringConstant(pass, val); ok && strings.Contains(s, " ") {
			pass.Reportf(val.Pos(), "a body's %s is English prose with no code: write it from a Phrase (reason.Text(ctx) beside reason.Code())", name)
		}
	}
}

func hasJSONField(st *types.Struct, name string) bool {
	for i := range st.NumFields() {
		if n, _, _ := strings.Cut(reflect.StructTag(st.Tag(i)).Get("json"), ","); n == name {
			return true
		}
	}
	return false
}

func isErrorText(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Error" && astx.IsErrorType(pass.TypesInfo.TypeOf(sel.X))
}

func checkParams(pass *analysis.Pass, ft *ast.FuncType, name string) {
	writer := false
	var msg *ast.Ident
	for _, field := range ft.Params.List {
		t := pass.TypesInfo.TypeOf(field.Type)
		if t == nil {
			continue
		}
		if httpshape.IsResponseWriter(t) {
			writer = true
		}
		if astx.IsString(t) && msg == nil {
			msg = firstMsgParam(field.Names)
		}
	}
	if writer && msg != nil {
		pass.Reportf(msg.Pos(), "%s writes a response from a %s string: take an i18n.Phrase (plus params) so every caller answers from the catalog", name, msg.Name)
	}
}

func firstMsgParam(names []*ast.Ident) *ast.Ident {
	for _, n := range names {
		if msgParams[n.Name] {
			return n
		}
	}
	return nil
}
