// Package errleak reports an error's text sent to a client: on a 5xx
// response, in a JSON-RPC internal error, or encoding/json's own decode
// text on any error answer, and an error type rebuilt from a callback's
// error text, which loses the code the callback chose. Log the error and
// send a fixed message, use handler.JSONErrorDetail for a decode error,
// and pass a typed error through with errors.AsType first.
package errleak

import (
	"go/ast"
	"go/token"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

var Analyzer = &analysis.Analyzer{
	Name:      "errleak",
	Doc:       "forbids sending an error's text to the client on a 5xx response or inside a JSON-RPC internal-error response, encoding/json's error text in 4xx/5xx HTTP and JSON-RPC error responses, and rebuilding a typed error from its own text; log it and write a fixed message instead",
	Run:       run,
	FactTypes: []analysis.Fact{(*rawJSONErr)(nil), (*foreignErr)(nil)},
}

const (
	serverErrMsg = "sends an internal error's text on a 5xx response: a server-side error string carries DSNs, paths and SQL to the client — log it and write a fixed message"
	internalMsg  = "sends an internal error's text in a JSON-RPC internal-error response: a server-side error string carries DSNs, paths and SQL to the caller — log it and answer a fixed message (core/mcp callTool's \"internal tool error\")"
)

func run(pass *analysis.Pass) (any, error) {
	reported := map[*ast.CallExpr]bool{}
	for _, f := range astx.ProdFiles(pass) {
		scanDirectErrorCalls(pass, f, reported)
	}
	decls := astx.FuncsWithBodies(pass)
	c := summarize(pass, decls)
	for _, fd := range decls {
		checkDecode(pass, c, fd, reported)
		checkRewrap(pass, c, fd)
	}
	return nil, nil
}

func scanDirectErrorCalls(pass *analysis.Pass, f *ast.File, reported map[*ast.CallExpr]bool) {
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if msg := directLeakMessage(pass, call.Args); msg != "" {
			reportFirstErrorText(pass, call, msg, reported)
		}
		return true
	})
}

func directLeakMessage(pass *analysis.Pass, args []ast.Expr) string {
	switch {
	case hasServerErrorStatus(pass, args):
		return serverErrMsg
	case hasInternalCodeArg(args):
		return internalMsg
	}
	return ""
}

func reportFirstErrorText(pass *analysis.Pass, call *ast.CallExpr, msg string, reported map[*ast.CallExpr]bool) {
	for _, arg := range call.Args {
		if pos := firstErrorText(pass, arg); pos.IsValid() {
			pass.Reportf(pos, "%s", msg)
			reported[call] = true
			return
		}
	}
}

func hasServerErrorStatus(pass *analysis.Pass, args []ast.Expr) bool {
	for _, a := range args {
		if n, ok := astx.IntConst(pass, a); ok && n >= 500 && n <= 599 {
			return true
		}
	}
	return false
}

func hasInternalCodeArg(args []ast.Expr) bool {
	for _, a := range args {
		if id, ok := a.(*ast.Ident); ok && strings.Contains(id.Name, "Internal") {
			return true
		}
	}
	return false
}

func firstErrorText(pass *analysis.Pass, expr ast.Expr) token.Pos {
	var formatted token.Pos
	for call := range errorTexts(pass, expr) {
		if len(call.Args) == 0 {
			return call.Pos()
		}
		if !formatted.IsValid() {
			formatted = call.Pos()
		}
	}
	return formatted
}
