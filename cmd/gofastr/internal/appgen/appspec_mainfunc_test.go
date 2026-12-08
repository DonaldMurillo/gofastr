package appgen

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
)

// The generated main hands its setup to framework.MainFunc, which reads
// the command line before the setup opens the database: main is the one
// call, and buildApp returns its errors instead of exiting.
func TestMainBuildsTheAppInsideMainFunc(t *testing.T) {
	for _, bp := range []appspec.AppSpec{
		{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}},
		{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Admin: appspec.AppSpecAdmin{Enabled: true}},
			Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}}},
	} {
		funcs := renderedFuncs(t, RenderAppSpecMain(bp))
		if got := bodyText(funcs["main"]); got != "framework.MainFunc(buildApp)" {
			t.Errorf("main is %q, want only framework.MainFunc(buildApp)", got)
		}
		checkBuildApp(t, funcs["buildApp"])
	}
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
