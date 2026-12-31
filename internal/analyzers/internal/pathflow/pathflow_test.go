package pathflow_test

import (
	"go/ast"
	"go/parser"
	"go/types"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

type guardFact struct{}

func (*guardFact) AFact()         {}
func (*guardFact) String() string { return "guard" }

func newGuardFact() analysis.Fact { return new(guardFact) }

func osSink(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr) (ast.Expr, bool) {
	switch pathflow.QualifiedFunc(pass, call.Fun) {
	case "os.WriteFile", "os.Remove":
		return pathflow.ArgAt(call, 0), true
	case "os.Mkdir":
		return pathflow.ArgAt(call, 0), false
	case "os.OpenFile":
		if pathflow.HasWriteFlag(pathflow.Resolve(pass, pathflow.ArgAt(call, 1), bound, 0)) {
			return pathflow.ArgAt(call, 0), true
		}
	}
	return nil, false
}

func sinksOf(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr, pkgFuncs map[string][]*ast.FuncDecl, helpers map[*ast.FuncDecl]map[int]bool) []pathflow.SinkArg {
	p, leaf := osSink(pass, call, bound)
	if p == nil {
		return pathflow.HelperSinkArgs(pass, call, pkgFuncs, helpers)
	}
	return []pathflow.SinkArg{{Path: p, Leaf: leaf}}
}

func resolvedHere(pass *analysis.Pass, body *ast.BlockStmt, s pathflow.SinkArg, bound map[types.Object]ast.Expr, isGuard pathflow.GuardFunc, sink ast.Node) bool {
	return pathflow.GuardsPath(pass, body, s.Path, bound, isGuard, sink) ||
		pathflow.SymlinkResolved(pass, s.Path, bound, body, sink) ||
		(s.Leaf && pathflow.LstatLeafCheck(pass, body, s.Path, bound, sink))
}

func isClean(pass *analysis.Pass) func(*ast.CallExpr) bool {
	return func(c *ast.CallExpr) bool { return pathflow.QualifiedFunc(pass, c.Fun) == "path/filepath.Clean" }
}

func verdict(pass *analysis.Pass, fn *ast.FuncDecl, call *ast.CallExpr, p ast.Expr, pkgFuncs map[string][]*ast.FuncDecl, isGuard pathflow.GuardFunc) string {
	bound := pathflow.PathBindings(pass, fn.Body)
	params := pathflow.CallerParams(pass, fn, bound)
	_, isParam := pathflow.SinkParam(pass, p, bound, pathflow.ParamIndexes(pass, fn))
	var held []string
	for _, c := range []struct {
		name string
		ok   bool
	}{
		{"joins", pathflow.JoinsUnderRooty(pass, p, bound, params, pkgFuncs, isGuard)},
		{"guarded", pathflow.GuardsPath(pass, fn.Body, p, bound, isGuard, call)},
		{"resolved", pathflow.SymlinkResolved(pass, p, bound, fn.Body, call)},
		{"parent", pathflow.ContainedParent(pass, p, bound, fn.Body, call)},
		{"lstat", pathflow.LstatLeafCheck(pass, fn.Body, p, bound, call)},
		{"clean", pathflow.MentionsCall(pass, p, bound, isClean(pass), 0)},
		{"param", isParam},
	} {
		if c.ok {
			held = append(held, c.name)
		}
	}
	return "<" + strings.Join(held, ",") + ">"
}

var verdictProbe = &analysis.Analyzer{
	Name:      "pathflowverdict",
	Doc:       "reports what each pathflow question answers for the path of every direct os sink",
	FactTypes: []analysis.Fact{new(guardFact)},
	Run: func(pass *analysis.Pass) (any, error) {
		pkgFuncs := pathflow.CollectFuncs(pass)
		isGuard := pathflow.SymlinkGuards(pass, newGuardFact)
		for _, fn := range pathflow.FuncsWithBodies(pass) {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if p, _ := osSink(pass, call, nil); p != nil {
					pass.Reportf(call.Pos(), "%s", verdict(pass, fn, call, p, pkgFuncs, isGuard))
				}
				return true
			})
		}
		return nil, nil
	},
}

func reportSinks(pass *analysis.Pass, fn *ast.FuncDecl, bound map[types.Object]ast.Expr, params map[types.Object]bool, pkgFuncs map[string][]*ast.FuncDecl, isGuard pathflow.GuardFunc, helpers map[*ast.FuncDecl]map[int]bool) {
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			pathflow.ReportSink(pass, fn.Body, call, bound, params, pkgFuncs, isGuard, helpers, sinksOf, resolvedHere, "write", "escapes")
		}
		return true
	})
}

