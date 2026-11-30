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
	"go/constant"
	"go/token"
	"go/types"
	"iter"
	"reflect"
	"regexp"
	"strings"
	"sync"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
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

func run(pass *analysis.Pass) (any, error) {
	if !inScope(pass.Pkg.Path()) {
		return nil, nil
	}
	defer localProseCache.Delete(pass)
	defer localNumberCache.Delete(pass)
	defer localParamsCache.Delete(pass)
	defer packageProseCache.Delete(pass)
	forwarders := phraseForwarders(pass)
	texts := textParams(pass)
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		bodies := astx.AllBodies(f)
		ui := uiReporter{pass: pass, specs: specLiterals(pass, f), forwarders: forwarders, textParams: texts}
		ast.Inspect(f, func(n ast.Node) bool {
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
				ast.Inspect(n, func(m ast.Node) bool {
					if fl, ok := m.(*ast.FuncLit); ok {
						checkCtxless(pass, fl.Type, fl.Body, nil, ui)
						return false
					}
					return true
				})
			case *ast.FuncLit:
				checkParams(pass, n.Type, "func literal")
			case *ast.AssignStmt:
				checkLabelIndex(pass, n, ui)
				checkUIAssign(pass, n, ui)
			}
			return true
		})
	}
	return nil, nil
}

func inBody(bodies []*ast.BlockStmt, n ast.Node) bool {
	for _, b := range bodies {
		if b.Pos() <= n.Pos() && n.End() <= b.End() {
			return true
		}
	}
	return false
}

func callee(pass *analysis.Pass, call *ast.CallExpr) (pkg, name string) {
	var id *ast.Ident
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		id = fun.Sel
	case *ast.Ident:
		id = fun
	default:
		return "", ""
	}
	fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return "", ""
	}
	if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
		return "", ""
	}
	return fn.Pkg().Path(), fn.Name()
}

func checkCall(pass *analysis.Pass, call *ast.CallExpr, bodies []*ast.BlockStmt, ui uiReporter) {
	pkg, name := callee(pass, call)
	switch {
	case pkg == "net/http" && name == "Error":
		pass.Reportf(call.Pos(), "http.Error writes untranslated text with no code: answer through i18n.HTTPError with a Phrase, or i18n.HTTPErrorFor with an error")
	case pkg == module+"core/i18n" && name == "Define":
		if inBody(bodies, call) {
			pass.Reportf(call.Pos(), "i18n.Define inside a function, not a package-level var: the catalog is the set of package-level definitions, so a phrase minted here cannot be translated ahead of time")
			return
		}
		for _, arg := range call.Args {
			if tv, ok := pass.TypesInfo.Types[arg]; !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
				pass.Reportf(arg.Pos(), "i18n.Define takes a constant key and constant English: a computed one cannot be listed in the catalog")
			}
		}
	case pkg == module+"core/handler" && name == "Errorf":
		pass.Reportf(call.Pos(), "handler.Errorf sends text as written, with no code: framework code answers with handler.Fail and a Phrase")
	case pkg == "fmt" && (name == "Fprint" || name == "Fprintf" || name == "Fprintln"),
		pkg == "io" && name == "WriteString":
		if len(call.Args) > 1 && isResponseWriter(pass.TypesInfo.TypeOf(call.Args[0])) {
			checkBody(pass, call.Args[1:])
		}
	case pkg == "" && isWriterWrite(pass, call):
		checkBody(pass, call.Args)
	case pkg == module+"core/render" && name == "Text" && len(call.Args) == 1:
		if s, ok := uiProse(pass, call.Args[0]); ok {
			ui.reportf(call.Args[0], "render.Text(%q) writes English into the page: define it as an i18n.Phrase at package level and render phrase.Text(ctx), or take it from the component's Strings", s)
		}
		reportNumberText(pass, call.Args[0], ui, "a number into the page")
	}
	if args, ok := nativeSinks[pkg][name]; ok {
		for _, i := range args {
			if i < len(call.Args) {
				if s, ok := uiProse(pass, call.Args[i]); ok {
					ui.reportf(call.Args[i], "%s(%q) hands English to the OS: define it as an i18n.Phrase at package level and pass phrase.Text of the shell's context (desktop.ShellContext)", name, s)
				}
			}
		}
	}
	checkPhraseParams(pass, call, ui)
	checkTextArgs(pass, call, ui)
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
	pass       *analysis.Pass
	specs      []*ast.CompositeLit
	forwarders map[*types.Func]bool
	textParams map[*types.Func]map[int]bool
}

