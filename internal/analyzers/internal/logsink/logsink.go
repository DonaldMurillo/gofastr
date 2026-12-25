// Package logsink names the log-sink call shapes controlbytes and
// recoverlog share: which calls carry a value toward the operator's
// terminal or log, and which of their arguments carry it.
package logsink

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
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
var Shapes = buildShapes(nil)

// ForPass returns the shared log-sink shapes with terminal-stream locals
// resolved lazily once for pass rather than re-scanned per call.
func ForPass(pass *analysis.Pass) []Shape {
	var cached map[types.Object]bool
	return buildShapes(func(p *analysis.Pass) map[types.Object]bool {
		if p == pass {
			if cached == nil {
				cached = stdStreamLocals(p)
			}
			return cached
		}
		return stdStreamLocals(p)
	})
}

func buildShapes(locals func(*analysis.Pass) map[types.Object]bool) []Shape {
	if locals == nil {
		locals = stdStreamLocals
	}
	return []Shape{
		{Name: "slog.String/slog.Any", Matches: matchSlogAttr, Args: ValueArg1},
		{Name: SlogLevels, Matches: matchSlogLevel, Args: astx.EvenOffsetArgs},
		{Name: "slog.Log key-value", Matches: matchSlogLog, Args: slogLogArgs},
		{Name: "std log print", Matches: matchStdLog, Args: allArgs},
		{
			Name:    "stdout/stderr print",
			Matches: func(pass *analysis.Pass, call *ast.CallExpr) bool { return matchStdStream(pass, call, locals) },
			Args:    stdStreamArgs,
		},
	}
}

func allArgs(call *ast.CallExpr) []ast.Expr { return call.Args }

func slogLogArgs(call *ast.CallExpr) []ast.Expr {
	var out []ast.Expr
	for i := 2; i < len(call.Args); i += 2 {
		out = append(out, call.Args[i])
	}
	return out
}

func stdStreamArgs(call *ast.CallExpr) []ast.Expr {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "F") {
		return call.Args[1:]
	}
	return call.Args
}

func matchSlogAttr(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	name := astx.PkgFuncName(pass, sel)
	return name == "slog.String" || name == "slog.Any"
}

func matchSlogLevel(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "Debug", "Info", "Warn", "Error",
		"DebugContext", "InfoContext", "WarnContext", "ErrorContext":
		return isLoggerOrPkg(pass, sel, "log/slog", "Logger")
	}
	return false
}

func matchSlogLog(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Log" && isLoggerOrPkg(pass, sel, "log/slog", "Logger")
}

func matchStdLog(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "Print", "Printf", "Println",
		"Fatal", "Fatalf", "Fatalln", "Panic", "Panicf", "Panicln":
		return isLoggerOrPkg(pass, sel, "log", "Logger")
	}
	return false
}

func isLoggerOrPkg(pass *analysis.Pass, sel *ast.SelectorExpr, pkg, typeName string) bool {
	if astx.PkgPathOf(pass, sel) == pkg {
		return true
	}
	tv, ok := pass.TypesInfo.Types[sel.X]
	return ok && astx.IsNamed(astx.Deref(tv.Type), pkg, typeName)
}

func matchStdStream(pass *analysis.Pass, call *ast.CallExpr, locals func(*analysis.Pass) map[types.Object]bool) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if (sel.Sel.Name == "WriteString" || sel.Sel.Name == "Write") && isOSStdStream(pass, sel.X) {
		return true
	}
	switch astx.PkgFuncName(pass, sel) {
	case "fmt.Print", "fmt.Printf", "fmt.Println":
		return true
	case "fmt.Fprint", "fmt.Fprintf", "fmt.Fprintln":
		return len(call.Args) > 0 && isStdStreamTarget(pass, call.Args[0], locals)
	}
	return false
}

func isStdStreamTarget(pass *analysis.Pass, arg ast.Expr, locals func(*analysis.Pass) map[types.Object]bool) bool {
	if isOSStdStream(pass, arg) {
		return true
	}
	id, ok := ast.Unparen(arg).(*ast.Ident)
	return ok && locals(pass)[pass.TypesInfo.ObjectOf(id)]
}

func isOSStdStream(pass *analysis.Pass, e ast.Expr) bool {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Stdout" && sel.Sel.Name != "Stderr") {
		return false
	}
	return astx.PkgPathOf(pass, sel) == "os"
}

// ValueArg1 returns the value argument of a two-argument key-value call
// (offset 1).
func ValueArg1(call *ast.CallExpr) []ast.Expr {
	if len(call.Args) >= 2 {
		return call.Args[1:2]
	}
	return nil
}

func stdStreamLocals(pass *analysis.Pass) map[types.Object]bool {
	out := map[types.Object]bool{}
	nonStd := map[types.Object]bool{}
	for _, f := range astx.ProdFiles(pass) {
		scanStdBindings(pass, f, out, nonStd)
	}
	for obj := range nonStd {
		delete(out, obj)
	}
	return out
}

func scanStdBindings(pass *analysis.Pass, f *ast.File, out, nonStd map[types.Object]bool) {
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			bindStdPairs(pass, x.Lhs, x.Rhs, out, nonStd)
		case *ast.ValueSpec:
			bindStdIdents(pass, x.Names, x.Values, out, nonStd)
		}
		return true
	})
}

func bindStdPairs(pass *analysis.Pass, lhs, rhs []ast.Expr, out, nonStd map[types.Object]bool) {
	for i, l := range lhs {
		if id, ok := l.(*ast.Ident); ok && i < len(rhs) {
			recordStdBinding(pass, id, rhs[i], out, nonStd)
		}
	}
}

func bindStdIdents(pass *analysis.Pass, names []*ast.Ident, vals []ast.Expr, out, nonStd map[types.Object]bool) {
	for i, name := range names {
		if i < len(vals) {
			recordStdBinding(pass, name, vals[i], out, nonStd)
		}
	}
}

func recordStdBinding(pass *analysis.Pass, id *ast.Ident, rhs ast.Expr, out, nonStd map[types.Object]bool) {
	obj := pass.TypesInfo.ObjectOf(id)
	if obj == nil {
		return
	}
	if isOSStdStream(pass, rhs) {
		out[obj] = true
	} else {
		nonStd[obj] = true
	}
}