var sinkProbe = &analysis.Analyzer{
	Name:      "pathflowsink",
	Doc:       "reports an unresolved sink under a root the way rootwrite and rootread do",
	FactTypes: []analysis.Fact{new(guardFact)},
	Run: func(pass *analysis.Pass) (any, error) {
		isGuard := pathflow.SymlinkGuards(pass, newGuardFact)
		pkgFuncs := pathflow.CollectFuncs(pass)
		helpers := pathflow.HelperSinkParams(pass, pkgFuncs, sinksOf, resolvedHere, isGuard)
		for _, fn := range pathflow.FuncsWithBodies(pass) {
			bound := pathflow.PathBindings(pass, fn.Body)
			reportSinks(pass, fn, bound, pathflow.CallerParams(pass, fn, bound), pkgFuncs, isGuard, helpers)
		}
		return nil, nil
	},
}

var bareProbe = &analysis.Analyzer{
	Name:      "pathflowbare",
	Doc:       "reports sinks with no function index, bindings or helper table, and marks the helpers found without an index",
	FactTypes: []analysis.Fact{new(guardFact)},
	Run: func(pass *analysis.Pass) (any, error) {
		isGuard := pathflow.SymlinkGuards(pass, newGuardFact)
		helpers := pathflow.HelperSinkParams(pass, nil, sinksOf, resolvedHere, isGuard)
		for _, f := range pass.Files {
			if pathflow.IsTestFile(pass, f) {
				continue
			}
			for _, d := range f.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				if helpers[fn] != nil {
					pass.Reportf(fn.Pos(), "sink helper")
				}
				reportSinks(pass, fn, nil, pathflow.ParamObjects(pass, fn), nil, isGuard, nil)
			}
		}
		return nil, nil
	},
}

func TestPathQuestionsAnswerPerSink(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), verdictProbe, "joins", "contain", "guards")
}

func TestReportSinkFollowsHelpers(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), sinkProbe, "helpers")
}

func TestReportSinkWithoutIndexesSeesOnlyInlineSinks(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), bareProbe, "bare")
}

func TestNothingToWalkAnswersNothing(t *testing.T) {
	e := ast.NewIdent("p")
	isGuard := func(*types.Func) bool { return true }
	if pathflow.InTestFile(nil, nil) {
		t.Error("a nil node counted as inside a test file")
	}
	if len(pathflow.Bindings(nil, nil)) != 0 || len(pathflow.PathBindings(nil, nil)) != 0 {
		t.Error("a nil body bound something")
	}
	if pathflow.ContainmentChecked(nil, nil, nil, nil, nil, nil, 0, e) {
		t.Error("a nil body counted as a containment check")
	}
	if pathflow.GuardsPath(nil, &ast.BlockStmt{}, e, nil, nil, e) || pathflow.GuardsPath(nil, &ast.BlockStmt{}, nil, nil, isGuard, e) {
		t.Error("a path counted as guarded with no guard predicate or no path")
	}
	if got := pathflow.Resolve(nil, e, nil, 8); got != e {
		t.Errorf("Resolve past its depth returned %v, want the expression unchanged", got)
	}
	params := map[types.Object]bool{}
	pathflow.AddRangeVars(nil, nil, nil, params)
	if len(params) != 0 {
		t.Errorf("AddRangeVars over a nil body added %d params", len(params))
	}
	bare := &ast.FuncDecl{Name: e, Type: &ast.FuncType{}}
	if name, idx := pathflow.RootyParam(bare), pathflow.RootyParamIndex(bare, "root"); name != "" || idx != -1 {
		t.Errorf("a signature with no parameter list gave %q at %d", name, idx)
	}
}

func TestNamePredicates(t *testing.T) {
	for name, want := range map[string]bool{"root": true, "BaseDir": true, "workdir": true, "name": false, "": false} {
		if got := pathflow.RootyName(name); got != want {
			t.Errorf("RootyName(%q) = %v, want %v", name, got, want)
		}
	}
	for src, want := range map[string]bool{"os.O_RDONLY": false, "os.O_WRONLY|os.O_CREATE": true, "flags | os.O_APPEND": true, "0": false} {
		e, err := parser.ParseExpr(src)
		if err != nil {
			t.Fatal(err)
		}
		if got := pathflow.HasWriteFlag(e); got != want {
			t.Errorf("HasWriteFlag(%s) = %v, want %v", src, got, want)
		}
	}
}

func TestRootyParamAndIndex(t *testing.T) {
	for src, want := range map[string]struct {
		name string
		idx  int
	}{
		"func(name, root string) {}":       {"root", 1},
		"func(int, baseDir string) {}":     {"baseDir", 1},
		"func(name string, n int) {}":      {"", -1},
		"func(a, b string, dir string) {}": {"dir", 2},
		"func(string, string) {}":          {"", -1},
		"func() {}":                        {"", -1},
	} {
		e, err := parser.ParseExpr(src)
		if err != nil {
			t.Fatal(err)
		}
		decl := &ast.FuncDecl{Name: ast.NewIdent("f"), Type: e.(*ast.FuncLit).Type}
		name := pathflow.RootyParam(decl)
		if idx := pathflow.RootyParamIndex(decl, name); name != want.name || idx != want.idx {
			t.Errorf("%s: rooty param %q at %d, want %q at %d", src, name, idx, want.name, want.idx)
		}
	}
}
