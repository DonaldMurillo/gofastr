// Package setupexit reports a process exit outside func main in a package
// main that hands the process to framework.Main or framework.MainFunc.
package setupexit

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

const frameworkPath = "github.com/DonaldMurillo/gofastr/framework"

var Analyzer = &analysis.Analyzer{
	Name: "setupexit",
	Doc:  "report log.Fatal, os.Exit and syscall.Exit outside func main in an app run by framework.Main or framework.MainFunc",
	Run:  run,
}

type span struct{ from, to token.Pos }

func (s span) holds(p token.Pos) bool { return s.from <= p && p < s.to }

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Name() != "main" || !handsOff(pass) {
		return nil, nil
	}
	body, lits := mainBody(pass)
	if body == nil {
		return nil, nil
	}
	var hits []*ast.Ident
	for id, obj := range pass.TypesInfo.Uses {
		if isExit(obj) && !inMain(id.Pos(), body, lits) && !inTestFile(pass, id.Pos()) {
			hits = append(hits, id)
		}
	}
	slices.SortFunc(hits, func(a, b *ast.Ident) int { return cmp.Compare(a.Pos(), b.Pos()) })
	for _, id := range hits {
		obj := pass.TypesInfo.Uses[id]
		pass.Reportf(id.Pos(), "%s.%s outside func main ends the process before framework.MainFunc can report the error: return the error to main instead", obj.Pkg().Name(), obj.Name())
	}
	return nil, nil
}

// handsOff reports whether code of the package outside its _test.go files
// refers to framework.Main or framework.MainFunc, called from main, from a
// function main calls, or taken as a value.
func handsOff(pass *analysis.Pass) bool {
	for id, obj := range pass.TypesInfo.Uses {
		if isFrameworkMain(obj) && !inTestFile(pass, id.Pos()) {
			return true
		}
	}
	return false
}

// mainBody returns the span of func main's body and the spans of the
// function literals inside it.
func mainBody(pass *analysis.Pass) (*span, []span) {
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Name.Name != "main" || fd.Body == nil {
				continue
			}
			var lits []span
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if lit, ok := n.(*ast.FuncLit); ok {
					lits = append(lits, span{lit.Pos(), lit.End()})
				}
				return true
			})
			return &span{fd.Body.Pos(), fd.Body.End()}, lits
		}
	}
	return nil, nil
}

func isFrameworkMain(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != frameworkPath {
		return false
	}
	return fn.Name() == "Main" || fn.Name() == "MainFunc"
}

func isExit(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "os", "syscall":
		return fn.Name() == "Exit"
	case "log":
		switch fn.Name() {
		case "Fatal", "Fatalf", "Fatalln":
			return true
		}
	}
	return false
}

func inMain(p token.Pos, body *span, lits []span) bool {
	if !body.holds(p) {
		return false
	}
	for _, l := range lits {
		if l.holds(p) {
			return false
		}
	}
	return true
}

func inTestFile(pass *analysis.Pass, p token.Pos) bool {
	for _, f := range pass.Files {
		if f.FileStart <= p && p < f.FileEnd {
			return pathflow.IsTestFile(pass, f)
		}
	}
	return true
}
