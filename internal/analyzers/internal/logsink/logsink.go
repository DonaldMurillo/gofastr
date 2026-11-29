// Package logsink names the log-sink call shapes controlbytes and
// recoverlog share: which calls carry a value toward the operator's
// terminal or log, and which of their arguments carry it.
package logsink

import (
	"go/ast"
	"go/types"
	"strings"
	"sync"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

// Shape is one sink call shape: its name for diagnostics, which calls
// match, and which arguments carry the logged value.
type Shape struct {
	Name    string
	Matches func(pass *analysis.Pass, call *ast.CallExpr) bool
	Args    func(call *ast.CallExpr) []ast.Expr
}

// SlogLevels names the shared slog level-call shape.
const SlogLevels = "slog.Debug/Info/Warn/Error key-value"

// Shapes are the log sinks both analyzers list: slog.String/slog.Any
// values, the key-value logger levels on a receiver or package-level,
// slog.Log, the std log package (Print*, and the Fatal* and Panic*
// families, which print the message before they exit or panic), fmt
// print to os.Stdout/os.Stderr, and the streams' own WriteString/Write.
var Shapes = []Shape{
	{
		Name: "slog.String/slog.Any",
		Matches: func(pass *analysis.Pass, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok {
				return false
			}
			switch astx.PkgFuncName(pass, sel) {
			case "slog.String", "slog.Any":
				return true
			}
			return false
		},
		Args: ValueArg1,
	},
	{
		Name: SlogLevels,
		Matches: func(pass *analysis.Pass, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok {
				return false
			}
			switch sel.Sel.Name {
			case "Debug", "Info", "Warn", "Error",
				"DebugContext", "InfoContext", "WarnContext", "ErrorContext":
			default:
				return false
			}
			if astx.PkgPathOf(pass, sel) == "log/slog" {
				return true
			}
			tv, ok := pass.TypesInfo.Types[sel.X]
			if !ok {
				return false
			}
			return astx.IsNamed(astx.Deref(tv.Type), "log/slog", "Logger")
		},
		Args: astx.EvenOffsetArgs,
	},
	{
		Name: "slog.Log key-value",
		Matches: func(pass *analysis.Pass, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Log" {
				return false
			}
			if astx.PkgPathOf(pass, sel) == "log/slog" {
				return true
			}
			tv, ok := pass.TypesInfo.Types[sel.X]
			return ok && astx.IsNamed(astx.Deref(tv.Type), "log/slog", "Logger")
		},
		Args: func(call *ast.CallExpr) []ast.Expr {
			var out []ast.Expr
			for i := 2; i < len(call.Args); i += 2 {
				out = append(out, call.Args[i])
			}
			return out
		},
	},
	{
		Name: "std log print",
		Matches: func(pass *analysis.Pass, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok {
				return false
			}
			switch sel.Sel.Name {
			case "Print", "Printf", "Println",
				"Fatal", "Fatalf", "Fatalln", "Panic", "Panicf", "Panicln":
			default:
				return false
			}
			if astx.PkgPathOf(pass, sel) == "log" {
				return true
			}
			tv, ok := pass.TypesInfo.Types[sel.X]
			return ok && astx.IsNamed(astx.Deref(tv.Type), "log", "Logger")
		},
		Args: func(call *ast.CallExpr) []ast.Expr { return call.Args },
	},
	{
		Name: "stdout/stderr print",
		Matches: func(pass *analysis.Pass, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok {
				return false
			}
			if sel.Sel.Name == "WriteString" || sel.Sel.Name == "Write" {
				if wsel, ok := ast.Unparen(sel.X).(*ast.SelectorExpr); ok &&
					(wsel.Sel.Name == "Stdout" || wsel.Sel.Name == "Stderr") && astx.PkgPathOf(pass, wsel) == "os" {
					return true
				}
			}
			switch astx.PkgFuncName(pass, sel) {
			case "fmt.Print", "fmt.Printf", "fmt.Println":
				return true
			case "fmt.Fprint", "fmt.Fprintf", "fmt.Fprintln":
			default:
				return false
			}
			if len(call.Args) == 0 {
				return false
			}
			if wsel, ok := ast.Unparen(call.Args[0]).(*ast.SelectorExpr); ok {
				if wsel.Sel.Name != "Stdout" && wsel.Sel.Name != "Stderr" {
					return false
				}
				return astx.PkgPathOf(pass, wsel) == "os"
			}
			if id, ok := ast.Unparen(call.Args[0]).(*ast.Ident); ok {
				return stdStreamLocals(pass)[pass.TypesInfo.ObjectOf(id)]
			}
			return false
		},
		Args: func(call *ast.CallExpr) []ast.Expr {
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "F") {
				return call.Args[1:]
			}
			return call.Args
		},
	},
}

// ValueArg1 returns the value argument of a two-argument key-value call
// (offset 1).
func ValueArg1(call *ast.CallExpr) []ast.Expr {
	if len(call.Args) >= 2 {
		return call.Args[1:2]
	}
	return nil
}

var stdLocalsMemo = struct {
	sync.Mutex
	byPass map[*analysis.Pass]map[types.Object]bool
}{byPass: map[*analysis.Pass]map[types.Object]bool{}}

func stdStreamLocals(pass *analysis.Pass) map[types.Object]bool {
	stdLocalsMemo.Lock()
	defer stdLocalsMemo.Unlock()
	if m, ok := stdLocalsMemo.byPass[pass]; ok {
		return m
	}
	out := map[types.Object]bool{}
	nonStd := map[types.Object]bool{}
	isStdStream := func(e ast.Expr) bool {
		sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Stdout" && sel.Sel.Name != "Stderr") {
			return false
		}
		return astx.PkgPathOf(pass, sel) == "os"
	}
	bind := func(id *ast.Ident, rhs ast.Expr) {
		obj := pass.TypesInfo.ObjectOf(id)
		if obj == nil {
			return
		}
		if isStdStream(rhs) {
			out[obj] = true
		} else {
			nonStd[obj] = true
		}
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				return true
			case *ast.AssignStmt:
				for i, l := range x.Lhs {
					if id, ok := l.(*ast.Ident); ok && i < len(x.Rhs) {
						bind(id, x.Rhs[i])
					}
				}
			case *ast.ValueSpec:
				for i, name := range x.Names {
					if i < len(x.Values) {
						bind(name, x.Values[i])
					}
				}
			}
			return true
		})
	}
	for obj := range nonStd {
		delete(out, obj)
	}
	stdLocalsMemo.byPass[pass] = out
	return out
}
