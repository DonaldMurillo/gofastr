package appgen

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
)

// The generated main hands its setup to framework.MainFunc, which reads
// the command line before the setup opens the database: main is the one
// call, and buildApp returns its errors instead of exiting.
func TestMainBuildsTheAppInsideMainFunc(t *testing.T) {
	t.Parallel()
	for _, bp := range []appspec.AppSpec{
		{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}},
		{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Admin: appspec.AppSpecAdmin{Enabled: true}},
			Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}}},
	} {
		src := RenderAppSpecMain(bp)
		if err := clitest.MainHandsOff([]byte(src)); err != nil {
			t.Error(err)
		}
		checkBuildApp(t, renderedFuncs(t, src)["buildApp"])
	}
}

// Every setup error the generated app can meet returns up to MainFunc: the
// auth battery's Init error through registerAuth and RegisterGenerated, and
// an unreadable locales/ through translatorOption, into buildApp's return.
func TestSetupErrorsReturnToBuildApp(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Auth: appspec.AppSpecAuth{Enabled: true}}}
	app := renderedFuncs(t, RenderAppSpecApp(bp))
	main := renderedFuncs(t, RenderAppSpecMain(bp))
	i18n := renderedFuncs(t, appSpecI18nGo)
	for _, c := range []struct {
		fn     *ast.FuncDecl
		callee string
	}{
		{app["registerAuth"], "authMgr.Init"},
		{app["RegisterGenerated"], "registerAuth"},
		{main["buildApp"], "RegisterGenerated"},
		{main["buildApp"], "translatorOption"},
		{i18n["translatorOption"], "i18n.LoadJSONCatalog"},
	} {
		if c.fn == nil {
			t.Fatalf("no function calls %s", c.callee)
		}
		if !returnsErrorOf(c.fn, c.callee) {
			t.Errorf("%s does not return the error of %s:\n%s", c.fn.Name.Name, c.callee, bodyText(c.fn))
		}
	}
}

// returnsErrorOf reports whether fn takes err from a call of callee and
// returns it from the if that tests it, in either the
// `if err := callee(); err != nil` form or `x, err := callee()` followed
// by `if err != nil`.
func returnsErrorOf(fn *ast.FuncDecl, callee string) bool {
	list := fn.Body.List
	for i, st := range list {
		if ifs, ok := st.(*ast.IfStmt); ok && assignsErrFrom(ifs.Init, callee) && returnsErr(ifs) {
			return true
		}
		if assignsErrFrom(st, callee) && i+1 < len(list) {
			if ifs, ok := list[i+1].(*ast.IfStmt); ok && ifs.Init == nil && returnsErr(ifs) {
				return true
			}
		}
	}
	return false
}

func assignsErrFrom(st ast.Stmt, callee string) bool {
	as, ok := st.(*ast.AssignStmt)
	if !ok || len(as.Rhs) != 1 {
		return false
	}
	call, ok := as.Rhs[0].(*ast.CallExpr)
	if !ok || exprText(call.Fun) != callee {
		return false
	}
	last, ok := as.Lhs[len(as.Lhs)-1].(*ast.Ident)
	return ok && last.Name == "err"
}

// returnsErr reports whether ifs tests err != nil and its body returns a
// last result that holds err.
func returnsErr(ifs *ast.IfStmt) bool {
	if exprText(ifs.Cond) != "err != nil" || len(ifs.Body.List) != 1 {
		return false
	}
	ret, ok := ifs.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) == 0 {
		return false
	}
	holds := false
	ast.Inspect(ret.Results[len(ret.Results)-1], func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "err" {
			holds = true
		}
		return !holds
	})
	return holds
}

func renderedFuncs(t *testing.T, src string) map[string]*ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok {
			funcs[fn.Name.Name] = fn
		}
	}
	return funcs
}

// checkBuildApp requires buildApp to return its errors and end by
// returning the App.
func checkBuildApp(t *testing.T, build *ast.FuncDecl) {
	t.Helper()
	if build == nil {
		t.Fatal("no buildApp")
	}
	if text := bodyText(build); strings.Contains(text, "log.Fatal") || strings.Contains(text, "framework.Main(") {
		t.Errorf("buildApp exits instead of returning its error:\n%s", text)
	}
	last := build.Body.List[len(build.Body.List)-1]
	if ret, ok := last.(*ast.ReturnStmt); !ok || len(ret.Results) != 3 || exprText(ret.Results[0]) != "fwApp" {
		t.Errorf("buildApp does not end by returning fwApp")
	}
}

func bodyText(fn *ast.FuncDecl) string {
	if fn == nil {
		return ""
	}
	var parts []string
	for _, st := range fn.Body.List {
		parts = append(parts, nodeText(st))
	}
	return strings.Join(parts, "\n")
}

func nodeText(n ast.Node) string {
	var b strings.Builder
	_ = printer.Fprint(&b, token.NewFileSet(), n)
	return b.String()
}

func exprText(e ast.Expr) string { return nodeText(e) }