func (u uiReporter) reportf(n ast.Node, format string, args ...any) {
	if docPackages[strings.TrimPrefix(u.pass.Pkg.Path(), module)] {
		return
	}
	for _, s := range u.specs {
		if s.Pos() <= n.Pos() && n.End() <= s.End() {
			return
		}
	}
	u.pass.Reportf(n.Pos(), format, args...)
}

func specLiterals(pass *analysis.Pass, f *ast.File) []*ast.CompositeLit {
	var out []*ast.CompositeLit
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if named, ok := types.Unalias(pass.TypesInfo.TypeOf(lit)).(*types.Named); ok {
			obj := named.Obj()
			if obj.Pkg() != nil && obj.Pkg().Path() == module+"framework/headless" && (obj.Name() == "Spec" || obj.Name() == "Strings") {
				out = append(out, lit)
				return false
			}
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
)

func uiProse(pass *analysis.Pass, e ast.Expr) (string, bool) {
	if id, ok := ast.Unparen(e).(*ast.Ident); ok {
		if v, ok := pass.TypesInfo.Uses[id].(*types.Var); ok {
			if s, ok := localProse(pass)[v]; ok {
				return s, true
			}
			if s, ok := packageProse(pass)[v]; ok {
				return s, true
			}
		}
	}
	return constProse(pass, e)
}

var reVerb = regexp.MustCompile(`%[-+# 0-9.*\[\]]*[a-zA-Z%]`)

func constProse(pass *analysis.Pass, e ast.Expr) (string, bool) {
	if call, ok := ast.Unparen(e).(*ast.CallExpr); ok && len(call.Args) > 0 {
		if pkg, name := callee(pass, call); pkg == "fmt" && name == "Sprintf" {
			tv, ok := pass.TypesInfo.Types[call.Args[0]]
			if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
				return "", false
			}
			return proseText(reVerb.ReplaceAllString(constant.StringVal(tv.Value), ""))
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
	if tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return proseText(constant.StringVal(tv.Value))
}

func proseText(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, "<>{}=") {
		return "", false
	}
	if strings.ToUpper(s) == s {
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
				if s, ok := uiProse(pass, n.Results[0]); ok {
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
		if !labelIndex(pass, lhs) {
			continue
		}
		k := pass.TypesInfo.Types[lhs.(*ast.IndexExpr).Index]
		checkLabelValue(pass, constant.StringVal(k.Value), as.Rhs[i], ui)
	}
}

func checkLabelValue(pass *analysis.Pass, key string, value ast.Expr, ui uiReporter) {
	if s, ok := uiProse(pass, value); ok {
		ui.reportf(value, "%s %q is English written into the page: define it as an i18n.Phrase at package level and set phrase.Text(ctx), or take it from the component's Strings", key, s)
	}
	reportNumberText(pass, value, ui, "a number into "+key)
}

func checkUIAssign(pass *analysis.Pass, as *ast.AssignStmt, ui uiReporter) {
	if (as.Tok != token.ASSIGN && as.Tok != token.DEFINE) || len(as.Lhs) != len(as.Rhs) {
		return
	}
	for i, lhs := range as.Lhs {
		sel, ok := lhs.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		selInfo, ok := pass.TypesInfo.Selections[sel]
		if !ok || selInfo.Kind() != types.FieldVal {
			continue
		}
		field, ok := selInfo.Obj().(*types.Var)
		if !ok || !uiField(field.Name()) {
			continue
		}
		recv := selInfo.Recv()
		if p, ok := recv.(*types.Pointer); ok {
			recv = p.Elem()
		}
		named, ok := types.Unalias(recv).(*types.Named)
		if !ok || named.Obj() == nil || named.Obj().Pkg() == nil || !uiPackage(named.Obj().Pkg().Path()) {
			continue
		}
		reportUIFieldText(pass, as.Rhs[i], field, ui)
	}
}

func reportUIFieldText(pass *analysis.Pass, val ast.Expr, field *types.Var, ui uiReporter) {
	if !uiField(field.Name()) {
		return
	}
	if b, ok := field.Type().Underlying().(*types.Basic); !ok || b.Kind() != types.String {
		return
	}
	if s, ok := uiProse(pass, val); ok {
		ui.reportf(val, "%s: %q is English written into the page: define it as an i18n.Phrase at package level and set phrase.Text(ctx), or take it from the component's Strings", field.Name(), s)
	}
	reportNumberText(pass, val, ui, "a number into "+field.Name())
}

var localProseCache, localNumberCache sync.Map

func localProse(pass *analysis.Pass) map[*types.Var]string {
	return localVars(pass, &localProseCache, false, func(e ast.Expr) (string, bool) { return constProse(pass, e) })
}

var packageProseCache sync.Map

func packageProse(pass *analysis.Pass) map[*types.Var]string {
	if m, ok := packageProseCache.Load(pass); ok {
		return m.(map[*types.Var]string)
	}
	out := map[*types.Var]string{}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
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
	}
	packageProseCache.Store(pass, out)
	return out
}

func localNumber(pass *analysis.Pass) map[*types.Var]string {
	return localVars(pass, &localNumberCache, true, func(e ast.Expr) (string, bool) { return numberCall(pass, e) })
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

func localVars(pass *analysis.Pass, cache *sync.Map, every bool, classify func(ast.Expr) (string, bool)) map[*types.Var]string {
	if m, ok := cache.Load(pass); ok {
		return m.(map[*types.Var]string)
	}
	out := map[*types.Var]string{}
	declared := map[*types.Var]bool{}
	poisoned := map[*types.Var]bool{}
	local := func(e ast.Expr) *types.Var { return localVarOf(pass, e) }
	poison := func(e ast.Expr) {
		if v := local(e); v != nil {
			poisoned[v] = true
		}
	}
	record := func(lhs, rhs ast.Expr, declares bool) {
		v := local(lhs)
		if v == nil {
			return
		}
		s, ok := classify(rhs)
		switch {
		case !every:
			if _, seen := out[v]; !seen && ok {
				out[v] = s
			}
		case !ok:
			poisoned[v] = true
		case declares:
			declared[v] = true
			if _, seen := out[v]; !seen {
				out[v] = s
			}
		}
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				switch {
				case n.Tok != token.ASSIGN && n.Tok != token.DEFINE:
				case len(n.Lhs) == len(n.Rhs):
					for i := range n.Lhs {
						record(n.Lhs[i], n.Rhs[i], n.Tok == token.DEFINE)
					}
				default:
					for _, l := range n.Lhs {
						poison(l)
					}
				}
			case *ast.ValueSpec:
				if len(n.Names) == len(n.Values) {
					for i := range n.Names {
						record(n.Names[i], n.Values[i], true)
					}
				} else {
					for _, name := range n.Names {
						poison(name)
					}
				}
			case *ast.RangeStmt:
				if n.Key != nil {
					poison(n.Key)
				}
				if n.Value != nil {
					poison(n.Value)
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					poison(n.X)
				}
			}
			return true
		})
	}
	if every {
		for v := range out {
			if !declared[v] || poisoned[v] {
				delete(out, v)
			}
		}
	}
	cache.Store(pass, out)
	return out
}

