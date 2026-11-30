// Package errleak reports an error's text sent to a client: on a 5xx
// response, in a JSON-RPC internal error, or encoding/json's own decode
// text on any error answer, and an error type rebuilt from a callback's
// error text, which loses the code the callback chose. Log the error and
// send a fixed message, use handler.JSONErrorDetail for a decode error,
// and pass a typed error through with errors.AsType first.
package errleak

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name:      "errleak",
	Doc:       "forbids sending an error's text to the client on a 5xx response or inside a JSON-RPC internal-error response, encoding/json's error text in 4xx/5xx HTTP and JSON-RPC error responses, and rebuilding a typed error from its own text; log it and write a fixed message instead",
	Run:       run,
	FactTypes: []analysis.Fact{(*rawJSONErr)(nil), (*foreignErr)(nil)},
}

const internalMsg = "sends an internal error's text in a JSON-RPC internal-error response: a server-side error string carries DSNs, paths and SQL to the caller — log it and answer a fixed message (core/mcp callTool's \"internal tool error\")"

func run(pass *analysis.Pass) (any, error) {
	reported := map[*ast.CallExpr]bool{}
	var decls []*ast.FuncDecl
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				decls = append(decls, fd)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var message string
			switch {
			case hasServerErrorStatus(pass, call.Args):
				message = "sends an internal error's text on a 5xx response: a server-side error string carries DSNs, paths and SQL to the client — log it and write a fixed message"
			case hasInternalCodeArg(pass, call.Args):
				message = internalMsg
			}
			if message != "" {
				for _, arg := range call.Args {
					if pos := firstErrorText(pass, arg); pos.IsValid() {
						pass.Reportf(pos, "%s", message)
						reported[call] = true
						break
					}
				}
			}
			return true
		})
	}
	c := summarize(pass, decls)
	for _, fd := range decls {
		checkDecode(pass, c, fd, reported)
		checkRewrap(pass, c, fd)
	}
	return nil, nil
}

func hasServerErrorStatus(pass *analysis.Pass, args []ast.Expr) bool {
	for _, a := range args {
		tv, ok := pass.TypesInfo.Types[a]
		if !ok || tv.Value == nil {
			continue
		}
		n, ok := constant.Int64Val(constant.ToInt(tv.Value))
		if !ok {
			continue
		}
		if n >= 500 && n <= 599 {
			return true
		}
	}
	return false
}

func hasInternalCodeArg(pass *analysis.Pass, args []ast.Expr) bool {
	for _, a := range args {
		id, ok := a.(*ast.Ident)
		if !ok {
			continue
		}
		if strings.Contains(id.Name, "Internal") {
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

var errorInterface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
