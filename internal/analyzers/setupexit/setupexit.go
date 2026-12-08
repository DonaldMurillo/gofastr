// Package setupexit reports a process exit outside func main in an app
// whose main hands the process to framework.Main or framework.MainFunc.
package setupexit

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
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
	if pass.Pkg.Name() != "main" {
		return nil, nil
	}
	body, lits := mainBody(pass)
	if body == nil {
		return nil, nil
	}
	for id, obj := range pass.TypesInfo.Uses {
		if !isExit(obj) || inMain(id.Pos(), body, lits) {
			continue
		}
		if f := fileOf(pass, id.Pos()); f == nil || pathflow.IsTestFile(pass, f) {
			continue
		}
		pass.Reportf(id.Pos(), "%s.%s outside func main ends the process before framework.MainFunc can report the error: return the error to main instead", obj.Pkg().Name(), obj.Name())
	}
	return nil, nil
}

// mainBody returns the body of a func main that calls framework.Main or
// framework.MainFunc, and the spans of the function literals inside it.
func mainBody(pass *analysis.Pass) (*span, []span) {
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Name.Name != "main" || fd.Body == nil {
				continue
			}
			var lits []span
			handsOff := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncLit:
					lits = append(lits, span{n.Pos(), n.End()})
				case *ast.CallExpr:
					handsOff = handsOff || isFrameworkMain(pass, n)
				}
				return true
			})
			if handsOff {
				return &span{fd.Body.Pos(), fd.Body.End()}, lits
			}
		}
	}
	return nil, nil
}

func isFrameworkMain(pass *analysis.Pass, call *ast.CallExpr) bool {
	fn, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Func)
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

func fileOf(pass *analysis.Pass, p token.Pos) *ast.File {
	for _, f := range pass.Files {
		if f.FileStart <= p && p < f.FileEnd {
			return f
		}
	}
	return nil
}
