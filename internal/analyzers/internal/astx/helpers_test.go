package astx_test

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

func checkPkg(t *testing.T, pkgPath, filename, src string) (*analysis.Pass, *ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Uses:       map[*ast.Ident]types.Object{},
		Defs:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	pkg, err := conf.Check(pkgPath, fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	return &analysis.Pass{Fset: fset, Files: []*ast.File{f}, Pkg: pkg, TypesInfo: info}, f
}

func TestFilesAndStdlib(t *testing.T) {
	pass, f := checkPkg(t, "example.com/p", "p.go", "package p\nfunc Foo() {}\n")
	if astx.IsTestFile(pass, f) || astx.IsStdlib(pass) {
		t.Fatal("expected non-test non-stdlib")
	}
	if len(astx.ProdFiles(pass)) != 1 || len(astx.FuncsWithBodies(pass)) != 1 {
		t.Fatal("expected 1 prod file and 1 func")
	}
	seen := 0
	astx.EachTopFunc(pass, func(fd *ast.FuncDecl, fn *types.Func) {
		if fd.Name.Name == "Foo" && fn != nil {
			seen++
		}
	})
	if seen != 1 {
		t.Fatalf("EachTopFunc seen=%d want 1", seen)
	}
	testPass, tf := checkPkg(t, "example.com/p", "p_test.go", "package p\nfunc T() {}\n")
	if !astx.IsTestFile(testPass, tf) || len(astx.ProdFiles(testPass)) != 0 {
		t.Fatal("expected test file filtered out")
	}
}

func TestTypeHelpers(t *testing.T) {
	pass, f := checkPkg(t, "example.com/p", "p.go", `package p
import "errors"
type E struct{}
func (E) Error() string { return "" }
type Alias = E
func F(a int, b **Alias, c any, d error) { _ = errors.New("") }
`)
	fd := f.Decls[len(f.Decls)-1].(*ast.FuncDecl)
	objs := astx.ParamObjects(pass, fd.Type)
	idxs := astx.ParamIndexes(pass, fd.Type)
	if len(objs) != 4 || len(idxs) != 4 {
		t.Fatalf("params=%d/%d want 4", len(objs), len(idxs))
	}
	sig := pass.TypesInfo.Defs[fd.Name].(*types.Func).Signature()
	if !astx.IsIntType(sig.Params().At(0).Type()) {
		t.Error("param 0 should be int")
	}
	if !astx.IsNamedDeref(sig.Params().At(1).Type(), "example.com/p", "E") {
		t.Error("param 1 should deref alias to E")
	}
	if !astx.IsEmptyInterface(sig.Params().At(2).Type()) {
		t.Error("param 2 should be empty interface")
	}
	if !astx.IsErrorType(sig.Params().At(3).Type()) {
		t.Error("param 3 should be error")
	}
}

func TestExprAndLiteralHelpers(t *testing.T) {
	pass, f := checkPkg(t, "example.com/p", "p.go", `package p
import "strings"
type S struct { A int; B string }
func g[T any](x T) T { return x }
func f(x int) {
	_ = g[int](int(42))
	_ = len("hi")
	strings.HasPrefix("a"+"b"+"c", "a")
	_ = S{A: 1, B: "x"}
	_ = S{2, "y"}
}
`)
	fd := f.Decls[len(f.Decls)-1].(*ast.FuncDecl)
	var declared []string
	for fn := range astx.EachFuncDecl(pass) {
		declared = append(declared, fn.Name())
	}
	if want := []string{"g", "f"}; !slices.Equal(declared, want) {
		t.Errorf("functions=%q want file order %q", declared, want)
	}
	discarded := astx.DiscardedCalls(fd.Body)
	if len(discarded) != 3 {
		t.Fatalf("discarded=%d want 3", len(discarded))
	}
	var lits, builtins, callees int
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok && len(maps.Collect(astx.StructLitFields(pass, lit))) == 2 {
			lits++
		}
		if call, ok := n.(*ast.CallExpr); ok {
			checkTestCall(t, pass, call, &builtins, &callees)
		}
		return true
	})
	if lits != 2 || builtins != 1 || callees != 1 {
		t.Fatalf("lits=%d builtins=%d callees=%d", lits, builtins, callees)
	}
}