var proseField = regexp.MustCompile(`"(error|message|title|detail)"\s*:\s*"[^"]*\s[^"]*"`)

func checkBody(pass *analysis.Pass, args []ast.Expr) {
	for _, arg := range args {
		if conv, ok := arg.(*ast.CallExpr); ok && len(conv.Args) == 1 {
			if tv, ok := pass.TypesInfo.Types[conv.Fun]; ok && tv.IsType() {
				arg = conv.Args[0]
			}
		}
		tv := pass.TypesInfo.Types[arg]
		if tv.Value == nil || tv.Value.Kind() != constant.String {
			continue
		}
		if m := proseField.FindStringSubmatch(constant.StringVal(tv.Value)); m != nil {
			pass.Reportf(arg.Pos(), "a raw JSON body's %s is English prose with no code: write the body from a Phrase (reason.Text(ctx) beside reason.Code())", m[1])
		}
	}
}

func isWriterWrite(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Write" || len(call.Args) != 1 {
		return false
	}
	return isResponseWriter(pass.TypesInfo.TypeOf(sel.X))
}

func checkLiteral(pass *analysis.Pass, lit *ast.CompositeLit, ui uiReporter) {
	t := pass.TypesInfo.TypeOf(lit)
	if t == nil {
		return
	}
	if named, ok := types.Unalias(t).(*types.Named); ok {
		obj := named.Obj()
		if st, ok := named.Underlying().(*types.Struct); ok && obj.Pkg() != nil && uiPackage(obj.Pkg().Path()) {
			checkUIFields(pass, lit, st, ui)
		}
		if obj.Pkg() != nil && obj.Pkg().Path() == module+"core/handler" && obj.Name() == "Error" {
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Message" {
						pass.Reportf(kv.Pos(), "handler.Error.Message sends text as written, with no code: framework code sets Reason to a Phrase")
					}
				}
			}
		}
	}
	if st, ok := t.Underlying().(*types.Struct); ok {
		checkEnvelopeFields(pass, lit, st)
	}
	m, ok := t.Underlying().(*types.Map)
	if !ok {
		return
	}
	if b, ok := m.Key().Underlying().(*types.Basic); !ok || b.Info()&types.IsString == 0 {
		return
	}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key := pass.TypesInfo.Types[kv.Key]
		if key.Value == nil || key.Value.Kind() != constant.String {
			continue
		}
		k := constant.StringVal(key.Value)
		if labelAttrs[k] {
			checkLabelValue(pass, k, kv.Value, ui)
			continue
		}
		if k != "error" && k != "message" {
			continue
		}
		if v := pass.TypesInfo.Types[kv.Value]; v.Value != nil && v.Value.Kind() == constant.String {
			if strings.Contains(constant.StringVal(v.Value), " ") {
				pass.Reportf(kv.Value.Pos(), "an envelope's %s is English prose with no code: write it from a Phrase (reason.Text(ctx) beside reason.Code())", constant.StringVal(key.Value))
			}
			continue
		}
		if isErrorText(pass, kv.Value) {
			pass.Reportf(kv.Value.Pos(), "an envelope's %s is an error's raw text: answer with the error's Phrase (i18n.ErrorText), never err.Error()", constant.StringVal(key.Value))
		}
	}
}

