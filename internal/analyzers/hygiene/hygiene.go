// Package hygiene holds emptyerrbranch and clienttimeout, gates on bug classes
// the repository has driven to zero: a report from either is a regression.
package hygiene

import (
	"go/ast"
	"go/types"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

// EmptyErrBranchAnalyzer forbids `if err != nil {}` with an empty body.
var EmptyErrBranchAnalyzer = &analysis.Analyzer{
	Name: "emptyerrbranch",
	Doc:  "forbids an error branch with an empty body; handle it, or say why ignoring is right",
	Run:  runEmptyErrBranch,
}

func runEmptyErrBranch(pass *analysis.Pass) (any, error) {
	eachFile(pass, func(f *ast.File) {
		ast.Inspect(f, func(n ast.Node) bool {
			ifs, ok := n.(*ast.IfStmt)
			if !ok || ifs.Body == nil || len(ifs.Body.List) != 0 {
				return true
			}
			bin, ok := ifs.Cond.(*ast.BinaryExpr)
			if !ok || !isErrorTyped(pass, bin.X) {
				return true
			}
			pass.Reportf(ifs.Pos(),
				"error branch with an empty body: the check reads as handling and does nothing. Handle it, or drop the branch and assign to _ where ignoring is deliberate")
			return true
		})
	})
	return nil, nil
}

// ClientTimeoutAnalyzer forbids an http.Client literal with no Timeout, the
// http.Get, Post, Head and PostForm helpers and any read of
// http.DefaultClient, unless the file deadlines its calls with
// context.WithTimeout or context.WithDeadline.
var ClientTimeoutAnalyzer = &analysis.Analyzer{
	Name: "clienttimeout",
	Doc:  "forbids a zero-timeout HTTP client: an http.Client literal with no Timeout, the http.Get/Post/Head/PostForm sugar, or http.DefaultClient",
	Run:  runClientTimeout,
}

const bareClientMsg = "zero-timeout HTTP client: %s waits forever on an unresponsive peer, so one wedged endpoint holds the caller (and its goroutine) indefinitely — use a client with a Timeout, or deadline the request context"

func runClientTimeout(pass *analysis.Pass) (any, error) {
	eachFile(pass, func(f *ast.File) {
		fileDeadlined := fileDeadlinesCalls(pass, f)
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || !isHTTPClient(pass, lit.Type) {
				return true
			}
			for _, el := range lit.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Timeout" {
						return true
					}
				}
			}
			if !fileDeadlined {
				pass.Reportf(lit.Pos(),
					"http.Client with no Timeout: the zero value waits forever, so one unresponsive peer holds the caller (and its goroutine) indefinitely")
			}
			return true
		})

		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CallExpr:
				q := astx.PkgFuncName(pass, v.Fun)
				switch q {
				case "http.Get", "http.Post", "http.Head", "http.PostForm":
					if !fileDeadlined {
						pass.Reportf(v.Pos(), bareClientMsg, q)
					}
				}
				return true
			case *ast.SelectorExpr:
				id, ok := v.X.(*ast.Ident)
				if !ok || v.Sel.Name != "DefaultClient" {
					return true
				}
				pkg, ok := pass.TypesInfo.Uses[id].(*types.PkgName)
				if !ok || pkg.Imported().Path() != "net/http" {
					return true
				}
				if !fileDeadlined {
					pass.Reportf(v.Pos(), bareClientMsg, "http.DefaultClient")
				}
				return true
			}
			return true
		})
	})
	return nil, nil
}

func fileDeadlinesCalls(pass *analysis.Pass, f *ast.File) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch astx.PkgFuncName(pass, call.Fun) {
		case "context.WithTimeout", "context.WithDeadline":
			found = true
		}
		return !found
	})
	return found
}

func eachFile(pass *analysis.Pass, fn func(*ast.File)) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		fn(f)
	}
}

func isErrorTyped(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Type == nil {
		return false
	}
	named, ok := tv.Type.(*types.Named)
	return ok && named.Obj() != nil && named.Obj().Name() == "error"
}

func isHTTPClient(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Type == nil {
		return false
	}
	named, ok := tv.Type.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == "Client" && named.Obj().Pkg().Path() == "net/http"
}