func checkTestCall(t *testing.T, pass *analysis.Pass, call *ast.CallExpr, builtins, callees *int) {
	t.Helper()
	if astx.IsBuiltin(pass, call, "len") {
		*builtins++
	}
	fn := astx.Callee(pass, call.Fun)
	if fn == nil || fn.Name() != "g" {
		return
	}
	*callees++
	inner := astx.UnwrapConversion(pass, astx.ArgAt(call, 0))
	if v, ok := astx.IntConst(pass, inner); !ok || v != 42 {
		t.Errorf("IntConst=%d,%v want 42,true", v, ok)
	}
}

func checkFixture(t *testing.T, name string) (*analysis.Pass, *ast.File) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return checkPkg(t, "example.com/p", "p.go", string(src))
}

func exprsByText(root ast.Node) map[string]ast.Expr {
	out := map[string]ast.Expr{}
	ast.Inspect(root, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok {
			out[types.ExprString(e)] = e
		}
		return true
	})
	return out
}

func declsByName(f *ast.File) map[string]*ast.FuncDecl {
	out := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			out[fd.Name.Name] = fd
		}
	}
	return out
}

func mustExpr(t *testing.T, src string) ast.Expr {
	t.Helper()
	e, err := parser.ParseExpr(src)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func texts(es []ast.Expr) string {
	var out []string
	for _, e := range es {
		out = append(out, types.ExprString(e))
	}
	return strings.Join(out, " | ")
}

func TestWordAndOperatorHelpers(t *testing.T) {
	for in, want := range map[string]string{"getUser": "get", "zipcode": "zipcode", "APIKey": "a", "": ""} {
		if got := astx.FirstWord(in); got != want {
			t.Errorf("FirstWord(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"confirmationCode": "confirmation Code", "api_key": "api key", "APIKey": "API Key",
		"zipcode": "zipcode", "a-b": "a b", "x__y": "x y", "": "",
	} {
		if got := strings.Join(astx.SplitWords(in), " "); got != want {
			t.Errorf("SplitWords(%q) = %q, want %q", in, got, want)
		}
	}
	for op, want := range map[token.Token]token.Token{
		token.LSS: token.GTR, token.GTR: token.LSS, token.LEQ: token.GEQ, token.GEQ: token.LEQ, token.EQL: token.EQL,
	} {
		if got := astx.FlipComparison(op); got != want || !astx.IsComparison(op) {
			t.Errorf("FlipComparison(%v) = %v (comparison %v), want %v", op, got, astx.IsComparison(op), want)
		}
	}
	if !astx.IsComparison(token.NEQ) || astx.IsComparison(token.ADD) {
		t.Error("IsComparison must accept != and refuse +")
	}
}

func TestSyntaxOnlyHelpers(t *testing.T) {
	for src, want := range map[string]bool{`"Content-Type"`: true, "`CONTENT-TYPE`": true, `"other"`: false, "contentType": false, "'c'": false} {
		if got := astx.EqualFoldStringLiteral(mustExpr(t, src), "content-type"); got != want {
			t.Errorf("EqualFoldStringLiteral(%s) = %v, want %v", src, got, want)
		}
	}
	for src, want := range map[string]string{"f": "f", "pkg.Fn": "Fn", "f()": ""} {
		if got := astx.CalleeName(mustExpr(t, src)); got != want {
			t.Errorf("CalleeName(%s) = %q, want %q", src, got, want)
		}
	}
	for src, want := range map[string]string{
		`slog.Info("m", "k", v, "k2", w)`: `"m" | v | w`, `l.InfoContext(ctx, "m", "k", v)`: `"m" | v`, `f()`: "",
	} {
		if got := texts(astx.EvenOffsetArgs(mustExpr(t, src).(*ast.CallExpr))); got != want {
			t.Errorf("EvenOffsetArgs(%s) = %s, want %s", src, got, want)
		}
	}
	for src, want := range map[string]string{"a + b + c": "a | b | c", "a + (b + c)": "a | (b + c)", "a*b + c": "a * b | c"} {
		if got := texts(astx.ConcatOperands(mustExpr(t, src).(*ast.BinaryExpr), nil)); got != want {
			t.Errorf("ConcatOperands(%s) = %s, want %s", src, got, want)
		}
	}
	call := mustExpr(t, "f(a, b)").(*ast.CallExpr)
	if astx.ArgAt(call, 1) != call.Args[1] || astx.ArgAt(call, 2) != nil || astx.ArgAt(call, -1) != nil || astx.ArgAt(nil, 0) != nil {
		t.Error("ArgAt must return the argument in range and nil outside it")
	}
}

func renderDirectives(format string, argCount int) string {
	var out []string
	for d := range astx.FormatDirectives(format, argCount) {
		mark := ""
		if d.Invalid {
			mark = "!"
		}
		out = append(out, fmt.Sprintf("%s@%d%s>%d", format[d.Start:d.End], d.Arg, mark, d.NextArg))
	}
	return strings.Join(out, " ")
}

func TestFormatDirectives(t *testing.T) {
	for _, tc := range []struct {
		format string
		args   int
		want   string
	}{
		{"%d and %s", 2, "%d@0>1 %s@1>2"},
		{"100%% of %v", 1, "%%@0>0 %v@0>1"},
		{"%+08.3f", 1, "%+08.3f@0>1"},
		{"%[2]d %d", 3, "%[2]d@1>2 %d@2>3"},
		{"%*d", 2, "%*d@1>2"},
		{"%.*f", 2, "%.*f@1>2"},
		{"%[2]*[1]d", 2, "%[2]*[1]d@0>1"},
		{"%d %d", 1, "%d@0>1 %d@1>1"},
		{"%[3]d", 2, "%[3]d@0!>0"},
		{"%[x]d", 2, "%[x]d@0!>0"},
		{"%[+1]d", 2, "%[+1]d@0!>0"},
		{"%[1", 2, "%[1@0!>0"},
		{"%[1]5d", 2, "%[1]5d@0!>0"},
		{"%[1].2f", 2, "%[1].2f@0!>0"},
		{"tail %", 1, "%@0!>0"},
		{"no verbs", 1, ""},
	} {
		if got := renderDirectives(tc.format, tc.args); got != tc.want {
			t.Errorf("FormatDirectives(%q, %d) = %q, want %q", tc.format, tc.args, got, tc.want)
		}
	}
	var shapes []string
	for d := range astx.FormatDirectives("%[1]*d %#x", 2) {
		shapes = append(shapes, fmt.Sprintf("%c star=%v indexed=%v flags=%q", d.Verb, d.Star, d.Indexed, d.Flags))
	}
	if got := strings.Join(shapes, "; "); got != `d star=true indexed=true flags=""; x star=false indexed=false flags="#"` {
		t.Errorf("star, index and flags of each directive = %s", got)
	}
	for d := range astx.FormatDirectives("%d %d", 2) {
		if d.Arg != 0 {
			t.Fatalf("stopping after the first directive still yielded %+v", d)
		}
		break
	}
	for format, want := range map[string]int{"%5.2f rest": 5, "%%": 0, "%": 0, "%[9": 0} {
		if got := astx.FormatVerbLen(format, 0); got != want {
			t.Errorf("FormatVerbLen(%q) = %d, want %d", format, got, want)
		}
	}
}

func TestCallAndSelectorNaming(t *testing.T) {
	pass, f := checkFixture(t, "typed.go")
	exprs := exprsByText(f)
	for src, want := range map[string]string{
		"str.TrimSpace(s)":        "TrimSpace|strings.TrimSpace|strings.TrimSpace|strings.TrimSpace|true",
		`local("x")`:              "local|||p.local|true",
		`(local)("y")`:            "local||||false",
		"gen[int](n)":             "gen||||false",
		"pair[int, string](n, s)": "pair||||false",
		"t.Get()":                 "Get||||true",
		"(func() literal)()":      "||||false",
	} {
		fun := exprs[src].(*ast.CallExpr).Fun
		name := ""
		if fn := astx.Callee(pass, fun); fn != nil {
			name = fn.Name()
		}
		_, direct := astx.CalleeFunc(pass, fun)
		got := fmt.Sprintf("%s|%s|%s|%s|%v", name, astx.QualifiedFunc(pass, fun), astx.PkgFuncName(pass, fun), astx.QualifiedCallee(pass, fun), direct)
		if got != want {
			t.Errorf("%s: callee|qualified|pkgfunc|qualifiedcallee|direct = %s, want %s", src, got, want)
		}
	}
	for src, want := range map[string]string{
		"str.TrimSpace": "strings|", "t.Get": "|T", "pt.Val": "|T", "arr[n].Get": "|T", "err.Error": "|", "time.Time": "time|",
	} {
		sel := exprs[src].(*ast.SelectorExpr)
		if got := astx.PkgPathOf(pass, sel) + "|" + astx.ReceiverTypeName(pass, sel.X); got != want {
			t.Errorf("%s: package path|receiver type = %s, want %s", src, got, want)
		}
	}
	for name, want := range map[string]bool{"Get": true, "Val": true, "local": false} {
		fn := pass.TypesInfo.Defs[declsByName(f)[name].Name].(*types.Func)
		if got := astx.ReceiverIs(fn, "example.com/p", "T"); got != want || astx.ReceiverIs(fn, "example.com/p", "Named") {
			t.Errorf("ReceiverIs(%s, T) = %v, want %v, and never Named", name, got, want)
		}
	}
	if got := astx.RecvBaseName(declsByName(f)["Get"]) + "|" + astx.RecvBaseName(declsByName(f)["local"]); got != "T|" {
		t.Errorf("RecvBaseName(Get)|RecvBaseName(local) = %s, want T|", got)
	}
}

func TestRootObjectsAndMentions(t *testing.T) {
	pass, f := checkFixture(t, "typed.go")
	exprs := exprsByText(f)
	for src, want := range map[string]string{
		"&arr[n].n": "arr", "*ppt": "ppt", "arr[1:]": "arr", "t.m": "t", "str.TrimSpace": "TrimSpace",
		"(answer)": "answer", "-n": "", "int64(n)": "",
	} {
		got := ""
		if obj := astx.RootObj(pass, exprs[src]); obj != nil {
			got = obj.Name()
		}
		if got != want {
			t.Errorf("RootObj(%s) = %q, want %q", src, got, want)
		}
	}
	n := pass.TypesInfo.ObjectOf(exprs["n"].(*ast.Ident))
	for src, want := range map[string]bool{"&arr[n].n": true, "t.m": false} {
		if got := astx.MentionsObj(pass, exprs[src], n); got != want || astx.MentionsAny(pass, exprs[src], map[types.Object]bool{n: true}) != want {
			t.Errorf("%s mentions n = %v, want %v from both MentionsObj and MentionsAny", src, got, want)
		}
	}
	if astx.MentionsObj(pass, nil, n) || astx.MentionsObj(pass, exprs["-n"], nil) || astx.MentionsAny(pass, exprs["-n"], nil) || astx.MentionsAny(pass, nil, map[types.Object]bool{n: true}) {
		t.Error("a nil node, a nil object or an empty set mentions nothing")
	}
	if astx.RootObj(pass, nil) != nil || astx.UnwrapConversion(pass, nil) != nil {
		t.Error("a nil expression has no root object and unwraps to nil")
	}
}

func constantsOf(pass *analysis.Pass, e ast.Expr) string {
	var got []string
	if v, ok := astx.IntConst(pass, e); ok {
		got = append(got, fmt.Sprintf("int %d", v))
	}
	if v, ok := astx.BoolConst(pass, e); ok {
		got = append(got, fmt.Sprintf("bool %v", v))
	}
	if v, ok := astx.StringConstant(pass, e); ok {
		got = append(got, fmt.Sprintf("string %q", v))
	}
	return strings.Join(got, ",")
}

func predicatesTrue(pass *analysis.Pass, preds map[string]func(types.Type) bool, name string) string {
	var typ types.Type
	if obj := pass.Pkg.Scope().Lookup(name); obj != nil {
		typ = obj.Type()
	}
	var got []string
	for _, pred := range slices.Sorted(maps.Keys(preds)) {
		if preds[pred](typ) {
			got = append(got, pred)
		}
	}
	return strings.Join(got, ",")
}

func TestConstantsAndTypePredicates(t *testing.T) {
	pass, f := checkFixture(t, "typed.go")
	exprs := exprsByText(f)
	for src, want := range map[string]string{
		"(answer)": "int 42", "yes": "bool true", "word": `string "word"`, "n": "", "s": "",
	} {
		if got := constantsOf(pass, exprs[src]); got != want {
			t.Errorf("constants of %s = %q, want %q", src, got, want)
		}
	}
	if _, ok := astx.IntConst(pass, nil); ok {
		t.Error("IntConst(nil) reported a constant")
	}
	if _, ok := astx.BoolConst(pass, nil); ok {
		t.Error("BoolConst(nil) reported a constant")
	}
	for src, want := range map[string]bool{"t.m": true, "nm": true, "arr[1:]": false} {
		if _, got := astx.MapUnderlying(pass, exprs[src]); got != want {
			t.Errorf("MapUnderlying(%s) ok = %v, want %v", src, got, want)
		}
	}
	if _, ok := astx.MapUnderlying(pass, ast.NewIdent("unknown")); ok {
		t.Error("MapUnderlying of an untyped expression reported a map")
	}
	preds := map[string]func(types.Type) bool{
		"string": astx.IsString, "bool": astx.IsBoolType, "int": astx.IsIntType, "any": astx.IsEmptyInterface,
		"error": astx.IsErrorType, "printf": astx.IsPrintfFunc, "clock": astx.IsClockFunc, "cancel": astx.IsCancelFunc,
	}
	for name, want := range map[string]string{
		"word": "string", "ok": "bool", "answer": "int", "box": "any", "err": "error", "local": "printf",
		"now": "clock", "stop": "cancel", "plain": "", "fixed": "", "gen": "", "t": "", "": "",
	} {
		if got := predicatesTrue(pass, preds, name); got != want {
			t.Errorf("predicates true for %q = %q, want %q", name, got, want)
		}
	}
	ppt := pass.Pkg.Scope().Lookup("ppt").Type()
	if !astx.IsNamed(astx.DerefAll(ppt), "example.com/p", "T") || astx.IsNamed(astx.Deref(ppt), "example.com/p", "T") || astx.IsNamedDeref(nil, "example.com/p", "T") {
		t.Error("DerefAll must strip every pointer level, Deref exactly one, and a nil type is never named")
	}
}

func TestStructLiteralsAndParams(t *testing.T) {
	pass, f := checkFixture(t, "typed.go")
	exprs := exprsByText(f)
	if n := len(maps.Collect(astx.StructLitFields(pass, nil))) + len(maps.Collect(astx.StructLitFields(pass, exprs["[]int{…}"].(*ast.CompositeLit)))); n != 0 {
		t.Errorf("a nil literal and a slice literal yielded %d struct fields", n)
	}
	for field := range astx.StructLitFields(pass, exprs["T{…}"].(*ast.CompositeLit)) {
		if field.Name() != "n" {
			t.Errorf("keyed literal field = %s, want n", field.Name())
		}
		break
	}
	if len(astx.ParamObjects(pass, nil)) != 0 || len(astx.ParamIndexes(pass, nil)) != 0 {
		t.Error("a nil signature has no parameters")
	}
	unnamed := mustExpr(t, "func(int, string) {}").(*ast.FuncLit).Type
	if len(astx.ParamIndexes(pass, unnamed)) != 0 || len(astx.ParamObjects(pass, unnamed)) != 0 {
		t.Error("unnamed parameters have no objects to index")
	}
	var seen []string
	for fn := range astx.EachFuncDecl(pass) {
		seen = append(seen, fn.Name())
		break
	}
	funcs := astx.CollectFuncs(pass)
	if !slices.Equal(seen, []string{"Get"}) || len(astx.FuncDecls(pass)) != 9 || len(funcs) != 9 || funcs["use"][0] != declsByName(f)["use"] {
		t.Errorf("first function %v, %d declarations, %d names", seen, len(astx.FuncDecls(pass)), len(funcs))
	}
}

func TestFunctionBodiesAndLiterals(t *testing.T) {
	_, f := checkPkg(t, "example.com/p", "p.go", `package p
func declared()
func outer() func() {
	inner := func() { _ = func() {} }
	return inner
}
var top = func() {}
`)
	outer := declsByName(f)["outer"]
	var nested []*ast.BlockStmt
	astx.CollectLiterals(outer.Body, &nested)
	if len(astx.AllFuncs(f)) != 4 || len(astx.AllBodies(f)) != 4 || len(nested) != 2 {
		t.Errorf("AllFuncs=%d AllBodies=%d nested literals=%d, want 4, 4, 2", len(astx.AllFuncs(f)), len(astx.AllBodies(f)), len(nested))
	}
	lit := outer.Body.List[0].(*ast.AssignStmt).Rhs[0].(*ast.FuncLit)
	if astx.BodyOf(outer) != outer.Body || astx.BodyOf(lit) != lit.Body || astx.BodyOf(outer.Name) != nil || astx.BodyOf(declsByName(f)["declared"]) != nil {
		t.Error("BodyOf must return the body of a declaration or literal and nil otherwise")
	}
	discarded := astx.DiscardedCalls(mustExpr(t, `func() {
		go a()
		defer b()
		_ = c()
		_, _ = d()
		x := e()
		_, y := f()
		_ = 1
		_, _ = g(), h()
	}`))
	var names []string
	for call := range discarded {
		names = append(names, astx.CalleeName(call.Fun))
	}
	slices.Sort(names)
	if got := strings.Join(names, ""); got != "abcd" || len(astx.DiscardedCalls(nil)) != 0 {
		t.Errorf("discarded calls = %q, want abcd, and none for a nil node", got)
	}
}

func TestDirectRecover(t *testing.T) {
	pass, f := checkFixture(t, "flow.go")
	checked := 0
	for name, decl := range declsByName(f) {
		isRec, isNot := strings.HasPrefix(name, "rec"), strings.HasPrefix(name, "not")
		if !isRec && !isNot {
			continue
		}
		checked++
		if got := astx.DirectRecover(pass, decl.Body); got != isRec {
			t.Errorf("DirectRecover(%s) = %v, want %v", name, got, isRec)
		}
	}
	if checked != 18 {
		t.Fatalf("checked %d fixture functions, want 18", checked)
	}
}

func TestBindingsDefersAndCallResolution(t *testing.T) {
	pass, f := checkFixture(t, "flow.go")
	decls := declsByName(f)
	bound := map[types.Object]ast.Expr{}
	ast.Inspect(decls["bind"].Body, func(n ast.Node) bool {
		astx.RecordLocalBindings(pass, n, bound)
		return true
	})
	var got []string
	for obj, rhs := range bound {
		got = append(got, obj.Name()+"="+types.ExprString(rhs))
	}
	slices.Sort(got)
	if want := `a=1 b="two" c=os.Open("f") d=a`; strings.Join(got, " ") != want {
		t.Errorf("bindings = %q, want %q", got, want)
	}

	owner := map[*ast.BlockStmt]string{}
	for name, d := range decls {
		owner[d.Body] = name
	}
	var deferred []string
	for body := range astx.DeferredBodies(pass, func(*ast.File) bool { return true }) {
		deferred = append(deferred, owner[body])
	}
	if want := []string{"", "cleanup", "cleanup", "close", "gen"}; !slices.Equal(deferred, want) {
		t.Errorf("deferred bodies belong to %q, want %q", deferred, want)
	}
	for range astx.DeferredBodies(pass, func(*ast.File) bool { return false }) {
		t.Error("an excluded file yielded a deferred body")
	}
	for body := range astx.DeferredBodies(pass, func(*ast.File) bool { return true }) {
		if owner[body] != "" {
			t.Errorf("stopping after the first body still yielded %s", owner[body])
		}
		break
	}

	funcs := astx.CollectFuncs(pass)
	methods := map[string][]*ast.FuncDecl{"S.close": {decls["close"]}}
	exprs := exprsByText(decls["defers"])
	for src, want := range map[string]*ast.FuncDecl{
		"cleanup()": decls["cleanup"], "s.close()": decls["close"], "s.inner.close()": nil,
		"twin()": nil, "os.Exit(1)": nil, "gen[int](2)": nil, "(cleanup)()": nil,
	} {
		if got := astx.ResolveCall(pass, exprs[src].(*ast.CallExpr).Fun, funcs, methods); got != want {
			t.Errorf("ResolveCall(%s) = %v, want %v", src, got, want)
		}
	}
}

func TestStdlibAndGOROOTDetection(t *testing.T) {
	inRoot := filepath.Join(build.Default.GOROOT, "src", "fake", "a.go")
	for _, tc := range []struct {
		pkgPath, file  string
		goroot, stdlib bool
	}{
		{"fake", inRoot, true, true},
		{"fake", filepath.Join("mod", "testdata", "src", "fake", "a.go"), false, false},
		{"example.com/fake", "a.go", false, false},
	} {
		pass, f := checkPkg(t, tc.pkgPath, tc.file, "package fake\n")
		if got := astx.InGOROOT(pass, f); got != tc.goroot {
			t.Errorf("InGOROOT(%s) = %v, want %v", tc.file, got, tc.goroot)
		}
		if got := astx.IsStdlib(pass); got != tc.stdlib {
			t.Errorf("IsStdlib(%s in %s) = %v, want %v", tc.pkgPath, tc.file, got, tc.stdlib)
		}
	}
	pass, _ := checkPkg(t, "fake", inRoot, "package fake\n")
	pass.Files = nil
	if astx.IsStdlib(pass) {
		t.Error("a package with no files counted as stdlib")
	}
}