func checkEnvelopeFields(pass *analysis.Pass, lit *ast.CompositeLit, st *types.Struct) {
	if !hasJSONField(st, "status") {
		return
	}
	for i, val := range litFields(lit, st) {
		name, _, _ := strings.Cut(reflect.StructTag(st.Tag(i)).Get("json"), ",")
		if name != "error" && name != "message" && name != "title" && name != "detail" {
			continue
		}
		if v := pass.TypesInfo.Types[val]; v.Value != nil && v.Value.Kind() == constant.String &&
			strings.Contains(constant.StringVal(v.Value), " ") {
			pass.Reportf(val.Pos(), "a body's %s is English prose with no code: write it from a Phrase (reason.Text(ctx) beside reason.Code())", name)
		}
	}
}

func litFields(lit *ast.CompositeLit, st *types.Struct) iter.Seq2[int, ast.Expr] {
	return func(yield func(int, ast.Expr) bool) {
		for pos, e := range lit.Elts {
			kv, ok := e.(*ast.KeyValueExpr)
			if !ok {
				if pos < st.NumFields() && !yield(pos, e) {
					return
				}
				continue
			}
			id, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			for i := range st.NumFields() {
				if st.Field(i).Name() == id.Name {
					if !yield(i, kv.Value) {
						return
					}
					break
				}
			}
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

func checkUIFields(pass *analysis.Pass, lit *ast.CompositeLit, st *types.Struct, ui uiReporter) {
	for i, val := range litFields(lit, st) {
		reportUIFieldText(pass, val, st.Field(i), ui)
	}
}

func isErrorText(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Error" {
		return false
	}
	t := pass.TypesInfo.TypeOf(sel.X)
	return t != nil && types.Implements(t, errorType)
}

var errorType = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

func checkParams(pass *analysis.Pass, ft *ast.FuncType, name string) {
	writer := false
	var msg *ast.Ident
	for _, field := range ft.Params.List {
		t := pass.TypesInfo.TypeOf(field.Type)
		if t == nil {
			continue
		}
		if isResponseWriter(t) {
			writer = true
		}
		if b, ok := t.Underlying().(*types.Basic); ok && b.Kind() == types.String {
			for _, n := range field.Names {
				if msgParams[n.Name] && msg == nil {
					msg = n
				}
			}
		}
	}
	if writer && msg != nil {
		pass.Reportf(msg.Pos(), "%s writes a response from a %s string: take an i18n.Phrase (plus params) so every caller answers from the catalog", name, msg.Name)
	}
}

func isResponseWriter(t types.Type) bool {
	if t == nil {
		return false
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj.Pkg() != nil && obj.Pkg().Path() == "net/http" && obj.Name() == "ResponseWriter"
}
