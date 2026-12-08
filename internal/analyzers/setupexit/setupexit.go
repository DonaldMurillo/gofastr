// Package setupexit reports the two ways a setup error in a package main
// that hands the process to framework.Main or framework.MainFunc fails to
// reach it: a process exit outside func main, and a call statement that
// drops the error it returns.
package setupexit

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

const frameworkPath = "github.com/DonaldMurillo/gofastr/framework"

var Analyzer = &analysis.Analyzer{
	Name: "setupexit",
	Doc:  "report log.Fatal, os.Exit and syscall.Exit outside func main, and call statements that drop an error, in an app run by framework.Main or framework.MainFunc",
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
	reportExits(pass, body, lits)
	reportDroppedErrors(pass)
	return nil, nil
}

func reportExits(pass *analysis.Pass, body *span, lits []span) {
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
}

// reportDroppedErrors reports each call statement outside _test.go files
// whose last result is an error, in file order.
func reportDroppedErrors(pass *analysis.Pass) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if st, ok := n.(*ast.ExprStmt); ok {
				if call, ok := st.X.(*ast.CallExpr); ok && dropsError(pass, call) {
					pass.Reportf(call.Pos(), "%s drops the error it returns: check it, and during setup return it so framework.MainFunc can report it", types.ExprString(call.Fun))
				}
			}
			return true
		})
	}
}

func dropsError(pass *analysis.Pass, call *ast.CallExpr) bool {
	t := pass.TypesInfo.TypeOf(call)
	if tuple, ok := t.(*types.Tuple); ok {
		if tuple.Len() == 0 {
			return false
		}
		t = tuple.At(tuple.Len() - 1).Type()
	}
	if t == nil || !types.Identical(t, types.Universe.Lookup("error").Type()) {
		return false
	}
	return !neverFails(typeutil.Callee(pass.TypesInfo, call))
}

// neverFails reports whether the callee is an fmt print function, whose
// write error to a terminal or response has nowhere useful to go, or a
// Write, WriteByte, WriteRune or WriteString method of strings.Builder or
// bytes.Buffer, which always return nil.
func neverFails(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "fmt":
		return strings.HasPrefix(fn.Name(), "Print") || strings.HasPrefix(fn.Name(), "Fprint")
	case "strings", "bytes":
		switch fn.Name() {
		case "Write", "WriteByte", "WriteRune", "WriteString":
		default:
			return false
		}
		recv := fn.Signature().Recv()
		if recv == nil {
			return false
		}
		ptr, ok := recv.Type().(*types.Pointer)
		if !ok {
			return false
		}
		named, ok := ptr.Elem().(*types.Named)
		return ok && (named.Obj().Name() == "Builder" || named.Obj().Name() == "Buffer")
	}
	return false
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
